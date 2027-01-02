package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type failedPodRig struct {
	t        *testing.T
	w        *workflowRuntime
	failures *podFailures
	pool     *store.Pool
	now      time.Time
}

func newFailedPodRig(t *testing.T) *failedPodRig {
	t.Helper()
	r := &failedPodRig{t: t, failures: &podFailures{}, pool: isolatedOutboxPool(t), now: time.Now().UTC().Truncate(time.Microsecond)}
	r.w = &workflowRuntime{log: quietLogger(), life: t.Context(), pool: r.pool, records: record.NewStore(), projectID: "legion", limits: supervise.Limits{LaunchFailures: 3}}
	r.failures.workflow.Store(r.w)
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

func (r *failedPodRig) exec(sql string, args ...any) {
	r.t.Helper()
	if _, err := r.pool.Exec(r.t.Context(), sql, args...); err != nil {
		r.t.Fatalf("%s: %v", sql, err)
	}
}

func (r *failedPodRig) change(do func(context.Context, pgx.Tx) error) {
	r.t.Helper()
	if err := store.Transact(r.t.Context(), r.pool, do); err != nil {
		r.t.Fatal(err)
	}
}

func (r *failedPodRig) seedIssues() {
	r.t.Helper()
	r.exec(`insert into issues (key, project, tree, title, phase, generation, status, rank, last_dispatch_seq)
		values ('LEGION-1', 'LEGION', 'LEGION-1', 'a stopped pod', 'implementing', 1, 'in_progress', '1', 0),
			('LEGION-2', 'LEGION', 'LEGION-2', 'a healthy pod', 'implementing', 1, 'in_progress', '2', 0)`)
}

func (r *failedPodRig) ready(role claim.Role) {
	r.t.Helper()
	r.now = r.now.Add(time.Minute)
	r.exec(`update claims set last_ready = $1 where token = $2`, r.now, string(mustClaimToken(r.t, "LEGION-1", role)))
}

func (r *failedPodRig) finishesATurn(role claim.Role) {
	r.t.Helper()
	r.ready(role)
	r.now = r.now.Add(time.Minute)
	run, err := json.Marshal(supervise.SessionRun{TurnFinishedAt: r.now})
	if err != nil {
		r.t.Fatal(err)
	}
	r.exec(`update claims set session_run = $1 where token = $2`, string(run), string(mustClaimToken(r.t, "LEGION-1", role)))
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

func (r *failedPodRig) failedAnHourAgo() runtime.PodFailure {
	r.t.Helper()
	at := r.now.Add(-time.Hour)
	r.exec(`update claims set last_ready = $1`, at.Add(-time.Hour))
	return runtime.PodFailure{Issue: "LEGION-1", Claim: mustClaimToken(r.t, "LEGION-1", claim.RoleTester), WaitedIn: "uid-stuck", At: at}
}

func (r *failedPodRig) starts(role claim.Role) {
	r.t.Helper()
	c := supervise.Claim{Issue: "LEGION-1", Role: role, Token: mustClaimToken(r.t, "LEGION-1", role)}
	if err := r.w.podTriesStopped(r.t.Context(), c); err != nil {
		r.t.Fatalf("a start of the %s of LEGION-1 is held: %v", role, err)
	}
}

func (r *failedPodRig) countRow() (version string) {
	r.t.Helper()
	if err := r.pool.QueryRow(r.t.Context(), `select coalesce(max(xmin::text), '') from processed_events where source = $1 and event_id = 'LEGION-1'`,
		record.PodCountSinceSource).Scan(&version); err != nil {
		r.t.Fatal(err)
	}
	return version
}

func (r *failedPodRig) failsBeforeItsRecord(f runtime.PodFailure) (recordIt func()) {
	r.t.Helper()
	r.failures.recording.Lock()
	if err := r.failures.failed(r.t.Context(), f); err != nil {
		r.t.Fatal(err)
	}
	return func() {
		r.t.Helper()
		before := r.countRow()
		r.failures.recording.Unlock()
		testwait.Eventually(r.t, "the record of the failed start", func() bool { return r.countRow() != before })
	}
}

func (r *failedPodRig) overlap(first func(context.Context, pgx.Tx) error, second func() error) {
	r.t.Helper()
	over := make(chan error, 1)
	r.change(func(ctx context.Context, tx pgx.Tx) error {
		var holder int32
		if err := first(ctx, tx); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `select pg_backend_pid()`).Scan(&holder); err != nil {
			return err
		}
		go func() { over <- second() }()
		testwait.Eventually(r.t, "the second transaction to wait for the first", func() bool {
			var waits bool
			err := r.pool.QueryRow(r.t.Context(), `select exists (select 1 from pg_stat_activity where $1 = any(pg_blocking_pids(pid)))`, holder).Scan(&waits)
			return err == nil && waits
		})
		return nil
	})
	if err := <-over; err != nil {
		r.t.Fatal(err)
	}
	r.failures.recording.Lock()
	defer r.failures.recording.Unlock()
}

func (r *failedPodRig) startFails(role claim.Role) runtime.PodFailure {
	return r.startFailsIn("uid-stuck", role)
}

func (r *failedPodRig) startFailsIn(pod string, role claim.Role) runtime.PodFailure {
	r.t.Helper()
	return r.fails(runtime.PodFailure{Claim: mustClaimToken(r.t, "LEGION-1", role), PodUID: pod, WaitedIn: pod, Node: "node-7"})
}

func (r *failedPodRig) freezes(pod string) runtime.PodFailure {
	r.t.Helper()
	return r.fails(runtime.PodFailure{PodUID: pod, Node: "node-7", Frozen: true, Created: r.now})
}

func (r *failedPodRig) updateFails() {
	r.t.Helper()
	r.fails(runtime.PodFailure{Claim: mustClaimToken(r.t, "LEGION-1", claim.RoleTester), PodUID: "uid-old", Node: "node-7", Update: true})
}

func (r *failedPodRig) notice() string {
	r.t.Helper()
	var reason, kind string
	if err := r.pool.QueryRow(r.t.Context(), `select payload->>'reason', payload->>'kind' from outbox where kind = $1
		order by id desc limit 1`, string(record.OutboxKindControllerNotice)).Scan(&reason, &kind); err != nil {
		r.t.Fatal(err)
	}
	if kind != "worker-died" {
		r.t.Errorf("the notice has the kind %q, want worker-died", kind)
	}
	return reason
}

type letsLaunch struct{ supervise.Store }

func (letsLaunch) CheckLaunch(context.Context, supervise.Claim) error { return nil }

func (r *failedPodRig) stopped(issue string) bool {
	r.t.Helper()
	return r.roleStopped(issue, claim.RoleTester)
}

func (r *failedPodRig) roleStopped(issue string, role claim.Role) bool {
	r.t.Helper()
	w := &workflowRuntime{log: quietLogger(), pool: r.pool, records: record.NewStore(), limits: r.w.limits}
	c := supervise.Claim{Issue: issue, Role: role, Token: mustClaimToken(r.t, issue, role)}
	launch := launchGatedStore{Store: letsLaunch{}, release: &projectRelease{}, podTries: w.podTriesStopped}.CheckLaunch(r.t.Context(), c)
	task := w.checkProcessStart(r.t.Context(), c)
	if launch == nil {
		if errors.Is(task, errPodTriesStopped) {
			r.t.Fatalf("the task start of %s on %s is held but its legacy start is admitted", role, issue)
		}
		return false
	}
	for _, err := range []error{launch, task} {
		if !errors.Is(err, errPodTriesStopped) || !errors.Is(err, supervise.ErrLaunchWaits) {
			r.t.Fatalf("a start of %s answered %v, want it held because its pod failed too often", issue, err)
		}
	}
	return true
}

func (r *failedPodRig) want(told int, stopped bool, when string) {
	r.t.Helper()
	r.told(told, when)
	if got := r.stopped("LEGION-1"); got != stopped {
		r.t.Fatalf("%s the starts of LEGION-1 are stopped: %t, want %t", when, got, stopped)
	}
}

func (r *failedPodRig) told(want int, when string) {
	r.t.Helper()
	if got := controllerNoticesOf(r.t, r.pool, "LEGION-1"); got != want {
		r.t.Fatalf("%s the controller was told %d times, want %d", when, got, want)
	}
}

func TestThreeFailuresOfAPodInARowStopItsIssueAndTellTheController(t *testing.T) {
	t.Parallel()
	const architect, implementer, tester = claim.RoleArchitect, claim.RoleImplementer, claim.RoleTester
	for _, tc := range []struct {
		name  string
		fails func(*failedPodRig)
		stops bool
	}{
		{"three failed starts of one agent", func(r *failedPodRig) { r.startFails(tester); r.startFails(tester); r.startFails(tester) }, true},
		{"two failed starts of each of three agents", func(r *failedPodRig) {
			for range 2 {
				r.startFails(architect)
				r.startFails(implementer)
				r.startFails(tester)
			}
		}, false},
		{"a failed start, a pod that froze before a turn ended, and a failed start", func(r *failedPodRig) {
			r.startFailsIn("uid-1", tester)
			r.freezes("uid-2")
			r.startFailsIn("uid-3", tester)
		}, true},
		{"three pods that froze before a turn ended, each with a ready agent", func(r *failedPodRig) {
			r.freezes("uid-1")
			r.ready(tester)
			r.freezes("uid-2")
			r.ready(tester)
			r.freezes("uid-3")
		}, true},
		{"one frozen pod that is told three times", func(r *failedPodRig) {
			f := r.freezes("uid-1")
			f.At = f.At.Add(time.Minute)
			r.record(f)
			f.At = f.At.Add(time.Minute)
			r.record(f)
		}, false},
		{"one failed start that is told three times", func(r *failedPodRig) {
			f := r.startFails(tester)
			r.record(f)
			r.record(f)
		}, false},
		{"two failed starts in a pod that froze too", func(r *failedPodRig) {
			r.startFailsIn("uid-1", tester)
			r.freezes("uid-1")
			r.startFailsIn("uid-1", tester)
		}, false},
		{"two failed starts of one agent, and a pod that froze while only another agent waited in it", func(r *failedPodRig) {
			r.startFailsIn("uid-1", architect)
			r.startFailsIn("uid-2", architect)
			r.startFailsIn("uid-3", tester)
			r.freezes("uid-3")
		}, true},
		{"two failed starts of one agent, the second in a pod that froze while another agent waited in it too", func(r *failedPodRig) {
			r.startFailsIn("uid-1", architect)
			r.startFailsIn("uid-2", architect)
			r.startFailsIn("uid-2", tester)
			r.freezes("uid-2")
		}, false},
		{"a finished turn between the second and the third failed start", func(r *failedPodRig) {
			r.startFails(tester)
			r.startFails(tester)
			r.finishesATurn(implementer)
			r.startFails(tester)
			r.startFails(tester)
		}, false},
		{"three failed starts after a finished turn", func(r *failedPodRig) {
			r.startFails(tester)
			r.startFails(tester)
			r.finishesATurn(implementer)
			r.startFails(tester)
			r.startFails(tester)
			r.startFails(tester)
		}, true},
		{"two failed starts after a pod that froze after a finished turn", func(r *failedPodRig) {
			made := r.now
			r.finishesATurn(implementer)
			r.fails(runtime.PodFailure{PodUID: "uid-1", Frozen: true, Created: made})
			r.startFails(tester)
			r.startFails(tester)
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newFailedPodRig(t)
			tc.fails(r)
			told := 0
			if tc.stops {
				told = 1
			}
			for _, role := range []claim.Role{architect, implementer} {
				if held := r.roleStopped("LEGION-1", role); held != tc.stops {
					t.Errorf("after %s the %s is held: %t, want %t", tc.name, role, held, tc.stops)
				}
			}
			r.want(told, tc.stops, "after "+tc.name)
		})
	}
}

func TestTheNoticeOfAStoppedPodNamesWhatFailedAndTheCommandThatLetsItGoOn(t *testing.T) {
	t.Parallel()
	r := newFailedPodRig(t)
	for range 3 {
		r.startFails(claim.RoleTester)
	}
	notice := r.notice()
	for _, want := range []string{"LEGION-1", "3 times in a row", "agents/legion-1", "uid-stuck", "node-7", "timed out waiting for the pod",
		"`legion controller delete-pod --issue LEGION-1 --reason <why>`", "`legion controller retry --issue LEGION-1`", "`legion controller retry --all`"} {
		if !strings.Contains(notice, want) {
			t.Errorf("the notice %q does not say %q", notice, want)
		}
	}
	for range 4 {
		r.startFails(claim.RoleTester)
		r.startFails(claim.RoleArchitect)
	}
	r.want(1, true, "after eight more failures of the stopped issue")
}

type startsTheCountOver func(context.Context, pgx.Tx, *failedPodRig) error

func somebodyRetries(ctx context.Context, tx pgx.Tx, _ *failedPodRig) error {
	_, err := record.LetPodTriesGoOn(ctx, tx, "LEGION", "LEGION-1")
	return err
}

func aPersonStops(ctx context.Context, tx pgx.Tx, r *failedPodRig) error {
	_, err := r.w.records.MarkStoppedBy(ctx, tx, []string{"LEGION-1"}, "LEGION-1", "")
	return err
}

func leavesTheWorkflow(ctx context.Context, tx pgx.Tx, _ *failedPodRig) error {
	return record.ForgetPodFailures(ctx, tx, "LEGION-1")
}

var waysTheCountStartsOver = map[string]startsTheCountOver{
	"somebody retries the issue":    somebodyRetries,
	"a person stops the issue":      aPersonStops,
	"the issue leaves the workflow": leavesTheWorkflow,
}

func (r *failedPodRig) startsOver(startOver startsTheCountOver) {
	r.t.Helper()
	r.change(func(ctx context.Context, tx pgx.Tx) error { return startOver(ctx, tx, r) })
}

var waysAStoppedPodGoesOn = []struct {
	name string
	ends func(*failedPodRig)
}{
	{"somebody retries the issue", func(r *failedPodRig) { r.startsOver(somebodyRetries) }},
	{"an agent of the issue was ready", func(r *failedPodRig) { r.ready(claim.RoleArchitect) }},
	{"a person stops the issue", func(r *failedPodRig) { r.startsOver(aPersonStops) }},
}

func TestAStoppedPodGoesOnWhenSomebodyLetsItOrAnAgentIsReady(t *testing.T) {
	t.Parallel()
	for _, tc := range waysAStoppedPodGoesOn {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newFailedPodRig(t)
			r.seedIssues()
			for range 3 {
				r.startFails(claim.RoleTester)
			}
			r.want(1, true, "after three failed starts")
			if r.stopped("LEGION-2") {
				t.Fatal("the starts of LEGION-2 are stopped too")
			}
			r.startFails(claim.RoleImplementer)
			r.startFails(claim.RoleTester)
			r.want(1, true, "after two late failed starts")

			tc.ends(r)

			r.want(1, false, "once "+tc.name)
			r.startFails(claim.RoleTester)
			r.startFails(claim.RoleTester)
			r.want(1, false, "after two more failed starts")
			r.startFails(claim.RoleTester)
			r.want(2, true, "after a third more failed start")
		})
	}
}

func TestAFailureFromBeforeTheIssueWentOnIsNotInTheNewCountHoweverLateItsRecordComes(t *testing.T) {
	t.Parallel()
	for _, tc := range waysAStoppedPodGoesOn {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newFailedPodRig(t)
			r.seedIssues()
			r.now = r.now.Add(-time.Hour)
			r.exec(`update claims set last_ready = $1`, r.now)
			r.starts(claim.RoleTester)
			for range 3 {
				r.startFails(claim.RoleTester)
			}
			r.want(1, true, "after three failed starts")
			recordLate := r.failsBeforeItsRecord(runtime.PodFailure{Issue: "LEGION-1", Claim: mustClaimToken(t, "LEGION-1", claim.RoleTester),
				WaitedIn: "uid-stuck", At: r.now.Add(time.Second)})

			tc.ends(r)

			r.now = time.Now().UTC().Truncate(time.Microsecond)
			r.startFails(claim.RoleTester)
			recordLate()
			r.startFails(claim.RoleTester)
			r.want(1, false, "after two new failed starts, and between them the record of one from before")
			r.startFails(claim.RoleTester)
			r.want(2, true, "after a third new failed start")
		})
	}
}

func TestAFailureFromBeforeTheIssueStoppedDoesNotCountAlsoWhenNoOtherWasRecorded(t *testing.T) {
	t.Parallel()
	for name, leaves := range map[string]startsTheCountOver{
		"a person stops the issue":      aPersonStops,
		"the issue leaves the workflow": leavesTheWorkflow,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newFailedPodRig(t)
			r.seedIssues()
			r.starts(claim.RoleTester)
			recordLate := r.failsBeforeItsRecord(r.failedAnHourAgo())
			r.startsOver(leaves)
			r.startFails(claim.RoleTester)
			recordLate()
			r.startFails(claim.RoleTester)
			r.want(0, false, "after two new failed starts, and between them the record of one from before")
			r.startFails(claim.RoleTester)
			r.want(1, true, "after a third new failed start")
		})
	}
}

func TestAFailureWhoseRecordOverlapsARetryIsNotInTheNewCount(t *testing.T) {
	t.Parallel()
	for name, recordFirst := range map[string]bool{"the record began first": true, "the retry began first": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newFailedPodRig(t)
			r.seedIssues()
			late := r.failedAnHourAgo()
			r.now = late.At.Add(-10 * time.Minute)
			r.starts(claim.RoleTester)
			for range 3 {
				r.startFails(claim.RoleTester)
			}
			r.want(1, true, "after three failed starts")
			retry := func(ctx context.Context, tx pgx.Tx) error { return somebodyRetries(ctx, tx, r) }
			if recordFirst {
				r.overlap(func(ctx context.Context, tx pgx.Tx) error { return r.w.recordPodFailure(ctx, tx, late) },
					func() error { return store.Transact(t.Context(), r.pool, retry) })
			} else {
				r.overlap(retry, func() error { return r.failures.failed(t.Context(), late) })
			}
			r.want(1, false, "after the retry")
			r.now = time.Now().UTC().Truncate(time.Microsecond)
			r.startFails(claim.RoleTester)
			r.startFails(claim.RoleTester)
			r.want(1, false, "after two new failed starts")
			r.startFails(claim.RoleTester)
			r.want(2, true, "after a third new failed start")
		})
	}
}

func (r *failedPodRig) stopsAndStartsOver(startOver startsTheCountOver, beside func(ctx context.Context, tx pgx.Tx) error) {
	r.t.Helper()
	r.seedIssues()
	r.starts(claim.RoleImplementer)
	for range 3 {
		r.startFails(claim.RoleTester)
	}
	r.want(1, true, "after three failed starts")
	r.change(func(ctx context.Context, tx pgx.Tx) error {
		if err := beside(ctx, tx); err != nil {
			return err
		}
		return startOver(ctx, tx, r)
	})
}

func (r *failedPodRig) wantOnlyThreeNewFailuresToStop(role claim.Role) {
	r.t.Helper()
	r.startFails(role)
	r.startFails(role)
	r.want(1, false, "after one failed start from before the count started over, and two new ones")
	r.startFails(role)
	r.want(2, true, "after a third new failed start")
}

func TestAStartThatFailsWhileTheCountStartsOverIsNotInTheNewCountThoughItsAgentStartsAgainBeforeItsRecord(t *testing.T) {
	t.Parallel()
	for name, startOver := range waysTheCountStartsOver {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newFailedPodRig(t)
			late := runtime.PodFailure{Issue: "LEGION-1", Claim: mustClaimToken(t, "LEGION-1", claim.RoleImplementer), WaitedIn: "uid-stuck"}
			var recordLate func()
			r.stopsAndStartsOver(startOver, func(ctx context.Context, tx pgx.Tx) error {
				if err := tx.QueryRow(ctx, `select now() + interval '1 millisecond'`).Scan(&late.At); err != nil {
					return err
				}
				recordLate = r.failsBeforeItsRecord(late)
				return nil
			})
			r.starts(claim.RoleImplementer)
			recordLate()
			r.wantOnlyThreeNewFailuresToStop(claim.RoleImplementer)
		})
	}
}

func TestAStartFromBeforeTheCountStartedOverIsNotInTheNewCountThoughItFailsLater(t *testing.T) {
	t.Parallel()
	for name, startOver := range waysTheCountStartsOver {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newFailedPodRig(t)
			late := runtime.PodFailure{Issue: "LEGION-1", Claim: mustClaimToken(t, "LEGION-1", claim.RoleImplementer), WaitedIn: "uid-stuck"}
			r.stopsAndStartsOver(startOver, func(ctx context.Context, tx pgx.Tx) error {
				return tx.QueryRow(ctx, `select now() + interval '1 hour'`).Scan(&late.At)
			})
			r.failsBeforeItsRecord(late)()
			r.wantOnlyThreeNewFailuresToStop(claim.RoleImplementer)
		})
	}
}

func TestThreeFailuresFromAfterTheCountStartedOverStopTheIssueWhateverTheClockOfPostgreSQLSays(t *testing.T) {
	t.Parallel()
	for name, startOver := range waysTheCountStartsOver {
		for what, freezes := range map[string]int{"three failed starts": 0, "a pod from before that freezes now, and two failed starts": 1} {
			t.Run(name+", and then "+what, func(t *testing.T) {
				t.Parallel()
				r := newFailedPodRig(t)
				made := r.now
				r.exec(`create schema ahead`)
				r.exec(`create function ahead.now() returns timestamptz language sql stable as $$ select pg_catalog.now() + interval '1 hour' $$`)
				r.stopsAndStartsOver(startOver, func(ctx context.Context, tx pgx.Tx) error {
					if _, err := tx.Exec(ctx, `select set_config('search_path', 'ahead, pg_catalog, ' || current_setting('search_path'), true)`); err != nil {
						return err
					}
					var ahead bool
					if err := tx.QueryRow(ctx, `select now() > clock_timestamp() + interval '50 minutes'`).Scan(&ahead); err != nil {
						return err
					}
					if !ahead {
						return errors.New("the clock of the transaction that starts the count over is not ahead")
					}
					return nil
				})
				r.now = time.Now().UTC().Truncate(time.Microsecond)
				for range freezes {
					if err := r.failures.failed(t.Context(), runtime.PodFailure{Issue: "LEGION-1", PodUID: "uid-old", Frozen: true, Created: made, At: r.now}); err != nil {
						t.Fatal(err)
					}
				}
				for range 3 - freezes {
					r.want(1, false, "before the third new failure")
					r.starts(claim.RoleTester)
					r.now = r.now.Add(time.Second)
					r.failsBeforeItsRecord(runtime.PodFailure{Issue: "LEGION-1", Claim: mustClaimToken(t, "LEGION-1", claim.RoleTester), WaitedIn: "uid-new", At: r.now})()
				}
				r.want(2, true, "after three new failures")
			})
		}
	}
}

func TestAFailureFromBeforeAnAgentWasReadyAgainIsNotInTheNewCount(t *testing.T) {
	t.Parallel()
	r := newFailedPodRig(t)
	for range 3 {
		r.startFails(claim.RoleTester)
	}
	late := runtime.PodFailure{Issue: "LEGION-1", Claim: mustClaimToken(t, "LEGION-1", claim.RoleImplementer), WaitedIn: "uid-stuck", At: r.now.Add(time.Second)}
	r.ready(claim.RoleArchitect)
	r.record(late)
	r.startFails(claim.RoleImplementer)
	r.startFails(claim.RoleImplementer)
	r.want(1, false, "after one late failure and two new ones")
	r.startFails(claim.RoleImplementer)
	r.want(2, true, "after a third new failure")
}

func TestTheControllerGetsOnlyThePodNoticeWhenTheRootArchitectCannotStartThere(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newFailedPodRig(t)
	r.w.limits.LaunchFailures = 1
	const issue = "LEGION-1"
	noticeTree(t, r.pool, r.w.records, false)
	st := outboxTreeStore(t, r.pool, issue)
	st.PublishArchitectFailures(r.w.limits.LaunchFailures, r.w.queueArchitectFailure)
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.deps.Limits.LaunchFailures = r.w.limits.LaunchFailures
	sup.deps.Timeouts.Probe = time.Hour
	onTheClaimsStore(sup, st, false)
	token := mustClaimToken(t, issue, claim.RoleArchitect)
	c, found, err := st.ReadClaim(ctx, token)
	if err != nil || !found {
		t.Fatalf("read the root architect: found %t, err %v", found, err)
	}
	if _, err := sup.restore(ctx, []supervise.Claim{c}); err != nil {
		t.Fatal(err)
	}
	m, ok := sup.Machine(token)
	if !ok {
		t.Fatal("the supervisor did not restore the architect")
	}
	rt.ScriptSpawn(fake.SpawnResult{Err: fmt.Errorf("%w: timed out waiting for the pod", runtime.ErrPodFailed)})
	if err := m.Handle(ctx, supervise.RequestSpawn{Claim: token}); err != nil {
		t.Fatalf("the failed pod start should leave the architect waiting: %v", err)
	}
	if got := m.Claim().Budgets.LaunchFailures; got != 0 {
		t.Fatalf("the pod failure charged %d failed architect starts, want zero", got)
	}
	r.told(0, "before the pod's failure is recorded")
	r.startFails(claim.RoleArchitect)
	r.told(1, "at the pod limit")
	if reason := r.notice(); !strings.Contains(reason, "The pod of LEGION-1 failed") {
		t.Fatalf("the only controller notice says %q, want the failed pod notice", reason)
	}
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

func TestThreePodsThatFreezeWithinADayAreToldAndStopNothing(t *testing.T) {
	t.Parallel()
	r := newFailedPodRig(t)
	freeze := func(n int) {
		r.freezes(fmt.Sprintf("uid-%d", n))
		r.finishesATurn(claim.RoleImplementer)
	}
	freeze(1)
	freeze(2)
	r.now = r.now.Add(podFreezesCountFor)
	freeze(3)
	r.want(0, false, "after a third frozen pod more than a day after the two others")
	freeze(4)
	freeze(5)
	r.want(1, false, "after three frozen pods within a day, with a finished turn between them")
	if notice := r.notice(); !strings.Contains(notice, "3 pods of LEGION-1 stopped answering within a day") || strings.Contains(notice, "legion controller ") {
		t.Errorf("the notice is %q, want the three frozen pods and no command, because nothing is stopped", notice)
	}
	freeze(5)
	freeze(6)
	freeze(7)
	r.want(1, false, "after a replay of the last pod and two more frozen pods")
	freeze(8)
	r.want(2, false, "after three more frozen pods")
}

func TestAFreezeNoticeSurvivesAVacancyRestartAndReplay(t *testing.T) {
	t.Parallel()
	r := newFailedPodRig(t)
	r.seedIssues()
	listener := newControllerRoleListener()
	server := httptest.NewServer(listener)
	t.Cleanup(server.Close)
	clock := r.now.Add(time.Hour)
	now := func() time.Time { return r.now }
	r.w.now = now
	newOutbox := func() *outbox {
		return &outbox{pool: r.pool, project: "legion", dispatchProject: "LEGION", records: record.NewStore(), log: quietLogger(),
			notices: notify.New(server.URL, ""), now: func() time.Time { return clock }, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: now}
	}
	runner := newOutbox()
	deliver := func(want int) []controllerRolePublish {
		t.Helper()
		clock = clock.Add(fault.BackoffMost + time.Second)
		if err := runner.RunOnce(t.Context()); err != nil {
			t.Fatal(err)
		}
		got := listener.publishes()
		if len(got) != want {
			t.Fatalf("delivered %d controller notices, want %d: %+v", len(got), want, got)
		}
		return got
	}
	freezeAfterTurn := func(uid string) runtime.PodFailure {
		t.Helper()
		made := r.now
		r.finishesATurn(claim.RoleImplementer)
		return r.fails(runtime.PodFailure{PodUID: uid, Node: "node-7", Frozen: true, Created: made})
	}
	freezeAfterTurn("uid-1")
	freezeAfterTurn("uid-2")
	r.want(0, false, "after two episodes")
	deliver(0)
	last := freezeAfterTurn("uid-3")
	deliver(0)
	if got := outboxRows(t, r.pool); got != 1 {
		t.Fatalf("the controller is vacant and %d notices are held, want one", got)
	}

	r.w = &workflowRuntime{log: quietLogger(), pool: r.pool, records: record.NewStore(), limits: r.w.limits, now: now}
	runner = newOutbox()
	r.record(last)
	listener.answer("ses_replaced_controller", notify.StateLive)
	registerProjectControllerAs(t, r.pool.Config().ConnString(), "legion", "ses_new_controller")
	deliver(0)
	listener.answer("ses_new_controller", notify.StateLive)
	published := deliver(1)[0]
	if published.Topic != controllerRoleTopic || published.DedupeKey == "" || published.Payload == nil {
		t.Fatalf("delivered %+v, want the persisted notice sent to the live controller role", published)
	}
	var payload struct{ Reason string }
	if err := json.Unmarshal([]byte(*published.Payload), &payload); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"3 pods of LEGION-1", "agents/legion-1", "uid-3", "node-7", "timed out waiting for the pod"} {
		if !strings.Contains(payload.Reason, want) {
			t.Errorf("delivered reason %q lacks %q", payload.Reason, want)
		}
	}
	r.record(last)
	r.freezes("uid-4")
	deliver(1)
	for _, uid := range []string{"uid-5", "uid-6", "uid-7"} {
		freezeAfterTurn(uid)
	}
	again := deliver(2)[1]
	if again.DedupeKey == published.DedupeKey || again.Topic != controllerRoleTopic {
		t.Errorf("the next interval delivered %+v, want a new notice to the controller", again)
	}
}

func TestAnUpdateWhoseOldPodDoesNotGoIsToldOnceAndStopsNothing(t *testing.T) {
	t.Parallel()
	r := newFailedPodRig(t)
	r.startFails(claim.RoleTester)
	r.updateFails()
	r.updateFails()
	r.want(0, false, "after one failed start and two failed tries of an update")
	r.updateFails()
	r.want(1, false, "when the third failed update reaches the notice threshold")
	for range 4 {
		r.updateFails()
	}
	r.want(1, false, "after seven failed tries of an update")
	if notice := r.notice(); !strings.Contains(notice, "update of the pod of LEGION-1 failed 3 times in a row") || !strings.Contains(notice, "uid-old") {
		t.Errorf("the notice is %q, want the update and its old pod", notice)
	}
	if notice := r.notice(); !strings.Contains(notice, "You may delete that pod, retire the node") {
		t.Errorf("the update notice is %q, want the manual instruction to delete the old pod", notice)
	}
	r.startFails(claim.RoleTester)
	r.startFails(claim.RoleTester)
	r.want(2, true, "after the third failed start, although the controller heard of the update")
}

func TestTheUpdateNoticeLeavesTheNextReplacementDue(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, leftByTheEarlierRelease(claim.RoleImplementer, true))
	w := podUpdateWorkflow(rig.pool, rig.records, rig.clock, rig.log)
	w.now = rig.clock.Now
	const limit = 3
	w.limits = supervise.Limits{LaunchFailures: limit}
	rig.rt.FailReplacePod(errWaitedOut)
	for attempt := 1; attempt <= limit; attempt++ {
		rig.awaitReplacement(attempt, "while the old pod remains")
		rig.clock.advance(time.Second)
		f := runtime.PodFailure{
			Issue: podUpdateIssue, PodUID: podUpdatePod, Pod: "agents/pod-update",
			At: rig.clock.Now(), Update: true, Cause: "the old pod did not go",
		}
		if err := store.Transact(rig.ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
			return w.recordPodFailure(ctx, tx, f)
		}); err != nil {
			t.Fatal(err)
		}
		want := 0
		if attempt == limit {
			want = 1
		}
		if got := controllerNoticesOf(t, rig.pool, podUpdateIssue); got != want {
			t.Fatalf("after %d failed updates, got %d notices, want %d", attempt, got, want)
		}
	}
	c := rig.claimOf(claim.RoleImplementer)
	if err := w.podTriesStopped(rig.ctx, c); err != nil {
		t.Fatalf("the planned update count held the issue's starts: %v", err)
	}

	rig.rt.FailReplacePod(nil)
	testwait.WithinPolling(t, 10*time.Second, 10*time.Millisecond, "the next replacement after the controller was told of the failures", func() bool {
		rig.tick()
		return len(rig.replacements()) >= limit+1
	})
	calls := rig.replacements()
	if len(calls) != limit+1 {
		t.Fatalf("made %d replacement attempts, want exactly %d", len(calls), limit+1)
	}
	retried := calls[limit].Pod.Locator
	if retried == nil || retried.Sandbox == nil || retried.Sandbox.PodUID != podUpdatePod {
		t.Fatalf("the next replacement targeted %+v, want the same old pod %s", retried, podUpdatePod)
	}
	rig.awaitClaim(claim.RoleImplementer, "its round to end after the update retry", func(c supervise.Claim) bool {
		return c.UpdateRound == ""
	})
	if got := controllerNoticesOf(t, rig.pool, podUpdateIssue); got != 1 {
		t.Fatalf("after the successful retry the controller has %d notices, want one", got)
	}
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

func TestAnIssuePodWaitingForCapacityTellsTheControllerOnce(t *testing.T) {
	t.Parallel()
	const issue, role = "LEGION-1", claim.RoleImplementer
	rig := newFailedPodRig(t)
	rig.seedIssues()
	ctx := t.Context()
	st := outboxTreeStore(t, rig.pool, issue)
	token := mustClaimToken(t, issue, role)
	name := sandbox.SandboxName(token)
	cluster := newIssueSandboxAPI()
	created := make(chan string, 1)
	cluster.onPodReady = func(pod, uid string, _ map[string]string) {
		if pod == name {
			select {
			case created <- uid:
			default:
			}
		}
	}
	cluster.run(t)
	api := cluster.serve(t)
	life, cancel := context.WithCancel(ctx)
	t.Cleanup(cancel)
	opts := issueSandboxOptions(t, st, quietLogger())
	opts.BootTimeout = 5 * time.Second
	opts.PodFailed = rig.failures.failed
	pods, err := sandbox.New(life, sandboxRESTConfig(api), opts)
	if err != nil {
		t.Fatal(err)
	}
	prompt := filepath.Join(t.TempDir(), "role.md")
	writeRoleFile(t, prompt, "Implement the task.")
	clock := &heldClock{}
	deps := supervise.Deps{
		Runtime: pods, Conns: fake.NewConns(), Store: st, Specs: issueLaunchSpecs{prompt: prompt}, Clock: clock, Log: quietLogger(),
		Limits:         supervise.Limits{LaunchFailures: 3, PromptFailures: 2, PromptRetires: 2},
		Timeouts:       supervise.Timeouts{Boot: opts.BootTimeout, RegistrationIntervals: 3, RPC: time.Second, Probe: time.Second, Stop: time.Second, LaunchBackoff: time.Millisecond},
		PluginContract: 24,
		RefreshGate:    supervise.NewRefreshGate(0),
	}
	c, found, err := st.ReadClaim(ctx, token)
	if err != nil || !found {
		t.Fatalf("read the implementer's claim: found=%t, %v", found, err)
	}
	m, err := supervise.NewMachine(life, deps, c)
	if err != nil {
		t.Fatal(err)
	}
	start := supervise.RequestSpawn{Claim: token}
	first := make(chan error, 1)
	go func() { first <- m.Handle(ctx, start) }()
	uid := testwait.Receive(t, "creation of the issue pod", created)
	setCapacityWait(t, cluster, pods, name, true)

	wantWait := func() {
		t.Helper()
		c, found, readErr := st.ReadClaim(ctx, token)
		if readErr != nil || !found || c.Budgets != (supervise.Budgets{}) || c.State != supervise.StateLaunching {
			t.Fatalf("persisted claim after the wait: state=%s budgets=%+v found=%t err=%v", c.State, c.Budgets, found, readErr)
		}
		if got := cluster.podUIDOf(name); got != uid || cluster.mode(name) != "Running" {
			t.Fatalf("capacity wait left pod %q and Sandbox mode %q, want original pod %q and Running", got, cluster.mode(name), uid)
		}
	}
	if err := testwait.Receive(t, "the first launch to wait for capacity", first); !errors.Is(err, supervise.ErrLaunchWaits) ||
		errors.Is(err, runtime.ErrPodFailed) || !strings.Contains(err.Error(), "Insufficient cpu") {
		t.Fatalf("start = %v, want an uncharged wait for scheduler capacity", err)
	}
	wantWait()
	retry := func() {
		t.Helper()
		if fired := clock.fireKind(supervise.TimerRelaunch); fired != 1 {
			t.Fatalf("fired %d relaunch timers, want one", fired)
		}
		if armed := clock.liveOfKind(supervise.TimerRelaunch); armed != 1 {
			t.Fatalf("the capacity retry armed %d more relaunch timers, want one", armed)
		}
		wantWait()
	}
	retry()
	retry()
	if got := controllerNoticeRows(t, rig.pool); got != 1 {
		t.Fatalf("after repeated capacity waits the controller has %d notices, want one", got)
	}
	listener := newControllerRoleListener()
	server := httptest.NewServer(listener)
	t.Cleanup(server.Close)
	const controller = "ses_capacity_controller"
	registerProjectControllerAs(t, rig.pool.Config().ConnString(), "legion", controller)
	listener.answer(controller, notify.StateLive)
	runner := &outbox{pool: rig.pool, project: "legion", dispatchProject: "LEGION", records: record.NewStore(), log: quietLogger(),
		notices: notify.New(server.URL, ""), now: clock.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: clock.Now}
	deliver := func() {
		t.Helper()
		if err := runner.RunOnce(ctx); err != nil {
			t.Fatal(err)
		}
		if got := controllerNoticeRows(t, rig.pool); got != 0 {
			t.Fatalf("after delivery the controller has %d queued notices, want none", got)
		}
	}
	deliver()
	rig.failures.workflow.Store(&workflowRuntime{
		log: quietLogger(), life: ctx, pool: rig.pool, records: record.NewStore(), projectID: "legion", limits: deps.Limits,
	})
	retry()
	deliver()
	sent := listener.publishes()
	if len(sent) != 1 || sent[0].Topic != controllerRoleTopic || sent[0].DedupeKey == "" || sent[0].Payload == nil {
		t.Fatalf("the controller received %+v, want one notice at its role topic", sent)
	}
	var payload struct{ Reason string }
	if err := json.Unmarshal([]byte(*sent[0].Payload), &payload); err != nil {
		t.Fatal(err)
	}
	for _, part := range []string{name, uid, "Insufficient cpu", "`legion controller delete-pod --issue LEGION-1 --reason <why>`"} {
		if !strings.Contains(payload.Reason, part) {
			t.Errorf("notice %q does not name %q", payload.Reason, part)
		}
	}
	if rig.stopped(issue) {
		t.Error("the capacity wait stopped the issue's pod tries")
	}
}

func TestCapacityWaitsTellTheProjectControllerAfterEachStreak(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const issue = "LEGION-1"
	r := newFailedPodRig(t)
	r.seedIssues()
	st := outboxTreeStore(t, r.pool, issue)
	token := mustClaimToken(t, issue, claim.RoleImplementer)
	c, found, err := st.ReadClaim(ctx, token)
	if err != nil || !found {
		t.Fatalf("read %s: found=%t, %v", token, found, err)
	}
	put := func() {
		t.Helper()
		if _, err := st.PutClaim(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	fail := func(detail string) {
		t.Helper()
		r.now = r.now.Add(time.Second)
		c.InfrastructureFailure = &supervise.InfrastructureFailure{
			ID: r.now.String(), Stage: fault.RegisterWorker, Boundary: fault.WorkerRuntimeBoundary,
			Class: fault.Transient.String(), Code: "RegistrationTimeout", Cause: supervise.CauseNeverRegistered,
			Detail: detail, At: r.now,
		}
		c.InfrastructureChanged = true
		put()
	}
	wait := func() {
		t.Helper()
		r.now = r.now.Add(time.Second)
		if err := r.failures.failed(ctx, runtime.PodFailure{
			Issue: issue, Claim: token, Pod: "agents/legion-legion-1", PodUID: "uid-same-pod", At: r.now,
			Cause: "Insufficient cpu", WaitingForCapacity: true,
		}); err != nil {
			t.Fatal(err)
		}
	}
	want := func(count, notices int) {
		t.Helper()
		var got, sent, pods int
		err := r.pool.QueryRow(ctx, `select (state->>'failures')::int,
			(select count(*) from outbox where payload->>'kind' = $1),
			(select count(*) from processed_events where source = 'pod-capacity-told' and event_id = $2)
			from core_obligation_tables where core = 'worker-infrastructure' and project = 'LEGION'`,
			record.InfrastructureFailuresNotice, issue+"/uid-same-pod").Scan(&got, &sent, &pods)
		if err != nil || got != count || sent != notices || pods != 1 {
			t.Fatalf("failure streak=%d general notices=%d pod receipts=%d, %v; want %d, %d, 1", got, sent, pods, err, count, notices)
		}
	}
	lastNotice := func(detail string) {
		t.Helper()
		var gotIssue, reason string
		err := r.pool.QueryRow(ctx, `select issue, payload->>'reason' from outbox where payload->>'kind' = $1 order by id desc limit 1`,
			record.InfrastructureFailuresNotice).Scan(&gotIssue, &reason)
		if err != nil || gotIssue != issue || !strings.Contains(reason, detail) {
			t.Fatalf("general notice for %q: %q, %v; want issue %q and reason containing %q", gotIssue, reason, err, issue, detail)
		}
	}
	fail("an older registration refused")
	wait()
	fail("the latest registration refused")
	wait()
	wait()
	want(5, 0)
	fail("the sixth failure was a registration refusal")
	want(6, 1)
	lastNotice("the sixth failure was a registration refusal")
	fail("a later failure after the notice")
	want(6, 1)

	c.InfrastructureChanged, c.InfrastructureFailure = false, nil
	c.State = supervise.StateRegistered
	put()
	c.State, c.LastReady, c.InfrastructureChanged = supervise.StateReady, r.now.Add(time.Second), true
	put()
	c.State = supervise.StateQueued
	want(0, 1)
	for range 5 {
		wait()
	}
	want(5, 1)
	wait()
	want(6, 2)
	lastNotice("Insufficient cpu")
	wait()
	want(6, 2)
	fail("a second failure after the notice")
	want(6, 2)
	if got := controllerNoticeRows(t, r.pool); got != 3 {
		t.Fatalf("controller notices=%d, want one exact pod notice and two distinct general notices", got)
	}
}
