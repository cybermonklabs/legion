package api

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const feedIssue = "LEGION-208"

type pullFeed struct {
	t        *testing.T
	h        *harness
	engine   *workflow.Engine
	events   workflowcore.Events
	complete ReportCompleter
	reports  map[claim.Token]feedReport
}

type feedReport struct {
	launch  record.ReportLaunch
	receipt report.Receipt
}

func newPullFeedOn(t *testing.T) *pullFeed {
	t.Helper()
	return newPullFeedWith(t, workflow.Config{Project: testProject, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()})
}

func newPullFeedWith(t *testing.T, cfg workflow.Config) *pullFeed {
	t.Helper()
	board := &boundReportDispatch{}
	var complete ReportCompleter
	h, engine, _ := newWorkflowHarnessWith(t, cfg, func(opts *Options) {
		board.Client = opts.Dispatch
		opts.Dispatch = board
		complete = NewReportCompleter(*opts)
	})
	adapter := workflowcore.New(record.NewStore(), engine)
	return &pullFeed{t: t, h: h, engine: engine, events: workflowcore.NewEvents(workflowcore.Runner(nil, adapter).WithClock(engine), adapter),
		complete: complete, reports: map[claim.Token]feedReport{}}
}

func newPullFeed(t *testing.T, commit string) (*pullFeed, claim.Token) {
	t.Helper()
	f := newPullFeedOn(t)
	f.h.recordIssue(record.Issue{Key: feedIssue, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: feedIssue,
		Project: testProject, Title: feedIssue, Phase: phase.Implementing, Generation: 1, Status: "in_progress"})
	implementer := newLiveClaim(t, f.h, feedIssue, claim.RoleImplementer)
	run := seedEntryRun(t, f.h, feedIssue, claim.RoleImplementer, record.RunEntry{Entry: 1, Task: "Implement the change."})
	f.prepare(implementer, run, commit, 1)
	return f, implementer.token
}

func (f *pullFeed) prepare(worker liveClaim, run record.Run, commit string, n int) {
	f.t.Helper()
	f.prepareAs(worker, run, report.Facts{Summary: "implemented", Commit: commit, Body: worker.report("implement", 1)}, n)
}

func (f *pullFeed) prepareAs(worker liveClaim, run record.Run, facts report.Facts, n int) {
	f.t.Helper()
	stored := f.h.stored(worker.token)
	launch := record.ReportLaunch{Issue: feedIssue, Run: run.Kept.ID, Launch: stored.Generation, Claim: string(stored.Token),
		Role: string(stored.Role), Session: stored.Session, BindingID: fmt.Sprintf("00000000-0000-4000-8000-0000000001%02d", n)}
	if err := store.Transact(f.t.Context(), f.h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if _, prepared, err := record.PrepareReportLaunch(ctx, tx, launch); err != nil || !prepared {
			return fmt.Errorf("prepare launch: prepared %t, error %v", prepared, err)
		}
		if acknowledged, err := record.AcknowledgeReportLaunch(ctx, tx, launch); err != nil || !acknowledged {
			return fmt.Errorf("acknowledge launch: acknowledged %t, error %v", acknowledged, err)
		}
		if _, given, err := record.ChooseReportLaunch(ctx, tx, launch); err != nil || !given {
			return fmt.Errorf("give launch: given %t, error %v", given, err)
		}
		return nil
	}); err != nil {
		f.t.Fatal(err)
	}
	kept, given, err := givenReportLaunchForTest(f.t.Context(), f.h, run.Kept.ID)
	if err != nil || !given {
		f.t.Fatalf("read the given report launch of run %s = %+v, %t, %v", run.Kept.ID, kept, given, err)
	}
	f.reports[worker.token] = feedReport{launch: kept, receipt: report.Receipt{
		ID: fmt.Sprintf("00000000-0000-4000-8000-0000000002%02d", n), Issue: feedIssue, Run: kept.Run, Launch: kept.Launch, Session: kept.Session,
		HandoffID: fmt.Sprintf("00000000-0000-4000-8000-0000000003%02d", n), HandoffVersion: 1, Status: report.Accepted, Facts: facts}}
}

func (f *pullFeed) report(worker claim.Token) (string, string) {
	f.t.Helper()
	sent := f.reports[worker]
	status, reason, err := f.complete(f.t.Context(), sent.launch, sent.receipt)
	if err != nil {
		f.t.Fatalf("complete the report of %s: %v", worker, err)
	}
	return status, reason
}

func (f *pullFeed) feed(pulls ...record.DispatchPull) {
	f.t.Helper()
	if err := store.TransactScoped(f.t.Context(), f.h.store.Pool(), "feed Dispatch's pull requests", treelock.ForIssues(feedIssue),
		func(ctx context.Context, tx pgx.Tx) error {
			return f.events.DispatchPullRequests(ctx, tx, feedIssue, pulls, time.Now().UTC())
		}); err != nil {
		f.t.Fatalf("feed %+v: %v", pulls, err)
	}
}

func (f *pullFeed) settle() {
	f.t.Helper()
	if err := store.TransactScoped(f.t.Context(), f.h.store.Pool(), "settle", treelock.ForIssues(feedIssue), func(ctx context.Context, tx pgx.Tx) error {
		return f.events.Settle(ctx, tx, feedIssue, fmt.Sprintf("settle:%s:%d", feedIssue, time.Now().UnixNano()))
	}); err != nil {
		f.t.Fatalf("settle %s: %v", feedIssue, err)
	}
}

func (f *pullFeed) observeStart(commit string) {
	f.t.Helper()
	if _, err := f.h.store.Pool().Exec(f.t.Context(), `update step_starts set observed_start_commit = $2 where issue = $1 and run = 'open'`,
		feedIssue, commit); err != nil {
		f.t.Fatalf("observe the start %s: %v", commit, err)
	}
}

func (f *pullFeed) starts(role claim.Role) int {
	f.t.Helper()
	var n int
	if err := f.h.store.Pool().QueryRow(f.t.Context(), `select count(*) from outbox
		where issue = $1 and kind = 'supervise' and payload->>'op' = 'start' and payload->>'role' = $2`, feedIssue, string(role)).Scan(&n); err != nil {
		f.t.Fatal(err)
	}
	return n
}

func (f *pullFeed) refusal(worker claim.Token) string {
	f.t.Helper()
	var code string
	if err := store.TransactWith(f.t.Context(), f.h.store.Pool(), pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		refusal, err := workflowcore.CompletionRefusal(ctx, tx, feedIssue, reportEventID(f.reports[worker].receipt.ID))
		if refusal != nil {
			code = refusal.Code
		}
		return err
	}); err != nil {
		f.t.Fatal(err)
	}
	return code
}

func dispatchPull(number int, head string, state record.PullRequestState, protected bool) record.DispatchPull {
	pull := record.DispatchPull{Repo: "acme/widgets", Number: number, Head: head, State: state, Base: "main", Protected: protected}
	if state == record.PullRequestMerged {
		pull.Merge = strings.Repeat("d", 40)
	}
	return pull
}

func TestADispatchPullOpenAtTheReportsCommitEndsTheImplementersStepAndOneAtAnotherHeadDoesNot(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, head, status string
		at                 phase.Phase
		testers            int
	}{
		{name: "open at the report's commit", head: headSHA, status: report.Applied, at: phase.Testing, testers: 1},
		{name: "open at another head", head: pushedSHA, status: report.Returned, at: phase.Implementing, testers: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f, implementer := newPullFeed(t, headSHA)
			f.feed(dispatchPull(42, tc.head, record.PullRequestOpen, false))
			status, reason := f.report(implementer)
			if status != tc.status || issuePhaseOf(t, f.h, feedIssue) != tc.at || f.starts(claim.RoleTester) != tc.testers {
				t.Fatalf("the report with Dispatch's pull open at %s answered %q (%q) and left %s in %s with %d tester starts; want %q, %s, %d",
					tc.head, status, reason, feedIssue, issuePhaseOf(t, f.h, feedIssue), f.starts(claim.RoleTester), tc.status, tc.at, tc.testers)
			}
		})
	}
}

func TestAKeptReportEndsItsStepOnceWhenDispatchLaterShowsItsPull(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		pull record.DispatchPull
	}{
		{name: "the pull opens at the report's commit", pull: dispatchPull(42, headSHA, record.PullRequestOpen, false)},
		{name: "the pull merges at the report's commit", pull: dispatchPull(42, headSHA, record.PullRequestMerged, true)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f, implementer := newPullFeed(t, headSHA)
			if status, _ := f.report(implementer); status != report.Returned || issuePhaseOf(t, f.h, feedIssue) != phase.Implementing {
				t.Fatalf("the report while the pull is pending answered %q in %s, want returned in implementing", status, issuePhaseOf(t, f.h, feedIssue))
			}
			for range 2 {
				f.feed(tc.pull)
			}
			if at, testers := issuePhaseOf(t, f.h, feedIssue), f.starts(claim.RoleTester); at != phase.Testing || testers != 1 {
				t.Fatalf("after Dispatch showed the pull twice %s is in %s with %d tester starts, want testing with one", feedIssue, at, testers)
			}
			if run := entryRunOf(t, f.h, feedIssue, claim.RoleImplementer); run.Mark != record.RunEnded {
				t.Fatalf("the implementer's run is %s after its pull arrived, want ended", run.Mark)
			}
		})
	}
}

func TestAReportWithNoPullIsRefusedByNameInTheRecordAndItsLaterPullSettlesIt(t *testing.T) {
	t.Parallel()
	f, implementer := newPullFeed(t, headSHA)
	first, reason := f.report(implementer)
	again, reasonAgain := f.report(implementer)
	if first != report.Returned || again != report.Returned || reasonAgain != reason ||
		!strings.Contains(reason, "no pull request of") || !strings.Contains(reason, headSHA) {
		t.Fatalf("the report with no pull answered %q (%q) and again %q (%q), want returned twice naming its commit", first, reason, again, reasonAgain)
	}
	if code := f.refusal(implementer); code != "HANDOFF_NO_PULL_REQUEST" {
		t.Fatalf("the record holds the refusal %q for the report, want HANDOFF_NO_PULL_REQUEST", code)
	}
	if named := recordsNamed(t, f.h, feedIssue, claim.RoleImplementer); !slices.Equal(named, []string{f.reports[implementer].receipt.HandoffID}) {
		t.Fatalf("the implementer's rows name %q, want the kept report's handoff", named)
	}
	if run := entryRunOf(t, f.h, feedIssue, claim.RoleImplementer); run.Mark != record.RunOpen || f.starts(claim.RoleTester) != 0 {
		t.Fatalf("after the refused report the implementer's run is %s with %d tester starts, want open and none", run.Mark, f.starts(claim.RoleTester))
	}
	f.feed(dispatchPull(42, headSHA, record.PullRequestOpen, false))
	if at, testers := issuePhaseOf(t, f.h, feedIssue), f.starts(claim.RoleTester); at != phase.Testing || testers != 1 {
		t.Fatalf("after the pull arrived %s is in %s with %d tester starts, want testing with one", feedIssue, at, testers)
	}
}

func TestAnObservedStartAtTheReportsCommitEndsTheStepWithNoPull(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, observed, status string
		at                     phase.Phase
	}{
		{name: "observed at the report's commit", observed: headSHA, status: report.Applied, at: phase.Testing},
		{name: "observed at another commit", observed: pushedSHA, status: report.Returned, at: phase.Implementing},
		{name: "no observed start", status: report.Returned, at: phase.Implementing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f, implementer := newPullFeed(t, headSHA)
			if tc.observed != "" {
				f.observeStart(tc.observed)
			}
			if status, reason := f.report(implementer); status != tc.status || issuePhaseOf(t, f.h, feedIssue) != tc.at {
				t.Fatalf("the report with observed start %q answered %q (%q) in %s, want %q in %s",
					tc.observed, status, reason, issuePhaseOf(t, f.h, feedIssue), tc.status, tc.at)
			}
		})
	}
}

func TestAStaleDispatchReadingNeverEndsAStep(t *testing.T) {
	t.Parallel()
	f, implementer := newPullFeed(t, headSHA)
	f.feed(dispatchPull(42, headSHA, record.PullRequestOpen, false))
	f.feed(dispatchPull(42, pushedSHA, record.PullRequestOpen, false))
	if status, _ := f.report(implementer); status != report.Returned || issuePhaseOf(t, f.h, feedIssue) != phase.Implementing {
		t.Fatalf("the report at %s after Dispatch moved the pull to %s answered %q in %s, want returned in implementing",
			headSHA, pushedSHA, status, issuePhaseOf(t, f.h, feedIssue))
	}
}

func TestAMergeDispatchDoesNotProtectLeavesTheNextStartWaitingForAnOpenChild(t *testing.T) {
	t.Parallel()
	elsewhere := dispatchPull(42, headSHA, record.PullRequestMerged, false)
	elsewhere.Base = "release"
	for _, tc := range []struct {
		name        string
		pull        record.DispatchPull
		reportFirst bool
		at          phase.Phase
		testers     int
	}{
		{name: "merged into another branch, read before the report", pull: elsewhere, at: phase.AwaitingChildren},
		{name: "merged into another branch, read after the report", pull: elsewhere, reportFirst: true, at: phase.AwaitingChildren},
		{name: "merged into the default branch with no protection", pull: dispatchPull(42, headSHA, record.PullRequestMerged, false),
			at: phase.AwaitingChildren},
		{name: "open", pull: dispatchPull(42, headSHA, record.PullRequestOpen, false), at: phase.AwaitingChildren},
		{name: "merged and protected", pull: dispatchPull(42, headSHA, record.PullRequestMerged, true), at: phase.Testing, testers: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f, implementer := newPullFeed(t, headSHA)
			commitSeed(t, f.h, feedIssue, func(ctx context.Context, tx pgx.Tx) error {
				return record.NewStore().PutDispatchIssue(ctx, tx, record.DispatchReading{Key: "LEGION-301", Project: testProject, Seq: 1,
					Status: record.Carry("todo"), Parent: record.Carry(feedIssue), Blockers: record.Carry[[]string](nil)})
			})
			if !tc.reportFirst {
				f.feed(tc.pull)
			}
			f.report(implementer)
			if tc.reportFirst {
				f.feed(tc.pull)
			}
			if at, testers := issuePhaseOf(t, f.h, feedIssue), f.starts(claim.RoleTester); at != tc.at || testers != tc.testers {
				t.Fatalf("with the child LEGION-301 open and Dispatch's pull %s into %s (protected %t) at the report's commit, %s is in %s "+
					"with %d tester starts; want %s with %d", tc.pull.State, tc.pull.Base, tc.pull.Protected, feedIssue, at, testers, tc.at, tc.testers)
			}
		})
	}
}
