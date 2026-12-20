package workflow

import (
	"context"
	"fmt"
	"slices"
	"strings"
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
// no merge of the issue (record.PullRequest.MergedIntoIssueBase): M stays at its merge, and its
// merger's run stays open, since nothing ends it there (the merged handler only tells the
// architect, and a merger's report in merging ends no run). A new pull request of M's branch onto
// main opens and takes the place of M's own (pullrequest.go's merged and pickOwnRow). The open
// merger run is told of that pull request: the open queues a row that names #60, or starts the
// merger again. The fault it catches is a merger left working a pull request that merged elsewhere
// while its task's own pull request is #60 (pullRequestOpened answers nothing outside
// implementing).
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
	outboxBefore := newPullOutboxTop(t, f.pool, f.issue.Key)
	mustTake(t, "a new pull request of M's branch onto main", apply("opened-new", intake.PullRequestOpened{Repo: own.Repo, Number: 60, Branch: own.Branch,
		Base: "main", HeadSHA: "head-m2", UpdatedAt: stepClock.Add(2 * time.Hour)}))
	// #60 is M's own pull request now: the row the take rule and the merge read of M
	// (record.Store.PullRequestRowOfTask), not a setup that left M's own elsewhere.
	var ownNow *record.PullRequest
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		stored, err := f.engine.store.Plan(t.Context(), tx, f.issue.Key, 1)
		if err != nil {
			return err
		}
		row, _ := stored.TaskOf("m")
		ownNow, err = f.engine.store.PullRequestRowOfTask(t.Context(), tx, row.ID)
		return err
	})
	if ownNow == nil || ownNow.Number != 60 || ownNow.State != record.PullRequestOpen {
		t.Fatalf("M's own pull request after #60 opened = %+v; want #60, open", ownNow)
	}
	after, queuedAfter := newPullMergerRuns(t, f.pool, f.issue.Key), len(startsOfTask(t, f.pool, f.issue.Key, claim.RoleMerger, "m"))
	m := tasksOf(t, f.pool, f.engine, f.issue.Key)["m"]
	t.Logf("after the new pull request: M's own pull request #%d (%s, head %s); issue in %s; M = state %s, place %+v, wait %q; merger runs open %v, starts queued %d",
		ownNow.Number, ownNow.State, ownNow.HeadSHA, issueAt(t, f.pool, f.issue.Key), m.State, m.Place, m.StepWait, after, queuedAfter)
	for _, run := range newPullMergerRunsWhole(t, f.pool, f.issue.Key) {
		t.Logf("the open merger run: step %+v, entry %d, started %s, given pull request %+v, declared wait %+v, its task names #45 %t and #60 %t",
			run.Ref, run.Entry.Entry, run.StartedAt.Format(time.RFC3339), run.PullRequest, run.Wait,
			strings.Contains(run.Entry.Task, "#45"), strings.Contains(run.Entry.Task, "#60"))
	}
	told := false
	for _, row := range newPullOutboxSince(t, f.pool, f.issue.Key, outboxBefore) {
		names := strings.Contains(row.payload, "#60") || strings.Contains(row.payload, `"number":60`)
		told = told || names
		t.Logf("outbox row queued by the open: %s, names #60 %t", row.kind, names)
	}
	begun := slices.ContainsFunc(after, func(entry int64) bool { return !slices.Contains(before, entry) })
	if !told && queuedAfter <= queuedBefore && !begun {
		t.Fatalf("the open merger run of M at its merge is not told of the new pull request #60: no row names #60, and no merger start "+
			"(merger runs open %v before and %v after, starts queued %d before and %d after)", before, after, queuedBefore, queuedAfter)
	}
}

// The same task at its merge as TestANewPullRequestOfATaskAtItsMergeStartsItsMerger, but its
// merger reports, as its role says (prompts/roles/merger.md, steps 2 and 8 and "Working with
// Legion"): it calls handoff_complete before the merge, naming #45 and the head it merges, with no
// report and no verdict (merging writes no handoff, phase.Handoff), and then merges #45, here into
// LEGION-209's branch, after which it only tells the architect. handoff_complete ends nothing, so
// the merge run stays open after it; the merge of the task's own pull request into another
// issue's branch ends that run (LEGION 2026-12-19 00:08:46Z). So after the merge no merger run is
// open, and the open of #60 then starts the merger on #60: one merger start of M queued, which
// names #60, and at most one open merger run.
func TestANewPullRequestOfATaskAtItsMergeWithNoMergerRunStartsItsMergerOnIt(t *testing.T) {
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
	run := taskRoleRun(t, f.pool, f.engine, f.issue.Key, "m", claim.RoleMerger)
	report := completedBy(t, f.issue.Key, claim.RoleMerger, "merger", "m", "")
	report.Claim, report.Entry, report.Commit = run.Claim, run.Entry.Entry, own.HeadSHA
	report.HandoffRecord, report.HandoffVersion = "", 0
	report.Summary = fmt.Sprintf("Merging %s#%d at %s.", own.Repo, own.Number, own.HeadSHA)
	mustTake(t, "M's merger's report before its merge", apply("merger-report", report))
	if runs := newPullMergerRuns(t, f.pool, f.issue.Key); len(runs) != 1 || runs[0] != int64(run.Entry.Entry) {
		t.Fatalf("M's merger's handoff_complete before its merge changed its merge run: merger runs open %v, want only entry %d", runs, run.Entry.Entry)
	}
	mustTake(t, "M's pull request merged into LEGION-209's branch", apply("merged-into-209", intake.PullRequestMerged{Repo: own.Repo, Number: own.Number,
		HeadSHA: own.HeadSHA, MergeSHA: "merge-m", Base: claim.IssueBranch("LEGION-209"), MergedAt: stepClock.Add(time.Hour)}))
	if runs := newPullMergerRuns(t, f.pool, f.issue.Key); len(runs) != 0 {
		t.Fatalf("the merge of M's own pull request into LEGION-209's branch ended no merge run: merger runs open %v (M = %+v)",
			runs, tasksOf(t, f.pool, f.engine, f.issue.Key)["m"])
	}
	queuedBefore := len(startsOfTask(t, f.pool, f.issue.Key, claim.RoleMerger, "m"))
	mustTake(t, "a new pull request of M's branch onto main", apply("opened-new", intake.PullRequestOpened{Repo: own.Repo, Number: 60, Branch: own.Branch,
		Base: "main", HeadSHA: "head-m2", UpdatedAt: stepClock.Add(2 * time.Hour)}))
	starts := startsOfTask(t, f.pool, f.issue.Key, claim.RoleMerger, "m")
	runs := newPullMergerRuns(t, f.pool, f.issue.Key)
	m := tasksOf(t, f.pool, f.engine, f.issue.Key)["m"]
	onSixty := 0
	for _, start := range starts {
		if strings.Contains(start.Task, "#60") {
			onSixty++
		}
	}
	t.Logf("after the new pull request: issue in %s; M = state %s, place %+v, wait %q; merger starts queued %d (before %d), naming #60 %d; merger runs open %v",
		issueAt(t, f.pool, f.issue.Key), m.State, m.Place, m.StepWait, len(starts), queuedBefore, onSixty, runs)
	if len(starts)-queuedBefore != 1 || onSixty != 1 || len(runs) > 1 {
		t.Fatalf("with no merger run open, the new pull request #60 queued %d merger starts of M, %d naming #60, with merger runs open %v; "+
			"want one start on #60 and at most one open run", len(starts)-queuedBefore, onSixty, runs)
	}
}

// newPullMergerRunsWhole is each open run of the merger on key the record holds, whole.
func newPullMergerRunsWhole(t *testing.T, pool *pgxpool.Pool, key string) []record.Run {
	t.Helper()
	var runs []record.Run
	seedRecord(t, pool, func(tx pgx.Tx) error {
		all, err := record.NewStore().OpenRuns(context.Background(), tx, []string{key})
		for _, run := range all {
			if string(run.Role) == string(claim.RoleMerger) {
				runs = append(runs, run)
			}
		}
		return err
	})
	return runs
}

// newPullOutboxTop is the id of key's newest outbox row, 0 for none.
func newPullOutboxTop(t *testing.T, pool *pgxpool.Pool, key string) int64 {
	t.Helper()
	var top int64
	if err := pool.QueryRow(t.Context(), "select coalesce(max(id), 0) from outbox where issue = $1", key).Scan(&top); err != nil {
		t.Fatalf("read the newest outbox row of %s: %v", key, err)
	}
	return top
}

type newPullOutboxRow struct{ kind, payload string }

// newPullOutboxSince is each outbox row of key queued after the row of id since, oldest first.
func newPullOutboxSince(t *testing.T, pool *pgxpool.Pool, key string, since int64) []newPullOutboxRow {
	t.Helper()
	rows, err := pool.Query(t.Context(), "select kind, payload::text from outbox where issue = $1 and id > $2 order by id", key, since)
	if err != nil {
		t.Fatalf("read the outbox rows of %s: %v", key, err)
	}
	got, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (newPullOutboxRow, error) {
		var r newPullOutboxRow
		return r, row.Scan(&r.kind, &r.payload)
	})
	if err != nil {
		t.Fatalf("read the outbox rows of %s: %v", key, err)
	}
	return got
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
