package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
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
	logs     *syncBuffer
}

func newFailedPodRig(t *testing.T) *failedPodRig {
	t.Helper()
	r := &failedPodRig{t: t, failures: &podFailures{}, pool: isolatedOutboxPool(t), now: time.Now().UTC().Truncate(time.Microsecond), logs: &syncBuffer{}}
	r.w = &workflowRuntime{log: slog.New(slog.NewJSONHandler(r.logs, nil)), life: t.Context(), pool: r.pool, records: record.NewStore(), limits: supervise.Limits{LaunchFailures: 3}}
	r.failures.workflow.Store(r.w)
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

// The warnings the daemon logs, once through record.PodTroubleTold, when the architect of a root issue or the root's
// own pod cannot start. What the daemon cannot recover for a root goes to its log alone, and to no person or agent.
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
	if got := len(cannotStartLogged(r.t, r.logs, "LEGION-1")); got != want {
		r.t.Fatalf("%s the daemon logged %d warnings that LEGION-1 cannot start, want %d", when, got, want)
	}
	if got := queuedOf(r.t, r.pool, "LEGION-1"); got != 0 {
		r.t.Fatalf("%s %d rows that tell someone of LEGION-1 are queued, want none: what the daemon cannot recover for a root goes to its log alone", when, got)
	}
}

func TestThreeFailuresOfAPodInARowStopItsIssueAndWarnOnce(t *testing.T) {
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

func TestOnlyThePodWarningIsLoggedWhenTheRootArchitectCannotStartInIt(t *testing.T) {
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
	if reason := r.notice(); !strings.HasPrefix(reason, wantPodCannotStartLog) || !strings.Contains(reason, "The pod of LEGION-1 failed") {
		t.Fatalf("the only warning says %q, want the failed pod warning", reason)
	}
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
			PodUID: "uid-stuck", WaitedIn: "uid-stuck", Node: "node-7", At: r.now, Cause: "timed out waiting for the pod"})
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
	if notice.Role != claim.RoleTester || !strings.Contains(notice.Reason, "The pod of LEGION-2 failed 3 times in a row") ||
		!strings.Contains(notice.Reason, "uid-stuck") || !strings.Contains(notice.Reason, "timed out waiting for the pod") {
		t.Errorf("the notice is %+v, want the tester's failed pod of LEGION-2 with its last error", notice)
	}
	for range 4 {
		fails()
	}
	told(1, "after four more failed starts of the stopped issue")
	if !r.stopped("LEGION-2") || r.stopped("LEGION-1") {
		t.Fatalf("the starts of LEGION-2 are stopped: %t, of LEGION-1: %t; want only the child's stopped", r.stopped("LEGION-2"), r.stopped("LEGION-1"))
	}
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

func TestAFreezeWarningIsLoggedOnceAcrossARestartAndReplay(t *testing.T) {
	t.Parallel()
	r := newFailedPodRig(t)
	r.seedIssues()
	now := func() time.Time { return r.now }
	r.w.now = now
	freezeAfterTurn := func(uid string) runtime.PodFailure {
		t.Helper()
		made := r.now
		r.finishesATurn(claim.RoleImplementer)
		return r.fails(runtime.PodFailure{PodUID: uid, Node: "node-7", Frozen: true, Created: made})
	}
	freezeAfterTurn("uid-1")
	freezeAfterTurn("uid-2")
	r.want(0, false, "after two episodes")
	last := freezeAfterTurn("uid-3")
	r.want(1, false, "after three episodes")
	for _, want := range []string{"3 pods of LEGION-1", "agents/legion-1", "uid-3", "node-7", "timed out waiting for the pod"} {
		if notice := r.notice(); !strings.Contains(notice, want) {
			t.Errorf("the warning %q lacks %q", notice, want)
		}
	}

	r.w = &workflowRuntime{log: slog.New(slog.NewJSONHandler(r.logs, nil)), life: t.Context(), pool: r.pool, records: record.NewStore(), limits: r.w.limits, now: now}
	r.failures.workflow.Store(r.w)
	r.record(last)
	r.want(1, false, "after a restart and a replay of the last pod")
	r.record(last)
	r.freezes("uid-4")
	r.want(1, false, "after another replay of the last pod and a pod that froze before a turn ended")
	for _, uid := range []string{"uid-5", "uid-6", "uid-7"} {
		freezeAfterTurn(uid)
	}
	r.want(2, false, "after three more episodes")
	if notice := r.notice(); !strings.Contains(notice, "uid-7") {
		t.Errorf("the next interval logged %q, want a new warning that names the last pod", notice)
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
	if notice := r.notice(); !strings.Contains(notice, "A person may delete that pod, or retire the node: ask a person in Dispatch for it.") {
		t.Errorf("the update warning is %q, want the instruction that a person deletes the old pod", notice)
	}
	r.startFails(claim.RoleTester)
	r.startFails(claim.RoleTester)
	r.want(2, true, "after the third failed start, although the daemon warned of the update")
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
		if got := len(cannotStartLogged(t, rig.logs, podUpdateIssue)); got != want {
			t.Fatalf("after %d failed updates, got %d warnings, want %d", attempt, got, want)
		}
		if got := controllerNoticesOf(t, rig.pool, podUpdateIssue); got != 0 {
			t.Fatalf("after %d failed updates, %d controller notices are queued, want none: a root's pod goes to the daemon's log alone", attempt, got)
		}
	}
	c := rig.claimOf(claim.RoleImplementer)
	if err := w.podTriesStopped(rig.ctx, c); err != nil {
		t.Fatalf("the planned update count held the issue's starts: %v", err)
	}

	rig.rt.FailReplacePod(nil)
	testwait.WithinPolling(t, 10*time.Second, 10*time.Millisecond, "the next replacement after the daemon warned of the failures", func() bool {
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
	if got, queued := len(cannotStartLogged(t, rig.logs, podUpdateIssue)), controllerNoticesOf(t, rig.pool, podUpdateIssue); got != 1 || queued != 0 {
		t.Fatalf("after the successful retry the daemon logged %d warnings and queued %d controller notices, want one warning and no notice", got, queued)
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
