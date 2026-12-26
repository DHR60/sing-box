package wireguard

import (
	"context"
	"encoding/binary"
	"net"
	"net/netip"
	"sync"
	"time"

	C "github.com/sagernet/sing-box/constant"
	"github.com/sagernet/sing-tun"
	"github.com/sagernet/sing-tun/gtcpip/header"
	E "github.com/sagernet/sing/common/exceptions"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"
)

const maxPeerUDPAuthEntriesPerSocket = 4096

type outboundOnlyPeerHandler struct{}

var _ tun.Handler = outboundOnlyPeerHandler{}

func (outboundOnlyPeerHandler) JudgeFlow(uint8, netip.AddrPort, netip.AddrPort, []byte) tun.FlowVerdict {
	return tun.FlowVerdict{Action: tun.ActionDrop}
}

func (outboundOnlyPeerHandler) NewConnectionEx(_ context.Context, conn net.Conn, _ M.Socksaddr, _ M.Socksaddr, onClose N.CloseHandlerFunc) {
	N.CloseOnHandshakeFailure(conn, onClose, E.New("inbound connection rejected on outbound-only WireGuard peer stack"))
}

func (outboundOnlyPeerHandler) NewPacketConnectionEx(_ context.Context, conn N.PacketConn, _ M.Socksaddr, _ M.Socksaddr, onClose N.CloseHandlerFunc) {
	N.CloseOnHandshakeFailure(conn, onClose, E.New("inbound packet connection rejected on outbound-only WireGuard peer stack"))
}

func (outboundOnlyPeerHandler) NewDNSPacket([]byte, M.Socksaddr, M.Socksaddr, N.PacketWriter) {
}

type peerUDPAuth struct {
	timeout time.Duration
	access  sync.RWMutex
	byLocal map[netip.AddrPort]*peerUDPSocketAuth
}

type peerUDPSocketAuth struct {
	parent          *peerUDPAuth
	local           netip.AddrPort
	connected       bool
	connectedRemote netip.AddrPort
	access          sync.RWMutex
	closed          bool
	remotes         map[netip.AddrPort]peerUDPAuthEntry
}

type peerConnectedUDPConn struct {
	net.Conn
	auth      *peerUDPSocketAuth
	closeOnce sync.Once
}

func (c *peerConnectedUDPConn) Close() error {
	var err error
	c.closeOnce.Do(func() {
		if c.auth != nil {
			c.auth.parent.unregister(c.auth)
		}
		err = c.Conn.Close()
	})
	return err
}

func (c *peerConnectedUDPConn) Upstream() any {
	return c.Conn
}

type peerUDPAuthEntry struct {
	deadline  time.Time
	confirmed bool
	inflight  int
}

type peerUDPSendToken struct {
	existedPrior bool
	wasConfirmed bool
	prevDeadline time.Time
}

func newPeerUDPAuth(timeout time.Duration) *peerUDPAuth {
	if timeout <= 0 {
		timeout = C.UDPTimeout
	}
	return &peerUDPAuth{
		timeout: timeout,
		byLocal: make(map[netip.AddrPort]*peerUDPSocketAuth),
	}
}

func normalizeAddrPort(ap netip.AddrPort) netip.AddrPort {
	if !ap.IsValid() {
		return netip.AddrPort{}
	}
	return netip.AddrPortFrom(ap.Addr().Unmap(), ap.Port())
}

func (a *peerUDPAuth) register(local netip.AddrPort) *peerUDPSocketAuth {
	local = normalizeAddrPort(local)
	socketAuth := &peerUDPSocketAuth{
		parent:  a,
		local:   local,
		remotes: make(map[netip.AddrPort]peerUDPAuthEntry),
	}
	a.access.Lock()
	a.byLocal[local] = socketAuth
	a.access.Unlock()
	return socketAuth
}

func (a *peerUDPAuth) registerConnected(local, remote netip.AddrPort) *peerUDPSocketAuth {
	local = normalizeAddrPort(local)
	remote = normalizeAddrPort(remote)
	socketAuth := &peerUDPSocketAuth{
		parent:          a,
		local:           local,
		connected:       true,
		connectedRemote: remote,
	}
	a.access.Lock()
	a.byLocal[local] = socketAuth
	a.access.Unlock()
	return socketAuth
}

func (a *peerUDPAuth) unregister(socketAuth *peerUDPSocketAuth) {
	if socketAuth == nil {
		return
	}
	a.access.Lock()
	if a.byLocal[socketAuth.local] == socketAuth {
		delete(a.byLocal, socketAuth.local)
	}
	a.access.Unlock()

	socketAuth.access.Lock()
	socketAuth.closed = true
	clear(socketAuth.remotes)
	socketAuth.access.Unlock()
}

func (a *peerUDPAuth) closeAll() {
	a.access.Lock()
	sockets := make([]*peerUDPSocketAuth, 0, len(a.byLocal))
	for _, s := range a.byLocal {
		sockets = append(sockets, s)
	}
	clear(a.byLocal)
	a.access.Unlock()

	for _, s := range sockets {
		s.access.Lock()
		s.closed = true
		clear(s.remotes)
		s.access.Unlock()
	}
}

// lookupInbound checks whether local is a registered unconnected UDP socket on
// this peerStack, and if so whether remote is currently authorized.
func (a *peerUDPAuth) lookupInbound(local, remote netip.AddrPort, now time.Time) (hasSocket bool, allowed bool) {
	local = normalizeAddrPort(local)
	a.access.RLock()
	socketAuth := a.byLocal[local]
	a.access.RUnlock()
	if socketAuth == nil {
		return false, false
	}
	return true, socketAuth.allows(remote, now)
}

func (s *peerUDPSocketAuth) beginSend(remote netip.AddrPort, now time.Time) peerUDPSendToken {
	remote = normalizeAddrPort(remote)
	s.access.Lock()
	defer s.access.Unlock()
	if s.closed {
		return peerUDPSendToken{}
	}
	entry, loaded := s.remotes[remote]
	if loaded && (entry.inflight > 0 || (entry.confirmed && !now.After(entry.deadline))) {
		token := peerUDPSendToken{
			existedPrior: true,
			wasConfirmed: entry.confirmed,
			prevDeadline: entry.deadline,
		}
		entry.inflight++
		s.remotes[remote] = entry
		return token
	}
	if len(s.remotes) >= maxPeerUDPAuthEntriesPerSocket {
		s.evictLocked(now)
	}
	s.remotes[remote] = peerUDPAuthEntry{
		deadline: now.Add(s.parent.timeout),
		inflight: 1,
	}
	return peerUDPSendToken{}
}

func (s *peerUDPSocketAuth) finishSend(remote netip.AddrPort, token peerUDPSendToken, ok bool, now time.Time) {
	remote = normalizeAddrPort(remote)
	s.access.Lock()
	defer s.access.Unlock()
	if s.closed {
		return
	}
	entry, loaded := s.remotes[remote]
	if !loaded {
		return
	}
	if entry.inflight > 0 {
		entry.inflight--
	}
	if ok {
		entry.confirmed = true
		newDeadline := now.Add(s.parent.timeout)
		if newDeadline.After(entry.deadline) {
			entry.deadline = newDeadline
		}
		s.remotes[remote] = entry
		return
	}
	if entry.confirmed {
		if token.existedPrior && token.wasConfirmed && token.prevDeadline.After(entry.deadline) {
			entry.deadline = token.prevDeadline
		}
		s.remotes[remote] = entry
		return
	}
	if entry.inflight == 0 {
		delete(s.remotes, remote)
		return
	}
	s.remotes[remote] = entry
}

func (s *peerUDPSocketAuth) allows(remote netip.AddrPort, now time.Time) bool {
	remote = normalizeAddrPort(remote)
	s.access.RLock()
	defer s.access.RUnlock()
	if s.closed {
		return false
	}
	if s.connected {
		return remote == s.connectedRemote
	}
	entry, loaded := s.remotes[remote]
	if !loaded {
		return false
	}
	if entry.inflight > 0 {
		return true
	}
	return entry.confirmed && !now.After(entry.deadline)
}

func (s *peerUDPSocketAuth) evictLocked(now time.Time) {
	for k, v := range s.remotes {
		if v.inflight == 0 && (!v.confirmed || now.After(v.deadline)) {
			delete(s.remotes, k)
		}
	}
	if len(s.remotes) < maxPeerUDPAuthEntriesPerSocket {
		return
	}
	var (
		oldestKey      netip.AddrPort
		oldestDeadline time.Time
		found          bool
	)
	for k, v := range s.remotes {
		if v.inflight > 0 {
			continue
		}
		if !found || v.deadline.Before(oldestDeadline) {
			oldestKey = k
			oldestDeadline = v.deadline
			found = true
		}
	}
	if found {
		delete(s.remotes, oldestKey)
	}
}

type parsedInboundPacket struct {
	ipVersion uint8
	protocol  uint8
	fragment  bool
	sourceIP  netip.Addr
	destIP    netip.Addr
	transport []byte
}

func parseInboundPacket(packet []byte) (parsedInboundPacket, bool) {
	if len(packet) == 0 {
		return parsedInboundPacket{}, false
	}
	switch packet[0] >> 4 {
	case 4:
		if len(packet) < header.IPv4MinimumSize {
			return parsedInboundPacket{}, false
		}
		ihl := int(packet[0]&0x0f) * 4
		totalLen := int(binary.BigEndian.Uint16(packet[2:4]))
		if ihl < header.IPv4MinimumSize || totalLen < ihl || totalLen > len(packet) {
			return parsedInboundPacket{}, false
		}
		flagsFrag := binary.BigEndian.Uint16(packet[6:8])
		fragment := (flagsFrag & 0x3fff) != 0 // MF (0x2000) or non-zero fragment offset (0x1fff)
		return parsedInboundPacket{
			ipVersion: 4,
			protocol:  packet[9],
			fragment:  fragment,
			sourceIP:  netip.AddrFrom4([4]byte(packet[12:16])),
			destIP:    netip.AddrFrom4([4]byte(packet[16:20])),
			transport: packet[ihl:totalLen],
		}, true
	case 6:
		if len(packet) < header.IPv6MinimumSize {
			return parsedInboundPacket{}, false
		}
		payloadLen := int(binary.BigEndian.Uint16(packet[4:6]))
		totalLen := header.IPv6MinimumSize + payloadLen
		if totalLen > len(packet) {
			return parsedInboundPacket{}, false
		}
		nextHeader := packet[6]
		offset := header.IPv6MinimumSize
		for {
			switch nextHeader {
			case 0, 43, 60: // Hop-by-Hop, Routing, Destination Options
				if offset+2 > totalLen {
					return parsedInboundPacket{}, false
				}
				extLen := (int(packet[offset+1]) + 1) * 8
				if offset+extLen > totalLen {
					return parsedInboundPacket{}, false
				}
				nextHeader = packet[offset]
				offset += extLen
			case 44: // Fragment Header
				if offset+8 > totalLen {
					return parsedInboundPacket{}, false
				}
				return parsedInboundPacket{
					ipVersion: 6,
					protocol:  packet[offset],
					fragment:  true,
					sourceIP:  netip.AddrFrom16([16]byte(packet[8:24])),
					destIP:    netip.AddrFrom16([16]byte(packet[24:40])),
					transport: packet[offset+8 : totalLen],
				}, true
			default:
				return parsedInboundPacket{
					ipVersion: 6,
					protocol:  nextHeader,
					fragment:  false,
					sourceIP:  netip.AddrFrom16([16]byte(packet[8:24])),
					destIP:    netip.AddrFrom16([16]byte(packet[24:40])),
					transport: packet[offset:totalLen],
				}, true
			}
		}
	default:
		return parsedInboundPacket{}, false
	}
}

func (s *peerStack) allowOutboundOnlyInbound(goStack *tun.Go, packet []byte, now time.Time) bool {
	parsed, ok := parseInboundPacket(packet)
	if !ok {
		return false
	}
	if parsed.fragment {
		// Allow fragmented packets into sing-tun's bounded reassembler.
		// Reassembled flows remain guarded by outboundOnlyPeerHandler (ActionDrop)
		// and unconnected UDP sockets re-verify remote authorization on read.
		return true
	}
	switch parsed.protocol {
	case uint8(header.TCPProtocolNumber):
		if len(parsed.transport) < header.TCPMinimumSize || goStack == nil {
			return false
		}
		srcPort := binary.BigEndian.Uint16(parsed.transport[0:2])
		dstPort := binary.BigEndian.Uint16(parsed.transport[2:4])
		return goStack.HasEndpoint(
			uint8(header.TCPProtocolNumber),
			netip.AddrPortFrom(parsed.destIP, dstPort),
			netip.AddrPortFrom(parsed.sourceIP, srcPort),
		)
	case uint8(header.UDPProtocolNumber):
		if len(parsed.transport) < header.UDPMinimumSize || s.udpAuth == nil {
			return false
		}
		srcPort := binary.BigEndian.Uint16(parsed.transport[0:2])
		dstPort := binary.BigEndian.Uint16(parsed.transport[2:4])
		local := netip.AddrPortFrom(parsed.destIP, dstPort)
		remote := netip.AddrPortFrom(parsed.sourceIP, srcPort)
		_, allowed := s.udpAuth.lookupInbound(local, remote, now)
		return allowed
	case uint8(header.ICMPv4ProtocolNumber):
		if parsed.ipVersion != 4 || len(parsed.transport) < header.ICMPv4MinimumSize {
			return false
		}
		switch header.ICMPv4Type(parsed.transport[0]) {
		case header.ICMPv4DstUnreachable, header.ICMPv4TimeExceeded, header.ICMPv4ParamProblem:
			return true
		default:
			return false
		}
	case uint8(header.ICMPv6ProtocolNumber):
		if parsed.ipVersion != 6 || len(parsed.transport) < header.ICMPv6MinimumSize {
			return false
		}
		switch header.ICMPv6Type(parsed.transport[0]) {
		case header.ICMPv6DstUnreachable, header.ICMPv6PacketTooBig, header.ICMPv6TimeExceeded, header.ICMPv6ParamProblem:
			return true
		default:
			return false
		}
	default:
		return false
	}
}
