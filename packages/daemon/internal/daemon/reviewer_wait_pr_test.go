package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// The commits reviewerWaitRig's GitHub stand-in answers acme/widgets#86 at, and the commit its
// merge made where a test merges it.
const (
	reviewWaitHead  = "1111111111111111111111111111111111111111"
	reviewWaitBase  = "2222222222222222222222222222222222222222"
	reviewWaitMerge = "3333333333333333333333333333333333333333"
)

// reviewerWaitRig wires sup's launches of the fixture issue's reviewer as the daemon wires them: the spec
// reads the commits the reviewer reviews from the pull request pool's record holds
// (specs.reviewCommits), the head the record holds fences its work (workflowRuntime.reviewHead),
// and the record's queued first-message start says whether a launch with no recorded pull request
// waits for one (workflowRuntime.firstMessageKeepEnds), against a GitHub stand-in that answers
// acme/widgets#86 at reviewWaitBase..reviewWaitHead. The machines run on the held clock it answers
// with a probe interval of an hour, so a reviewer launch that waits for a pull request is tried
// again after reviewPullRequestRetry's 30 seconds alone.
func reviewerWaitRig(t *testing.T, sup *supervisor, pool *store.Pool) *heldClock {
	t.Helper()
	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/repos/acme/widgets/pulls/86" {
			http.NotFound(w, r)
			return
		}
		fmt.Fprintf(w, `{"number":86,"head":{"sha":%q},"base":{"sha":%q}}`, reviewWaitHead, reviewWaitBase)
	}))
	t.Cleanup(github.Close)
	workflow := readRuntime(pool, github.URL, quietLogger())
	workflow.records = projectRecords{Store: record.NewStore(), project: "LEGION"}
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	builder := specs{stateDir: t.TempDir(), project: "legion", prompts: composer, appOwners: noAppOwners,
		repository: func(context.Context, string) (launchRepository, error) {
			return launchRepository{Repo: ghrepo.MustParse("acme/widgets"), DefaultBranch: "main"}, nil
		}, reviewCommits: workflow.reviewCommits}
	clock := &heldClock{}
	sup.deps.Specs, sup.deps.Clock, sup.deps.ReviewHead = builder, clock, workflow.reviewHead
	sup.deps.FirstMessageKeepEnds = workflow.firstMessageKeepEnds
	sup.deps.Timeouts.Probe = time.Hour
	return clock
}

// recordReviewPullRequest records acme/widgets#86 at reviewWaitHead as the fixture issue's open pull
// request in pool.
func recordReviewPullRequest(t *testing.T, pool *store.Pool) {
	t.Helper()
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutPullRequest(ctx, tx, record.PullRequest{Issue: "LEGION-208", Repo: "acme/widgets", Number: 86,
			Branch: "legion/LEGION-208", HeadSHA: reviewWaitHead, State: record.PullRequestOpen, Failing: []string{}})
	}); err != nil {
		t.Fatalf("record LEGION-208's pull request: %v", err)
	}
}

// queueReviewerStart queues request, a supervise start of the fixture issue's reviewer, in pool's outbox
// as the workflow queues one, and answers the row's id: the id the outbox hands the claim before it
// runs the start (supervise.Machine.StartedBy).
func queueReviewerStart(t *testing.T, pool *store.Pool, request record.SuperviseRequest) int64 {
	t.Helper()
	row := mustOutboxRow(t, "LEGION-208", request, time.Now())
	var id int64
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		id, err = record.NewStore().EnqueueID(ctx, tx, row)
		return err
	}); err != nil {
		t.Fatalf("queue the reviewer's start: %v", err)
	}
	return id
}

// reviewerFirstMessage is the first-message start of the fixture issue's reviewer at generation, as the
// workflow queues it for a message to a role with no claim (workflow's firstMessageWake): taskless,
// of the role message's wake, marked FirstMessage.
func reviewerFirstMessage(t *testing.T, generation uint64) record.SuperviseRequest {
	t.Helper()
	return record.SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: claim.RoleReviewer, Generation: generation,
		WakeKind: pods.WakeRoleMessage, WakeDetail: string(mustClaimToken(t, "LEGION-208", claim.RoleReviewer)), FirstMessage: true}
}

// reviewerStep is the start of the fixture issue's reviewer for its own step: the reviewing phase's
// first entry at generation, with its task.
func reviewerStep(generation uint64) record.SuperviseRequest {
	return record.SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: claim.RoleReviewer, Generation: generation,
		Phase: phase.Reviewing, Entry: 1, Task: "Review the change."}
}

// waitingReviewer gives the fixture issue's reviewer its claim from its first message, as the outbox runs
// the first-message start (internal/daemon's outbox): the start queued at generation 1, the claim
// created and told of the start's row, then spawned for the start's work. The launch waits for the
// issue's pull request: no recorded pull request is the rig's start.
func waitingReviewer(t *testing.T, sup *supervisor, pool *store.Pool) (*supervise.Machine, claim.Token) {
	t.Helper()
	ctx := context.Background()
	row := queueReviewerStart(t, pool, reviewerFirstMessage(t, 1))
	token := mustClaimToken(t, "LEGION-208", claim.RoleReviewer)
	machine, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-208", Issue: "LEGION-208",
		Role: claim.RoleReviewer, State: supervise.StateQueued}, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := machine.StartedBy(ctx, row, nil); err != nil {
		t.Fatalf("record the first-message start against the reviewer's claim: %v", err)
	}
	if err := machine.Handle(ctx, supervise.RequestSpawn{Claim: token, Start: supervise.StartWork{Generation: 1}}); !errors.Is(err, supervise.ErrLaunchWaits) {
		t.Fatalf("first launch = %v, want wait for the pull request", err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
	return machine, token
}

// failsAsOnMain holds that machine's reviewer launch ended as main ends a reviewer launch whose
// issue records no pull request: every try refused and charged, the claim failed once its
// launch budget ran out, its failure naming the refusal, and no process started. A failed claim is
// what the workflow tells the tree's architect of (a worker-died notice). launched is what the
// launch's own decision answered, nil for a launch a timer ran.
func failsAsOnMain(t *testing.T, sup *supervisor, machine *supervise.Machine, launched error) {
	t.Helper()
	if errors.Is(launched, supervise.ErrLaunchWaits) {
		t.Fatalf("the reviewer's launch = %v, want it refused, not waiting", launched)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
	limit := sup.deps.Limits.LaunchFailures
	if c := machine.Claim(); c.State != supervise.StateFailed || c.FailureCause != supervise.CauseLaunchRefused ||
		c.Budgets.LaunchFailures != limit || !strings.Contains(c.Failure, "launch failures ran out") ||
		!strings.Contains(c.Failure, "no pull request is recorded") {
		t.Fatalf("the reviewer's claim = %s (%s), %d launch failures, failure %q, last start failure %q; want it failed as on main: refused and charged %d times, naming the pull request no record holds",
			c.State, c.FailureCause, c.Budgets.LaunchFailures, c.Failure, c.LastStartFailure, limit)
	}
	if starts := sup.deps.Runtime.(*fake.Runtime).CallsOf("Spawn"); len(starts) != 0 {
		t.Fatalf("launches = %+v, want none", starts)
	}
}

// noReviewPullRequest holds that pool's record answers no pull request for the fixture issue's reviewer
// (record.Postgres.MergePullRequestRow, which the launch reads): the precondition of a refusal.
func noReviewPullRequest(t *testing.T, pool *store.Pool) {
	t.Helper()
	if err := store.TransactWith(context.Background(), pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		pr, err := record.NewStore().MergePullRequestRow(ctx, tx, "LEGION-208")
		if err == nil && pr != nil {
			err = fmt.Errorf("the record holds #%d on %s, %s", pr.Number, pr.Branch, pr.State)
		}
		return err
	}); err != nil {
		t.Fatalf("want no pull request recorded for LEGION-208's reviewer: %v", err)
	}
}

func TestReviewerWaitsForPullRequestAndReceivesHeldMessage(t *testing.T) {
	t.Parallel()
	const message = "Please review the issue."
	publisher := &holderPublisher{}
	runner, sup, pool := runnerIn(t, phase.Implementing, "in_progress", publisher, quietLogger())
	clock := reviewerWaitRig(t, sup, pool)
	var logs syncBuffer
	sup.deps.Log = slog.New(slog.NewJSONHandler(&logs, nil))
	sup.deps.PluginContract = api.DaemonAPIVersion()
	rt := sup.deps.Runtime.(*fake.Runtime)
	conns := sup.deps.Conns.(*fake.Conns)
	ctx := context.Background()
	conns.Register(mustClaimToken(t, "LEGION-208", claim.RoleReviewer), fake.NewConn())
	machine, token := waitingReviewer(t, sup, pool)
	if c := machine.Claim(); c.State != supervise.StateLaunching || c.Budgets.LaunchFailures != 0 || len(rt.CallsOf("Spawn")) != 0 {
		t.Fatalf("waiting claim = %+v, want launching without charge or process", c)
	}
	view := api.ClaimViewOf(machine.Claim())
	if view.State != string(api.ClaimWordOf(supervise.StateLaunching)) || view.InTurn == nil || *view.InTurn ||
		!strings.Contains(view.LastStartFailure, "no pull request is recorded") {
		t.Fatalf("visible claim = %+v, want launching with the pull request wait", view)
	}
	issue := record.Issue{Key: "LEGION-208", Tree: "LEGION-208", Repo: "acme/widgets", Phase: phase.Implementing}
	row := mustOutboxRow(t, issue.Key, record.MergeForwardMessage{Role: claim.RoleReviewer, Step: record.MergeForwardLanded, Head: reviewWaitBase, Landed: reviewWaitHead, Base: "main", Phase: phase.Reviewing, PullRequest: 86}, time.Now())
	held := heldMessage{token: token, role: claim.RoleReviewer, what: "the early reviewer message", message: message, claimEnded: "ended", delivered: "delivered"}
	if err := runner.deliverHeld(ctx, row, held); !errors.Is(err, wait.ErrWaiting) {
		t.Fatalf("delivery before launch = %v, want wait", err)
	}
	if attempts, _ := publisher.snapshot(); attempts != 0 {
		t.Fatalf("published before launch: %d", attempts)
	}
	if n := clock.fire(30 * time.Second); n != 1 {
		t.Fatalf("fired %d retries while no pull request exists, want one", n)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
	if count := strings.Count(logs.String(), `"retryAfter"`); count != 2 {
		t.Fatalf("logged %d bounded waits, want one for each of the two attempts: %s", count, logs.String())
	}
	// The wait is logged once per try at WARN; a timer's retry that waits again is no fault.
	if strings.Contains(logs.String(), `"msg":"supervise: timer"`) {
		t.Fatalf("a waiting retry logged a timer fault: %s", logs.String())
	}
	recordReviewPullRequest(t, pool)
	if n := clock.fire(30 * time.Second); n != 1 {
		t.Fatalf("fired %d launch retries, want one", n)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
	starts := rt.CallsOf("Spawn")
	if len(starts) != 1 || starts[0].Spec.ReviewHead != reviewWaitHead || starts[0].Spec.ReviewBase != reviewWaitBase {
		t.Fatalf("launches = %+v, want one at %s..%s", starts, reviewWaitBase, reviewWaitHead)
	}
	generation := machine.Claim().Generation
	for _, ev := range []supervise.Event{
		supervise.RequestRegister{Claim: token, Generation: generation, Session: "ses-reviewer", SessionFile: "/sessions/reviewer.jsonl", PluginContract: api.DaemonAPIVersion()},
		supervise.RequestReady{Claim: token, Generation: generation, Session: "ses-reviewer"},
	} {
		if err := machine.Handle(ctx, ev); err != nil {
			t.Fatalf("handle %T: %v", ev, err)
		}
	}
	testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
	publisher.holdBy(func() string { return "ses-reviewer" })
	if err := runner.deliverHeld(ctx, row, held); err != nil {
		t.Fatalf("delivery after launch: %v", err)
	}
	if _, delivered := publisher.snapshot(); len(delivered) != 1 || delivered[0].message != message || delivered[0].holder != "ses-reviewer" {
		t.Fatalf("delivered = %+v, want the held message once", delivered)
	}
}

func TestReviewerWaitingForPullRequestStopsWhenIssueLeaves(t *testing.T) {
	t.Parallel()
	_, sup, pool := runnerIn(t, phase.Implementing, "in_progress", &holderPublisher{}, quietLogger())
	clock := reviewerWaitRig(t, sup, pool)
	rt := sup.deps.Runtime.(*fake.Runtime)
	machine, token := waitingReviewer(t, sup, pool)
	// The issue leaves the workflow: the daemon ends the waiting reviewer's session, and the end
	// takes the wait with it, since a launch that made no process has nothing to stop, so the wait's
	// retry launches nothing, even with the pull request recorded by then.
	if err := machine.Handle(context.Background(), supervise.RequestEnd{Claim: token, Reason: "the issue left the workflow"}); err != nil {
		t.Fatalf("end the waiting reviewer = %v, want it ended", err)
	}
	recordReviewPullRequest(t, pool)
	clock.fire(30 * time.Second)
	testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
	if c := machine.Claim(); c.State != supervise.StateQueued || c.Locator != nil {
		t.Fatalf("the claim after the wait's retry = %+v, want queued with no process", c)
	}
	if starts := rt.CallsOf("Spawn"); len(starts) != 0 {
		t.Fatalf("launches after the issue left = %+v, want none", starts)
	}
}

// A closed tree's cleanup ends the session of its reviewer, whether the reviewer's launch still
// waits for the issue's first pull request or the reviewer runs, and the reviewer's claim is
// queued with no process before its launch retry comes due. The issue went to backlog, which is no
// status the workflow is left for good (store's issues_left_workflow), so the claim is not over and
// the operator's inventory shows it beside its exact-token lookup, both queued. The retry starts
// nothing.
func TestAClosedTreeEndsTheSessionOfAReviewerWaitingForItsPullRequest(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-208"
	for _, started := range []bool{true, false} {
		name := "waiting reviewer"
		if started {
			name = "started reviewer"
		}
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			runner, sup, pool := runnerIn(t, phase.Implementing, "in_progress", &holderPublisher{}, quietLogger())
			st := runner.trees.(*store.Store)
			sup.store, sup.deps.Store = st, st
			launchedClaim(t, sup, issue, issue, claim.RoleImplementer)
			clock := reviewerWaitRig(t, sup, pool)
			var logs syncBuffer
			runner.log = slog.New(slog.NewJSONHandler(&logs, nil))
			now := time.Now().UTC()
			runner.now = func() time.Time { return now }
			engine := workflow.New(runner.records, workflow.Config{
				Project: "legion", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(),
				Clock: runner.now,
			}, quietLogger(), workflowtest.Core)
			runner.engine = engine
			sup.deps.PluginContract = api.DaemonAPIVersion()
			rt := sup.deps.Runtime.(*fake.Runtime)
			token := mustClaimToken(t, issue, claim.RoleReviewer)
			sup.deps.Conns.(*fake.Conns).Register(token, fake.NewConn())
			machine, _ := waitingReviewer(t, sup, pool)
			waiting := machine.Claim()
			if waiting.State != supervise.StateLaunching || waiting.Locator != nil || len(rt.CallsOf("Spawn")) != 1 {
				t.Fatalf("reviewer did not wait without starting: state %s, locator %v", waiting.State, waiting.Locator)
			}
			if started {
				recordReviewPullRequest(t, pool)
				if n := clock.fire(30 * time.Second); n != 1 {
					t.Fatalf("fired %d launch retries, want one", n)
				}
				testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
				generation := machine.Claim().Generation
				if err := machine.Handle(ctx, supervise.RequestRegister{Claim: token, Generation: generation, Session: "ses-reviewer", SessionFile: "/sessions/reviewer.jsonl", PluginContract: api.DaemonAPIVersion()}); err != nil {
					t.Fatal(err)
				}
				if err := machine.Handle(ctx, supervise.RequestReady{Claim: token, Generation: generation, Session: "ses-reviewer"}); err != nil {
					t.Fatal(err)
				}
				if got := machine.Claim(); got.State != supervise.StateReady || got.Locator == nil {
					t.Fatalf("control reviewer did not start: state %s, locator %v", got.State, got.Locator)
				}
			}
			now = time.Now().UTC()
			if _, err := pool.Exec(ctx, `update outbox set next_at = $2 where id = $1`, waiting.LastStartRow, now.Add(2*time.Second)); err != nil {
				t.Fatal(err)
			}

			applyFact(t, pool, "dispatch", "backlog", intake.DispatchIssue{Key: issue, Type: "issue.updated",
				Seq: 6, Status: "backlog", ResolvedRepo: "acme/widgets", Title: "Workflow", Rank: "U"}, engine)
			applyFact(t, pool, "outbox", "linger", intake.LingerExpired{Issue: issue, Generation: 1}, engine)
			for range 2 {
				now = now.Add(time.Second)
				rows, err := runner.listDue(ctx, issue, []record.OutboxKind{record.OutboxKindSupervise}, now)
				if err != nil {
					t.Fatal(err)
				}
				for _, row := range rows {
					if err := runner.runRow(ctx, row); err != nil {
						t.Fatal(err)
					}
				}
			}
			var startExists bool
			if err := pool.QueryRow(ctx, `select exists (select 1 from outbox where id = $1)`, waiting.LastStartRow).Scan(&startExists); err != nil || startExists {
				t.Fatalf("the invalid first-message start did not finish: still queued %t, read error %v\n%s", startExists, err, logs.String())
			}
			live, err := st.TreeLive(ctx, "legion", issue)
			if err != nil {
				t.Fatal(err)
			}
			stored, found, err := st.ClaimOfProject(ctx, "legion", token)
			if err != nil || !found || stored.State != supervise.StateQueued || stored.Locator != nil {
				t.Fatalf("stored reviewer: found=%t, state=%s, locator %v, read error %v; want queued with no process before the launch retry\n%s",
					found, stored.State, stored.Locator, err, logs.String())
			}
			t.Logf("stored reviewer %s: %s", token, stored.State)
			if releases := len(rt.CallsOf("CleanupTree")); live || releases != 1 {
				t.Fatalf("closed tree %s: live=%t, runtime cleanups=%d; want confirmed cleanup once\n%s", issue, live, releases, logs.String())
			}
			t.Logf("tree %s: cleanup confirmed, one runtime release", issue)

			server := api.NewServer("127.0.0.1", 0, api.Options{
				Supervisor: sup, Project: "legion", DispatchProject: "LEGION", OperatorToken: testOperatorToken,
			})
			httpServer := httptest.NewServer(server.Handler)
			t.Cleanup(httpServer.Close)
			d := &daemon{t: t, client: httpServer.Client(), base: httpServer.URL}
			shown := false
			for _, view := range d.claims() {
				if view.Token == token {
					shown = true
					if view.State != string(api.ClaimQueued) {
						t.Fatalf("operator inventory shows reviewer %s as %s, want queued", token, view.State)
					}
				}
			}
			if !shown {
				t.Fatalf("operator inventory omits reviewer %s, want it shown: its claim is queued and not over", token)
			}
			if view := d.claim(token); view.State != string(api.ClaimQueued) {
				t.Fatalf("operator lookup of %s = %s, want queued", token, view.State)
			}
			t.Logf("operator inventory and exact-token lookup both answer %s queued", token)
			clock.fire(30 * time.Second)
			testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
			wantStarts := 1
			if started {
				wantStarts++
			}
			if got, starts := machine.Claim(), len(rt.CallsOf("Spawn")); got.State != supervise.StateQueued || got.Locator != nil || starts != wantStarts {
				t.Fatalf("after the launch retry was due, reviewer is %s, locator %v, starts %d; want queued with no locator and %d starts", got.State, got.Locator, starts, wantStarts)
			}
		})
	}
}

// TestAWaitingReviewerTakesNoPacedWake holds that a reviewer whose launch waits for its issue's
// first recorded pull request spends none of its project's paced wakes while it waits: each
// 30-second retry asks the record before the wake gate (supervise's reviewPullRequestWaits). The
// first launch takes its one paced wake; ten retries, five minutes of waiting, each log their try
// and take no wake; the retry after the pull request is recorded takes one wake and starts the
// reviewer. Where each retry went through the wake gate, the same five minutes took eleven paced
// wakes, two of the shipped eight a minute for as long as the reviewer waited.
func TestAWaitingReviewerTakesNoPacedWake(t *testing.T) {
	t.Parallel()
	_, sup, pool := runnerIn(t, phase.Implementing, "in_progress", &holderPublisher{}, quietLogger())
	clock := reviewerWaitRig(t, sup, pool)
	sup.deps.WakePace = lettingOutAtOnce(clock)
	var logs syncBuffer
	sup.deps.Log = slog.New(slog.NewJSONHandler(&logs, nil))
	rt := sup.deps.Runtime.(*fake.Runtime)
	machine, _ := waitingReviewer(t, sup, pool)
	count := func(pattern ...string) int {
		n := 0
		for line := range strings.SplitSeq(logs.String(), "\n") {
			matches := line != ""
			for _, part := range pattern {
				matches = matches && strings.Contains(line, part)
			}
			if matches {
				n++
			}
		}
		return n
	}
	paced := func() int { return count(`"msg":"`+supervise.WakeRanMessage+`"`, `"paced":true`) }
	tries := func() int { return count(`"msg":"supervise: the launch waits for what its spec reads`, `"retryAfter"`) }
	if got := paced(); got != 1 {
		t.Fatalf("the first launch took %d paced wakes, want one: %s", got, logs.String())
	}
	for retry := 1; retry <= 10; retry++ {
		if n := clock.fire(30 * time.Second); n != 1 {
			t.Fatalf("retry %d fired %d timers, want the one the wait armed", retry, n)
		}
		testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
	}
	if got := tries(); got != 11 {
		t.Fatalf("logged %d tries of the waiting launch, want the first and ten retries: %s", got, logs.String())
	}
	if got := paced(); got != 1 {
		t.Fatalf("five minutes of waiting took %d paced wakes, want the first launch's alone: %s", got, logs.String())
	}
	if c := machine.Claim(); c.State != supervise.StateLaunching || c.Budgets.LaunchFailures != 0 || len(rt.CallsOf("Spawn")) != 0 {
		t.Fatalf("the waiting claim = %+v, want launching with no charge and no process", c)
	}
	recordReviewPullRequest(t, pool)
	if n := clock.fire(30 * time.Second); n != 1 {
		t.Fatalf("the retry after the pull request fired %d timers, want one", n)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
	if got := paced(); got != 2 {
		t.Fatalf("the launch once the pull request was recorded left %d paced wakes, want two: %s", got, logs.String())
	}
	if starts := rt.CallsOf("Spawn"); len(starts) != 1 || starts[0].Spec.ReviewHead != reviewWaitHead {
		t.Fatalf("launches = %+v, want one at %s", starts, reviewWaitHead)
	}
}

// TestAFirstMessageReviewersWaitEndsAtTheBound holds the bound of the one wait a first message's
// reviewer takes: a reviewer that got its
// claim from its first message waits for its issue's pull request only while its message can still
// arrive, firstMessageKeepBound after the first-message start was queued
// (workflowRuntime.firstMessageKeepEnds, supervise's firstMessageWaits). A minute inside the bound
// the retry still waits, charging nothing; a minute past it the retry is refused and charged as on
// main, and the claim fails once its launch budget runs out. Without the bound the reviewer waited
// for good.
func TestAFirstMessageReviewersWaitEndsAtTheBound(t *testing.T) {
	t.Parallel()
	_, sup, pool := runnerIn(t, phase.Implementing, "in_progress", &holderPublisher{}, quietLogger())
	clock := reviewerWaitRig(t, sup, pool)
	machine, _ := waitingReviewer(t, sup, pool)
	clock.advance(firstMessageKeepBound - time.Minute)
	if n := clock.fire(30 * time.Second); n != 1 {
		t.Fatalf("the retry inside the bound fired %d timers, want the one the wait armed", n)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
	if c := machine.Claim(); c.State != supervise.StateLaunching || c.Budgets.LaunchFailures != 0 || len(sup.deps.Runtime.(*fake.Runtime).CallsOf("Spawn")) != 0 {
		t.Fatalf("the claim a minute inside the bound = %s with %d launch failures, want launching, waiting with no charge and no process",
			c.State, c.Budgets.LaunchFailures)
	}
	clock.advance(2 * time.Minute)
	if n := clock.fire(30 * time.Second); n != 1 {
		t.Fatalf("the retry past the bound fired %d timers, want the one the wait armed", n)
	}
	failsAsOnMain(t, sup, machine, nil)
}

// nextChangeWithoutPullRequest records the fixture issue as a next change leaves it (workflow's
// StartNextChange): its pull request acme/widgets#86 merged at generation 1, the change's clear
// deleted that merged row and kept the merge only as the issue's snapshot
// (record.Postgres.ClearChangeGeneration), and the issue stands at generation 2 in at, so no pull
// request is recorded on its branch.
func nextChangeWithoutPullRequest(t *testing.T, pool *store.Pool, at phase.Phase) {
	t.Helper()
	records := record.NewStore()
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutPullRequest(ctx, tx, record.PullRequest{Issue: "LEGION-208", Repo: "acme/widgets", Number: 86,
			Branch: "legion/LEGION-208", HeadSHA: reviewWaitHead, State: record.PullRequestMerged,
			MergeSHA: reviewWaitMerge, MergedAt: time.Now().UTC(), Failing: []string{}}); err != nil {
			return err
		}
		return records.ClearChangeGeneration(ctx, tx, "LEGION-208", 1)
	}); err != nil {
		t.Fatalf("merge LEGION-208's pull request and clear its generation for the next change: %v", err)
	}
	putOutboxIssue(t, pool, records, record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: at, Generation: 2, NextChange: 2, NextChanges: 1,
		Status: "in_progress", Rank: "U", LastDispatchSeq: 6})
	noReviewPullRequest(t, pool)
}

// TestAReviewerWokenInAProductionCheckGenerationFailsAsOnMain is the production-check generation
// after the merge. A next change that changed nothing in the repository left the fixture issue verifying
// at generation 2, its production check open on the merge its snapshot keeps, which the tester
// checks (a check's role is the implementer or the tester), and no pull request recorded on its
// branch (nextChangeWithoutPullRequest). The architect's message wakes the reviewer, which holds a
// claim queued with its session kept from generation 1 (the message's start): a launch
// no first message's start raised. The reviewer reviews only recorded commits, so its launch
// is refused and charged, and the claim fails once its launch budget runs out, as on main.
func TestAReviewerWokenInAProductionCheckGenerationFailsAsOnMain(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	_, sup, pool := runnerIn(t, phase.Merging, "in_progress", &holderPublisher{}, quietLogger())
	reviewerWaitRig(t, sup, pool)
	nextChangeWithoutPullRequest(t, pool, phase.Verifying)
	opened := time.Now().UTC().Truncate(time.Microsecond)
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutProductionCheck(ctx, tx, record.ProductionCheck{Issue: "LEGION-208", Project: "LEGION", Tree: "LEGION-208",
			Repo: "acme/widgets", Number: 86, MergeSHA: reviewWaitMerge, OpenedAt: opened, BoundAt: opened.Add(time.Hour),
			Role: claim.RoleTester, Generation: 2, OpenedGeneration: 2})
	}); err != nil {
		t.Fatalf("open LEGION-208's production check of generation 2: %v", err)
	}
	machine := queuedClaim(t, sup, claim.RoleReviewer)
	launched := machine.Handle(ctx, supervise.RequestSpawn{Claim: machine.Claim().Token})
	failsAsOnMain(t, sup, machine, launched)
}

// TestAReviewerOfAnIssueWithOnlyLinkedPullRequestsFailsAsOnMain is the issue with only linked pull
// requests. The fixture issue links acme/gadgets#7, a pull request on a branch of its own, and records none
// on its own issue branch, the one branch the launch reads (record.Postgres.MergePullRequestRow). Its
// reviewer's step starts the reviewer, so its launch is refused and charged, and the claim fails
// once its launch budget runs out, as on main.
func TestAReviewerOfAnIssueWithOnlyLinkedPullRequestsFailsAsOnMain(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	_, sup, pool := runnerIn(t, phase.Reviewing, "in_progress", &holderPublisher{}, quietLogger())
	reviewerWaitRig(t, sup, pool)
	records := record.NewStore()
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := records.ReplacePullRequestLinks(ctx, tx, "LEGION-208", []record.PullRequestLink{{Issue: "LEGION-208", Repo: "acme/gadgets", Number: 7}}); err != nil {
			return err
		}
		return records.PutPullRequest(ctx, tx, record.PullRequest{Issue: "LEGION-208", Repo: "acme/gadgets", Number: 7,
			Branch: "gadgets/split-reader", HeadSHA: "4444444444444444444444444444444444444444", State: record.PullRequestOpen, Failing: []string{}})
	}); err != nil {
		t.Fatalf("link acme/gadgets#7 to LEGION-208: %v", err)
	}
	if err := store.TransactWith(ctx, pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		links, err := records.PullRequestLinksOf(ctx, tx, "LEGION-208")
		if err == nil && len(links) != 1 {
			err = fmt.Errorf("the issue holds %d links, want acme/gadgets#7 alone", len(links))
		}
		return err
	}); err != nil {
		t.Fatalf("read LEGION-208's links: %v", err)
	}
	noReviewPullRequest(t, pool)
	step := queueReviewerStart(t, pool, reviewerStep(1))
	token := mustClaimToken(t, "LEGION-208", claim.RoleReviewer)
	machine, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-208", Issue: "LEGION-208",
		Role: claim.RoleReviewer, State: supervise.StateQueued}, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := machine.StartedBy(ctx, step, nil); err != nil {
		t.Fatalf("record the step's start against the reviewer's claim: %v", err)
	}
	launched := machine.Handle(ctx, supervise.RequestSpawn{Claim: token, Start: supervise.StartWork{Phase: phase.Reviewing, Generation: 1}})
	failsAsOnMain(t, sup, machine, launched)
}

// TestARetriedReviewerOfANextChangeFailsAsOnMain is the case of a next change whose pull
// request rows ClearChangeGeneration deleted. A reason found after the fixture issue's merge started its
// next change, which works at generation 2 with no pull request recorded on its branch
// (nextChangeWithoutPullRequest). The reviewer's claim failed when the record held none, and the
// controller retries it (`resume_agent`, an asked retry, which gives the whole launch budget back):
// a launch no first message's start raised, so its launch is refused and charged again, and the
// claim fails once its launch budget runs out, as on main.
func TestARetriedReviewerOfANextChangeFailsAsOnMain(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	_, sup, pool := runnerIn(t, phase.Merging, "in_progress", &holderPublisher{}, quietLogger())
	reviewerWaitRig(t, sup, pool)
	nextChangeWithoutPullRequest(t, pool, phase.Implementing)
	token := mustClaimToken(t, "LEGION-208", claim.RoleReviewer)
	machine, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-208", Issue: "LEGION-208",
		Role: claim.RoleReviewer, Generation: 4, ServingGeneration: 1, State: supervise.StateFailed, FailureCause: supervise.CauseLaunchRefused,
		Failure:  "launch failures ran out: the commits " + string(token) + " reviews: no pull request is recorded for LEGION-208",
		FailedAt: time.Now().UTC(), Session: "ses-reviewer", SessionFile: t.TempDir() + "/session.jsonl"}, "")
	if err != nil {
		t.Fatalf("create the reviewer's failed claim: %v", err)
	}
	before := machine.Claim().Generation
	launched := machine.Handle(ctx, supervise.RequestAskedRetry{Claim: token, By: supervise.AskedByController})
	failsAsOnMain(t, sup, machine, launched)
	if tries := machine.Claim().Generation - before; tries != uint64(sup.deps.Limits.LaunchFailures) {
		t.Fatalf("the retry made %d tries, want the whole budget of %d", tries, sup.deps.Limits.LaunchFailures)
	}
}

// TestAClaimedReviewerWhoseStepHasComeFailsAsOnMain is the claimed reviewer whose own step has
// come. The fixture issue's reviewer holds a claim queued with its session kept, and its step's start launches it for the
// reviewing phase while no pull request is recorded. A launch for the reviewer's step is no
// first message's (only a launch before the step waits), so it is
// refused and charged, and the claim fails once its launch budget runs out, as on main.
func TestAClaimedReviewerWhoseStepHasComeFailsAsOnMain(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	_, sup, pool := runnerIn(t, phase.Reviewing, "in_progress", &holderPublisher{}, quietLogger())
	reviewerWaitRig(t, sup, pool)
	noReviewPullRequest(t, pool)
	step := queueReviewerStart(t, pool, reviewerStep(1))
	machine := queuedClaim(t, sup, claim.RoleReviewer)
	if err := machine.StartedBy(ctx, step, nil); err != nil {
		t.Fatalf("record the step's start against the reviewer's claim: %v", err)
	}
	launched := machine.Handle(ctx, supervise.RequestSpawn{Claim: machine.Claim().Token,
		Start: supervise.StartWork{Phase: phase.Reviewing, Generation: 1}})
	failsAsOnMain(t, sup, machine, launched)
}
