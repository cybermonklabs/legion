//go:build testhooks

package testserver

import (
	"net/http"
	"sync/atomic"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
)

type FlakyIdentity struct {
	Inner    identity.Identity
	Failures atomic.Int32
}

func (f *FlakyIdentity) Login(r *http.Request) (string, error) {
	if f.Failures.Add(-1) >= 0 {
		return "", api.ErrorfForTest(apicode.SigninUnavailable, "the identity lookup failed for a moment")
	}
	return f.Inner.Login(r)
}
