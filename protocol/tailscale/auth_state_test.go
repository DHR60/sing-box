//go:build with_tailscale

package tailscale

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/sagernet/sing-box/adapter/endpoint"
	C "github.com/sagernet/sing-box/constant"
	"github.com/sagernet/sing-tailscale"
)

func TestStartupPendingAuthErrorStates(t *testing.T) {
	ep := &Endpoint{
		Adapter:      endpoint.NewAdapter(C.TypeTailscale, "ts-test", nil, nil),
		startup:      endpoint.NewStartupCoordinator("ts-test"),
		readyUpdated: make(chan struct{}),
	}
	startupCtx := endpoint.ContextWithStartupDial(context.Background())

	err := ep.startupPendingAuthError(startupCtx, &tailscale.Snapshot{
		State:   tailscale.StateNeedsLogin,
		AuthURL: "https://login.example/step1",
	})
	if !errors.Is(err, endpoint.ErrInteractiveAuthRequired) || !strings.Contains(err.Error(), "https://login.example/step1") {
		t.Fatalf("NeedsLogin: got err=%v, want ErrInteractiveAuthRequired with step1 URL", err)
	}

	err = ep.startupPendingAuthError(startupCtx, &tailscale.Snapshot{
		State: tailscale.StateNeedsMachineAuth,
	})
	if !errors.Is(err, endpoint.ErrInteractiveAuthRequired) {
		t.Fatalf("NeedsMachineAuth: got err=%v, want ErrInteractiveAuthRequired", err)
	}

	lockErr := errors.New("node key unsigned")
	err = ep.startupPendingAuthError(startupCtx, &tailscale.Snapshot{
		State:     tailscale.StateNeedsTailnetLock,
		LockError: lockErr,
	})
	if !errors.Is(err, endpoint.ErrInteractiveAuthRequired) || !strings.Contains(err.Error(), "node key unsigned") {
		t.Fatalf("NeedsTailnetLock: got err=%v, want ErrInteractiveAuthRequired with lock error", err)
	}

	// Online with a reauthentication URL must not block startup dials.
	if err := ep.startupPendingAuthError(startupCtx, &tailscale.Snapshot{
		State:   tailscale.StateNeedsLogin,
		AuthURL: "https://login.example/reauth",
		Online:  true,
	}); err != nil {
		t.Fatalf("Online with reauth URL: got err=%v, want nil", err)
	}

	// Normal starting state without interactive auth must wait instead of failing fast.
	if err := ep.startupPendingAuthError(startupCtx, &tailscale.Snapshot{
		State: tailscale.StateStarting,
	}); err != nil {
		t.Fatalf("Starting: got err=%v, want nil", err)
	}
}
