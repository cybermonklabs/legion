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

func TestReviewerWaitsForPullRequestAndReceivesHeldMessage(t *testing.T) {
	t.Parallel()
	const head = "1111111111111111111111111111111111111111"
	const base = "2222222222222222222222222222222222222222"
	const message = "Please review the issue."
	publisher := &holderPublisher{}
	runner, sup, pool := runnerIn(t, phase.Implementing, "in_progress", publisher, quietLogger())
	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/repos/acme/widgets/pulls/86" {
			http.NotFound(w, r)
			return
		}
		fmt.Fprintf(w, `{"number":86,"head":{"sha":%q},"base":{"sha":%q}}`, head, base)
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
	var logs syncBuffer
	sup.deps.Log = slog.New(slog.NewJSONHandler(&logs, nil))
	sup.deps.PluginContract = api.DaemonAPIVersion()
	rt := sup.deps.Runtime.(*fake.Runtime)
	conns := sup.deps.Conns.(*fake.Conns)
	ctx := context.Background()
	token := mustClaimToken(t, "LEGION-208", claim.RoleReviewer)
	machine, _, err := sup.Create(ctx, supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-208", Issue: "LEGION-208", Role: claim.RoleReviewer, State: supervise.StateQueued}, "")
	if err != nil {
		t.Fatal(err)
	}
	conns.Register(token, fake.NewConn())
	if err := machine.Handle(ctx, supervise.RequestSpawn{Claim: token}); !errors.Is(err, supervise.ErrLaunchWaits) {
		t.Fatalf("first launch = %v, want wait for the pull request", err)
	}
	machine.Wait()
	if c := machine.Claim(); c.State != supervise.StateLaunching || c.Budgets.LaunchFailures != 0 || len(rt.CallsOf("Spawn")) != 0 {
		t.Fatalf("waiting claim = %+v, want launching without charge or process", c)
	}
	view := api.ClaimViewOf(machine.Claim())
	if view.State != string(supervise.StateLaunching) || !strings.Contains(view.LastStartFailure, "no pull request is recorded") {
		t.Fatalf("visible claim = %+v, want launching with the pull request wait", view)
	}
	issue := record.Issue{Key: "LEGION-208", Tree: "LEGION-208", Repo: "acme/widgets", Phase: phase.Implementing}
	row := mustOutboxRow(t, issue.Key, record.MergeForwardMessage{Role: claim.RoleReviewer, Step: record.MergeForwardLanded, Head: base, Landed: head, Base: "main", Phase: phase.Reviewing, PullRequest: 86}, time.Now())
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
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutPullRequest(ctx, tx, record.PullRequest{Issue: issue.Key, Repo: "acme/widgets", Number: 86, Branch: "legion/LEGION-208", HeadSHA: head, State: record.PullRequestOpen, Failing: []string{}})
	}); err != nil {
		t.Fatal(err)
	}
	if n := clock.fire(30 * time.Second); n != 1 {
		t.Fatalf("fired %d launch retries, want one", n)
	}
	machine.Wait()
	starts := rt.CallsOf("Spawn")
	if len(starts) != 1 || starts[0].Spec.ReviewHead != head || starts[0].Spec.ReviewBase != base {
		t.Fatalf("launches = %+v, want one at %s..%s", starts, base, head)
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
	const head = "1111111111111111111111111111111111111111"
	const base = "2222222222222222222222222222222222222222"
	_, sup, pool := runnerIn(t, phase.Implementing, "in_progress", &holderPublisher{}, quietLogger())
	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/repos/acme/widgets/pulls/86" {
			http.NotFound(w, r)
			return
		}
		fmt.Fprintf(w, `{"number":86,"head":{"sha":%q},"base":{"sha":%q}}`, head, base)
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
	rt := sup.deps.Runtime.(*fake.Runtime)
	ctx := context.Background()
	token := mustClaimToken(t, "LEGION-208", claim.RoleReviewer)
	machine, _, err := sup.Create(ctx, supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-208", Issue: "LEGION-208", Role: claim.RoleReviewer, State: supervise.StateQueued}, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := machine.Handle(ctx, supervise.RequestSpawn{Claim: token}); !errors.Is(err, supervise.ErrLaunchWaits) {
		t.Fatalf("first launch = %v, want wait for the pull request", err)
	}
	// The issue leaves the workflow: the suspension is held, as one of any launching claim is, and
	// the retry ends the wait in that suspension rather than a launch, even with the pull request
	// recorded by then.
	if err := machine.Handle(ctx, supervise.RequestSuspend{Claim: token, By: supervise.SuspendedByDaemon, Reason: "the issue left the workflow"}); !errors.Is(err, supervise.ErrSuspendHeld) {
		t.Fatalf("suspend the waiting reviewer = %v, want it held", err)
	}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutPullRequest(ctx, tx, record.PullRequest{Issue: "LEGION-208", Repo: "acme/widgets", Number: 86, Branch: "legion/LEGION-208", HeadSHA: head, State: record.PullRequestOpen, Failing: []string{}})
	}); err != nil {
		t.Fatal(err)
	}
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
