package workflow

import (
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A completed run keeps its own PR after a later PR on the same branch ranks first.
// A new start must use the current PR consistently in the worker's entry, its start commit,
// and its stored run. An attestation return and the final ancestry barrier exercise different
// callers of that start. The merger case keeps both PR heads equal: the wrong base and reviews
// still matter even when a comparison of commit strings cannot distinguish the PRs.
func TestAttestationStartsUseTheCurrentPullRequest(t *testing.T) {
	t.Parallel()
	t.Run("an attester returns a completed input", func(t *testing.T) {
		t.Parallel()
		f := newAttestationFixture(t,
			planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
			planTask{id: "c", steps: []string{"tester"}, agents: []claim.Agent{"test-c"}, needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(1)})
		ended := taskRoleRun(t, f.pool, f.engine, f.issue.Key, "a", claim.RoleImplementer)
		current := laterRankedAttestationPR(t, f, "a", ended, "later-head-a")

		deliverStart(t, f.pool, f.issue.Key, "c", claim.RoleTester)
		mustTake(t, "the attester's failed read", f.complete("c", claim.RoleTester, "test-c", "fail", "c-rejects-a", "a"))
		assertAttestationStartPR(t, f, "a", claim.RoleImplementer, ended, current)
	})
	t.Run("the ancestry barrier starts the merger", func(t *testing.T) {
		t.Parallel()
		f := newAttestationFixture(t,
			planTask{id: "a", steps: []string{"implementer", "tester"}, agents: []claim.Agent{"impl-a", "test-a"}, state: record.TaskRunning, place: stepPlace(2)})
		seedRecord(t, f.pool, func(tx pgx.Tx) error {
			return f.engine.store.SetPassedHead(t.Context(), tx, f.issue.Key, 1, "a", f.heads["a"])
		})
		deliverStart(t, f.pool, f.issue.Key, "a", claim.RoleTester)
		mustTake(t, "the task's own test", f.complete("a", claim.RoleTester, "test-a", "pass", "a-test"))
		if task := tasksOf(t, f.pool, f.engine, f.issue.Key)["a"]; task.StepWait != record.StepWaitAttestation ||
			len(startsOfTask(t, f.pool, f.issue.Key, claim.RoleMerger, "a")) != 0 {
			t.Fatalf("before the ancestry read task a = %+v, want its ended test waiting and no merger", task)
		}
		ended := taskRoleRun(t, f.pool, f.engine, f.issue.Key, "a", claim.RoleTester)
		current := laterRankedAttestationPR(t, f, "a", ended, f.heads["a"])

		proveTaskHead(t, f.pool, f.engine, f.issue.Key, "a")
		assertAttestationStartPR(t, f, "a", claim.RoleMerger, ended, current)
	})
}

// laterRankedAttestationPR leaves the ended run on X, puts X onto a release base, and adds Y
// onto the issue's default base. The ranking prefers Y without rewriting historical ownership.
func laterRankedAttestationPR(t *testing.T, f *attestationFixture, task string, ended record.Run, head string) record.PullRequest {
	t.Helper()
	old := f.pulls[task]
	if ended.Mark != record.RunEnded || !ended.PullRequest.Names(old.Repo, old.Number) {
		t.Fatalf("historical run = %+v, want an ended run of %s#%d", ended, old.Repo, old.Number)
	}
	old.Base = "release/" + task
	seedPR(t, f.pool, old)
	current := old
	current.Number += 1000
	current.Base = "main"
	current.HeadSHA = head
	seedPR(t, f.pool, current)
	if ranked := ownTaskPullRequest(t, f.pool, task); ranked.Number != current.Number {
		t.Fatalf("ranked PR = %+v, want later #%d onto main: the premise of the case", ranked, current.Number)
	}
	return current
}

func assertAttestationStartPR(t *testing.T, f *attestationFixture, task string, role claim.Role, ended record.Run, current record.PullRequest) {
	t.Helper()
	starts := startsOfTask(t, f.pool, f.issue.Key, role, task)
	if len(starts) != 1 {
		t.Fatalf("new %s starts of %s = %+v, want one", role, task, starts)
	}
	run := taskRoleRun(t, f.pool, f.engine, f.issue.Key, task, role)
	if run.Mark != record.RunOpen || run.Ref == ended.Ref {
		t.Fatalf("new %s run = %+v, want a different open run", role, run)
	}
	operational := fmt.Sprintf("Pull request: %s#%d", current.Repo, current.Number)
	if !strings.Contains(starts[0].Task, operational) {
		t.Errorf("new %s entry names the historical PR, want current %s: %q", role, operational, starts[0].Task)
	}
	if !run.PullRequest.Names(current.Repo, current.Number) {
		t.Errorf("new %s run names %+v, want current %s#%d", role, run.PullRequest, current.Repo, current.Number)
	}
	if run.StartCommit != current.HeadSHA {
		t.Errorf("new %s run starts at %q, want current PR #%d head %q", role, run.StartCommit, current.Number, current.HeadSHA)
	}
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		old, found, err := f.engine.store.Run(t.Context(), tx, ended.Ref)
		if err != nil {
			return err
		}
		if !found || old.Mark != record.RunEnded || !old.PullRequest.Names(ended.PullRequest.Repo, ended.PullRequest.Number) {
			t.Errorf("historical run after the new start = %+v (found %t), want ended ownership %+v", old, found, ended.PullRequest)
		}
		return nil
	})
}
