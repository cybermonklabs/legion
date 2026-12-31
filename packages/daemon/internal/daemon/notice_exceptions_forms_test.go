package daemon

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

func TestAStoredNoticeOfAnUnsupportedKindIsNoneOfThisDaemons(t *testing.T) {
	t.Parallel()
	runner := outbox{dispatchProject: "LEGION", project: "legion"}
	for _, tc := range []struct {
		kind string
		want bool
	}{
		{"pull-request-missing", true},
		{"resting-root", false},
		{"retro-held", false},
		{"workspace-kept", false},
		{"workspace-taken", false},
		{"workspace-no-reader", false},
		{"unsupported-notice", false},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			notice, ok, err := runner.exceptionNotice(t.Context(), listenerwire.RoleLaneException{
				OriginalTopic:  "notifications.role.LEGION.legion-legion-legion-1-architect",
				DedupeKey:      "legion-outbox:9",
				PayloadSummary: tc.kind + " on LEGION-1",
				Payload:        `{"kind":"` + tc.kind + `","reason":"no pull request"}`,
			})
			if err != nil {
				t.Fatalf("read the stored notice of %q: %v", tc.kind, err)
			}
			if ok != tc.want {
				t.Fatalf("took the stored notice of %q as this daemon's = %t, want %t", tc.kind, ok, tc.want)
			}
			if ok && (notice.key != "legion-outbox:9" || notice.issue != "LEGION-1" || string(notice.notice.Kind) != tc.kind) {
				t.Fatalf("read notice %+v, want %s for LEGION-1 under legion-outbox:9", notice, tc.kind)
			}
		})
	}
}
