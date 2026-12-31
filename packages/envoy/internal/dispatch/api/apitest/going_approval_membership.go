//go:build testhooks

package apitest

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/oidc/oidctest"
)

type RestingFault struct {
	FailingStatement
	Armed atomic.Bool
	Once  bool
}

func (f *RestingFault) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !f.Armed.Load() || f.Once && f.Failed.Load() > 0 {
		return ctx
	}
	return f.FailingStatement.TraceQueryStart(ctx, conn, data)
}

var (
	signInPoolKeyOnce sync.Once
	signInPoolKey     *oidctest.Key
)

func DocumentSocketSigningKey(t *testing.T) *oidctest.Key {
	t.Helper()
	signInPoolKeyOnce.Do(func() { signInPoolKey = oidctest.NewKey(t, "signing-key") })
	if signInPoolKey == nil {
		t.Fatal("the sign-in pool's signing key was never generated: the rig that generated it failed first")
	}
	return signInPoolKey
}
