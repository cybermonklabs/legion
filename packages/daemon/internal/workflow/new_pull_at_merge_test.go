package workflow

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// M merges and waits at its merge's gate for X; X's report moves M into its merge and the outbox
// runs its merger's start. M's own pull request then merges, but into LEGION-209's branch, which is
// no merge of the issue (record.PullRequest.MergedIntoIssueBase): M stays at its merge. A new pull
// request of M's branch onto main opens and takes the place of M's own (pullrequest.go's merged
// and pickOwnRow). The merger is started on that pull request: after the open, a merger start of M
// is queued or a run of it begun that was not open before the open. The fault it catches is a task
// left idle at its merge with an open pull request of its own and no merger working it
// (pullRequestOpened answers nothing outside implementing).
func TestANewPullRequestOfATaskAtItsMergeStartsItsMerger(t *testing.T) {
	t.Parallel()
	f := mergeTaskAtItsMerge(t)
	deliverStart(t, f.pool, f.issue.Key, "m", claim.RoleMerger)
	own := f.pulls["m"]
	parent := f.issue.Key
	seedIssue(t, f.pool, record.Issue{Key: "LEGION-209", Repo: own.Repo, DefaultBranch: "main", GitHubRepo: own.Repo, Tree: f.issue.Tree, Project: "LEGION",
		Title: "another issue", Parent: &parent, Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "V", LastDispatchSeq: 1})
	seedPR(t, f.pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-209", Repo: own.Repo, Number: 50,
		Branch: claim.IssueBranch("LEGION-209"), Base: "main", HeadSHA: "head-209", Failing: []string{}})
	apply := applyFactsRaw(t, f.pool, f.engine)
	mustTake(t, "M's pull request merged into LEGION-209's branch", apply("merged-into-209", intake.PullRequestMerged{Repo: own.Repo, Number: own.Number,
		HeadSHA: own.HeadSHA, MergeSHA: "merge-m", Base: claim.IssueBranch("LEGION-209"), MergedAt: stepClock.Add(time.Hour)}))
	merged := pullRequestsOf(t, f.pool, f.issue.Key)[own.Number]
	before, queuedBefore := newPullMergerRuns(t, f.pool, f.issue.Key), len(startsOfTask(t, f.pool, f.issue.Key, claim.RoleMerger, "m"))
	t.Logf("after the merge into LEGION-209's branch: #%d state %s, into another issue's branch %t; issue in %s; M %+v; merger runs open %v, starts queued %d",
		own.Number, merged.State, merged.MergedIntoIssueBase, issueAt(t, f.pool, f.issue.Key), tasksOf(t, f.pool, f.engine, f.issue.Key)["m"].Place,
		before, queuedBefore)
	if !merged.MergedIntoIssueBase || issueAt(t, f.pool, f.issue.Key) != phase.Merging {
		t.Fatalf("after the merge into LEGION-209's branch: #%d into another issue's branch %t, issue in %s; want true and merging",
			own.Number, merged.MergedIntoIssueBase, issueAt(t, f.pool, f.issue.Key))
	}
	mustTake(t, "a new pull request of M's branch onto main", apply("opened-new", intake.PullRequestOpened{Repo: own.Repo, Number: 60, Branch: own.Branch,
		Base: "main", HeadSHA: "head-m2", UpdatedAt: stepClock.Add(2 * time.Hour)}))
	after, queuedAfter := newPullMergerRuns(t, f.pool, f.issue.Key), len(startsOfTask(t, f.pool, f.issue.Key, claim.RoleMerger, "m"))
	m := tasksOf(t, f.pool, f.engine, f.issue.Key)["m"]
	t.Logf("after the new pull request: issue in %s; M = state %s, place %+v, wait %q; merger runs open %v, starts queued %d",
		issueAt(t, f.pool, f.issue.Key), m.State, m.Place, m.StepWait, after, queuedAfter)
	begun := slices.ContainsFunc(after, func(entry int64) bool { return !slices.Contains(before, entry) })
	if queuedAfter <= queuedBefore && !begun {
		t.Fatalf("the new pull request #60 of M at its merge started no merger: merger runs open %v before and %v after, starts queued %d before and %d after",
			before, after, queuedBefore, queuedAfter)
	}
}

// mergeTaskAtItsMerge is M in its merge with its merger's start queued: M merges and waits at its
// merge's gate for X, its owner's sign-off standing, and X's implementer report moves it in.
func mergeTaskAtItsMerge(t *testing.T) *attestationFixture {
	t.Helper()
	f := newAttestationFixture(t,
		planTask{id: "x", steps: []string{"implementer"}, agents: []claim.Agent{"impl-x"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "m", steps: []string{"implementer", "acceptance:owner"}, agents: []claim.Agent{"impl-m", "owner"}, needs: []string{"x"},
			state: record.TaskRunning, place: stepPlace(2)})
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		ctx, store := t.Context(), f.engine.store
		if err := store.SetPassedHead(ctx, tx, f.issue.Key, 1, "x", "head-x"); err != nil {
			return err
		}
		if err := store.SetJoinedHeads(ctx, tx, f.issue.Key, 1, "x", "head-x", map[string]string{
			record.HeadReadKey("x"): "head-x", record.ReadInputsKey("x"): record.ReadInputsDigest(map[string]string{})}); err != nil {
			return err
		}
		if err := store.SetPassedHead(ctx, tx, f.issue.Key, 1, "m", "head-m"); err != nil {
			return err
		}
		if err := store.SetJoinedHeads(ctx, tx, f.issue.Key, 1, "m", "head-m", map[string]string{"x": "head-x",
			record.HeadReadKey("m"): "head-m", record.ReadInputsKey("m"): record.ReadInputsDigest(map[string]string{"x": "head-x"})}); err != nil {
			return err
		}
		if err := store.PutPhase(ctx, tx, record.PhaseRow{Issue: f.issue.Key, Role: "acceptance", StepTask: "m", StepPlace: 2,
			HandoffCommit: "head-m", HandoffRecord: "owner-m", HandoffVersion: 1, Verdict: "pass", CompletedAt: stepClock}); err != nil {
			return err
		}
		stored, err := store.Plan(ctx, tx, f.issue.Key, 1)
		if err != nil {
			return err
		}
		row, _ := stored.TaskOf("m")
		if err := record.NewStore().MarkSignedOff(ctx, tx, row.ID, stepPlace(2), stepClock); err != nil {
			return err
		}
		since := stepClock
		return store.SetStepWait(ctx, tx, f.issue.Key, 1, "m", record.StepWaitAttestation, &since)
	})
	mustTake(t, "X's implementation", f.complete("x", claim.RoleImplementer, "impl-x", "", "x-report"))
	if at := issueAt(t, f.pool, f.issue.Key); at != phase.Merging || len(startsOfTask(t, f.pool, f.issue.Key, claim.RoleMerger, "m")) != 1 {
		t.Fatalf("after X's report the issue stands in %s with %d merger starts of M; want merging and one",
			at, len(startsOfTask(t, f.pool, f.issue.Key, claim.RoleMerger, "m")))
	}
	return f
}

// newPullMergerRuns is the entry of each open run of the merger on key the record holds
// (record.Store.OpenRuns).
func newPullMergerRuns(t *testing.T, pool *pgxpool.Pool, key string) []int64 {
	t.Helper()
	var entries []int64
	seedRecord(t, pool, func(tx pgx.Tx) error {
		all, err := record.NewStore().OpenRuns(context.Background(), tx, []string{key})
		for _, run := range all {
			if string(run.Role) == string(claim.RoleMerger) {
				entries = append(entries, int64(run.Entry.Entry))
			}
		}
		return err
	})
	return entries
}
