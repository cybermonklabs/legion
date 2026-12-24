package layouttest

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/issuemaplayout"
)

func RequireMapArrows(t *testing.T, answer issuemaplayout.IssueMapResponse, want ...issuemaplayout.IssueMapArrow) {
	t.Helper()
	if want == nil {
		want = []issuemaplayout.IssueMapArrow{}
	}
	if answer.Arrows == nil || !slices.Equal(answer.Arrows, want) {
		t.Fatalf("arrows = %+v, want %+v", answer.Arrows, want)
	}
}
