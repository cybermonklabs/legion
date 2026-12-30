package supervise

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

func TestAReportOfATaskStoredWithItsWakesDetailNamesOnlyTheKind(t *testing.T) {
	t.Parallel()
	const marker = "markedwordsq7x"
	for _, stored := range []struct{ reason, kind string }{
		{"wake checks: a1b2c3d4e5f6 failed " + marker, "wake checks"},
		{"wake followed_topic: notifications.dispatch.document.LEGION." + marker + ".comment.created", "wake followed_topic"},
		{"wake role_message: " + marker, "wake role_message"},
		{"wake agent_message: " + marker, "wake agent_message"},
	} {
		for _, delivery := range []Delivery{{Reason: stored.reason}, {Reason: stored.reason, Prompted: true},
			{Reason: stored.reason, Interrupted: true}, {Reason: stored.reason, ProviderErrorRetries: 1}} {
			got := delivery.promptReason(claim.RoleImplementer)
			if strings.Contains(got, marker) || !strings.Contains(got, stored.kind) {
				t.Errorf("a task stored with the reason %q is reported as %q, want its kind %q and no detail", stored.reason, got, stored.kind)
			}
		}
	}
}
