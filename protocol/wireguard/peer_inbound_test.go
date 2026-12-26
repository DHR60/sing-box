package wireguard

import (
	"bytes"
	"context"
	"encoding/binary"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sagernet/sing-box/adapter"
	"github.com/sagernet/sing-box/log"
	"github.com/sagernet/sing-box/option"
	"github.com/sagernet/sing-tun"
	"github.com/sagernet/sing-tun/gtcpip/checksum"
	"github.com/sagernet/sing-tun/gtcpip/header"
	"github.com/sagernet/sing-wireguard"
	"github.com/sagernet/sing/common/buf"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"
	"github.com/sagernet/sing/service"

	"github.com/stretchr/testify/require"
)

type countingInboundRouter struct {
	adapter.Router
	tcpCount atomic.Int32
	udpCount atomic.Int32
	dnsCount atomic.Int32
}

func (r *countingInboundRouter) RouteConnectionEx(_ context.Context, conn net.Conn, _ adapter.InboundContext, onClose N.CloseHandlerFunc) {
	r.tcpCount.Add(1)
	if conn != nil {
		_ = conn.Close()
	}
	if onClose != nil {
		onClose(nil)
	}
}

func (r *countingInboundRouter) RoutePacketConnectionEx(_ context.Context, conn N.PacketConn, _ adapter.InboundContext, onClose N.CloseHandlerFunc) {
	r.udpCount.Add(1)
	if conn != nil {
		_ = conn.Close()
	}
	if onClose != nil {
		onClose(nil)
	}
}

func (r *countingInboundRouter) HijackDNSPacket(_ context.Context, _ []byte, _ N.PacketWriter, _ adapter.InboundContext) {
	r.dnsCount.Add(1)
}

func (r *countingInboundRouter) PreMatch(adapter.InboundContext, []byte) adapter.PreMatchResult {
	return adapter.PreMatchResult{}
}

func buildTestIPv4UDP(srcIP, dstIP [4]byte, srcPort, dstPort uint16, payload []byte) []byte {
	udpLen := header.UDPMinimumSize + len(payload)
	udpBuf := make([]byte, udpLen)
	binary.BigEndian.PutUint16(udpBuf[0:2], srcPort)
	binary.BigEndian.PutUint16(udpBuf[2:4], dstPort)
	binary.BigEndian.PutUint16(udpBuf[4:6], uint16(udpLen))
	copy(udpBuf[8:], payload)
	xsum := header.PseudoHeaderChecksum(header.UDPProtocolNumber, srcIP[:], dstIP[:], uint16(udpLen))
	xsum = checksum.Checksum(udpBuf, xsum)
	cs := ^xsum
	if cs == 0 {
		cs = 0xffff
	}
	binary.BigEndian.PutUint16(udpBuf[6:8], cs)
	return buildTestIPv4Packet(uint8(header.UDPProtocolNumber), srcIP, dstIP, udpBuf)
}

func buildTestIPv4TCP(srcIP, dstIP [4]byte, srcPort, dstPort uint16, seq, ack uint32, flags uint8) []byte {
	tcpBuf := make([]byte, header.TCPMinimumSize)
	binary.BigEndian.PutUint16(tcpBuf[0:2], srcPort)
	binary.BigEndian.PutUint16(tcpBuf[2:4], dstPort)
	binary.BigEndian.PutUint32(tcpBuf[4:8], seq)
	binary.BigEndian.PutUint32(tcpBuf[8:12], ack)
	tcpBuf[12] = 5 << 4
	tcpBuf[13] = flags
	binary.BigEndian.PutUint16(tcpBuf[14:16], 65535)
	xsum := header.PseudoHeaderChecksum(header.TCPProtocolNumber, srcIP[:], dstIP[:], uint16(len(tcpBuf)))
	xsum = checksum.Checksum(tcpBuf, xsum)
	binary.BigEndian.PutUint16(tcpBuf[16:18], ^xsum)
	return buildTestIPv4Packet(uint8(header.TCPProtocolNumber), srcIP, dstIP, tcpBuf)
}

func buildTestIPv4ICMP(srcIP, dstIP [4]byte, icmpType, icmpCode uint8, rest []byte) []byte {
	icmpBuf := make([]byte, 4+len(rest))
	icmpBuf[0] = icmpType
	icmpBuf[1] = icmpCode
	copy(icmpBuf[4:], rest)
	binary.BigEndian.PutUint16(icmpBuf[2:4], ^checksum.Checksum(icmpBuf, 0))
	return buildTestIPv4Packet(uint8(header.ICMPv4ProtocolNumber), srcIP, dstIP, icmpBuf)
}

func buildTestIPv6Packet(nextHeader uint8, srcIP, dstIP [16]byte, payload []byte) []byte {
	pkt := make([]byte, header.IPv6MinimumSize+len(payload))
	pkt[0] = 0x60
	binary.BigEndian.PutUint16(pkt[4:6], uint16(len(payload)))
	pkt[6] = nextHeader
	pkt[7] = 64
	copy(pkt[8:24], srcIP[:])
	copy(pkt[24:40], dstIP[:])
	copy(pkt[40:], payload)
	return pkt
}

func buildTestIPv6ICMP(srcIP, dstIP [16]byte, icmpType, icmpCode uint8, rest []byte) []byte {
	icmpBuf := make([]byte, 4+len(rest))
	icmpBuf[0] = icmpType
	icmpBuf[1] = icmpCode
	copy(icmpBuf[4:], rest)
	xsum := header.PseudoHeaderChecksum(header.ICMPv6ProtocolNumber, srcIP[:], dstIP[:], uint16(len(icmpBuf)))
	xsum = checksum.Checksum(icmpBuf, xsum)
	binary.BigEndian.PutUint16(icmpBuf[2:4], ^xsum)
	return buildTestIPv6Packet(uint8(header.ICMPv6ProtocolNumber), srcIP, dstIP, icmpBuf)
}

func fragmentIPv4Packet(pkt []byte, id uint16, fragPayloadSize int) [][]byte {
	ihl := int(pkt[0]&0x0f) * 4
	payload := pkt[ihl:]
	var frags [][]byte
	for offset := 0; offset < len(payload); offset += fragPayloadSize {
		end := min(offset+fragPayloadSize, len(payload))
		chunk := payload[offset:end]
		frag := make([]byte, ihl+len(chunk))
		copy(frag[:ihl], pkt[:ihl])
		binary.BigEndian.PutUint16(frag[2:4], uint16(len(frag)))
		binary.BigEndian.PutUint16(frag[4:6], id)
		flagsOff := uint16(offset / 8)
		if end < len(payload) {
			flagsOff |= 0x2000 // MF
		}
		binary.BigEndian.PutUint16(frag[6:8], flagsOff)
		frag[10], frag[11] = 0, 0
		var sum uint32
		for i := 0; i < ihl; i += 2 {
			sum += uint32(binary.BigEndian.Uint16(frag[i : i+2]))
		}
		for sum>>16 != 0 {
			sum = (sum & 0xffff) + (sum >> 16)
		}
		binary.BigEndian.PutUint16(frag[10:12], ^uint16(sum))
		copy(frag[ihl:], chunk)
		frags = append(frags, frag)
	}
	return frags
}

func buildTestIPv6UDP(srcIP, dstIP [16]byte, srcPort, dstPort uint16, payload []byte) []byte {
	udpLen := header.UDPMinimumSize + len(payload)
	udpBuf := make([]byte, udpLen)
	binary.BigEndian.PutUint16(udpBuf[0:2], srcPort)
	binary.BigEndian.PutUint16(udpBuf[2:4], dstPort)
	binary.BigEndian.PutUint16(udpBuf[4:6], uint16(udpLen))
	copy(udpBuf[8:], payload)
	xsum := header.PseudoHeaderChecksum(header.UDPProtocolNumber, srcIP[:], dstIP[:], uint16(udpLen))
	xsum = checksum.Checksum(udpBuf, xsum)
	cs := ^xsum
	if cs == 0 {
		cs = 0xffff
	}
	binary.BigEndian.PutUint16(udpBuf[6:8], cs)
	return buildTestIPv6Packet(uint8(header.UDPProtocolNumber), srcIP, dstIP, udpBuf)
}

func fragmentIPv6Packet(pkt []byte, id uint32, fragPayloadSize int) [][]byte {
	nextHeader := pkt[6]
	payload := pkt[header.IPv6MinimumSize:]
	var frags [][]byte
	for offset := 0; offset < len(payload); offset += fragPayloadSize {
		end := min(offset+fragPayloadSize, len(payload))
		chunk := payload[offset:end]
		fragPayload := make([]byte, 8+len(chunk))
		fragPayload[0] = nextHeader
		offFlags := uint16(offset) & 0xfff8
		if end < len(payload) {
			offFlags |= 0x0001 // M flag
		}
		binary.BigEndian.PutUint16(fragPayload[2:4], offFlags)
		binary.BigEndian.PutUint32(fragPayload[4:8], id)
		copy(fragPayload[8:], chunk)
		frag := buildTestIPv6Packet(44, [16]byte(pkt[8:24]), [16]byte(pkt[24:40]), fragPayload)
		frags = append(frags, frag)
	}
	return frags
}

func wrapPacketBuffer(raw []byte) *buf.Buffer {
	b := buf.NewSize(len(raw))
	_, _ = b.Write(raw)
	return b
}

func TestOutboundOnlyPeerStackInboundSecurity(t *testing.T) {
	privB64, _, _, _ := mustGenWGKeyPair(t)
	_, pubA, _, _ := mustGenWGKeyPair(t)
	_, pubPure, _, _ := mustGenWGKeyPair(t)

	router := &countingInboundRouter{}
	ctx := service.ContextWith[adapter.NetworkManager](t.Context(), recoveryTestNetworkManager{})
	raw, err := NewEndpoint(ctx, router, log.NewNOPFactory().Logger(), "wg-sec", option.WireGuardEndpointOptions{
		Address:    []netip.Prefix{netip.MustParsePrefix("10.77.0.1/24"), netip.MustParsePrefix("fd77::1/64")},
		PrivateKey: privB64,
		Peers: []option.WireGuardPeer{
			{Tag: "a", Address: "127.0.0.1", Port: 51820, PublicKey: pubA, AllowedIPs: []netip.Prefix{netip.MustParsePrefix("10.77.0.2/32")}},
			{Tag: "pure", Address: "127.0.0.1", Port: 51821, PublicKey: pubPure},
		},
	})
	require.NoError(t, err)
	ep := raw.(*Endpoint)
	require.NoError(t, ep.initialize())
	t.Cleanup(func() {
		_ = ep.close()
		_ = ep.device.Close()
	})
	ep.active = true
	ep.testStartDevice = func() error { return nil }
	ep.startup.Initialize(adapter.NewScope(t.Context(), log.NewNOPFactory().Logger()), log.NewNOPFactory().Logger(), true, nil)
	ep.startup.MarkPrepared()
	require.NoError(t, ep.ensureStarted(t.Context()))
	ep.startup.EnableInbound()

	peerStackA := ep.peers[0].stack
	require.True(t, peerStackA.outboundOnly)

	// 1. Before load, unmatched packets must be dropped WITHOUT lazily starting peerStack.
	localV4 := [4]byte{10, 77, 0, 1}
	spoofV4 := [4]byte{198, 51, 100, 99}
	require.NoError(t, peerStackA.writeInbound([]*buf.Buffer{
		wrapPacketBuffer(buildTestIPv4TCP(spoofV4, localV4, 40000, 8080, 1, 0, 0x02)),
		wrapPacketBuffer(buildTestIPv4UDP(spoofV4, localV4, 5353, 53, []byte("dns"))),
		wrapPacketBuffer(buildTestIPv4ICMP(spoofV4, localV4, uint8(header.ICMPv4Echo), 0, []byte{0, 1, 0, 1})),
	}))
	require.Nil(t, peerStackA.activeDev.Load(), "unmatched packets before dial must not load outbound-only peerStack")

	// 2. Load peerStackA and capture all outbound packets it emits.
	devA, err := peerStackA.load()
	require.NoError(t, err)
	var emittedMu sync.Mutex
	var emitted [][]byte
	devA.SetPacketWriter(func(packets []*buf.Buffer) error {
		emittedMu.Lock()
		for _, pkt := range packets {
			emitted = append(emitted, bytes.Clone(pkt.Bytes()))
		}
		emittedMu.Unlock()
		buf.ReleaseMulti(packets)
		return nil
	})
	snapshotEmitted := func() [][]byte {
		emittedMu.Lock()
		defer emittedMu.Unlock()
		out := make([][]byte, len(emitted))
		copy(out, emitted)
		return out
	}

	// 3. Unsolicited TCP SYN, stray TCP ACK/SYN-ACK, DNS UDP, ICMPv4/v6 Echo must all be dropped with zero routing and zero emitted packets (no RST / no Echo Reply).
	localV6 := netip.MustParseAddr("fd77::1").As16()
	spoofV6 := netip.MustParseAddr("2001:db8::99").As16()
	require.NoError(t, peerStackA.writeInbound([]*buf.Buffer{
		wrapPacketBuffer(buildTestIPv4TCP(spoofV4, localV4, 40001, 8080, 10, 0, 0x02)),
		wrapPacketBuffer(buildTestIPv4TCP(spoofV4, localV4, 40002, 8080, 10, 20, 0x10)),
		wrapPacketBuffer(buildTestIPv4TCP(spoofV4, localV4, 40003, 8080, 10, 20, 0x12)),
		wrapPacketBuffer(buildTestIPv4UDP(spoofV4, localV4, 40004, 53, []byte("fake-dns"))),
		wrapPacketBuffer(buildTestIPv4ICMP(spoofV4, localV4, uint8(header.ICMPv4Echo), 0, []byte{0, 1, 0, 1})),
		wrapPacketBuffer(buildTestIPv6ICMP(spoofV6, localV6, uint8(header.ICMPv6EchoRequest), 0, []byte{0, 1, 0, 1})),
	}))
	time.Sleep(40 * time.Millisecond)
	require.Zero(t, router.tcpCount.Load())
	require.Zero(t, router.udpCount.Load())
	require.Zero(t, router.dnsCount.Load())
	require.Empty(t, snapshotEmitted(), "unsolicited TCP/UDP/ICMP on outbound-only stack must not emit RST or Echo Reply")

	// 4. Unconnected UDP via peerPacketConn: authorize one remote, reject unsolicited/wrong-port/fragmented spoof, accept authorized & authorized fragmented reply.
	require.NoError(t, ep.link.Start())
	pc, err := newPeerPacketConn(t.Context(), ep, peerStackA, peerStackA.domain, M.ParseSocksaddr("203.0.113.10:443"))
	require.NoError(t, err)
	defer pc.Close()

	localUDP := M.SocksaddrFromNet(pc.LocalAddr())
	require.True(t, localUDP.IsIP())
	require.NotZero(t, localUDP.Port)

	// Before any WriteTo, even 203.0.113.10:443 is NOT authorized!
	allowedV4 := [4]byte{203, 0, 113, 10}
	require.NoError(t, peerStackA.writeInbound([]*buf.Buffer{
		wrapPacketBuffer(buildTestIPv4UDP(allowedV4, localV4, 443, localUDP.Port, []byte("before-send"))),
	}))
	require.NoError(t, pc.SetReadDeadline(time.Now().Add(40*time.Millisecond)))
	_, _, err = pc.ReadFrom(make([]byte, 64))
	require.Error(t, err)

	// Send one packet to 203.0.113.10:443 to authorize that exact (IP, port).
	_, err = pc.WriteTo([]byte("hello"), net.UDPAddrFromAddrPort(netip.MustParseAddrPort("203.0.113.10:443")))
	require.NoError(t, err)

	// Inject: wrong IP, same IP wrong port, unauthorized fragmented packet, authorized normal packet, authorized fragmented packet.
	spoofBig := buildTestIPv4UDP(spoofV4, localV4, 443, localUDP.Port, bytes.Repeat([]byte("X"), 600))
	okBigPayload := bytes.Repeat([]byte("O"), 600)
	okBig := buildTestIPv4UDP(allowedV4, localV4, 443, localUDP.Port, okBigPayload)

	var batch []*buf.Buffer
	batch = append(batch,
		wrapPacketBuffer(buildTestIPv4UDP(spoofV4, localV4, 443, localUDP.Port, []byte("spoof-ip"))),
		wrapPacketBuffer(buildTestIPv4UDP(allowedV4, localV4, 444, localUDP.Port, []byte("wrong-port"))),
	)
	for _, frag := range fragmentIPv4Packet(spoofBig, 101, 200) {
		batch = append(batch, wrapPacketBuffer(frag))
	}
	batch = append(batch, wrapPacketBuffer(buildTestIPv4UDP(allowedV4, localV4, 443, localUDP.Port, []byte("ok-reply"))))
	for _, frag := range fragmentIPv4Packet(okBig, 102, 200) {
		batch = append(batch, wrapPacketBuffer(frag))
	}
	require.NoError(t, peerStackA.writeInbound(batch))

	require.NoError(t, pc.SetReadDeadline(time.Now().Add(2*time.Second)))
	buf1 := make([]byte, 2048)
	n1, src1, err := pc.ReadFrom(buf1)
	require.NoError(t, err)
	require.Equal(t, "203.0.113.10:443", src1.String())

	buf2 := make([]byte, 2048)
	n2, src2, err := pc.ReadFrom(buf2)
	require.NoError(t, err)
	require.Equal(t, "203.0.113.10:443", src2.String())

	receivedSet := [][]byte{buf1[:n1], buf2[:n2]}
	require.ElementsMatch(t, [][]byte{[]byte("ok-reply"), okBigPayload}, receivedSet)

	// Ensure no extra spoofed packets were delivered.
	require.NoError(t, pc.SetReadDeadline(time.Now().Add(40*time.Millisecond)))
	_, _, err = pc.ReadFrom(make([]byte, 2048))
	require.Error(t, err)

	// 4b. IPv6 fragmented UDP via peerPacketConn: authorized fragmented reply passes, unauthorized fragmented spoof is dropped.
	allowedV6 := netip.MustParseAddr("2606:4700::10").As16()
	_, err = pc.WriteTo([]byte("hello-v6"), net.UDPAddrFromAddrPort(netip.MustParseAddrPort("[2606:4700::10]:443")))
	require.NoError(t, err)
	pc.access.Lock()
	localV6UDP := M.SocksaddrFromNet(pc.slots[peerPacketSlotPeer6].conn.LocalAddr())
	pc.access.Unlock()
	require.True(t, localV6UDP.IsIP())

	spoofV6Big := buildTestIPv6UDP(spoofV6, localV6, 443, localV6UDP.Port, bytes.Repeat([]byte("S"), 600))
	okV6Payload := bytes.Repeat([]byte("V"), 600)
	okV6Big := buildTestIPv6UDP(allowedV6, localV6, 443, localV6UDP.Port, okV6Payload)
	var batchV6 []*buf.Buffer
	for _, frag := range fragmentIPv6Packet(spoofV6Big, 201, 200) {
		batchV6 = append(batchV6, wrapPacketBuffer(frag))
	}
	for _, frag := range fragmentIPv6Packet(okV6Big, 202, 200) {
		batchV6 = append(batchV6, wrapPacketBuffer(frag))
	}
	require.NoError(t, peerStackA.writeInbound(batchV6))

	require.NoError(t, pc.SetReadDeadline(time.Now().Add(2*time.Second)))
	bufV6 := make([]byte, 2048)
	nV6, srcV6, err := pc.ReadFrom(bufV6)
	require.NoError(t, err)
	require.Equal(t, "[2606:4700::10]:443", srcV6.String())
	require.Equal(t, okV6Payload, bufV6[:nV6])

	require.NoError(t, pc.SetReadDeadline(time.Now().Add(40*time.Millisecond)))
	_, _, err = pc.ReadFrom(make([]byte, 2048))
	require.Error(t, err)

	// 4c. Connected UDP via peerCycleDialer.DialContext("udp", ...) wraps peerConnectedUDPConn,
	//     accepts exact remote, drops spoofed IP/wrong port, and unregisters on Close.
	dialerA := &peerCycleDialer{endpoint: ep, domain: peerStackA.domain, stack: peerStackA}
	connUDP, err := dialerA.DialContext(t.Context(), N.NetworkUDP, M.ParseSocksaddr("203.0.113.20:5353"))
	require.NoError(t, err)
	localConnUDP := M.SocksaddrFromNet(connUDP.LocalAddr())
	require.True(t, localConnUDP.IsIP())
	connRemoteV4 := [4]byte{203, 0, 113, 20}
	require.NoError(t, peerStackA.writeInbound([]*buf.Buffer{
		wrapPacketBuffer(buildTestIPv4UDP(spoofV4, localV4, 5353, localConnUDP.Port, []byte("spoof-conn"))),
		wrapPacketBuffer(buildTestIPv4UDP(connRemoteV4, localV4, 5354, localConnUDP.Port, []byte("wrong-port-conn"))),
		wrapPacketBuffer(buildTestIPv4UDP(connRemoteV4, localV4, 5353, localConnUDP.Port, []byte("ok-conn-udp"))),
	}))
	require.NoError(t, connUDP.SetReadDeadline(time.Now().Add(2*time.Second)))
	connBuf := make([]byte, 128)
	nConn, err := connUDP.Read(connBuf)
	require.NoError(t, err)
	require.Equal(t, []byte("ok-conn-udp"), connBuf[:nConn])
	require.NoError(t, connUDP.Close())
	_, stillAllowed := peerStackA.udpAuth.lookupInbound(localConnUDP.AddrPort(), netip.MustParseAddrPort("203.0.113.20:5353"), time.Now())
	require.False(t, stillAllowed, "closing connected UDP conn must unregister its peerUDPAuth entry")

	// 5. Defensive outboundOnlyPeerHandler directly closes and fires onClose once.
	h := outboundOnlyPeerHandler{}
	require.Equal(t, tun.ActionDrop, h.JudgeFlow(uint8(header.TCPProtocolNumber), netip.MustParseAddrPort("1.2.3.4:1234"), netip.MustParseAddrPort("10.77.0.1:80"), nil).Action)
	c1, c2 := net.Pipe()
	defer c2.Close()
	var onCloseCalled atomic.Int32
	h.NewConnectionEx(t.Context(), c1, M.ParseSocksaddr("1.2.3.4:1234"), M.ParseSocksaddr("10.77.0.1:80"), func(error) {
		onCloseCalled.Add(1)
	})
	require.Equal(t, int32(1), onCloseCalled.Load())

	// 6. Verify pure-tag peer (omitted allowed_ips) keeps normal upstream inbound behavior (not outboundOnly).
	pureStack := ep.peers[1].stack
	require.False(t, pureStack.outboundOnly)
	require.NoError(t, pureStack.writeInbound([]*buf.Buffer{
		wrapPacketBuffer(buildTestIPv4UDP(spoofV4, [4]byte{198, 51, 100, 1}, 40010, 9999, []byte("pure-in"))),
	}))
	require.Eventually(t, func() bool {
		return router.udpCount.Load() >= 1
	}, 2*time.Second, 10*time.Millisecond, "pure-tag peer without allowed_ips must keep upstream inbound routing")
}

func TestPeerUDPAuthLifecycleExpiryRollbackAndPortReuse(t *testing.T) {
	auth := newPeerUDPAuth(50 * time.Millisecond)
	local := netip.MustParseAddrPort("10.77.0.1:50000")
	r1 := netip.MustParseAddrPort("203.0.113.10:443")
	r2 := netip.MustParseAddrPort("203.0.113.10:444")

	s1 := auth.register(local)
	now := time.Now()

	// Unconfirmed send rolled back on failure.
	tok := s1.beginSend(r1, now)
	require.True(t, s1.allows(r1, now))
	s1.finishSend(r1, tok, false, now)
	require.False(t, s1.allows(r1, now), "failed first send must revoke authorization")

	// Confirmed send authorizes exact (IP, port) only; checking allows does NOT extend TTL.
	tok = s1.beginSend(r1, now)
	s1.finishSend(r1, tok, true, now)
	require.True(t, s1.allows(r1, now.Add(20*time.Millisecond)))
	require.False(t, s1.allows(r2, now.Add(20*time.Millisecond)))
	require.False(t, s1.allows(r1, now.Add(60*time.Millisecond)), "expired entry must not be kept alive by inbound checks")

	// Re-authorize then unregister; port reuse by s2 must NOT inherit s1's authorization.
	tok = s1.beginSend(r1, now.Add(70*time.Millisecond))
	s1.finishSend(r1, tok, true, now.Add(70*time.Millisecond))
	auth.unregister(s1)
	require.False(t, s1.allows(r1, now.Add(75*time.Millisecond)))

	s2 := auth.register(local)
	_, allowed := auth.lookupInbound(local, r1, now.Add(75*time.Millisecond))
	require.False(t, allowed, "reused local UDP port must not inherit closed socket authorization")
	auth.unregister(s2)

	// Connected UDP registration only allows its exact remote until closed.
	sc := auth.registerConnected(local, r1)
	_, allowed = auth.lookupInbound(local, r1, now.Add(10*time.Second))
	require.True(t, allowed)
	_, allowed = auth.lookupInbound(local, r2, now.Add(10*time.Second))
	require.False(t, allowed)
	auth.unregister(sc)
	_, allowed = auth.lookupInbound(local, r1, now.Add(10*time.Second))
	require.False(t, allowed)
}

func TestPeerStackLoadCloseWriteInboundRace(t *testing.T) {
	privB64, _, _, _ := mustGenWGKeyPair(t)
	_, pubA, _, _ := mustGenWGKeyPair(t)
	ctx := service.ContextWith[adapter.NetworkManager](t.Context(), recoveryTestNetworkManager{})

	for range 10 {
		raw, err := NewEndpoint(ctx, nil, log.NewNOPFactory().Logger(), "wg-race", option.WireGuardEndpointOptions{
			Address:    []netip.Prefix{netip.MustParsePrefix("10.77.0.1/24")},
			PrivateKey: privB64,
			Peers: []option.WireGuardPeer{
				{Tag: "a", Address: "127.0.0.1", Port: 51820, PublicKey: pubA, AllowedIPs: []netip.Prefix{netip.MustParsePrefix("10.77.0.2/32")}},
			},
		})
		require.NoError(t, err)
		ep := raw.(*Endpoint)
		require.NoError(t, ep.initialize())
		s := ep.peers[0].stack

		var wg sync.WaitGroup
		wg.Go(func() {
			_, _ = s.load()
		})
		wg.Go(func() {
			for range 16 {
				_ = s.writeInbound([]*buf.Buffer{
					wrapPacketBuffer(buildTestIPv4TCP([4]byte{1, 2, 3, 4}, [4]byte{10, 77, 0, 1}, 1234, 80, 1, 0, 0x02)),
				})
			}
		})
		wg.Go(func() {
			_ = s.close()
		})
		wg.Wait()
		_ = ep.close()
		_ = ep.device.Close()
	}
}

func TestWireGuardPendingWakeInterleavedPeers(t *testing.T) {
	privB64, _, priv, _ := mustGenWGKeyPair(t)
	_, pubA, _, pubABytes := mustGenWGKeyPair(t)
	_, pubB, _, pubBBytes := mustGenWGKeyPair(t)

	ctx := service.ContextWith[adapter.NetworkManager](t.Context(), recoveryTestNetworkManager{})
	raw, err := NewEndpoint(ctx, nil, log.NewNOPFactory().Logger(), "wg-wake-mix", option.WireGuardEndpointOptions{
		Address:    []netip.Prefix{netip.MustParsePrefix("10.77.0.1/24")},
		PrivateKey: privB64,
		Peers: []option.WireGuardPeer{
			{Tag: "a", Address: "127.0.0.1", Port: 51820, PublicKey: pubA, AllowedIPs: []netip.Prefix{netip.MustParsePrefix("10.77.0.2/32")}},
			{Tag: "b", Address: "127.0.0.1", Port: 51821, PublicKey: pubB, AllowedIPs: []netip.Prefix{netip.MustParsePrefix("10.77.0.3/32")}},
		},
	})
	require.NoError(t, err)
	ep := raw.(*Endpoint)

	dev, err := wireguard.NewDevice(wireguard.Options[struct{}]{
		Logger:     ep.logger,
		PrivateKey: priv,
		MTU:        1408,
		WriteInbound: func(_ *wireguard.Peer[struct{}], packets []*buf.Buffer) error {
			buf.ReleaseMulti(packets)
			return nil
		},
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = dev.Close() })
	ep.wgDevice = dev
	ep.device = noopTestDevice{}
	require.NoError(t, dev.SetPeers([]wireguard.PeerOptions{
		{PublicKey: pubABytes, Endpoint: nopTestEndpoint{}, AllowedIPs: ep.peers[0].options.AllowedIPs},
		{PublicKey: pubBBytes, Endpoint: nopTestEndpoint{}, AllowedIPs: ep.peers[1].options.AllowedIPs},
	}, func(i int, p *wireguard.Peer[struct{}]) {
		ep.peers[i].peer = p
	}))

	t.Cleanup(func() {
		_ = ep.onDemandCtrl.Close()
		_ = ep.close()
	})
	// Hold wakeInFlight to keep queued packets deterministically staged until markLinkRunningLocked.
	ep.wakeInFlight.Store(true)
	ep.wakeNeeded.Store(true)
	pMain := wrapPacketBuffer(buildTestIPv4UDP([4]byte{10, 77, 0, 1}, [4]byte{10, 77, 0, 2}, 1000, 53, []byte("m")))
	pPeerA := wrapPacketBuffer(buildTestIPv4UDP([4]byte{10, 77, 0, 1}, [4]byte{1, 1, 1, 1}, 1001, 53, []byte("a")))
	pMain2 := wrapPacketBuffer(buildTestIPv4UDP([4]byte{10, 77, 0, 1}, [4]byte{10, 77, 0, 3}, 1002, 53, []byte("m2")))
	pPeerB := wrapPacketBuffer(buildTestIPv4UDP([4]byte{10, 77, 0, 1}, [4]byte{8, 8, 8, 8}, 1003, 53, []byte("b")))

	require.True(t, ep.enqueuePendingWakeBuffers([]*buf.Buffer{pMain}))
	require.True(t, ep.enqueuePendingWakeBuffersForPeer(ep.peers[0].peer, []*buf.Buffer{pPeerA}))
	require.True(t, ep.enqueuePendingWakeBuffers([]*buf.Buffer{pMain2}))
	require.True(t, ep.enqueuePendingWakeBuffersForPeer(ep.peers[1].peer, []*buf.Buffer{pPeerB}))

	pending := ep.markLinkRunningLocked()
	require.Len(t, pending, 4)
	require.Nil(t, pending[0].peer)
	require.Same(t, ep.peers[0].peer, pending[1].peer)
	require.Nil(t, pending[2].peer)
	require.Same(t, ep.peers[1].peer, pending[3].peer)
	ep.flushPendingWake(pending)
}

type nopTestEndpoint struct{}

func (nopTestEndpoint) Send(packets []*buf.Buffer) error        { buf.ReleaseMulti(packets); return nil }
func (nopTestEndpoint) SendInitiation(packet *buf.Buffer) error { packet.Release(); return nil }
func (nopTestEndpoint) Authenticated(wireguard.Source)          {}
