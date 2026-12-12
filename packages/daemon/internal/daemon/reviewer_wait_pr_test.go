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
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// The commits reviewerWaitRig's GitHub stand-in answers acme/widgets#86 at.
const (
	reviewWaitHead = "1111111111111111111111111111111111111111"
	reviewWaitBase = "2222222222222222222222222222222222222222"
)

// reviewerWaitRig wires sup's launches of LEGION-208's reviewer as the daemon wires them: the spec
// reads the commits the reviewer reviews from the pull request pool's record holds
// (specs.reviewCommits), and the head the record holds fences its work (workflowRuntime.reviewHead),
// against a GitHub stand-in that answers acme/widgets#86 at reviewWaitBase..reviewWaitHead. The
// machines run on the held clock it answers with a probe interval of an hour, so a reviewer launch
// with no recorded pull request is tried again after reviewPullRequestRetry's 30 seconds alone.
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
	sup.deps.Timeouts.Probe = time.Hour
	return clock
}

// recordReviewPullRequest records acme/widgets#86 at reviewWaitHead as LEGION-208's open pull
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

// waitingReviewer creates LEGION-208's reviewer claim in sup and makes its first launch, which waits
// for the issue's pull request: no recorded pull request is the rig's start.
func waitingReviewer(t *testing.T, sup *supervisor) (*supervise.Machine, claim.Token) {
	t.Helper()
	token := mustClaimToken(t, "LEGION-208", claim.RoleReviewer)
	machine, _, err := sup.Create(context.Background(), supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-208", Issue: "LEGION-208",
		Role: claim.RoleReviewer, State: supervise.StateQueued}, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := machine.Handle(context.Background(), supervise.RequestSpawn{Claim: token}); !errors.Is(err, supervise.ErrLaunchWaits) {
		t.Fatalf("first launch = %v, want wait for the pull request", err)
	}
	machine.Wait()
	return machine, token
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
	machine, token := waitingReviewer(t, sup)
	if c := machine.Claim(); c.State != supervise.StateLaunching || c.Budgets.LaunchFailures != 0 || len(rt.CallsOf("Spawn")) != 0 {
		t.Fatalf("waiting claim = %+v, want launching without charge or process", c)
	}
	view := api.ClaimViewOf(machine.Claim())
	if view.State != string(supervise.StateLaunching) || !strings.Contains(view.LastStartFailure, "no pull request is recorded") {
		t.Fatalf("visible claim = %+v, want launching with the pull request wait", view)
	}
	issue := record.Issue{Key: "LEGION-208", Tree: "LEGION-208", Repo: "acme/widgets", Phase: phase.Implementing}
	row := mustOutboxRow(t, issue.Key, record.MergeForwardMessage{Role: claim.RoleReviewer, Step: record.MergeForwardLanded, Head: reviewWaitBase, Landed: reviewWaitHead, Base: "main", Phase: phase.Reviewing, PullRequest: 86}, time.Now())
	held := heldMessage{issue: issue, token: token, role: claim.RoleReviewer, what: "the early reviewer message", message: message, claimEnded: "ended", delivered: "delivered"}
	if err := runner.deliverHeld(ctx, row, held); !errors.Is(err, wait.ErrWaiting) {
		t.Fatalf("delivery before launch = %v, want wait", err)
	}
	if attempts, _ := publisher.snapshot(); attempts != 0 {
		t.Fatalf("published before launch: %d", attempts)
	}
	if n := clock.fire(30 * time.Second); n != 1 {
		t.Fatalf("fired %d retries while no pull request exists, want one", n)
	}
	machine.Wait()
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
	machine.Wait()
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
	machine.Wait()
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
	machine, token := waitingReviewer(t, sup)
	// The issue leaves the workflow: the suspension is held, as one of any launching claim is, and
	// the retry ends the wait in that suspension rather than a launch, even with the pull request
	// recorded by then.
	if err := machine.Handle(context.Background(), supervise.RequestSuspend{Claim: token, By: supervise.SuspendedByDaemon, Reason: "the issue left the workflow"}); !errors.Is(err, supervise.ErrSuspendHeld) {
		t.Fatalf("suspend the waiting reviewer = %v, want it held", err)
	}
	recordReviewPullRequest(t, pool)
	if n := clock.fire(30 * time.Second); n != 1 {
		t.Fatalf("fired %d retries, want the one the wait armed", n)
	}
	machine.Wait()
	if c := machine.Claim(); c.State != supervise.StateSuspended || c.SuspendedBy != supervise.SuspendedByDaemon || c.Locator != nil {
		t.Fatalf("the claim after its retry = %+v, want suspended by the daemon with no process", c)
	}
	if starts := rt.CallsOf("Spawn"); len(starts) != 0 {
		t.Fatalf("launches after the issue left = %+v, want none", starts)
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
	machine, _ := waitingReviewer(t, sup)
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
		machine.Wait()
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
	machine.Wait()
	if got := paced(); got != 2 {
		t.Fatalf("the launch once the pull request was recorded left %d paced wakes, want two: %s", got, logs.String())
	}
	if starts := rt.CallsOf("Spawn"); len(starts) != 1 || starts[0].Spec.ReviewHead != reviewWaitHead {
		t.Fatalf("launches = %+v, want one at %s", starts, reviewWaitHead)
	}
}
