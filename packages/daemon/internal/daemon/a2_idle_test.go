package daemon

import (
	"context"
	"testing"
)

func TestTheIdleReleaseLeavesAnA2IssuesPodAlone(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		mode   string
		marked bool
	}{
		{"an A2 issue's idle pod", "a2", false},
		{"control: an A1 issue's idle pod", "a1", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newIdleRig(t)
			ctx := context.Background()
			if _, err := rig.pool.Exec(ctx, `update issues set mode = $2 where key = $1`, rig.issue.Key, tc.mode); err != nil {
				t.Fatalf("set %s's mode to %s: %v", rig.issue.Key, tc.mode, err)
			}
			rig.w.releaseIdlePod(ctx, rig.issue.Key)
			if marked := rig.marked(t); marked != tc.marked {
				t.Fatalf("the idle pass over %s marked a release %t, want %t", tc.name, marked, tc.marked)
			}
		})
	}
}
