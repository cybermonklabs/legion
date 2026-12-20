package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	coreworkflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// M merges and waits at its merge's gate for X; X's report moves M into its merge and the outbox
// runs its merger's start. M's own pull request then merges, but into LEGION-209's branch, which is
// no merge of the issue (record.PullRequest.MergedIntoIssueBase): M stays at its merge, and that
// merge ends its merger's run, which has nothing left to merge. A new pull request of M's branch onto
// main opens and takes the place of M's own (pullrequest.go's merged and pickOwnRow). M's merger is
// told of that pull request or started on it: the open queues a row that names #60, or starts the
// merger again. The fault it catches is a merger left working a pull request that merged elsewhere
// while its task's own pull request is #60 (pullRequestOpened answering nothing outside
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

// M stands at its merge with its merger's run open on #45 (mergeTaskAtItsMerge). In "replaced", #45
// closes unmerged and #60 of M's branch opens onto main, so #60 takes the place of M's own
// (pickOwnRow) while the run is open: the run's merger is told of #60 (one role message to the run's
// claim), no merger starts, and the run's task names #60, so the merger, its claim ready again behind
// the run's entry, is sent the work of #60 (sendOwedEntry), not of #45. The control, "not replaced",
// opens #60 onto another base while #45 stays open and M's own: nobody is told, and the same ready
// sends the work of #45. The fault it catches is the run's task left naming #45, which a claim behind
// the run's entry is sent again however its merger was told.
func TestAReplacedPullRequestAtAMergeIsTheWorkOfItsOpenMergerRun(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		replaced bool
	}{{name: "replaced", replaced: true}, {name: "not replaced"}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := mergeTaskAtItsMerge(t)
			deliverStart(t, f.pool, f.issue.Key, "m", claim.RoleMerger)
			own, key := f.pulls["m"], f.issue.Key
			old, sixty := fmt.Sprintf("#%d", own.Number), "#60"
			run := taskRoleRun(t, f.pool, f.engine, key, "m", claim.RoleMerger)
			if run.Mark != record.RunOpen || !strings.Contains(run.Entry.Task, old) {
				t.Fatalf("M's merger's run = %+v; want it open on a task that names %s", run, old)
			}
			apply := applyFactsRaw(t, f.pool, f.engine)
			base := "release"
			if tc.replaced {
				mustTake(t, "M's pull request closed unmerged", apply("closed-own", intake.PullRequestClosed{Repo: own.Repo, Number: own.Number,
					HeadSHA: own.HeadSHA, UpdatedAt: stepClock.Add(time.Hour), ClosedAt: stepClock.Add(time.Hour)}))
				base = "main"
			}
			since := newPullOutboxTop(t, f.pool, key)
			mustTake(t, "a new pull request of M's branch", apply("opened-new", intake.PullRequestOpened{Repo: own.Repo, Number: 60, Branch: own.Branch,
				Base: base, HeadSHA: "head-m2", UpdatedAt: stepClock.Add(2 * time.Hour)}))
			told := 0
			for _, row := range newPullOutboxSince(t, f.pool, key, since) {
				if row.kind != string(record.OutboxKindRoleMessage) {
					continue
				}
				var message record.RoleMessage
				if err := json.Unmarshal([]byte(row.payload), &message); err != nil {
					t.Fatalf("decode the role message %s: %v", row.payload, err)
				}
				if message.Role == string(run.Claim) && strings.Contains(message.Body, sixty) {
					told++
				}
			}
			now := taskRoleRun(t, f.pool, f.engine, key, "m", claim.RoleMerger)
			runs, queued := newPullMergerRuns(t, f.pool, key), len(startsOfTask(t, f.pool, key, claim.RoleMerger, "m"))
			t.Logf("after #60 opened onto %s: the merger told of #60 %d times; merger runs open %v, starts queued %d; the run's task names %s %t and %s %t, its selection %+v",
				base, told, runs, queued, old, strings.Contains(now.Entry.Task, old), sixty, strings.Contains(now.Entry.Task, sixty), now.Entry.GivenPull)
			wantTold, names, absent := 0, old, sixty
			if tc.replaced {
				wantTold, names, absent = 1, sixty, old
			}
			if told != wantTold {
				t.Errorf("the merger of the open run was told of #60 %d times, want %d", told, wantTold)
			}
			if len(runs) != 1 || runs[0] != run.Entry.Entry || queued != 0 {
				t.Errorf("merger runs open %v and merger starts queued %d; want the run of entry %d alone and no start", runs, queued, run.Entry.Entry)
			}
			// The merger's claim never took its entry, so, ready again, it is behind that entry
			// (OwedEntry) and is sent the entry's work as its run keeps it.
			if token := seedPhaseWorker(t, f.pool, key, claim.RoleMerger, ""); token != run.Claim {
				t.Fatalf("the merger's claim is %s; want the run's, %s", token, run.Claim)
			}
			if _, err := f.pool.Exec(t.Context(), `update claims set given_entry = 0 where token = $1`, string(run.Claim)); err != nil {
				t.Fatalf("leave the merger's claim behind its entry: %v", err)
			}
			mustTake(t, "the ready of M's merger", apply("merger-ready", intake.ClaimReady{Issue: key, Role: claim.RoleMerger, Launch: 2}))
			starts := startsOfTask(t, f.pool, key, claim.RoleMerger, "m")
			if len(starts) != 1 || starts[0].Entry != run.Entry.Entry {
				t.Fatalf("the ready of the merger behind its entry queued %+v; want one start at entry %d", starts, run.Entry.Entry)
			}
			if sent := starts[0].Task; !strings.Contains(sent, names) || strings.Contains(sent, absent) {
				t.Fatalf("the merger behind its entry is sent %q; want the work of %s and not of %s", sent, names, absent)
			}
		})
	}
}

// silentPullRequests is the engine's door to the workflow core with a pull_request event whose
// step emits nothing: no run_pull_request gives a run the work of a pull request.
type silentPullRequests struct{ CoreEvents }

func (silentPullRequests) PullRequest(context.Context, pgx.Tx, string, string, string, record.PullRequest, bool, bool, time.Time) error {
	return nil
}

// The "replaced" case of TestAReplacedPullRequestAtAMergeIsTheWorkOfItsOpenMergerRun under a core
// whose pull_request event emits nothing: no run_pull_request names M's open merger run, so its task
// and its selection stay the ones its start wrote, which name #45. The fault it catches is the
// engine deciding by itself that the open run works #60 (an open run of M's merge, #60 open and M's
// own), where the core alone decides which run is given which pull request's work.
func TestAnOpenMergerRunTakesNoPullRequestTheCoreDoesNotGiveIt(t *testing.T) {
	t.Parallel()
	f := mergeTaskAtItsMerge(t)
	deliverStart(t, f.pool, f.issue.Key, "m", claim.RoleMerger)
	own, key := f.pulls["m"], f.issue.Key
	run := taskRoleRun(t, f.pool, f.engine, key, "m", claim.RoleMerger)
	f.engine.coreEvents = silentPullRequests{f.engine.coreEvents}
	apply := applyFactsRaw(t, f.pool, f.engine)
	mustTake(t, "M's pull request closed unmerged", apply("closed-own", intake.PullRequestClosed{Repo: own.Repo, Number: own.Number,
		HeadSHA: own.HeadSHA, UpdatedAt: stepClock.Add(time.Hour), ClosedAt: stepClock.Add(time.Hour)}))
	mustTake(t, "a new pull request of M's branch onto main", apply("opened-new", intake.PullRequestOpened{Repo: own.Repo, Number: 60,
		Branch: own.Branch, Base: "main", HeadSHA: "head-m2", UpdatedAt: stepClock.Add(2 * time.Hour)}))
	now := taskRoleRun(t, f.pool, f.engine, key, "m", claim.RoleMerger)
	if now.Ref != run.Ref || now.Entry.Task != run.Entry.Task || now.Entry.Given != run.Entry.Given || now.Entry.GivenPull != run.Entry.GivenPull {
		t.Fatalf("with no run_pull_request from the core, M's merger run became %+v (task names #60 %t); want it as its start wrote it: %+v",
			now.Entry, strings.Contains(now.Entry.Task, "#60"), run.Entry)
	}
}

// pullRequestEventsSeen is the engine's door to the workflow core with each pull_request event seen
// before it applies: its pull request and own, beside the task the event names as the core's loader
// reads it in the event's transaction (loadCoreState), the state that event applies to.
type pullRequestEventsSeen struct {
	CoreEvents
	engine *Engine
	seen   *[]seenPullRequestEvent
}

type seenPullRequestEvent struct {
	pr     record.PullRequest
	own    bool
	loaded coreworkflow.Task
}

func (p pullRequestEventsSeen) PullRequest(ctx context.Context, tx pgx.Tx, issue, key, task string, pr record.PullRequest, own, tells bool,
	at time.Time) error {
	s, err := loadCoreState(ctx, tx, p.engine, issue)
	if err != nil {
		return err
	}
	seen := seenPullRequestEvent{pr: pr, own: own}
	if i := slices.IndexFunc(s.Tasks, func(t coreworkflow.Task) bool { return t.ID == task }); i >= 0 {
		seen.loaded = s.Tasks[i]
	}
	*p.seen = append(*p.seen, seen)
	return p.CoreEvents.PullRequest(ctx, tx, issue, key, task, pr, own, tells, at)
}

// carriesLoadedPull says whether the event's pull request is the one the loaded task's own pull
// request fields name, in the state the core reads of it: its repository, number, state and whether
// it merged into another issue's branch.
func (e seenPullRequestEvent) carriesLoadedPull() bool {
	return strings.EqualFold(e.loaded.PullRepo, e.pr.Repo) && e.loaded.PullNumber == int64(e.pr.Number) &&
		e.loaded.PullState == string(e.pr.State) && e.loaded.PullMergedIntoIssueBase == e.pr.MergedIntoIssueBase
}

// At M's merge each pull_request event the engine raises as M's own carries the pull request the
// core's loader reads as M's own (workflowcore's task reads record.Store.PullRequestRowOfTask, as
// the engine's ownAtMerge does): the M the core loads for that event has the event's pull request,
// its PullState the event's state and its PullMergedIntoIssueBase the event's MergedIntoIssueBase.
// At the run end, #45 merging into LEGION-209's branch while M stands at its merge, the event is own
// and #45 merged into another issue's branch, and the M loaded for it, and loaded next, has
// PullState merged and PullMergedIntoIssueBase true. The control is #60 opening onto another base
// after it, no pull request of M's own (#45 still ranks first): its event is raised not own, and its
// pull request is not the loaded M's, which the comparison tells apart. The fault it catches is the
// engine raising as M's own a pull request that is not M's row, such as #60 here.
func TestAPullRequestEventAtAMergeCarriesTheTasksOwnPullRequest(t *testing.T) {
	t.Parallel()
	f := mergeTaskAtItsMerge(t)
	deliverStart(t, f.pool, f.issue.Key, "m", claim.RoleMerger)
	own, key := f.pulls["m"], f.issue.Key
	parent := key
	seedIssue(t, f.pool, record.Issue{Key: "LEGION-209", Repo: own.Repo, DefaultBranch: "main", GitHubRepo: own.Repo, Tree: f.issue.Tree,
		Project: "LEGION", Title: "another issue", Parent: &parent, Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "V",
		LastDispatchSeq: 1})
	seedPR(t, f.pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-209", Repo: own.Repo, Number: 50,
		Branch: claim.IssueBranch("LEGION-209"), Base: "main", HeadSHA: "head-209", Failing: []string{}})
	var seen []seenPullRequestEvent
	f.engine.coreEvents = pullRequestEventsSeen{CoreEvents: f.engine.coreEvents, engine: f.engine, seen: &seen}
	apply := applyFactsRaw(t, f.pool, f.engine)
	mustTake(t, "#45 merged into LEGION-209's branch", apply("merged-into-209", intake.PullRequestMerged{Repo: own.Repo, Number: own.Number,
		HeadSHA: own.HeadSHA, MergeSHA: "merge-m", Base: claim.IssueBranch("LEGION-209"), MergedAt: stepClock.Add(time.Hour)}))
	mustTake(t, "#60 of M's branch opened onto release", apply("opened-60", intake.PullRequestOpened{Repo: own.Repo, Number: 60, Branch: own.Branch,
		Base: "release", HeadSHA: "head-m2", UpdatedAt: stepClock.Add(2 * time.Hour)}))
	next := committedCoreState(t, f.pool, f.engine, key)
	m := next.Tasks[slices.IndexFunc(next.Tasks, func(t coreworkflow.Task) bool { return t.ID == "m" })]
	for i, event := range seen {
		t.Logf("event %d: %s#%d %s, into another issue's branch %t, own %t; M loaded for it: %s#%d %s, into another issue's branch %t",
			i, event.pr.Repo, event.pr.Number, event.pr.State, event.pr.MergedIntoIssueBase, event.own, event.loaded.PullRepo,
			event.loaded.PullNumber, event.loaded.PullState, event.loaded.PullMergedIntoIssueBase)
	}
	t.Logf("M loaded next: %s#%d %s, into another issue's branch %t", m.PullRepo, m.PullNumber, m.PullState, m.PullMergedIntoIssueBase)
	if len(seen) != 2 {
		t.Fatalf("the merge of #45 and the open of #60 at M's merge raised %d pull_request events; want two", len(seen))
	}
	for i, event := range seen {
		if event.own && !event.carriesLoadedPull() {
			t.Errorf("event %d is raised as M's own with %s#%d %s, into another issue's branch %t, and the M the core loads for it has "+
				"%s#%d %s, into another issue's branch %t; want an own event to carry M's own pull request",
				i, event.pr.Repo, event.pr.Number, event.pr.State, event.pr.MergedIntoIssueBase, event.loaded.PullRepo, event.loaded.PullNumber,
				event.loaded.PullState, event.loaded.PullMergedIntoIssueBase)
		}
	}
	end, control := seen[0], seen[1]
	if !end.own || end.pr.Number != own.Number || end.pr.State != record.PullRequestMerged || !end.pr.MergedIntoIssueBase {
		t.Errorf("the run end's event = %+v own %t; want #%d own, merged into another issue's branch", end.pr, end.own, own.Number)
	}
	if m.PullNumber != int64(own.Number) || m.PullState != string(record.PullRequestMerged) || !m.PullMergedIntoIssueBase {
		t.Errorf("M loaded after the run end names %s#%d %s, into another issue's branch %t; want #%d merged into another issue's branch",
			m.PullRepo, m.PullNumber, m.PullState, m.PullMergedIntoIssueBase, own.Number)
	}
	if control.own || control.pr.Number != 60 || control.carriesLoadedPull() {
		t.Errorf("the control's event = %+v own %t, M loaded for it %+v; want #60 not own, a pull request other than the loaded M's",
			control.pr, control.own, control.loaded)
	}
}

// A task whose last step is the tester's, `implementer tester`, enters its merge on the tester's
// pass, and the merger's start carries the tester's report: its handoff line, its fenced report,
// the commit it passed, headOne, the head of the task's own pull request #42, and its verdict. #42
// then closes unmerged and #60 of the branch opens onto main while the merger's run is open, and
// the core gives that run #60's work: the run's task names #60 and not #42, and keeps the tester's
// report, but for the commit it passed, which named #42's head and names no work of #60. The fault
// it catches is the run's task composed again from where the work stands, which drops the report
// of the step before.
func TestAnOpenMergerRunGivenANewPullRequestKeepsTheReportItStartedOn(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	r := newRetroRig(t)
	r.root(t, phase.Admitted)
	seedStepsPlan(t, r.pool, key, 1, "implementer", "tester")
	firstStep(t, r.pool, r.engine, key)
	r.walkTo(t, key, phase.Merging)
	task := readOnlyWalk(t, r.pool, r.engine, key).Task
	run := taskRoleRun(t, r.pool, r.engine, key, task, claim.RoleMerger)
	handoff, commit, verdict := " "+handoffLabel+": ", " Handoff commit: "+headOne+".", " "+testerVerdictLabel+": pass."
	fence := "```json tester's report\n"
	if run.Mark != record.RunOpen || !strings.Contains(run.Entry.Task, "sjawhar/legion#42") {
		t.Fatalf("the merger's run = %+v; want it open on a task that names sjawhar/legion#42", run)
	}
	for _, part := range []string{handoff, fence, commit, verdict} {
		if !strings.Contains(run.Entry.Task, part) {
			t.Fatalf("the merger's start task = %q; want the tester's report in it, %q among it", run.Entry.Task, part)
		}
	}
	at := r.engine.now()
	mustTake(t, "#42 closed unmerged", r.apply("closed-42", intake.PullRequestClosed{Repo: "sjawhar/legion", Number: 42, HeadSHA: headOne,
		UpdatedAt: at.Add(time.Minute), ClosedAt: at.Add(time.Minute)}))
	mustTake(t, "#60 opened onto main", r.apply("opened-60", intake.PullRequestOpened{Repo: "sjawhar/legion", Number: 60,
		Branch: claim.IssueBranch(key), Base: "main", HeadSHA: headTwo, UpdatedAt: at.Add(2 * time.Minute)}))
	now := taskRoleRun(t, r.pool, r.engine, key, task, claim.RoleMerger)
	rewritten := now.Entry.Task
	t.Logf("the merger's run before: %q\nafter: %q, selection %+v", run.Entry.Task, rewritten, now.Entry.GivenPull)
	if now.Ref != run.Ref || !strings.Contains(rewritten, "sjawhar/legion#60") || strings.Contains(rewritten, "#42") ||
		now.Entry.GivenPull != (record.PullRequestSnapshot{Known: true, Repo: "sjawhar/legion", Number: 60}) {
		t.Fatalf("the open merger run after #60 opened = %+v; want the same run, its task and selection naming #60 and not #42", now.Entry)
	}
	for _, part := range []string{handoff, fence, verdict} {
		if !strings.Contains(rewritten, part) {
			t.Errorf("the run's task after #60 opened lost %q of the tester's report: %q", part, rewritten)
		}
	}
	if strings.Contains(rewritten, commit) {
		t.Errorf("the run's task after #60 opened still names the commit the tester passed, #42's head: %q", rewritten)
	}
	if strings.Replace(run.Entry.Task, commit, "", 1) != strings.Replace(rewritten, "sjawhar/legion#60", "sjawhar/legion#42", 1) {
		t.Errorf("the run's task after #60 opened changed more than the pull request it names and #42's head:\nbefore %q\nafter  %q",
			run.Entry.Task, rewritten)
	}
}

// M's merger run ends at the merge of #45, M's own pull request, into LEGION-209's branch, and #60
// of M's branch then merges into main, M's own pull request by the record's ranking
// (record.Store.PullRequestRowOfTask). In "retargeted", #60 opened onto another base, where #45
// stays M's own and no merger starts, and a synchronize moved it onto main at a new head: it takes
// #45's place with no open, so no merger run names it, and the latest run of M's merge, ended, names
// #45. In "opened onto main", the control, #60 opens onto main, which starts the merger on it (merger
// run 2, open, naming #60), so every reading of M's pull request names #60. Either way the merge of
// #60 is M's own merge, which closeMerged takes: the issue leaves merging, and #60 is recorded merged
// as M's own; the merge of the pull request of the task that merges queues the close of X's open pull
// request (closeOtherTaskPullRequests), and X's close, when GitHub reports it, is the close after
// that merge (closingMerge, closedAfterMerge), which tells nobody and reads no branch. The fault it
// catches is the merge handler reading M's own pull request off the ended run (#45), as the pull
// request event at a merge does not (ownAtMerge), so a merge of M's own pull request is taken as no
// merge of M, and X's pull request stays open.
func TestAMergeOfATasksOwnPullRequestAfterItsMergerRunEndedIsItsMerge(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		retarget bool
	}{{name: "retargeted", retarget: true}, {name: "opened onto main"}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := mergeTaskAtItsMerge(t)
			deliverStart(t, f.pool, f.issue.Key, "m", claim.RoleMerger)
			own, key := f.pulls["m"], f.issue.Key
			parent := key
			seedIssue(t, f.pool, record.Issue{Key: "LEGION-209", Repo: own.Repo, DefaultBranch: "main", GitHubRepo: own.Repo, Tree: f.issue.Tree,
				Project: "LEGION", Title: "another issue", Parent: &parent, Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "V",
				LastDispatchSeq: 1})
			seedPR(t, f.pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-209", Repo: own.Repo, Number: 50,
				Branch: claim.IssueBranch("LEGION-209"), Base: "main", HeadSHA: "head-209", Failing: []string{}})
			apply := applyFactsRaw(t, f.pool, f.engine)
			mustTake(t, "#45 merged into LEGION-209's branch", apply("merged-into-209", intake.PullRequestMerged{Repo: own.Repo, Number: own.Number,
				HeadSHA: own.HeadSHA, MergeSHA: "merge-m", Base: claim.IssueBranch("LEGION-209"), MergedAt: stepClock.Add(time.Hour)}))
			if runs := newPullMergerRuns(t, f.pool, key); len(runs) != 0 {
				t.Fatalf("the merge of #45 into LEGION-209's branch left merger runs open %v; want none", runs)
			}
			base, head := "main", "head-m2"
			if tc.retarget {
				base = "release"
			}
			mustTake(t, "#60 of M's branch opened onto "+base, apply("opened-60", intake.PullRequestOpened{Repo: own.Repo, Number: 60, Branch: own.Branch,
				Base: base, HeadSHA: head, UpdatedAt: stepClock.Add(2 * time.Hour)}))
			if tc.retarget {
				if runs, starts := newPullMergerRuns(t, f.pool, key), startsOfTask(t, f.pool, key, claim.RoleMerger, "m"); len(runs) != 0 || len(starts) != 0 {
					t.Fatalf("#60 opened onto release, which is not M's own, left merger runs open %v and merger starts %d; want none", runs, len(starts))
				}
				head = "head-m3"
				mustTake(t, "#60 moved onto main", apply("retargeted-60", intake.PullRequestSynchronized{Repo: own.Repo, Number: 60, Branch: own.Branch,
					Base: "main", Before: "head-m2", HeadSHA: head, UpdatedAt: stepClock.Add(3 * time.Hour)}))
			}
			var ownNow *record.PullRequest
			seedRecord(t, f.pool, func(tx pgx.Tx) error {
				stored, err := f.engine.store.Plan(t.Context(), tx, key, 1)
				if err != nil {
					return err
				}
				row, _ := stored.TaskOf("m")
				ownNow, err = f.engine.store.PullRequestRowOfTask(t.Context(), tx, row.ID)
				return err
			})
			if ownNow == nil || ownNow.Number != 60 {
				t.Fatalf("M's own pull request before #60's merge = %+v; want #60", ownNow)
			}
			x := pullRequestsOf(t, f.pool, key)[f.pulls["x"].Number]
			if x.State != record.PullRequestOpen {
				t.Fatalf("X's pull request before #60's merge = %+v; want it open", x)
			}
			startsBefore, runsBefore := startsOfTask(t, f.pool, key, claim.RoleMerger, "m"), newPullMergerRunsWhole(t, f.pool, key)
			since := newPullOutboxTop(t, f.pool, key)
			mustTake(t, "#60 merged into main", apply("merged-60", intake.PullRequestMerged{Repo: own.Repo, Number: 60, HeadSHA: head,
				MergeSHA: "merge-60", Base: "main", MergedAt: stepClock.Add(4 * time.Hour)}))
			var closes []int
			for _, row := range newPullOutboxSince(t, f.pool, key, since) {
				if row.kind != string(record.TaskPullRequestsClose{}.OutboxKind()) {
					continue
				}
				var queued record.TaskPullRequestsClose
				if err := json.Unmarshal([]byte(row.payload), &queued); err != nil {
					t.Fatalf("decode the close of the tasks' pull requests %s: %v", row.payload, err)
				}
				closes = append(closes, queued.Numbers...)
			}
			t.Logf("the merge of #60 queued the close of %v", closes)
			if !slices.Equal(closes, []int{x.Number}) {
				t.Errorf("the merge of #60, M's own, queued the close of %v; want X's open pull request #%d alone", closes, x.Number)
			}
			merged, issue := pullRequestsOf(t, f.pool, key)[60], storedIssue(t, f.pool, key)
			runsAfter := newPullMergerRunsWhole(t, f.pool, key)
			t.Logf("before #60's merge: merger starts queued %d, merger runs open %d; after it: issue in %s (status %s), #60 %s merged as M's own %t, "+
				"the issue's merge snapshot %+v, merger starts queued %d, merger runs open %d",
				len(startsBefore), len(runsBefore), issue.Phase, issue.Status, merged.State, merged.MergedAsOwn, issue.Merge,
				len(startsOfTask(t, f.pool, key, claim.RoleMerger, "m")), len(runsAfter))
			for _, start := range startsBefore {
				t.Logf("the merger start queued before #60's merge: entry %d, names #60 %t", start.Entry, strings.Contains(start.Task, "#60"))
			}
			if at := issueAt(t, f.pool, key); at == phase.Merging || !merged.MergedAsOwn {
				t.Fatalf("after #60, M's own pull request, merged into main the issue stands in %s and #60 is merged as M's own %t; "+
					"want the issue out of merging and #60 M's own merge", at, merged.MergedAsOwn)
			}
			reads, unmerged := len(branchReadsOf(t, f.pool, key)), len(noticesOf(t, f.pool, key, "pr-closed-unmerged"))
			mustTake(t, "X's pull request closed", apply("closed-x", intake.PullRequestClosed{Repo: x.Repo, Number: x.Number, HeadSHA: x.HeadSHA,
				UpdatedAt: stepClock.Add(5 * time.Hour), ClosedAt: stepClock.Add(5 * time.Hour)}))
			if got, told := len(branchReadsOf(t, f.pool, key)), len(noticesOf(t, f.pool, key, "pr-closed-unmerged")); got != reads || told != unmerged {
				t.Errorf("X's close after M's merge queued %d branch reads and %d pr-closed-unmerged notices; want none: it is the close that merge queued",
					got-reads, told-unmerged)
			}
		})
	}
}

// retargetedAtMerge is M at its merge after rule 2's run end with a new own pull request and no run
// of its merger: #45, M's own, merged into LEGION-209's branch, which ended the merger's run; #60 of
// M's branch opened onto release, which is not M's own, and a synchronize moved it onto main at
// head-m3, so #60 is M's own (record.Store.PullRequestRowOfTask) and open, while the latest run of
// M's merge, ended, names #45. It answers the fixture and its apply.
func retargetedAtMerge(t *testing.T) (*attestationFixture, func(string, intake.Fact) intake.Result) {
	t.Helper()
	f := mergeTaskAtItsMerge(t)
	deliverStart(t, f.pool, f.issue.Key, "m", claim.RoleMerger)
	own, key := f.pulls["m"], f.issue.Key
	parent := key
	seedIssue(t, f.pool, record.Issue{Key: "LEGION-209", Repo: own.Repo, DefaultBranch: "main", GitHubRepo: own.Repo, Tree: f.issue.Tree,
		Project: "LEGION", Title: "another issue", Parent: &parent, Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "V",
		LastDispatchSeq: 1})
	seedPR(t, f.pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-209", Repo: own.Repo, Number: 50,
		Branch: claim.IssueBranch("LEGION-209"), Base: "main", HeadSHA: "head-209", Failing: []string{}})
	apply := applyFactsRaw(t, f.pool, f.engine)
	mustTake(t, "#45 merged into LEGION-209's branch", apply("merged-into-209", intake.PullRequestMerged{Repo: own.Repo, Number: own.Number,
		HeadSHA: own.HeadSHA, MergeSHA: "merge-m", Base: claim.IssueBranch("LEGION-209"), MergedAt: stepClock.Add(time.Hour)}))
	mustTake(t, "#60 of M's branch opened onto release", apply("opened-60", intake.PullRequestOpened{Repo: own.Repo, Number: 60, Branch: own.Branch,
		Base: "release", HeadSHA: "head-m2", UpdatedAt: stepClock.Add(2 * time.Hour)}))
	mustTake(t, "#60 moved onto main", apply("retargeted-60", intake.PullRequestSynchronized{Repo: own.Repo, Number: 60, Branch: own.Branch,
		Base: "main", Before: "head-m2", HeadSHA: "head-m3", UpdatedAt: stepClock.Add(3 * time.Hour)}))
	var ownNow *record.PullRequest
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		stored, err := f.engine.store.Plan(t.Context(), tx, key, 1)
		if err != nil {
			return err
		}
		row, _ := stored.TaskOf("m")
		ownNow, err = f.engine.store.PullRequestRowOfTask(t.Context(), tx, row.ID)
		return err
	})
	runs, starts := newPullMergerRuns(t, f.pool, key), startsOfTask(t, f.pool, key, claim.RoleMerger, "m")
	if ownNow == nil || ownNow.Number != 60 || ownNow.State != record.PullRequestOpen || len(runs) != 0 || len(starts) != 0 ||
		issueAt(t, f.pool, key) != phase.Merging {
		t.Fatalf("premise: M's own pull request %+v, merger runs open %v, merger starts %d, issue in %s; want #60 open, no merger run or start, "+
			"and the issue at its merge", ownNow, runs, len(starts), issueAt(t, f.pool, key))
	}
	return f, apply
}

// After a merge of M's own pull request into another issue's branch ended its merger's run, and a
// new own pull request #60 started no merger (retargetedAtMerge), each reader of the merging task's
// pull request reads #60, M's own, and not #45, the pull request the ended run of M's merge names
// and that merged into another issue's branch: the merge is still to land (mergeToLand), the phase
// is not finished while #60 is open and is finished by #60's merge (PhaseFinished), no idle claim
// reads the issue as merged in merging (record.FillIdleClaimsAt), the boot's sweep takes #60's merge
// once the record holds it merged (sweepMerged) and completes the merge snapshot from #60's row
// (sweepMerged), the take of a merge that waited on its set takes #60's (closeAwaitingMerge), a next
// change that follows #45's merge has opened #60 (changeOpenedNoPullRequest), and the owning
// architect's done of a held merge stands it in verifying on #60's merge (stoppedMergeVerifies). The
// fault it catches is a reader that reads the pull request of the ended run
// (record.Store.MergeRunPullRequestRow) where the task's own is #60.
func TestTheReadersOfAMergeReadTheMergingTasksOwnPullRequestAfterItsMergerRunEnded(t *testing.T) {
	t.Parallel()
	merged60 := func(t *testing.T, f *attestationFixture) {
		t.Helper()
		execSQL(t, f.pool, `update pull_requests set state = 'merged', merge_sha = 'merge-60', merged_at = $2, base = 'main'
			where issue = $1 and number = 60`, f.issue.Key, stepClock.Add(4*time.Hour))
	}
	in := func(t *testing.T, f *attestationFixture, do func(ctx context.Context, tx pgx.Tx) error) {
		t.Helper()
		if err := tryInTx(t, f.pool, f.engine, do); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		reader string
		check  func(t *testing.T, f *attestationFixture, apply func(string, intake.Fact) intake.Result)
	}{
		{reader: "mergeToLand", check: func(t *testing.T, f *attestationFixture, _ func(string, intake.Fact) intake.Result) {
			issue := storedIssue(t, f.pool, f.issue.Key)
			var toLand bool
			in(t, f, func(ctx context.Context, tx pgx.Tx) (err error) {
				toLand, err = f.engine.mergeToLand(ctx, tx, issue)
				return err
			})
			if !toLand {
				t.Errorf("mergeToLand of M with #60 open = false; want true: #60, M's own, is still to land")
			}
		}},
		{reader: "PhaseFinished", check: func(t *testing.T, f *attestationFixture, _ func(string, intake.Fact) intake.Result) {
			finished := func() bool {
				issue := storedIssue(t, f.pool, f.issue.Key)
				var done bool
				in(t, f, func(ctx context.Context, tx pgx.Tx) (err error) {
					done, err = PhaseFinished(ctx, f.engine.store, f.engine.cfg.RepositoryRenames, tx, issue)
					return err
				})
				return done
			}
			if finished() {
				t.Errorf("PhaseFinished of M with #60 open = true; want false: #60, M's own, has not merged")
			}
			merged60(t, f)
			if !finished() {
				t.Errorf("PhaseFinished of M with #60 merged = false; want true: #60's merge finishes M's merge")
			}
		}},
		{reader: "FillIdleClaimsAt", check: func(t *testing.T, f *attestationFixture, _ func(string, intake.Fact) intake.Result) {
			issue := storedIssue(t, f.pool, f.issue.Key)
			claims := []pods.IdleClaim{{Token: claim.Token(treeRoleToken(t, issue.Key, claim.RoleMerger)), Role: claim.RoleMerger}}
			in(t, f, func(ctx context.Context, tx pgx.Tx) error {
				return record.FillIdleClaimsAt(ctx, f.engine.store, tx, issue, phase.Merging, claims)
			})
			if claims[0].MergedInMerging {
				t.Errorf("the merger's idle claim reads M as merged in merging with #60 open; want not merged")
			}
		}},
		{reader: "sweepMerged takes the merge", check: func(t *testing.T, f *attestationFixture, _ func(string, intake.Fact) intake.Result) {
			merged60(t, f)
			in(t, f, f.engine.sweepMerged)
			if at := issueAt(t, f.pool, f.issue.Key); at == phase.Merging {
				t.Errorf("after the boot's sweep with #60 merged M's issue stands in %s; want #60's merge taken", at)
			}
		}},
		{reader: "sweepMerged completes the snapshot", check: func(t *testing.T, f *attestationFixture, apply func(string, intake.Fact) intake.Result) {
			mustTake(t, "#60 merged into main", apply("merged-60", intake.PullRequestMerged{Repo: f.pulls["m"].Repo, Number: 60, HeadSHA: "head-m3",
				MergeSHA: "merge-60", Base: "main", MergedAt: stepClock.Add(4 * time.Hour)}))
			if issue := storedIssue(t, f.pool, f.issue.Key); issue.Phase != phase.Verifying || issue.Merge.Number != 60 {
				t.Fatalf("premise: after #60's merge M's issue = %s, snapshot %+v; want verifying on #60", issue.Phase, issue.Merge)
			}
			execSQL(t, f.pool, `update issues set merge_head = null where key = $1`, f.issue.Key)
			in(t, f, f.engine.sweepMerged)
			if merge := storedIssue(t, f.pool, f.issue.Key).Merge; merge.Number != 60 || merge.Head != "head-m3" {
				t.Errorf("after the boot's sweep the merge snapshot = %+v; want #60 completed at head-m3 from #60's row", merge)
			}
		}},
		{reader: "closeAwaitingMerge", check: func(t *testing.T, f *attestationFixture, _ func(string, intake.Fact) intake.Result) {
			merged60(t, f)
			issue := storedIssue(t, f.pool, f.issue.Key)
			var judged judgedMerge
			in(t, f, func(ctx context.Context, tx pgx.Tx) (err error) {
				judged, err = f.engine.closeAwaitingMerge(ctx, tx, issue, nil, "the test's judgment")
				return err
			})
			if at := issueAt(t, f.pool, f.issue.Key); !judged.moved || at == phase.Merging {
				t.Errorf("closeAwaitingMerge with #60 merged = %+v, issue in %s; want #60's merge taken and the issue moved on", judged, at)
			}
		}},
		{reader: "changeOpenedNoPullRequest", check: func(t *testing.T, f *attestationFixture, _ func(string, intake.Fact) intake.Result) {
			issue := storedIssue(t, f.pool, f.issue.Key)
			issue.NextChangeFollows, issue.NextChangeFollowsRepo = f.pulls["m"].Number, f.pulls["m"].Repo
			var none bool
			in(t, f, func(ctx context.Context, tx pgx.Tx) (err error) {
				none, err = f.engine.changeOpenedNoPullRequest(ctx, tx, issue)
				return err
			})
			if none {
				t.Errorf("changeOpenedNoPullRequest of a change that follows #45's merge, with #60 M's own = true; want false: the change opened #60")
			}
		}},
		{reader: "stoppedMergeVerifies", check: func(t *testing.T, f *attestationFixture, _ func(string, intake.Fact) intake.Result) {
			merged60(t, f)
			issue := storedIssue(t, f.pool, f.issue.Key)
			issue.Hold = &record.Hold{From: phase.Merging, Reason: record.HoldTaskStopped}
			var why string
			in(t, f, func(ctx context.Context, tx pgx.Tx) (err error) {
				_, why, err = f.engine.stoppedMergeVerifies(ctx, tx, issue)
				return err
			})
			if strings.Contains(why, "no merged pull request") {
				t.Errorf("stoppedMergeVerifies with #60 merged answers %q; want #60's merge read as the merge of the task that merges", why)
			}
		}},
	} {
		t.Run(tc.reader, func(t *testing.T) {
			t.Parallel()
			f, apply := retargetedAtMerge(t)
			tc.check(t, f, apply)
		})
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
