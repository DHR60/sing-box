package dialer

import (
	"net/netip"
	"syscall"
	"testing"

	"github.com/sagernet/sing-box/adapter"
	"github.com/sagernet/sing-tun"
	"github.com/sagernet/sing/common/control"
	"github.com/sagernet/sing/common/logger"

	"github.com/stretchr/testify/require"
)

type stubNilMonitorNetworkManager struct {
	adapter.NetworkManager
}

func (*stubNilMonitorNetworkManager) InterfaceMonitor() tun.DefaultInterfaceMonitor { return nil }
func (*stubNilMonitorNetworkManager) InterfaceFinder() control.InterfaceFinder      { return nil }
func (*stubNilMonitorNetworkManager) AutoRedirectOutputMark() uint32                { return 0 }

func TestDefaultDialerListenUDPSkipsEgressWithoutMonitor(t *testing.T) {
	d := &DefaultDialer{
		networkManager:     &stubNilMonitorNetworkManager{},
		autoDetectBindFunc: func(string, string, syscall.RawConn) error { return nil },
	}
	pc, err := d.ListenUDP(t.Context(), logger.NOP(), "udp4", netip.MustParseAddrPort("127.0.0.1:0"))
	require.NoError(t, err)
	require.NoError(t, pc.Close())

	stop := d.WatchUDPEgress("udp4", logger.NOP(), func(netip.Prefix, control.Func) (func(), error) {
		t.Fatal("unexpected egress watch callback when InterfaceMonitor is nil")
		return nil, nil
	})
	require.Nil(t, stop)
}
