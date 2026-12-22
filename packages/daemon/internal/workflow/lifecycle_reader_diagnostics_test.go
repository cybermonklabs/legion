package workflow

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestLingeringRefusalNamesTheGoverningTree(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, want string
		moved      bool
	}{
		{"a reparented member", "LEGION-210", true},
		{"a takeover that keeps the parent", "LEGION-208", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			issue := record.Issue{Key: "LEGION-209", Tree: "LEGION-208", Managing: "LEGION-210", ManagedAway: tc.moved}
			got := refusedLingering(issue, "sign_off").Refusal
			if got == nil || got.Code != "TREE_LINGERING" || !strings.Contains(got.Message, "the tree "+tc.want+" is lingering") {
				t.Fatalf("lingering refusal = %+v, want TREE_LINGERING naming %s", got, tc.want)
			}
		})
	}
}
