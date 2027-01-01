package daemon

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

type failedPodRig struct {
	t    *testing.T
	w    *workflowRuntime
	pool *store.Pool
	now  time.Time
}

func newFailedPodRig(t *testing.T) *failedPodRig {
	t.Helper()
	r := &failedPodRig{t: t, pool: isolatedOutboxPool(t), now: time.Now().UTC().Truncate(time.Microsecond)}
	r.w = &workflowRuntime{log: quietLogger(), pool: r.pool, records: record.NewStore(), limits: supervise.Limits{LaunchFailures: 3}}
	for _, role := range []claim.Role{claim.RoleArchitect, claim.RoleImplementer, claim.RoleTester} {
		if _, err := r.pool.Exec(t.Context(), `insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
			serving_generation, launch_failures, prompt_failures, prompt_retires, uncertain_streak, last_ready)
			values ($1, 'legion', 'LEGION-1', 'LEGION-1', $2, 1, '', '', 'queued', 1, 0, 0, 0, 0, $3)`,
			string(mustClaimToken(t, "LEGION-1", role)), string(role), r.now); err != nil {
			t.Fatalf("seed the %s of LEGION-1: %v", role, err)
		}
	}
	return r
}

func (r *failedPodRig) ready(role claim.Role) {
	r.t.Helper()
	r.now = r.now.Add(time.Minute)
	if _, err := r.pool.Exec(r.t.Context(), `update claims set last_ready = $1 where token = $2`, r.now, string(mustClaimToken(r.t, "LEGION-1", role))); err != nil {
		r.t.Fatal(err)
	}
}

func (r *failedPodRig) fails(f runtime.PodFailure) runtime.PodFailure {
	r.t.Helper()
	r.now = r.now.Add(time.Minute)
	f.Issue, f.Pod, f.At, f.Cause = "LEGION-1", "agents/legion-1", r.now, "timed out waiting for the pod"
	r.record(f)
	return f
}

func (r *failedPodRig) record(f runtime.PodFailure) {
	r.t.Helper()
	if err := store.Transact(r.t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error { return r.w.recordPodFailure(ctx, tx, f) }); err != nil {
		r.t.Fatalf("record %+v: %v", f, err)
	}
}

func (r *failedPodRig) startFails(role claim.Role) runtime.PodFailure {
	r.t.Helper()
	return r.fails(runtime.PodFailure{Claim: mustClaimToken(r.t, "LEGION-1", role), PodUID: "uid-stuck", Node: "node-7"})
}

func (r *failedPodRig) told(want int, when string) {
	r.t.Helper()
	if got := controllerNoticesOf(r.t, r.pool, "LEGION-1"); got != want {
		r.t.Fatalf("%s the controller was told %d times, want %d", when, got, want)
	}
}

func TestTheControllerIsToldOnceOfAPodThatCannotStart(t *testing.T) {
	t.Parallel()
	r := newFailedPodRig(t)
	for range 2 {
		for _, role := range []claim.Role{claim.RoleArchitect, claim.RoleImplementer, claim.RoleTester} {
			r.startFails(role)
		}
	}
	r.told(0, "after two failed starts of each of three agents")

	last := r.startFails(claim.RoleArchitect)
	r.told(1, "after the third failed start of one agent")
	r.record(last)
	r.startFails(claim.RoleImplementer)
	r.startFails(claim.RoleTester)
	for range 4 {
		r.startFails(claim.RoleArchitect)
	}
	r.told(1, "after a replay, the third failed start of the two others and four more")

	var reason, kind string
	if err := r.pool.QueryRow(t.Context(), `select payload->>'reason', payload->>'kind' from outbox where kind = $1`,
		string(record.OutboxKindControllerNotice)).Scan(&reason, &kind); err != nil {
		t.Fatal(err)
	}
	if kind != "worker-died" {
		t.Errorf("the notice has the kind %q, want worker-died", kind)
	}
	for _, want := range []string{"LEGION-1", "3 starts", "agents/legion-1", "uid-stuck", "node-7", "timed out waiting for the pod", "You may delete that pod"} {
		if !strings.Contains(reason, want) {
			t.Errorf("the notice %q does not say %q", reason, want)
		}
	}

	r.ready(claim.RoleTester)
	for range 2 {
		r.startFails(claim.RoleArchitect)
	}
	r.told(1, "after an agent was ready and two more starts failed")
	r.startFails(claim.RoleArchitect)
	r.told(2, "after an agent was ready and a third start failed")
}

func TestAFailedStartThatTheStoreRefusesIsCountedLater(t *testing.T) {
	t.Parallel()
	r := newFailedPodRig(t)
	var logs syncBuffer
	r.w.life, r.w.log = t.Context(), slog.New(slog.NewTextHandler(&logs, nil))
	failures := &podFailures{}
	failures.workflow.Store(r.w)
	fails := func(f runtime.PodFailure) error {
		r.now = r.now.Add(time.Minute)
		f.Issue, f.Pod, f.At, f.Cause = "LEGION-1", "agents/legion-1", r.now, "timed out waiting for the pod"
		return failures.failed(t.Context(), f)
	}
	r.startFails(claim.RoleTester)
	r.startFails(claim.RoleTester)
	if _, err := r.pool.Exec(t.Context(), `alter table processed_events rename to processed_events_away`); err != nil {
		t.Fatal(err)
	}
	if err := fails(runtime.PodFailure{PodUID: "uid-frozen", Frozen: true}); err == nil {
		t.Error("a frozen pod that the store refused counts as recorded, so the runtime would end it")
	}
	if err := fails(runtime.PodFailure{Claim: mustClaimToken(t, "LEGION-1", claim.RoleTester), PodUID: "uid-stuck"}); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the store to refuse the third failed start", func() bool {
		return strings.Contains(logs.String(), "could not record the failed start of an issue's pod")
	})
	r.told(0, "while the store refuses the third failed start")
	if _, err := r.pool.Exec(t.Context(), `alter table processed_events_away rename to processed_events`); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the notice of the third failed start", func() bool { return controllerNoticesOf(t, r.pool, "LEGION-1") == 1 })
}

func TestThreePodsThatFreezeWithinADayAreToldToTheController(t *testing.T) {
	t.Parallel()
	r := newFailedPodRig(t)
	freeze := func(n int) {
		r.fails(runtime.PodFailure{PodUID: fmt.Sprintf("uid-%d", n), Node: "node-7", Frozen: true})
	}
	freeze(1)
	freeze(1)
	freeze(1)
	r.told(0, "after one frozen pod that was told three times")
	r.ready(claim.RoleImplementer)
	freeze(2)
	r.now = r.now.Add(podFreezesCountFor)
	freeze(3)
	r.told(0, "after a third frozen pod more than a day after the two others")
	r.ready(claim.RoleImplementer)
	freeze(4)
	freeze(5)
	r.told(1, "after three frozen pods within a day, with an agent ready between them")
	freeze(5)
	r.ready(claim.RoleImplementer)
	freeze(5)
	freeze(6)
	freeze(7)
	r.told(1, "after an agent was ready, a replay of the last pod and two more frozen pods")
	freeze(8)
	r.told(2, "after an agent was ready and three more frozen pods")
}

func TestAPodFailureOfNoIssueOrBeforeTheWorkflowIsToldToNobody(t *testing.T) {
	t.Parallel()
	r := newFailedPodRig(t)
	for range 3 {
		r.now = r.now.Add(time.Minute)
		r.record(runtime.PodFailure{At: r.now, Pod: "agents/controller"})
	}
	if err := (&podFailures{}).failed(t.Context(), runtime.PodFailure{Issue: "LEGION-1", At: r.now}); err == nil {
		t.Error("a daemon without its workflow says that it recorded the failure")
	}
	if rows := outboxRows(t, r.pool); rows != 0 {
		t.Errorf("%d rows queued, want none", rows)
	}
}
