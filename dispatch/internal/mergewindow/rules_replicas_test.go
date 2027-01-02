package mergewindow_test

import (
	"context"
	"net/http"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/duty"
	"github.com/cybermonklabs/legion/dispatch/internal/mergewindow"
	"github.com/cybermonklabs/legion/dispatch/internal/mergewindow/mergewindowtest"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/cievidence"
)

// readyUnderRules is a harness whose #1 is approved and passes ci-ok, the one check the rules of main
// require, before any decision.
func readyUnderRules(t *testing.T) (*mergewindowtest.Harness, string) {
	t.Helper()
	requireDatabaseInCI(t)
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	h.Issue("ACME-1", "ACME", 2, "A")
	head := h.Commit(h.Origin.SHA("main"), "add a file", map[string]string{"a.txt": "a\n"})
	h.Open(1, "ACME-1", head, "b1", "main")
	h.Approve(1, head)
	h.CI.Add(head, cievidence.CheckRun{ID: 101, Name: "ci-ok", AppID: mergewindowtest.RequiredCheckApp, AppSlug: "github-actions",
		CheckSuiteID: 1, Status: cievidence.RunCompleted, Conclusion: cievidence.ConclusionSuccess})
	h.SettleAsRecorded(1, head)
	h.Refresh()
	return h, head
}

type windowDecision struct {
	input     string
	judgement int64
	verdict   string
}

func lastDecision(t *testing.T, h *mergewindowtest.Harness) windowDecision {
	t.Helper()
	var d windowDecision
	if err := h.Store.Pool.QueryRow(t.Context(), `select i.input, i.judgement, coalesce(d.verdict, '')
		from merge_window_decision_inputs i left join merge_window_decisions d on d.repo = i.repo and d.number = 1
		where i.repo = $1`, mergewindowtest.Repo).Scan(&d.input, &d.judgement, &d.verdict); err != nil {
		t.Fatalf("read the window's last decision: %v", err)
	}
	return d
}

func requireReady(t *testing.T, h *mergewindowtest.Harness, head string) {
	t.Helper()
	if run, posted := h.GitHub.LatestCheckRun(head); !posted || run.Conclusion != "success" {
		t.Fatalf("under the rules that require ci-ok alone the window posted %+v (%t), want success", run, posted)
	}
}

// A replica whose read of the rules failed waits before it reads them again, and decides nothing
// while it waits: another replica that read the rules since may have decided under them, and the
// waiting replica's unread rules say nothing that decision does not know. At the stored time it
// reads them again.
//
// Fails where the waiting replica decides its pull requests unread over the decision another
// replica made under the rules it read after the failure.
func TestARulesReadBackoffOfOneReplicaKeepsAnotherReplicasDecision(t *testing.T) {
	t.Parallel()
	h, head := readyUnderRules(t)
	failing, reading := h.Evaluator, replica(h.Evaluator)
	h.Pass()
	requireReady(t, h, head)
	h.GitHub.FailRulesReads(1, http.StatusServiceUnavailable)
	start := h.Clock.Now()
	failing.Pass(t.Context())
	if got := lastDecision(t, h); got.verdict != "unread" {
		t.Fatalf("setup: after a failed read of the rules #1's decision is %+v, want unread", got)
	}
	reading.Pass(t.Context())
	decided := lastDecision(t, h)
	if decided.verdict != "free" {
		t.Fatalf("setup: the replica that read the rules decided %+v, want #1 free", decided)
	}
	reads, _ := h.GitHub.RulesReads()
	// The harness's clock runs with the wall clock: the pass starts from the time the failed pass
	// started, so it runs before the stored time however long the passes took.
	h.Clock.Set(start)
	failing.Pass(t.Context())
	if again, _ := h.GitHub.RulesReads(); again != reads {
		t.Fatalf("the replica read the rules %d times before its stored time, want none", again-reads)
	}
	if got := lastDecision(t, h); got != decided {
		t.Fatalf("the replica that waits to read the rules again decided %+v over the other replica's %+v", got, decided)
	}
}

// fixedRules answers rules that require the check required alone, of the Version required.
type fixedRules struct{ required string }

func (f fixedRules) ReadBranchRules(_ context.Context, _, branch string) (mergewindow.GitHubReadinessRules, error) {
	return mergewindow.GitHubReadinessRules{Ref: branch, Required: []string{f.required},
		Checks: mergewindow.BranchRules{Read: true, Version: f.required}}, nil
}

// A decision records the rules it read on the repository's row, where the intake reads which checks
// are required. A holder of the window's lease that lost it records nothing: its late read would
// replace the rules its successor recorded.
//
// Fails where the record of the rules is not fenced by the generation of the lease.
func TestARulesRecordOfAHolderThatLostTheLeaseKeepsItsSuccessorsRules(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	ctx := t.Context()
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	h.Exec(`insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', 'base', '{}', now()) on conflict (repo) do update set default_branch = 'main'`, mergewindowtest.Repo)
	former, successor := replica(h.Evaluator), replica(h.Evaluator)
	former.Rules, successor.Rules = fixedRules{"former-check"}, fixedRules{"successor-check"}
	formerFence, err := duty.AdvanceGeneration(ctx, h.Store.Pool, "merge-window")
	if err != nil {
		t.Fatal(err)
	}
	formerCtx, endFormer := duty.WithFence(ctx, formerFence)
	defer endFormer()
	successorFence, err := duty.AdvanceGeneration(ctx, h.Store.Pool, "merge-window")
	if err != nil {
		t.Fatal(err)
	}
	successorCtx, endSuccessor := duty.WithFence(ctx, successorFence)
	defer endSuccessor()
	recorded := func() []string {
		t.Helper()
		var required []string
		if err := h.Store.Pool.QueryRow(ctx, `select required_checks from merge_window_repositories where repo = $1`,
			mergewindowtest.Repo).Scan(&required); err != nil {
			t.Fatal(err)
		}
		return required
	}
	successor.ReadBranchRules(successorCtx, mergewindowtest.Repo, mergewindow.Snapshot{DefaultBranch: "main"})
	if got := recorded(); !slices.Equal(got, []string{"successor-check"}) {
		t.Fatalf("control: the successor recorded the required checks %v, want [successor-check]", got)
	}
	former.ReadBranchRules(formerCtx, mergewindowtest.Repo, mergewindow.Snapshot{DefaultBranch: "main"})
	if got := recorded(); !slices.Equal(got, []string{"successor-check"}) {
		t.Fatalf("the former holder's late read recorded the required checks %v over its successor's [successor-check]", got)
	}
}

// A ruleset wake holds the repository's row from before it writes its fence until it commits. A
// record of the rules that meets such a wake waits for it, then reads its fence: a read that
// started after the wake, within its settle margin, keeps the recorded rules unread.
//
// Fails where the record's update waits for the row with no lock taken before it: the update then
// judges the margin by a snapshot taken before the wake committed, which holds no fence, and marks
// the rules read.
func TestARulesRecordWaitsForARulesetWakeThatHoldsTheRepository(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	ctx := t.Context()
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	h.Exec(`insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at, reviews_read)
		values ($1, 'main', 'base', '{ci-ok}', now(), true)
		on conflict (repo) do update set default_branch = 'main', required_checks = '{ci-ok}', reviews_read = true`, mergewindowtest.Repo)
	e := replica(h.Evaluator)
	e.Rules = fixedRules{"new-check"}
	wake, err := h.Store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = wake.Rollback(context.WithoutCancel(ctx)) }()
	for _, statement := range []struct {
		sql  string
		args []any
	}{
		{`select from merge_window_repositories where repo = $1 for no key update`, []any{mergewindowtest.Repo}},
		{`insert into merge_window_readiness_policy_fences as p (repo, ruleset_id, recorded_at, witness)
			values ($1, $2, clock_timestamp(), '{}') on conflict (repo, ruleset_id) do update set recorded_at = excluded.recorded_at`,
			[]any{mergewindowtest.Repo, mergewindow.RulesetWakeFenceID}},
		{`update merge_window_repositories set reviews_read = false where repo = $1`, []any{mergewindowtest.Repo}},
	} {
		if _, err := wake.Exec(ctx, statement.sql, statement.args...); err != nil {
			t.Fatal(err)
		}
	}
	read := make(chan mergewindow.Snapshot, 1)
	go func() {
		read <- e.ReadBranchRules(ctx, mergewindowtest.Repo, mergewindow.Snapshot{DefaultBranch: "main"})
	}()
	waiting := testwait.Until(t, "the record of the rules to queue behind the wake, or to answer (the count of waiters)", func() (int, bool) {
		if len(read) > 0 {
			return 0, true
		}
		n, err := storetest.LockWaiters(ctx, wake)
		if err != nil {
			t.Fatal(err)
		}
		return n, n > 0
	})
	if waiting == 0 {
		t.Fatal("setup: the record of the rules answered without waiting for the wake that holds the repository's row")
	}
	if err := wake.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the read of the rules after the wake commits", read)
	var required []string
	var reviewsRead bool
	if err := h.Store.Pool.QueryRow(ctx, `select required_checks, reviews_read from merge_window_repositories where repo = $1`,
		mergewindowtest.Repo).Scan(&required, &reviewsRead); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(required, []string{"new-check"}) {
		t.Fatalf("setup: the record that waited for the wake recorded the required checks %v, want [new-check]", required)
	}
	if reviewsRead {
		t.Fatal("a record of rules read within the settle margin of a ruleset wake it waited for marked them read")
	}
}
