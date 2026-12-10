package daemon_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"sync"
	"testing"

	box "github.com/sagernet/sing-box"
	"github.com/sagernet/sing-box/adapter"
	"github.com/sagernet/sing-box/daemon"
	"github.com/sagernet/sing-box/include"
	"github.com/sagernet/sing-box/option"
	"github.com/sagernet/sing-tun"
	"github.com/sagernet/sing/common/control"
	"github.com/sagernet/sing/common/json"
	"github.com/sagernet/sing/common/logger"
	"github.com/sagernet/sing/common/x/list"
	"github.com/sagernet/sing/service"

	"github.com/stretchr/testify/require"
)

// singleListenerPlatformInterface mimics the libbox platform interface used by
// Android and Apple clients, which keep a single default interface listener.
type singleListenerPlatformInterface struct {
	adapter.PlatformInterface

	access          sync.Mutex
	listener        tun.DefaultInterfaceMonitor
	monitorCount    int
	initializeCount int
	protectCount    int
	networkManager  adapter.NetworkManager
}

func (p *singleListenerPlatformInterface) Initialize(networkManager adapter.NetworkManager) error {
	p.access.Lock()
	defer p.access.Unlock()
	p.initializeCount++
	p.networkManager = networkManager
	return nil
}

func (p *singleListenerPlatformInterface) UsePlatformAutoDetectInterfaceControl() bool {
	return true
}

func (p *singleListenerPlatformInterface) AutoDetectInterfaceControl(fd int) error {
	p.access.Lock()
	defer p.access.Unlock()
	p.protectCount++
	return nil
}

func (p *singleListenerPlatformInterface) UsePlatformDefaultInterfaceMonitor() bool {
	return true
}

func (p *singleListenerPlatformInterface) CreateDefaultInterfaceMonitor(logger.Logger) tun.DefaultInterfaceMonitor {
	p.access.Lock()
	defer p.access.Unlock()
	p.monitorCount++
	return &singleListenerMonitor{platform: p}
}

func (p *singleListenerPlatformInterface) UsePlatformNetworkInterfaces() bool {
	return true
}

func (p *singleListenerPlatformInterface) NetworkInterfaces() ([]adapter.NetworkInterface, error) {
	return nil, nil
}

func (p *singleListenerPlatformInterface) currentListener() tun.DefaultInterfaceMonitor {
	p.access.Lock()
	defer p.access.Unlock()
	return p.listener
}

func (p *singleListenerPlatformInterface) counters() (monitorCount int, initializeCount int, protectCount int) {
	p.access.Lock()
	defer p.access.Unlock()
	return p.monitorCount, p.initializeCount, p.protectCount
}

func (p *singleListenerPlatformInterface) startListener(listener tun.DefaultInterfaceMonitor) {
	p.access.Lock()
	defer p.access.Unlock()
	p.listener = listener
}

func (p *singleListenerPlatformInterface) closeListener() {
	p.access.Lock()
	defer p.access.Unlock()
	p.listener = nil
}

type singleListenerMonitor struct {
	platform  *singleListenerPlatformInterface
	callbacks list.List[tun.DefaultInterfaceUpdateCallback]
}

func (m *singleListenerMonitor) Start() error {
	m.platform.startListener(m)
	return nil
}

func (m *singleListenerMonitor) Close() error {
	m.platform.closeListener()
	return nil
}

func (m *singleListenerMonitor) DefaultInterface() *control.Interface {
	return nil
}

func (m *singleListenerMonitor) OverrideAndroidVPN() bool {
	return false
}

func (m *singleListenerMonitor) AndroidVPNEnabled() bool {
	return false
}

func (m *singleListenerMonitor) RegisterCallback(callback tun.DefaultInterfaceUpdateCallback) *list.Element[tun.DefaultInterfaceUpdateCallback] {
	return m.callbacks.PushBack(callback)
}

func (m *singleListenerMonitor) UnregisterCallback(element *list.Element[tun.DefaultInterfaceUpdateCallback]) {
	m.callbacks.Remove(element)
}

func (m *singleListenerMonitor) RegisterMyInterface(interfaceName string) {}

func (m *singleListenerMonitor) MyInterfaces() []string {
	return nil
}

func (p *singleListenerPlatformInterface) UsePlatformInterface() bool { return false }

func (p *singleListenerPlatformInterface) OpenInterface(*tun.Options, option.TunPlatformOptions, bool) (tun.Tun, error) {
	return nil, nil
}

func (p *singleListenerPlatformInterface) ProcessPlatformOptions(option.TunPlatformOptions) error {
	return nil
}

func (p *singleListenerPlatformInterface) UnderNetworkExtension() bool { return false }

func (p *singleListenerPlatformInterface) NetworkExtensionIncludeAllNetworks() bool { return false }

func (p *singleListenerPlatformInterface) ClearDNSCache() {}

func (p *singleListenerPlatformInterface) RequestPermissionForWIFIState() error { return nil }

func (p *singleListenerPlatformInterface) ReadWIFIState(context.Context) adapter.WIFIState {
	return adapter.WIFIState{}
}

func (p *singleListenerPlatformInterface) UsePlatformConnectionOwnerFinder() bool { return false }

func (p *singleListenerPlatformInterface) FindConnectionOwner(*adapter.FindConnectionOwnerRequest) (*adapter.ConnectionOwner, error) {
	return nil, nil
}

func (p *singleListenerPlatformInterface) UsePlatformWIFIMonitor() bool { return false }

func (p *singleListenerPlatformInterface) UsePlatformNotification() bool { return false }

func (p *singleListenerPlatformInterface) SendNotification(*adapter.Notification) error { return nil }

func (p *singleListenerPlatformInterface) CancelNotification(string, int32) error { return nil }

func (p *singleListenerPlatformInterface) MyInterfaceAddress() []netip.Addr { return nil }

func (p *singleListenerPlatformInterface) UsePlatformNeighborResolver() bool { return false }

func (p *singleListenerPlatformInterface) StartNeighborMonitor(adapter.NeighborUpdateListener) error {
	return nil
}

func (p *singleListenerPlatformInterface) CloseNeighborMonitor(adapter.NeighborUpdateListener) error {
	return nil
}

func (p *singleListenerPlatformInterface) UsePlatformShell() bool { return false }

func (p *singleListenerPlatformInterface) CheckPlatformShell() error { return nil }

func (p *singleListenerPlatformInterface) OpenShellSession(*adapter.PlatformUser, string, []string, string, int32, int32) (adapter.ShellSession, error) {
	return nil, nil
}

func (p *singleListenerPlatformInterface) LookupUser(string) (*adapter.PlatformUser, error) {
	return nil, nil
}

func (p *singleListenerPlatformInterface) LookupSFTPServer() (string, error) { return "", nil }

func (p *singleListenerPlatformInterface) ReadSystemSSHHostKey() ([]byte, error) { return nil, nil }

func (p *singleListenerPlatformInterface) TailscaleHostname() string { return "" }

func (p *singleListenerPlatformInterface) UsePlatformBridge() bool { return false }

func (p *singleListenerPlatformInterface) CreateBridge(adapter.BridgeOptions) (adapter.BridgeSession, error) {
	return nil, nil
}

func (p *singleListenerPlatformInterface) UsePlatformAutoRedirect() bool { return false }

func (p *singleListenerPlatformInterface) CreateAutoRedirectListener(bool) (int, error) {
	return 0, nil
}

func (p *singleListenerPlatformInterface) CreateAutoRedirect(adapter.AutoRedirectOptions) (adapter.AutoRedirectSession, error) {
	return nil, nil
}

func TestURLTestConfigWithRunningVPN(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	platformInterface := new(singleListenerPlatformInterface)
	baseContext := service.ContextWith[adapter.PlatformInterface](include.Context(context.Background()), platformInterface)

	vpnContext := service.ExtendContext(baseContext)
	vpnOptions, err := json.UnmarshalExtendedContext[option.Options](vpnContext, []byte(`{
		"route": {"auto_detect_interface": true},
		"outbounds": [{"type": "direct", "tag": "direct"}]
	}`))
	require.NoError(t, err)
	vpnInstance, err := box.New(box.Options{Context: vpnContext, Options: vpnOptions})
	require.NoError(t, err)
	require.NoError(t, vpnInstance.Start())
	defer vpnInstance.Close()

	vpnListener := platformInterface.currentListener()
	require.NotNil(t, vpnListener, "vpn instance did not start its interface monitor")
	monitorCount, initializeCount, _ := platformInterface.counters()

	startedService := daemon.NewStartedService(daemon.ServiceOptions{Context: baseContext})
	testCases := []struct {
		name   string
		config string
	}{
		{"outbound", `{"type":"direct","tag":"direct"}`},
		{"bound outbound", `{"type":"direct","tag":"direct","inet4_bind_address":"127.0.0.1"}`},
	}
	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			_, _, protectCountBefore := platformInterface.counters()
			response, err := startedService.URLTestConfig(context.Background(), &daemon.URLTestConfigRequest{
				Config:    testCase.config,
				Link:      server.URL,
				TimeoutMs: 5000,
			})
			require.NoError(t, err)
			require.GreaterOrEqual(t, response.LatencyMs, int32(0))

			require.NotNil(t, platformInterface.currentListener(), "the running vpn lost its interface listener")
			newMonitorCount, newInitializeCount, protectCount := platformInterface.counters()
			require.Equal(t, monitorCount, newMonitorCount, "the test instance started a platform interface monitor")
			require.Equal(t, initializeCount, newInitializeCount, "the test instance replaced the shared network manager")
			require.Greater(t, protectCount, protectCountBefore, "the test connection was not protected from the vpn tun")
		})
	}
}
