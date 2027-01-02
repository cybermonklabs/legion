package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
)

func TestATaskNoticeReadsEachLaunchsIssueHold(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"the claim is held", "one task is held", "one task cannot be read"} {
		t.Run(name, func(t *testing.T) {
			token := mustClaimToken(t, startTaskIssue, claim.RoleImplementer)
			first := startTaskLaunchRow(token, startTaskSession, startTaskGeneration)
			first.Issue = "OTHER-1"
			second := first
			second.Issue, second.Attempt, second.BindingID = "OTHER-2", "attempt-2", "binding-2"
			var asked []string
			hold := func(_ context.Context, issue string) (taskWorkHold, error) {
				asked = append(asked, issue)
				if issue == startTaskIssue && name == "the claim is held" {
					return taskWorkStopped, nil
				}
				if issue == first.Issue && name == "one task is held" {
					return taskWorkStopped, nil
				}
				if issue == first.Issue && name == "one task cannot be read" {
					return taskWorkUnread, errors.New("the task hold cannot be read")
				}
				return taskWorkFree, nil
			}
			rig := newTaskNoticeRig(t, hold, []store.SavedTaskLaunch{first, second})
			rig.authority.current = []store.SavedTaskLaunch{first, second}
			rig.pass()
			want := 1
			if name == "the claim is held" {
				want = 2
			}
			if len(rig.sent) != want {
				t.Fatalf("notices=%d, want %d; holds read for %v", len(rig.sent), want, asked)
			}
			if len(asked) != 2 || asked[0] != first.Issue || asked[1] != second.Issue {
				t.Fatalf("hold reads=%v, want both task issues in order", asked)
			}
			if want == 1 {
				var payload taskWaitingNotice
				if err := json.Unmarshal([]byte(rig.sent[0].Payload), &payload); err != nil {
					t.Fatal(err)
				}
				if payload.Issue != second.Issue {
					t.Fatalf("the held task was told: %+v", payload)
				}
			}
		})
	}
}
