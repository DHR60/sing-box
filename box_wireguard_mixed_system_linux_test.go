//go:build linux && with_wireguard

package box_test

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"io"
	"net"
	"net/netip"
	"testing"
	"time"

	box "github.com/sagernet/sing-box"
	"github.com/sagernet/sing-box/adapter"
	C "github.com/sagernet/sing-box/constant"
	"github.com/sagernet/sing-box/include"
	"github.com/sagernet/sing-box/option"
	"github.com/sagernet/sing/common/json"
	M "github.com/sagernet/sing/common/metadata"

	"github.com/stretchr/testify/require"
)

func TestWireGuardMixedSystemInterfaceMultiPeerDirectDelivery(t *testing.T) {
	if !runInIsolatedNetns(t) {
		return
	}

	genKey := func() (string, string) {
		k, err := ecdh.X25519().GenerateKey(rand.Reader)
		require.NoError(t, err)
		return base64.StdEncoding.EncodeToString(k.Bytes()), base64.StdEncoding.EncodeToString(k.PublicKey().Bytes())
	}

	reserveUDP := func() uint16 {
		c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
		require.NoError(t, err)
		port := uint16(c.LocalAddr().(*net.UDPAddr).Port)
		require.NoError(t, c.Close())
		return port
	}

	for _, reverseOrder := range []bool{false, true} {
		t.Run(fmt.Sprintf("reverse_peer_order=%v", reverseOrder), func(t *testing.T) {
			aPriv, aPub := genKey()
			bPriv, bPub := genKey()
			cPriv, cPub := genKey()
			exitPriv, exitPub := genKey()

			bListenPort := reserveUDP()
			exitListenPort := reserveUDP()

			// Start echo services behind exit peer and behind C peer so B can dial external public IPs via both
			// pure-tag peer "exit" and explicitly allowed_ips+tag peer "c".
			startBannerTCP := func(banner string) uint16 {
				ln, listenErr := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
				require.NoError(t, listenErr)
				t.Cleanup(func() { _ = ln.Close() })
				go func() {
					for {
						conn, acceptErr := ln.Accept()
						if acceptErr != nil {
							return
						}
						go func(c net.Conn) {
							defer c.Close()
							_, _ = io.WriteString(c, banner)
						}(conn)
					}
				}()
				return uint16(ln.Addr().(*net.TCPAddr).Port)
			}
			exitEchoPort := startBannerTCP("EXIT-PUBLIC-OK")
			cPublicEchoPort := startBannerTCP("C-PUBLIC-OK")

			peerA := option.WireGuardPeer{
				Tag:       "a",
				PublicKey: aPub,
				AllowedIPs: []netip.Prefix{
					netip.MustParsePrefix("10.77.0.1/32"),
					netip.MustParsePrefix("fd77::1/128"),
				},
			}
			peerC := option.WireGuardPeer{
				Tag:       "c",
				PublicKey: cPub,
				AllowedIPs: []netip.Prefix{
					netip.MustParsePrefix("10.77.0.3/32"),
					netip.MustParsePrefix("fd77::3/128"),
				},
			}
			peerExit := option.WireGuardPeer{
				Tag:       "exit",
				Address:   "127.0.0.1",
				Port:      exitListenPort,
				PublicKey: exitPub,
			}

			bPeers := []option.WireGuardPeer{peerA, peerC, peerExit}
			if reverseOrder {
				bPeers = []option.WireGuardPeer{peerC, peerA, peerExit}
			}

			ctx := include.Context(t.Context())
			instance, err := box.New(box.Options{
				Context: ctx,
				Options: option.Options{
					Log: &option.LogOptions{Disabled: true},
					Endpoints: []option.Endpoint{
						{
							Type: C.TypeWireGuard,
							Tag:  "wg-b",
							Options: &option.WireGuardEndpointOptions{
								System:     true,
								MTU:        1280,
								Address:    []netip.Prefix{netip.MustParsePrefix("10.77.0.2/24"), netip.MustParsePrefix("fd77::2/64")},
								PrivateKey: bPriv,
								ListenPort: bListenPort,
								Peers:      bPeers,
							},
						},
						{
							Type: C.TypeWireGuard,
							Tag:  "wg-a",
							Options: &option.WireGuardEndpointOptions{
								System:     false,
								MTU:        1280,
								Address:    []netip.Prefix{netip.MustParsePrefix("10.77.0.1/24"), netip.MustParsePrefix("fd77::1/64")},
								PrivateKey: aPriv,
								Peers: []option.WireGuardPeer{{
									Address:    "127.0.0.1",
									Port:       bListenPort,
									PublicKey:  bPub,
									AllowedIPs: []netip.Prefix{netip.MustParsePrefix("10.77.0.2/32"), netip.MustParsePrefix("fd77::2/128")},
								}},
							},
						},
						{
							Type: C.TypeWireGuard,
							Tag:  "wg-c",
							Options: &option.WireGuardEndpointOptions{
								System:     false,
								MTU:        1280,
								Address:    []netip.Prefix{netip.MustParsePrefix("10.77.0.3/24"), netip.MustParsePrefix("fd77::3/64")},
								PrivateKey: cPriv,
								Peers: []option.WireGuardPeer{{
									Address:    "127.0.0.1",
									Port:       bListenPort,
									PublicKey:  bPub,
									AllowedIPs: []netip.Prefix{netip.MustParsePrefix("10.77.0.2/32"), netip.MustParsePrefix("fd77::2/128")},
								}},
							},
						},
						{
							Type: C.TypeWireGuard,
							Tag:  "wg-exit",
							Options: &option.WireGuardEndpointOptions{
								System:     false,
								MTU:        1280,
								Address:    []netip.Prefix{netip.MustParsePrefix("10.77.0.4/32")},
								PrivateKey: exitPriv,
								ListenPort: exitListenPort,
								Peers: []option.WireGuardPeer{{
									PublicKey:  bPub,
									AllowedIPs: []netip.Prefix{netip.MustParsePrefix("10.77.0.2/32")},
								}},
							},
						},
					},
					Outbounds: []option.Outbound{
						{Type: C.TypeDirect, Tag: "direct", Options: &option.DirectOutboundOptions{}},
					},
					Route: &option.RouteOptions{
						DefaultInterface: "lo",
						Rules: []option.Rule{
							{
								Type: C.RuleTypeDefault,
								DefaultOptions: option.DefaultRule{
									RawDefaultRule: option.RawDefaultRule{
										Inbound: []string{"wg-exit"},
									},
									RuleAction: option.RuleAction{
										Action: C.RuleActionTypeRoute,
										RouteOptions: option.RouteActionOptions{
											Outbound: option.OutboundReference{Tag: "direct"},
											RawRouteOptionsActionOptions: option.RawRouteOptionsActionOptions{
												OverrideAddress: "127.0.0.1",
												OverridePort:    exitEchoPort,
											},
										},
									},
								},
							},
							{
								Type: C.RuleTypeDefault,
								DefaultOptions: option.DefaultRule{
									RawDefaultRule: option.RawDefaultRule{
										Inbound: []string{"wg-c"},
									},
									RuleAction: option.RuleAction{
										Action: C.RuleActionTypeRoute,
										RouteOptions: option.RouteActionOptions{
											Outbound: option.OutboundReference{Tag: "direct"},
											RawRouteOptionsActionOptions: option.RawRouteOptionsActionOptions{
												OverrideAddress: "127.0.0.1",
												OverridePort:    cPublicEchoPort,
											},
										},
									},
								},
							},
						},
						Final: option.OutboundReference{Tag: "direct"},
					},
				},
			})
			require.NoError(t, err)
			require.NoError(t, instance.Start())
			defer instance.Close()

			// Bind services strictly to B's system WireGuard interface addresses (NEVER 127.0.0.1 / 0.0.0.0 / ::).
			startSourceEcho := func(bindIP string) (tcpPort, udpPort uint16) {
				tcpLn, listenErr := net.Listen("tcp", net.JoinHostPort(bindIP, "0"))
				require.NoError(t, listenErr)
				t.Cleanup(func() { _ = tcpLn.Close() })
				go func() {
					for {
						conn, acceptErr := tcpLn.Accept()
						if acceptErr != nil {
							return
						}
						go func(c net.Conn) {
							defer c.Close()
							host, _, _ := net.SplitHostPort(c.RemoteAddr().String())
							_, _ = io.WriteString(c, host)
						}(conn)
					}
				}()

				udpConn, listenErr := net.ListenPacket("udp", net.JoinHostPort(bindIP, "0"))
				require.NoError(t, listenErr)
				t.Cleanup(func() { _ = udpConn.Close() })
				go func() {
					buf := make([]byte, 2048)
					for {
						n, remote, readErr := udpConn.ReadFrom(buf)
						if readErr != nil {
							return
						}
						host, _, _ := net.SplitHostPort(remote.String())
						_, _ = udpConn.WriteTo([]byte(host+":"+string(buf[:n])), remote)
					}
				}()

				return uint16(tcpLn.Addr().(*net.TCPAddr).Port), uint16(udpConn.LocalAddr().(*net.UDPAddr).Port)
			}

			bTCP4Port, bUDP4Port := startSourceEcho("10.77.0.2")
			bTCP6Port, bUDP6Port := startSourceEcho("fd77::2")

			epA, loaded := instance.Endpoint().Get("wg-a")
			require.True(t, loaded)
			epC, loaded := instance.Endpoint().Get("wg-c")
			require.True(t, loaded)
			epB, loaded := instance.Endpoint().Get("wg-b")
			require.True(t, loaded)

			checkPeerAccess := func(clientEP adapter.Endpoint, dstIP string, tcpPort, udpPort uint16, wantSourceIP string) {
				dialCtx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
				defer cancel()
				tcpConn, dialErr := clientEP.DialContext(dialCtx, "tcp", M.ParseSocksaddrHostPort(dstIP, tcpPort))
				require.NoError(t, dialErr)
				defer tcpConn.Close()
				require.NoError(t, tcpConn.SetDeadline(time.Now().Add(5*time.Second)))
				gotTCP, readErr := io.ReadAll(tcpConn)
				require.NoError(t, readErr)
				require.Equal(t, wantSourceIP, string(gotTCP), "B must observe original tunnel source IP over TCP, not loopback")

				udpConn, dialErr := clientEP.DialContext(dialCtx, "udp", M.ParseSocksaddrHostPort(dstIP, udpPort))
				require.NoError(t, dialErr)
				defer udpConn.Close()
				require.NoError(t, udpConn.SetDeadline(time.Now().Add(5*time.Second)))
				_, writeErr := io.WriteString(udpConn, "ping")
				require.NoError(t, writeErr)
				buf := make([]byte, 256)
				n, readErr := udpConn.Read(buf)
				require.NoError(t, readErr)
				require.Equal(t, wantSourceIP+":ping", string(buf[:n]), "B must observe original tunnel source IP over UDP, not loopback")
			}

			// Both A and C reach B's system WG interface listener directly over IPv4 & IPv6 TCP/UDP,
			// regardless of peer ordering in B's config, preserving their real tunnel source IPs.
			checkPeerAccess(epA, "10.77.0.2", bTCP4Port, bUDP4Port, "10.77.0.1")
			checkPeerAccess(epC, "10.77.0.2", bTCP4Port, bUDP4Port, "10.77.0.3")
			checkPeerAccess(epA, "fd77::2", bTCP6Port, bUDP6Port, "fd77::1")
			checkPeerAccess(epC, "fd77::2", bTCP6Port, bUDP6Port, "fd77::3")

			// Simultaneously, B can dial external public IPs via pure-tag peer "exit" AND via explicitly
			// allowed_ips+tag peer "c" (using C's outbound-only peerStack while C's 10.77.0.3 traffic still uses B's system WG interface).
			paramB, ok := epB.(adapter.ParameterizedOutbound)
			require.True(t, ok)
			for _, tc := range []struct {
				peerTag string
				want    string
			}{
				{"exit", "EXIT-PUBLIC-OK"},
				{"c", "C-PUBLIC-OK"},
			} {
				derived, deriveErr := paramB.DeriveOutbound(json.RawMessage(`{"peer":"` + tc.peerTag + `"}`))
				require.NoError(t, deriveErr)
				dCtx, dCancel := context.WithTimeout(t.Context(), 5*time.Second)
				dConn, dialErr := derived.DialContext(dCtx, "tcp", M.ParseSocksaddr("203.0.113.88:443"))
				dCancel()
				require.NoError(t, dialErr, "peer=%s", tc.peerTag)
				require.NoError(t, dConn.SetDeadline(time.Now().Add(5*time.Second)))
				got, readErr := io.ReadAll(dConn)
				require.NoError(t, readErr)
				require.NoError(t, dConn.Close())
				require.Equal(t, tc.want, string(got))
			}
		})
	}
}
