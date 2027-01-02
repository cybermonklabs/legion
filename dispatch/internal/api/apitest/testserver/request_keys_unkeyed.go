//go:build testhooks

package testserver

import (
	"net/http"
	"sync/atomic"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apicode"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/identity"
)

type FlakyIdentity struct {
	Inner    identity.Identity
	Failures atomic.Int32
}

func (f *FlakyIdentity) Login(r *http.Request) (string, error) {
	if f.Failures.Add(-1) >= 0 {
		return "", core.ErrorfForTest(apicode.SigninUnavailable, "the identity lookup failed for a moment")
	}
	return f.Inner.Login(r)
}
