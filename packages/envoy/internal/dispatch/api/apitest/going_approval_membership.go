//go:build testhooks

package apitest

import (
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/oidc/oidctest"
)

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
