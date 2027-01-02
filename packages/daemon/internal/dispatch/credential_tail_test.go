package dispatch

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch/dispatchtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store/storetext"
)

func TestTheDispatchClientsErrorHoldsNoTailOfThePassword(t *testing.T) {
	passwordAt := "legion:p" + "@"
	for name, tc := range map[string]struct{ route, secret string }{
		"an ASCII tail":                   {"http://" + passwordAt + "madeuptail0123.invalid", "madeuptail"},
		"a tail that is not ASCII":        {"http://" + passwordAt + "madeuptail0123\u00f6rd.invalid", "madeuptail"},
		"a tail ending in digits":         {"http://" + passwordAt + "madeuptail0123.invalid:98765432", "98765432"},
		"a head of digits before a slash": {"http://legion:48213579" + "/madeuptail@dispatch.invalid", "48213579"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := New(tc.route, dispatchtest.Contract, BearerTransport("dispatch-token", nil)).Whoami(context.Background())
			if err == nil {
				t.Fatal("Whoami = nil, want the failed dial")
			}
			var transient *TransientError
			if !errors.As(err, &transient) {
				t.Errorf("Whoami = %v, want a TransientError", err)
			}
			for what, text := range map[string]string{"the error": err.Error(), "the stored last_error": storetext.FarSideError(err.Error())} {
				if lower := strings.ToLower(text); strings.Contains(lower, tc.secret) || strings.Contains(lower, "xn--") {
					t.Errorf("%s %q holds part of the password", what, text)
				}
			}
		})
	}
}
