package daemon

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// atItsMerge is the place of a task's merge.
var atItsMerge = record.TaskPlace{Kind: record.PlaceMerge}

// The tests of this file stand e, the task that merges, at its merge with no pull request of its own
// (atMergeWithNoPullRequest), and assert on what the merger's report and the events after it leave.
// Each runs the outbox's rows of e's branch to their end before it asserts (runBranchRows), as the
// daemon's lanes run every row they hold, so what a row of e's branch reads or opens on the fake
// GitHub is applied through the engine first.

// e, the task that merges, implements nothing, and stands at its merge with no pull request of its own
// (atMergeWithNoPullRequest). A commit main lacks then lands on e's branch, and GitHub's push of it is
// applied, which asks the outbox to open e's pull request (a task_branch row, workflow's
// queueTaskPullRequestOpen). e's merger reports before that row runs. e's branch holds work main
// lacks, which no pull request holds yet, so the report does not finish the merge: the issue stands in
// merging, e running at its merge. The outbox then runs the rows of e's branch: the row that asks the
// open opens e's pull request on the fake GitHub, and the read of e's branch the report asked finds
// it open and records it as e's own (the daemon's recordTaskPullRequest), which tells e's merger to
// merge it (the workflow core's atMergePull); GitHub's opened of it, applied after, changes nothing.
// The issue stays in merging.
//
// The fault it catches is a report that finishes the merge while the pushed commit is in no pull
// request: the issue in verifying and e done at its merge, so the queued open finds e done and
// finishes without acting (openTaskPullRequestAfterJoin), and the commit never reaches main. Its
// control is TestAMergeTaskWhoseBranchHoldsNothingMainLacksFinishesItsMergeAtItsMergersReport, the
// same report and rows with nothing ahead of main.
func TestAMergeTasksCommitPushedBeforeItsMergersReportIsOpenedAsItsPullRequestAndTheMergeWaitsForIt(t *testing.T) {
	t.Parallel()
	rig, merger := atMergeWithNoPullRequest(t)
	branch := rig.branch(t, "e")
	before := rig.github.Head(t, branch)
	after := rig.github.Commit(t, branch, map[string]string{"cleanup.txt": "cleanup\n"}, "e: a neutral cleanup")
	applyAsGitHub(t, rig, "push-e", intake.Push{Repo: taskBranchIssue.Repo, Branch: branch, Before: before, After: after,
		Pusher: "legion-implement[bot]", Sender: "legion-implement[bot]"})
	if opens := taskPullOpenRows(t, rig, "e"); len(opens) != 1 {
		t.Fatalf("premise: the outbox holds %d rows asking the open of e's pull request after the push; want one", len(opens))
	}

	reportMerge(t, rig, merger)
	stillMerging(t, rig, "the merger's report, with the open of the pull request of e's pushed commit still queued")

	runBranchRows(t, rig)
	pulls := rig.github.PullRequests()
	if len(pulls) != 1 {
		t.Fatalf("the pull requests GitHub holds after the rows of e's branch ran = %+v; want the one Legion opens for task e", pulls)
	}
	if wrong := legionPullRequest(pulls[0], "e", branch, "main"); wrong != "" {
		t.Fatalf("the pull request Legion opened for task e = %+v: %s", pulls[0], wrong)
	}
	applyAsGitHub(t, rig, "opened-e", intake.PullRequestOpened{Repo: taskBranchIssue.Repo, Number: pulls[0].Number, Branch: branch,
		Base: "main", HeadSHA: after, UpdatedAt: time.Now()})
	own := ownPullOfTask(t, rig, "e")
	if own == nil || own.Number != pulls[0].Number || own.State != record.PullRequestOpen || own.HeadSHA != after {
		t.Fatalf("task e's own pull request after GitHub's opened = %+v; want #%d open at %s", own, pulls[0].Number, after)
	}
	stillMerging(t, rig, "GitHub's opened of e's pull request")
	name := fmt.Sprintf("%s#%d", taskBranchIssue.Repo, pulls[0].Number)
	told := roleMessageBodiesTo(t, rig, merger.Claim)
	if !slices.ContainsFunc(told, func(body string) bool { return strings.Contains(body, name) }) {
		t.Fatalf("e's merger %s was told %q after GitHub's opened; want it told to merge %s", merger.Claim, told, name)
	}
}

// e, the task that merges, stands at its merge with no pull request of its own
// (atMergeWithNoPullRequest), and its branch holds nothing main lacks:
//   - "no commit since its join": nothing lands on e's branch;
//   - "a push that leaves nothing main lacks": main moves on, e's branch moves to main's new head,
//     and GitHub's push of it is applied, which asks the outbox to open e's pull request.
//
// e's merger reports, and the outbox runs the rows of e's branch. Nothing is left to merge, so the
// merge finishes: the issue stands in verifying, e done at its merge, and GitHub holds no pull
// request. It is the control of
// TestAMergeTasksCommitPushedBeforeItsMergersReportIsOpenedAsItsPullRequestAndTheMergeWaitsForIt: in
// the same rig, the same report and the same rows finish the merge where nothing is ahead of main, so
// the merge that test keeps open is kept open for the pushed commit alone.
func TestAMergeTaskWhoseBranchHoldsNothingMainLacksFinishesItsMergeAtItsMergersReport(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		push bool
	}{
		{name: "no commit since its join"},
		{name: "a push that leaves nothing main lacks", push: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig, merger := atMergeWithNoPullRequest(t)
			if tc.push {
				branch := rig.branch(t, "e")
				before := rig.github.Head(t, branch)
				after := rig.github.Commit(t, "main", map[string]string{"main.txt": "main moved\n"}, "main moved")
				fixturegit.Isolated(t, t.TempDir()).Run(rig.github.Dir(), "git", "update-ref", "refs/heads/"+branch, after)
				applyAsGitHub(t, rig, "push-e", intake.Push{Repo: taskBranchIssue.Repo, Branch: branch, Before: before, After: after,
					Pusher: "legion-implement[bot]", Sender: "legion-implement[bot]"})
				if opens := taskPullOpenRows(t, rig, "e"); len(opens) != 1 {
					t.Fatalf("premise: the outbox holds %d rows asking the open of e's pull request after the push; want one", len(opens))
				}
			}

			reportMerge(t, rig, merger)
			runBranchRows(t, rig)
			mergeFinished(t, rig, "the merger's report and the rows of e's branch, which holds nothing main lacks")
			if pulls := rig.github.PullRequests(); len(pulls) != 0 {
				t.Fatalf("the pull requests GitHub holds after the rows of e's branch ran = %+v; want none: e's branch holds nothing main lacks", pulls)
			}
		})
	}
}

// e, the task that merges, stands at its merge with no pull request of its own
// (atMergeWithNoPullRequest), and the issue links none. The daemon then restarts: its new engine holds
// every merge in merging until its boot's fact is applied (workflow.Engine.AwaitBoot), since the boot
// first takes the links Dispatch gained while no daemon ran. e's merger reports before that fact: the
// boot holds the close, so the report finishes nothing, and the outbox runs the rows of e's branch.
// The boot's fact then applies, reading no link (intake.DaemonBooted with no Links). Nothing holds the
// close and nothing is left to merge, so the merge finishes once the outbox runs the rows of e's
// branch: the issue stands in verifying, e done at its merge.
//
// The fault it catches is a report taken while the boot held the close that nothing takes again: the
// boot's sweep takes the merge of an issue's own merged pull request alone (workflow's sweepMerged),
// and e has none, so the issue stays in merging with no event to come. The control, "control: the
// boot applied before the report", is the same report after the boot's fact, which finishes the merge
// in the same rig.
func TestAMergerReportTakenBeforeTheBootFinishesTheMergeOnceTheBootIsApplied(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		bootsFirst bool
	}{
		{name: "the report before the boot"},
		{name: "control: the boot applied before the report", bootsFirst: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig, merger := atMergeWithNoPullRequest(t)
			const source, event = "daemon", "boot:LEGION:1"
			restarted := workflow.New(rig.records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
			restarted.AwaitBoot(source, event)
			rig.runner.handlers = []intake.Handler{restarted}
			boot := func() {
				t.Helper()
				applyFrom(t, rig, source, event, intake.DaemonBooted{Boot: 1})
				runBranchRows(t, rig)
			}

			if tc.bootsFirst {
				boot()
				stillMerging(t, rig, "the boot's fact before the merger's report")
				reportMerge(t, rig, merger)
				runBranchRows(t, rig)
				mergeFinished(t, rig, "the merger's report after the boot's fact")
				return
			}
			reportMerge(t, rig, merger)
			runBranchRows(t, rig)
			stillMerging(t, rig, "the merger's report while the boot's fact holds the close")
			boot()
			mergeFinished(t, rig, "the boot's fact, applied after the merger's report, which took no link")
		})
	}
}

// e, the task that merges, stands at its merge with no pull request of its own
// (atMergeWithNoPullRequest), and the issue links #70, a pull request of its repository on a branch of
// no task, read open. e's merger reports while #70 is open: #70 holds the close, so the report
// finishes nothing, and the outbox runs the rows of e's branch. The architect then removes the link of
// #70 (Dispatch's event of the issue with no link). Nothing of the issue's set is left and nothing is
// left to merge, so the merge finishes once the outbox runs the rows of e's branch: the issue stands
// in verifying, e done at its merge.
//
// The fault it catches is a report taken while a link held the close that the removal of that link
// does not take again: the removal judges the merge's wait (workflow's judgeMergeWait), which takes
// the merge of the issue's own merged pull request alone (closeAwaitingMerge), so the issue stays in
// merging with no event to come. Its control is
// TestARemovedLinkThatLeavesAnotherLinkOpenDoesNotFinishTheMerge.
func TestAMergerReportTakenWhileALinkHeldTheCloseFinishesTheMergeWhenTheArchitectRemovesThatLink(t *testing.T) {
	t.Parallel()
	rig, merger := atMergeWithNoPullRequest(t)
	setLinks(t, rig, 1, 70)
	readLinkOpen(t, rig, 70)
	stillMerging(t, rig, "the link and the read of #70")

	reportMerge(t, rig, merger)
	runBranchRows(t, rig)
	stillMerging(t, rig, "the merger's report while #70 is open")

	setLinks(t, rig, 2)
	runBranchRows(t, rig)
	mergeFinished(t, rig, "the architect's removal of the link of #70, the last pull request of the issue's set, after the merger's report")
}

// e, the task that merges, stands at its merge with no pull request of its own
// (atMergeWithNoPullRequest), and the issue links #70 and #71, pull requests of its repository on
// branches of no task, each read open. e's merger reports, the outbox runs the rows of e's branch, and
// the architect removes the link of #70. #71 still holds the close, so the merge does not finish: the
// issue stands in merging, e running at its merge. #71 then merges onto main, which finishes the merge
// once the outbox runs the rows of e's branch.
//
// It is the control of
// TestAMergerReportTakenWhileALinkHeldTheCloseFinishesTheMergeWhenTheArchitectRemovesThatLink: the
// removal of a link that leaves another open finishes nothing, and the merge of the last open one
// finishes the merge in the same rig. The fault it catches is a removal that finishes the merge while
// another link of the set holds the close.
func TestARemovedLinkThatLeavesAnotherLinkOpenDoesNotFinishTheMerge(t *testing.T) {
	t.Parallel()
	rig, merger := atMergeWithNoPullRequest(t)
	setLinks(t, rig, 1, 70, 71)
	readLinkOpen(t, rig, 70)
	readLinkOpen(t, rig, 71)

	reportMerge(t, rig, merger)
	runBranchRows(t, rig)
	stillMerging(t, rig, "the merger's report while #70 and #71 are open")

	setLinks(t, rig, 2, 71)
	runBranchRows(t, rig)
	stillMerging(t, rig, "the architect's removal of the link of #70 while #71 is open")

	applyAsGitHub(t, rig, "merged-71", intake.PullRequestMerged{Repo: taskBranchIssue.Repo, Number: 71, MergeSHA: "merge-71", HeadSHA: "head-71",
		Base: "main", MergedAt: time.Now()})
	runBranchRows(t, rig)
	mergeFinished(t, rig, "the merge onto main of #71, the last open pull request of the issue's set")
}

// atMergeWithNoPullRequest is taskBranchRig of a plan whose task e, the task that merges, needs d and
// has one reviewer's step and no implementer's. d's branch stands at main, so e's join leaves e's
// branch holding nothing main lacks and opens no pull request (openTaskPullRequest). d is then done,
// and e stands at its merge, running with no wait, with an open run of its merger and no pull request
// of its own, the issue in merging, as e's pass and the release of its merge's gate leave it: the
// record's own writes (record.Store.MoveTask, record.Store.StartRun) put it there, since this rig's
// engine starts no merger. It answers the merger's run.
func atMergeWithNoPullRequest(t *testing.T) (*taskBranchRig, record.Run) {
	t.Helper()
	rig := newTaskBranchRig(t, plannedTask{id: "d"}, plannedTask{id: "e", needs: []string{"d"}, stepType: stepplan.TypeReview})
	fixturegit.Isolated(t, t.TempDir()).Run(rig.github.Dir(), "git", "update-ref", "refs/heads/"+rig.branch(t, "d"), rig.github.Head(t, "main"))
	rig.run(t, "e")
	if pulls := rig.github.PullRequests(); len(pulls) != 0 {
		t.Fatalf("setup: the pull requests GitHub holds after e's join = %+v; want none: e's branch holds nothing main lacks", pulls)
	}
	key, generation := taskBranchIssue.Key, taskBranchIssue.Generation
	project, err := claim.ProjectToken(taskBranchIssue.Project)
	if err != nil {
		t.Fatalf("setup: the project token of %s: %v", taskBranchIssue.Project, err)
	}
	token, err := claim.NewToken(project, key, claim.RoleMerger)
	if err != nil {
		t.Fatalf("setup: the merger's claim of %s: %v", key, err)
	}
	if err := store.Transact(context.Background(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := rig.records.MoveTask(ctx, tx, storedTaskID(t, tx, rig.records, key, generation, "d"),
			record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskDone); err != nil {
			return err
		}
		open, err := rig.records.OpenRuns(ctx, tx, []string{key})
		if err != nil {
			return err
		}
		for _, run := range open {
			if _, _, err := rig.records.EndRun(ctx, tx, run.Ref, ""); err != nil {
				return err
			}
		}
		e := storedTaskID(t, tx, rig.records, key, generation, "e")
		if err := rig.records.MoveTask(ctx, tx, e, atItsMerge, record.TaskRunning); err != nil {
			return err
		}
		started := time.Now().UTC().Truncate(time.Microsecond)
		_, err = rig.records.StartRun(ctx, tx, e, atItsMerge, record.RunStart{Claim: token, StartedAt: started,
			Record: func(ref record.StepRef) record.StepRecord {
				return record.StepRecord{ID: workflow.StepID(key, generation, ref.Place(), ref.Starts()), Task: "e", Kind: atItsMerge.Kind,
					Role: string(claim.RoleMerger), Agent: string(token), Generation: generation, StartedAt: &started}
			}})
		return err
	}); err != nil {
		t.Fatalf("setup: stand e at its merge with its merger's run open: %v", err)
	}
	merging := taskBranchIssue
	merging.Phase = phase.Merging
	putOutboxIssue(t, rig.pool, rig.records, merging)

	var merger record.Run
	if err := store.Transact(context.Background(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		open, err := rig.records.OpenRuns(ctx, tx, []string{key})
		for _, run := range open {
			if run.Role == claim.RoleMerger {
				merger = run
			}
		}
		return err
	}); err != nil {
		t.Fatalf("setup: read the open runs of %s: %v", key, err)
	}
	if merger.Claim != token {
		t.Fatalf("setup: the open merger's run of %s is %+v; want one under %s", key, merger, token)
	}
	if e := rig.task(t, "e"); e.State != record.TaskRunning || e.Place != atItsMerge || e.StepWait != "" {
		t.Fatalf("setup: e is %s at %+v waiting %q; want it running at its merge with no wait", e.State, e.Place, e.StepWait)
	}
	if own := ownPullOfTask(t, rig, "e"); own != nil {
		t.Fatalf("setup: e has its own pull request %+v; want none", own)
	}
	stillMerging(t, rig, "the setup")
	return rig, merger
}

// reportMerge applies the report of e's merger on merger, its open run, as the completion route
// applies it (complete), and fails the test unless it is taken.
func reportMerge(t *testing.T, rig *taskBranchRig, merger record.Run) {
	t.Helper()
	result, err := complete(t, context.Background(), rig.pool, "merger-report", intake.HandoffComplete{Issue: taskBranchIssue.Key,
		Role: claim.RoleMerger, Claim: merger.Claim, Generation: taskBranchIssue.Generation, Entry: merger.Entry.Entry,
		Summary: "Merging the work of task e.", Commit: rig.github.Head(t, rig.branch(t, "e"))}, rig.runner.handlers...)
	if err != nil || result.Refusal != nil || result.Unspent || result.Duplicate {
		t.Fatalf("the report of e's merger = %+v (refusal %+v), %v; want it taken", result, result.Refusal, err)
	}
}

// runBranchRows runs, as a lane does, each row the outbox holds for taskBranchIssue whose kind begins
// task_branch, the rows that read or write a task's branch on the fake GitHub and apply what they
// find through the rig's engine, then each such row those runs queued, until none is left. It fails
// the test where a row answers an error, or where rows are still left after five passes.
func runBranchRows(t *testing.T, rig *taskBranchRig) {
	t.Helper()
	for pass := 1; ; pass++ {
		var ids []int64
		if err := store.Transact(context.Background(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
			rows, err := tx.Query(ctx, `select id from outbox where issue = $1 and starts_with(kind, 'task_branch') order by id`, taskBranchIssue.Key)
			if err != nil {
				return err
			}
			ids, err = pgx.CollectRows(rows, pgx.RowTo[int64])
			return err
		}); err != nil {
			t.Fatalf("read the branch rows of %s: %v", taskBranchIssue.Key, err)
		}
		if len(ids) == 0 {
			return
		}
		if pass > 5 {
			t.Fatalf("after %d passes the outbox still holds the branch rows %v of %s; want each run to its end", pass-1, ids, taskBranchIssue.Key)
		}
		for _, id := range ids {
			if err := rig.execute(id); err != nil {
				t.Fatalf("the branch row %d of %s answered %v; want it finished", id, taskBranchIssue.Key, err)
			}
		}
	}
}

// stillMerging fails the test unless, after after, the issue stands in merging and e runs at its
// merge.
func stillMerging(t *testing.T, rig *taskBranchRig, after string) {
	t.Helper()
	issue := readIssue(t, rig.pool, taskBranchIssue.Key)
	e := rig.task(t, "e")
	if issue == nil || issue.Phase != phase.Merging || e.State != record.TaskRunning || e.Place != atItsMerge {
		t.Fatalf("after %s %s stands in %s and e is %s at %+v; want merging, e running at its merge", after, taskBranchIssue.Key,
			phaseOf(issue), e.State, e.Place)
	}
}

// mergeFinished fails the test unless, after after, the issue stands in verifying and e is done at
// its merge: the merge finished with nothing left to merge.
func mergeFinished(t *testing.T, rig *taskBranchRig, after string) {
	t.Helper()
	issue := readIssue(t, rig.pool, taskBranchIssue.Key)
	e := rig.task(t, "e")
	if issue == nil || issue.Phase != phase.Verifying || e.State != record.TaskDone || e.Place != atItsMerge {
		t.Fatalf("after %s %s stands in %s and e is %s at %+v; want verifying, e done at its merge: nothing holds the close and nothing is left to merge",
			after, taskBranchIssue.Key, phaseOf(issue), e.State, e.Place)
	}
}

// phaseOf is the phase issue stands in, "no issue" for none.
func phaseOf(issue *record.Issue) string {
	if issue == nil {
		return "no issue"
	}
	return string(issue.Phase)
}

// applyFrom applies fact under source and id through the rig's handlers, the real workflow engine,
// and fails the test on an error or a refusal.
func applyFrom(t *testing.T, rig *taskBranchRig, source, id string, fact intake.Fact) {
	t.Helper()
	result, err := intake.ApplyFact(context.Background(), rig.pool, source, id, fact, rig.runner.handlers...)
	if err != nil || result.Refusal != nil {
		t.Fatalf("apply %s: refusal %+v, error %v", id, result.Refusal, err)
	}
}

// setLinks applies Dispatch's event of taskBranchIssue at seq whose links are numbers, pull requests
// of the issue's repository: none for an event that removes every link.
func setLinks(t *testing.T, rig *taskBranchRig, seq int64, numbers ...int) {
	t.Helper()
	issue := readIssue(t, rig.pool, taskBranchIssue.Key)
	if issue == nil {
		t.Fatalf("the record holds no %s", taskBranchIssue.Key)
	}
	links := []intake.PullRequestLink{}
	for _, number := range numbers {
		links = append(links, intake.PullRequestLink{Repo: taskBranchIssue.Repo, Number: number})
	}
	applyFrom(t, rig, "dispatch", fmt.Sprintf("links-%d", seq), intake.DispatchIssue{Key: issue.Key, ResolvedRepo: taskBranchIssue.Repo, Seq: seq,
		Type: "issue.updated", Status: issue.Status, Title: issue.Title, Rank: issue.Rank, Links: links, LinksKnown: true})
}

// readLinkOpen applies the read of the link of pull request number of taskBranchIssue's repository:
// open on fix/linked-<number>, a branch of no task, against main.
func readLinkOpen(t *testing.T, rig *taskBranchRig, number int) {
	t.Helper()
	repo := taskBranchIssue.Repo
	applyFrom(t, rig, "outbox", fmt.Sprintf("link-read:%s:%d", taskBranchIssue.Key, number), intake.PullRequestLinkReadDone{Issue: taskBranchIssue.Key,
		Repo: repo, Number: number, State: record.PullRequestOpen, HeadSHA: fmt.Sprintf("head-%d", number), HeadRepo: repo, BaseRepo: repo,
		Branch: fmt.Sprintf("fix/linked-%d", number), Base: "main", URL: fmt.Sprintf("https://github.com/%s/pull/%d", repo, number), UpdatedAt: time.Now()})
	var pr *record.PullRequest
	if err := store.Transact(context.Background(), rig.pool, func(ctx context.Context, tx pgx.Tx) (err error) {
		pr, err = rig.records.PullRequestRowByNumber(ctx, tx, repo, number)
		return err
	}); err != nil {
		t.Fatalf("read %s#%d: %v", repo, number, err)
	}
	if pr == nil || !pr.Linked || pr.State != record.PullRequestOpen || pr.Issue != taskBranchIssue.Key {
		t.Fatalf("premise: %s#%d is %+v; want it open and linked by %s", repo, number, pr, taskBranchIssue.Key)
	}
}

// roleMessageBodiesTo is the body of each role message the outbox holds for taskBranchIssue sent to
// the claim to, oldest first.
func roleMessageBodiesTo(t *testing.T, rig *taskBranchRig, to claim.Token) []string {
	t.Helper()
	var bodies []string
	if err := store.Transact(context.Background(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select payload->>'body' from outbox where issue = $1 and kind = $2 and payload->>'role' = $3 order by id`,
			taskBranchIssue.Key, string(record.OutboxKindRoleMessage), string(to))
		if err != nil {
			return err
		}
		bodies, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	}); err != nil {
		t.Fatalf("read the role messages of %s to %s: %v", taskBranchIssue.Key, to, err)
	}
	return bodies
}
