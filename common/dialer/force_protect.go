package dialer

import "context"

type forceProtectKey struct{}

// ContextWithForceProtect makes dialers protect their sockets with the platform
// interface even when interface binding is configured or interface
// auto-detection is disabled. It is used by temporary URL test instances,
// whose connections must not be routed into the TUN of a running VPN.
func ContextWithForceProtect(ctx context.Context) context.Context {
	return context.WithValue(ctx, forceProtectKey{}, true)
}

func forceProtectFromContext(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	enabled, _ := ctx.Value(forceProtectKey{}).(bool)
	return enabled
}
