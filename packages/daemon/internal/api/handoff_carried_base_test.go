package api

import (
	"net/http"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

func TestACarriedUnmergedNeedIsNoBaseOfACompletion(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, key string
		carried   bool
	}{
		{"a carried need", "LEGION-214", true},
		{"control: a need of the running change", "LEGION-215", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			github, served := newBaseGitHub(t)
			h, facts := newHandoffHarness(t, served, nil, nil)
			seedTasksOfBases(t, h, tc.key, "d")
			seedIssueAt(t, h, tc.key, phase.Implementing)
			if tc.carried {
				if _, err := h.store.Pool().Exec(t.Context(), `update plan_tasks set state = 'done', ended_unmerged = true
					where issue = $1 and generation = 1 and task = 'a'`, tc.key); err != nil {
					t.Fatal(err)
				}
			}
			branch, base := "legion/"+tc.key+".d", "legion/"+tc.key+".c"
			github.opens(branch, openPull{number: 9, base: base})
			got := completeImplementing(t, h, tc.key)()
			if !tc.carried {
				refused(t, got, http.StatusConflict, "HANDOFF_PULL_REQUEST_BASE")
				return
			}
			completion(t, got)
			if opened, ok := facts.recorded()[0].(intake.PullRequestOpened); !ok || opened.Number != 9 || opened.Branch != branch || opened.Base != base {
				t.Fatalf("the first fact applied = %#v, want #9 on %s against %s", facts.recorded()[0], branch, base)
			}
		})
	}
}
