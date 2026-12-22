package workflow

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestCIQueueRemovalWakesOnlyTheCurrentAttester(t *testing.T) {
	for _, tc := range []struct {
		name                             string
		stale, unread, implementer, wake bool
	}{
		{name: "the current integration head", wake: true},
		{name: "a former head", stale: true},
		{name: "GitHub's answer was not read", unread: true},
		{name: "the task has an implementer", implementer: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			task := planTask{id: "integration", steps: []string{"tester"}, agents: []claim.Agent{"tester"},
				needs: []string{"source"}, state: record.TaskRunning, place: record.TaskPlace{Kind: record.PlaceMerge}}
			if tc.implementer {
				task.steps, task.agents = []string{"implementer", "tester"}, []claim.Agent{"integration-impl", "tester"}
			}
			f := newAttestationFixture(t, planTask{id: "source", steps: []string{"implementer"}, agents: []claim.Agent{"source-impl"},
				state: record.TaskDone, place: stepPlace(1)}, task)
			f.engine.cfg.TestingLeavesCI = true
			pr := f.pulls[task.id]
			seedAt(t, f.pool, f.issue, phase.Merging)
			merger := taskRoleRun(t, f.pool, f.engine, f.issue.Key, task.id, claim.RoleMerger)
			if merger.Entry.Entry == 0 {
				t.Fatal("control requires an actual merger run")
			}
			sourceBefore := tasksOf(t, f.pool, f.engine, f.issue.Key)["source"]
			fact := intake.MergeQueueReadDone{Issue: f.issue.Key, Repo: pr.Repo, Number: pr.Number, Head: pr.HeadSHA, Unread: tc.unread}
			if tc.stale {
				fact.Head = "former-head"
			}
			apply := applyFactsRaw(t, f.pool, f.engine)
			mustTake(t, "the queue removal read", apply("remove-once", fact))
			mustTake(t, "redelivery under another read", apply("remove-again", fact))
			starts := startsOfTask(t, f.pool, f.issue.Key, claim.RoleTester, task.id)
			want := 0
			if tc.wake {
				want = 1
			}
			if len(starts) != want {
				t.Fatalf("tester starts after GitHub removed this head = %d, want %d", len(starts), want)
			}
			notices := 0
			for _, notice := range attestationMessages(t, f.pool, f.issue.Key) {
				if notice.Claim == agentClaim(t, f.issue.Key, "tester") && strings.Contains(notice.Body, pr.HeadSHA) {
					notices++
				}
			}
			if notices != want {
				t.Fatalf("notices to the tester for %s = %d, want %d", pr.HeadSHA, notices, want)
			}
			if source := tasksOf(t, f.pool, f.engine, f.issue.Key)["source"]; source.State != sourceBefore.State || source.Counts.Pass != sourceBefore.Counts.Pass {
				t.Fatalf("GitHub's removal returned an input on the tester's behalf: before %+v, after %+v", sourceBefore, source)
			}
		})
	}
}
