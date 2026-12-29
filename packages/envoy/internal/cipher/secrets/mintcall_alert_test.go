package secrets

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testport"
	"github.com/cybermonklabs/legion/packages/envoy/tlsalert/tlsalerttest"
)

func TestATLSAlertReadsAsTheUpstreamAnswering(t *testing.T) {
	for _, row := range []struct{ name, addr, want string }{
		{"the upstream's TLS alert", tlsalerttest.Remote(t), "answered, but the TLS exchange failed"},
		{"this side's TLS alert on a record it could not take", tlsalerttest.Local(t), "answered, but the TLS exchange failed"},
		{"control: a refused dial", testport.Refused(t), "could not be reached"},
	} {
		t.Run(row.name, func(t *testing.T) {
			err := tlsalerttest.Get(t, row.addr)
			if got := TransportFailure(context.Background(), err); got != row.want {
				t.Fatalf("TransportFailure(%v) = %q, want %q", err, got, row.want)
			}
		})
	}
}
