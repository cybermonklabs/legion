package daemon

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/appauth"
)

type forgettingTokens struct {
	outboxTokens
	minted time.Time
	forgot string
}

func (t *forgettingTokens) Token(ctx context.Context, role appauth.AppRole, owner string) (appauth.Lease, error) {
	lease, err := t.outboxTokens.Token(ctx, role, owner)
	lease.Minted = t.minted
	return lease, err
}

func (t *forgettingTokens) Forget(role appauth.AppRole, owner string) {
	t.forgot = string(role) + " " + owner
}

type notInstalledTokens struct{ calls int }

func (t *notInstalledTokens) Token(_ context.Context, role appauth.AppRole, owner string) (appauth.Lease, error) {
	t.calls++
	return appauth.Lease{}, fmt.Errorf("%w: %s not installed on %s", appauth.ErrNotInstalled, role, owner)
}

func (t *notInstalledTokens) ReadToken(_ context.Context, role appauth.AppRole, owner string) (appauth.Lease, error) {
	t.calls++
	return appauth.Lease{}, fmt.Errorf("%w: %s not installed on %s", appauth.ErrNotInstalled, role, owner)
}

type transientOnceTokens struct{ calls int }

func (t *transientOnceTokens) Token(context.Context, appauth.AppRole, string) (appauth.Lease, error) {
	t.calls++
	if t.calls == 1 {
		return appauth.Lease{}, &appauth.TransientError{Err: errors.New("mint refused: GitHub's rate limit")}
	}
	return appauth.Lease{Token: "token", ExpiresAt: time.Now().Add(time.Hour)}, nil
}

func (t *transientOnceTokens) ReadToken(ctx context.Context, role appauth.AppRole, _ string) (appauth.Lease, error) {
	lease, err := t.Token(ctx, role, "")
	lease.Token += "-read"
	return lease, err
}
