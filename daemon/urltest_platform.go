package daemon

import (
	"github.com/sagernet/sing-box/adapter"
)

// urlTestPlatformInterface isolates a temporary URL test instance from the
// platform interface shared with the running service.
//
// libbox implementations keep a single default interface listener (Android's
// DefaultNetworkMonitor and Apple's NWPathMonitor), and the platform wrapper
// stores the network manager of the most recently created instance. A second
// instance must therefore neither initialize the wrapper nor create platform
// monitors, otherwise the running VPN loses its interface listener and network
// manager as soon as the test instance closes.
type urlTestPlatformInterface struct {
	adapter.PlatformInterface
}

func (p urlTestPlatformInterface) Initialize(adapter.NetworkManager) error {
	return nil
}

func (p urlTestPlatformInterface) UsePlatformDefaultInterfaceMonitor() bool {
	return false
}

func (p urlTestPlatformInterface) UsePlatformNetworkInterfaces() bool {
	return false
}

func (p urlTestPlatformInterface) UsePlatformInterface() bool {
	return false
}

func (p urlTestPlatformInterface) UsePlatformNeighborResolver() bool {
	return false
}

func (p urlTestPlatformInterface) UsePlatformNotification() bool {
	return false
}

func (p urlTestPlatformInterface) UsePlatformShell() bool {
	return false
}

func (p urlTestPlatformInterface) UsePlatformBridge() bool {
	return false
}

func (p urlTestPlatformInterface) UsePlatformAutoRedirect() bool {
	return false
}
