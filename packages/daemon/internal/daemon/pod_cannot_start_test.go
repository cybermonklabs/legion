package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type failedPodRig struct {
	t    *testing.T
	w    *workflowRuntime
	pool *store.Pool
	now  time.Time
	logs *syncBuffer
}

func newFailedPodRig(t *testing.T) *failedPodRig {
	t.Helper()
	r := &failedPodRig{t: t, pool: isolatedOutboxPool(t), now: time.Now().UTC().Truncate(time.Microsecond), logs: &syncBuffer{}}
	r.w = &workflowRuntime{log: slog.New(slog.NewJSONHandler(r.logs, nil)), life: t.Context(), pool: r.pool, records: record.NewStore(),
		limits: supervise.Limits{LaunchFailures: 3}}
	r.seedClaims("LEGION-1", "LEGION-1")
	return r
}

// seedClaims gives issue, in tree, a queued architect, implementer and tester that were ready at the rig's start.
func (r *failedPodRig) seedClaims(issue, tree string) {
	r.t.Helper()
	for _, role := range []claim.Role{claim.RoleArchitect, claim.RoleImplementer, claim.RoleTester} {
		if _, err := r.pool.Exec(r.t.Context(), `insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
			serving_generation, launch_failures, prompt_failures, prompt_retires, uncertain_streak, last_ready)
			values ($1, 'legion', $2, $3, $4, 1, '', '', 'queued', 1, 0, 0, 0, 0, $5)`,
			string(mustClaimToken(r.t, issue, role)), tree, issue, string(role), r.now); err != nil {
			r.t.Fatalf("seed the %s of %s: %v", role, issue, err)
		}
	}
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

// The warnings the daemon logs, once until an agent of the issue is ready again (podTroubleTold), when the architect
// of a root issue or the root's own pod cannot start. What the daemon cannot recover for a root goes to its log
// alone, and to no person or agent.
const (
	wantArchitectCannotStartLog = "workflow: the architect of a tree root cannot start; the daemon goes on trying and no agent is told"
	wantPodCannotStartLog       = "workflow: the pod of a tree root cannot start; no agent is told"
)

// cannotStartLogged answers, in their order, the text of each warning in logs that the architect of the root issue,
// or the root's own pod, cannot start: its message and each of its values.
func cannotStartLogged(t *testing.T, logs *syncBuffer, issue string) []string {
	t.Helper()
	var told []string
	for line := range strings.SplitSeq(logs.String(), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var entry map[string]any
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("decode the log line %q: %v", line, err)
		}
		msg, _ := entry["msg"].(string)
		if entry["level"] != "WARN" || entry["issue"] != issue || msg != wantArchitectCannotStartLog && msg != wantPodCannotStartLog {
			continue
		}
		text := []string{msg}
		for key, value := range entry {
			if key != "msg" && key != "level" && key != "time" {
				text = append(text, fmt.Sprintf("%s=%v", key, value))
			}
		}
		told = append(told, strings.Join(text, " "))
	}
	return told
}

// queuedOf counts the rows that would tell a person or an agent of issue that it cannot start: its worker-died notices,
// its controller notices and its Dispatch messages.
func queuedOf(t *testing.T, pool *store.Pool, issue string) int {
	t.Helper()
	var queued int
	if err := pool.QueryRow(context.Background(), `select count(*) from outbox where issue = $1
		and (kind in ($2, $3) or kind = $4 and payload->>'kind' = 'worker-died')`, issue,
		string(record.OutboxKindControllerNotice), string(record.OutboxKindDispatchMessage), string(record.OutboxKindNotice)).Scan(&queued); err != nil {
		t.Fatalf("count the rows queued for %s: %v", issue, err)
	}
	return queued
}

// notice answers the last warning that LEGION-1, a root whose pod is its architect's own, cannot start.
func (r *failedPodRig) notice() string {
	r.t.Helper()
	told := cannotStartLogged(r.t, r.logs, "LEGION-1")
	if len(told) == 0 {
		r.t.Fatal("the daemon logged no warning that LEGION-1 cannot start")
	}
	return told[len(told)-1]
}

func (r *failedPodRig) told(want int, when string) {
	r.t.Helper()
	if got := len(cannotStartLogged(r.t, r.logs, "LEGION-1")); got != want {
		r.t.Fatalf("%s the daemon logged %d warnings that LEGION-1 cannot start, want %d", when, got, want)
	}
	if got := queuedOf(r.t, r.pool, "LEGION-1"); got != 0 {
		r.t.Fatalf("%s %d rows that tell someone of LEGION-1 are queued, want none: what the daemon cannot recover for a root goes to its log alone", when, got)
	}
}

func TestTheDaemonWarnsOnceOfARootsPodThatCannotStart(t *testing.T) {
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

	notice := r.notice()
	for _, want := range []string{wantPodCannotStartLog, "LEGION-1", "3 starts", "agents/legion-1", "uid-stuck", "node-7", "timed out waiting for the pod",
		"A person may delete that pod", "ask a person in Dispatch"} {
		if !strings.Contains(notice, want) {
			t.Errorf("the warning %q does not say %q", notice, want)
		}
	}
	if strings.Contains(notice, "You need no order") {
		t.Errorf("the warning %q tells an agent to act without an order, want a person asked", notice)
	}

	r.ready(claim.RoleTester)
	for range 2 {
		r.startFails(claim.RoleArchitect)
	}
	r.told(1, "after an agent was ready and two more starts failed")
	r.startFails(claim.RoleArchitect)
	r.told(2, "after an agent was ready and a third start failed")
}

// The pod of a child issue is not its root architect's own, so what the daemon cannot recover there goes to the child's
// architect through the architect-notice path: one worker-died notice on the child, with the role of the agent whose
// start failed, the same count and the same once-only rule as a root's warning. Nothing is logged as a root's warning,
// and no controller notice or Dispatch message is queued.
func TestAChildsPodThatCannotStartTellsItsArchitectOnce(t *testing.T) {
	t.Parallel()
	r := newFailedPodRig(t)
	r.seedClaims("LEGION-2", "LEGION-1")
	fails := func() {
		t.Helper()
		r.now = r.now.Add(time.Minute)
		r.record(runtime.PodFailure{Issue: "LEGION-2", Claim: mustClaimToken(t, "LEGION-2", claim.RoleTester), Pod: "agents/legion-2",
			PodUID: "uid-stuck", Node: "node-7", At: r.now, Cause: "timed out waiting for the pod"})
	}
	told := func(want int, when string) []record.Notice {
		t.Helper()
		notices := noticesOfKind(t, r.pool, "LEGION-2", "worker-died")
		if len(notices) != want {
			t.Fatalf("%s LEGION-2 has %d worker-died notices, want %d", when, len(notices), want)
		}
		if queued := queuedOf(t, r.pool, "LEGION-2"); queued != want {
			t.Fatalf("%s %d rows tell someone of LEGION-2, want only its %d notices", when, queued, want)
		}
		if logged := cannotStartLogged(t, r.logs, "LEGION-2"); len(logged) != 0 {
			t.Fatalf("%s the daemon logged %q, want no warning: the child's architect hears of its pod", when, logged)
		}
		r.told(0, when)
		return notices
	}
	fails()
	fails()
	told(0, "after two failed starts")
	fails()
	notice := told(1, "after three failed starts")[0]
	if notice.Role != claim.RoleTester || !strings.Contains(notice.Reason, "The pod of LEGION-2 cannot start: 3 starts of the pod failed in a row") ||
		!strings.Contains(notice.Reason, "uid-stuck") || !strings.Contains(notice.Reason, "timed out waiting for the pod") ||
		!strings.Contains(notice.Reason, "ask a person in Dispatch") {
		t.Errorf("the notice is %+v, want the tester's failed pod of LEGION-2 with its last error and a person to ask", notice)
	}
	for range 4 {
		fails()
	}
	told(1, "after four more failed starts with no agent ready between")
}

// A tree root's architect that cannot start is the daemon's own to recover: the daemon warns once in its log and tells
// no agent, and warns again only once the architect was ready after the warning. The warning and the warning of the
// root's pod are one: after either, the other waits for an agent that was ready again.
func TestARootsArchitectThatCannotStartIsWarnedOfOnceUntilItIsReadyAgain(t *testing.T) {
	t.Parallel()
	r := newFailedPodRig(t)
	r.w.now = func() time.Time { return r.now }
	fails := func(ready time.Time, failures int) {
		t.Helper()
		c := supervise.Claim{Token: mustClaimToken(t, "LEGION-1", claim.RoleArchitect), Project: "legion", Tree: "LEGION-1", Issue: "LEGION-1",
			Role: claim.RoleArchitect, State: supervise.StateLaunching, Budgets: supervise.Budgets{LaunchFailures: failures},
			LastStartFailure: "the session could not be opened", LastReady: ready}
		if err := store.Transact(t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
			return r.w.tellRootArchitectCannotStart(ctx, tx, c)
		}); err != nil {
			t.Fatal(err)
		}
	}
	says := func(wanted ...string) {
		t.Helper()
		warning := r.notice()
		for _, want := range append(wanted, wantArchitectCannotStartLog, "LEGION-1", "the session could not be opened",
			string(mustClaimToken(t, "LEGION-1", claim.RoleArchitect))) {
			if !strings.Contains(warning, want) {
				t.Errorf("the warning %q does not say %q", warning, want)
			}
		}
	}
	ready := r.now
	fails(ready, 3)
	r.told(1, "after the architect could not start")
	says("its last 3 starts failed")
	fails(ready, 6)
	r.told(1, "after the architect failed again")
	for range 3 {
		r.startFails(claim.RoleTester)
	}
	r.told(1, "after the root's pod could not start either, with no agent ready since the warning")
	r.now = r.now.Add(time.Hour)
	fails(r.now, 1)
	r.told(2, "after the architect was ready and then could not start")
	says("its last start failed")
}

func TestAFailedStartThatTheStoreRefusesIsCountedLater(t *testing.T) {
	t.Parallel()
	r := newFailedPodRig(t)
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
		return strings.Contains(r.logs.String(), "could not record the failed start of an issue's pod")
	})
	r.told(0, "while the store refuses the third failed start")
	if _, err := r.pool.Exec(t.Context(), `alter table processed_events_away rename to processed_events`); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the warning of the third failed start", func() bool { return len(cannotStartLogged(t, r.logs, "LEGION-1")) == 1 })
	r.told(1, "after the store recorded the third failed start")
}

func TestThreePodsOfARootThatFreezeWithinADayAreWarnedOfOnce(t *testing.T) {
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
	if notice := r.notice(); !strings.Contains(notice, "3 pods of the issue stopped answering within a day") || !strings.Contains(notice, "uid-5") {
		t.Errorf("the warning is %q, want the three frozen pods and the last one", notice)
	}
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
