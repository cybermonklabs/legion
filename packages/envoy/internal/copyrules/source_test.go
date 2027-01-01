package copyrules

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func TestSourceRefusalMapsTheNativeVerdict(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ source, subject, want string }{
		{"dispatch", "notifications.dispatch.issue.INFRA.INFRA-1.created", ""},
		{"dispatch", "notifications.agent.INFRA.ses_a", native.ForgedSourceReason},
	} {
		if got := SourceRefusal(row.source, row.subject); got != row.want {
			t.Errorf("SourceRefusal(%q, %q) = %q, want %q", row.source, row.subject, got, row.want)
		}
	}
}
