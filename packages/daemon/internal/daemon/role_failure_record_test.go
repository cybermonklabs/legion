package daemon

import (
	"context"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type roleFailurePost struct {
	Issue   string
	Failure dispatch.RoleFailure
}

type roleFailureDispatch struct {
	*outboxDispatch
	mu     sync.Mutex
	answer func(n int) error
	posts  []roleFailurePost
}

func (d *roleFailureDispatch) PostRoleFailure(_ context.Context, issue string, failure dispatch.RoleFailure) error {
	d.mu.Lock()
	d.posts = append(d.posts, roleFailurePost{Issue: issue, Failure: failure})
	n, answer := len(d.posts)-1, d.answer
	d.mu.Unlock()
	if answer == nil {
		return nil
	}
	return answer(n)
}

func (d *roleFailureDispatch) received() []roleFailurePost {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.posts)
}

// A failed start and a lost process of an issue's agents each reach Dispatch as the issue's record: the
// workflow queues one row on the agent's own issue, the outbox posts it with the failure's kind, role,
// session, cause, launch and time, a Dispatch that does not serve the route yet keeps the row waiting
// without dropping it, and a Dispatch that refuses the record for good drops it with one warning.
func TestAnAgentsFailedStartAndLostProcessReachDispatchAsItsIssuesRecord(t *testing.T) {
	t.Parallel()
	pool, w := providerErrorsRig(t)
	at := time.Date(2026, 12, 31, 9, 30, 0, 0, time.UTC)
	failures := []supervise.RoleFailure{
		{Claim: supervise.Claim{Token: mustClaimToken(t, "LEGION-2", claim.RoleArchitect), Project: "legion", Tree: "LEGION-1",
			Issue: "LEGION-2", Role: claim.RoleArchitect, Session: "ses-architect"},
			Kind: supervise.RoleStartFailed, Cause: supervise.CauseLaunchRefused, Detail: "spawn refused: no capacity", Launch: 4, At: at},
		{Claim: supervise.Claim{Token: mustClaimToken(t, "LEGION-3", claim.RoleImplementer), Project: "legion", Tree: "LEGION-1",
			Issue: "LEGION-3", Role: claim.RoleImplementer, Session: "ses-implementer"},
			Kind: supervise.RoleProcessLost, Cause: supervise.CauseDied, Detail: "oom_killed", Task: "build", Launch: 2, At: at.Add(time.Minute)},
	}
	queue := func(f supervise.RoleFailure) {
		t.Helper()
		if err := w.roleFailuresWith(t.Context(), []supervise.RoleFailure{f}, func(context.Context) error { return nil }); err != nil {
			t.Fatalf("queue the failure: %v", err)
		}
	}
	for _, f := range failures {
		queue(f)
	}

	noRoute := &dispatch.Error{Status: http.StatusNotFound, Code: "NO_ROUTE", Message: "no route for POST /api/v2/issues/LEGION-2/role-failures"}
	client := &roleFailureDispatch{outboxDispatch: &outboxDispatch{}, answer: func(n int) error {
		if n < 2 {
			return noRoute
		}
		return nil
	}}
	clock := microClock()
	logs := &syncBuffer{}
	runner := &outbox{pool: pool, dispatchProject: "LEGION", records: w.records, dispatch: client,
		log: slog.New(slog.NewJSONHandler(logs, nil)), now: clock.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: clock.Now}
	run := func() {
		t.Helper()
		if err := runner.RunOnce(context.Background()); err != nil {
			t.Fatalf("drain the outbox: %v", err)
		}
		clock.advance(2 * fault.BackoffMost)
	}
	run()
	if posts := client.received(); len(posts) != 2 || outboxRowsOf(t, pool, "LEGION-2")+outboxRowsOf(t, pool, "LEGION-3") != 2 {
		t.Fatalf("a Dispatch without the route got %d posts and left %d rows, want both rows kept to wait for the route",
			len(posts), outboxRowsOf(t, pool, "LEGION-2")+outboxRowsOf(t, pool, "LEGION-3"))
	}
	if dropped := loggedLines(t, logs.String(), "outbox role failure record refused by Dispatch and dropped"); len(dropped) != 0 {
		t.Fatalf("a Dispatch without the route dropped %d records, want none: %s", len(dropped), logs.String())
	}
	if failed := loggedLines(t, logs.String(), "outbox row failed"); len(failed) != 0 {
		t.Fatalf("logged %d failed attempts while Dispatch had no route, want the rows to wait for it quietly: %s", len(failed), logs.String())
	}
	run()
	if left := outboxRowsOf(t, pool, "LEGION-2") + outboxRowsOf(t, pool, "LEGION-3"); left != 0 {
		t.Fatalf("%d role-failure rows left after Dispatch took them, want none", left)
	}
	want := map[string]dispatch.RoleFailure{
		"LEGION-2": {Kind: "start_failed", Role: "architect", Session: "ses-architect", Cause: "launch_refused",
			Detail: "spawn refused: no capacity", Launch: 4, At: at},
		"LEGION-3": {Kind: "process_lost", Role: "implementer", Task: "build", Session: "ses-implementer", Cause: "died",
			Detail: "oom_killed", Launch: 2, At: at.Add(time.Minute)},
	}
	posts := client.received()
	for _, p := range posts[2:] {
		wanted, ok := want[p.Issue]
		if !ok || p.Failure.Kind != wanted.Kind || p.Failure.Role != wanted.Role || p.Failure.Task != wanted.Task ||
			p.Failure.Session != wanted.Session || p.Failure.Cause != wanted.Cause || p.Failure.Detail != wanted.Detail ||
			p.Failure.Launch != wanted.Launch || !p.Failure.At.Equal(wanted.At) {
			t.Errorf("Dispatch took %+v for %s, want %+v on the agent's own issue", p.Failure, p.Issue, wanted)
		}
		delete(want, p.Issue)
	}
	if len(want) != 0 || len(posts) != 4 {
		t.Fatalf("Dispatch took %d posts in all and never the records of %v, want each record once after the route came", len(posts), want)
	}

	refused := &dispatch.Error{Status: http.StatusBadRequest, Code: "VALIDATION_FAILED", Message: "launch must be positive"}
	client.mu.Lock()
	client.answer = func(int) error { return refused }
	client.mu.Unlock()
	queue(failures[0])
	run()
	if left := outboxRowsOf(t, pool, "LEGION-2"); left != 0 {
		t.Fatalf("%d rows left after Dispatch refused the record for good, want it dropped", left)
	}
	if dropped := loggedLines(t, logs.String(), "outbox role failure record refused by Dispatch and dropped"); len(dropped) != 1 {
		t.Fatalf("logged %d drops, want one warning for the refused record: %s", len(dropped), logs.String())
	}
}

func TestTaskFailureOutboxKeepsRecordsTheReceiverCannotResolve(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-2"
	const task = "LEGION-2/plan-md#work@1"
	for _, tc := range []struct {
		name, task, binding string
		refusal             *dispatch.Error
	}{
		{"older receiver", task, "bffac2bb-c323-4a20-ae8d-01a4dec92194", &dispatch.Error{
			Status: http.StatusBadRequest, Code: "INVALID_BODY",
			Message: `task "LEGION-2/plan-md#work@1" is no task: a task is lowercase letters, digits and hyphens, starting with a letter or a digit, at most 64 bytes. Nothing was recorded.`,
		}},
		{"compatibility receiver", "work", "bffac2bb-c323-4a20-ae8d-01a4dec92194", &dispatch.Error{
			Status: http.StatusBadRequest, Code: "INVALID_BODY",
			Message: "this Dispatch receiver does not accept task_binding. Nothing was recorded.",
		}},
		{"ambiguous older outbox row", task, "", &dispatch.Error{
			Status: http.StatusConflict, Code: "RUN_REPORT_CONFLICT", Message: "the task needs its launch binding",
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool, w := providerErrorsRig(t)
			clock := microClock()
			ctx := t.Context()
			if tc.binding != "" {
				failure := supervise.RoleFailure{
					Claim: supervise.Claim{Token: mustClaimToken(t, issue, claim.RoleImplementer), Issue: issue, Role: claim.RoleImplementer},
					Kind:  supervise.RoleStartFailed, Cause: supervise.CauseLaunchRefused, Launch: 1, At: clock.Now(),
					Task: tc.task, TaskBinding: tc.binding,
				}
				if err := w.roleFailuresWith(ctx, []supervise.RoleFailure{failure}, func(context.Context) error { return nil }); err != nil {
					t.Fatal(err)
				}
			} else {
				legacy := record.RoleFailure{
					Kind: "start_failed", Role: claim.RoleImplementer, Task: tc.task,
					Cause: "launch_refused", Launch: 1, At: clock.Now(),
				}
				row, err := record.NewOutboxRow(issue, legacy, clock.Now())
				if err != nil {
					t.Fatal(err)
				}
				if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
					return w.records.Enqueue(ctx, tx, row)
				}); err != nil {
					t.Fatal(err)
				}
			}
			clock.advance(time.Second)
			client := &roleFailureDispatch{outboxDispatch: &outboxDispatch{}, answer: func(n int) error {
				if n == 0 || tc.binding == "" {
					return tc.refusal
				}
				return nil
			}}
			logs := &syncBuffer{}
			for i := range 2 {
				runner := &outbox{pool: pool, dispatchProject: "LEGION", records: w.records, dispatch: client,
					log: slog.New(slog.NewJSONHandler(logs, nil)), now: clock.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: clock.Now}
				if err := runner.RunOnce(t.Context()); err != nil {
					t.Fatal(err)
				}
				posts := client.received()
				if len(posts) != i+1 || posts[i].Failure.Task != tc.task || posts[i].Failure.TaskBinding != tc.binding {
					t.Fatalf("attempt %d did not replay the original task and binding", i+1)
				}
				want := 1
				if i == 1 && tc.binding != "" {
					want = 0
				}
				if got := outboxRowsOf(t, pool, issue); got != want {
					t.Fatalf("after attempt %d, got %d pending records; want %d", i+1, got, want)
				}
				clock.advance(2 * fault.BackoffMost)
			}
			if strings.Contains(logs.String(), "role failure record refused by Dispatch and dropped") ||
				!strings.Contains(logs.String(), tc.refusal.Code) {
				t.Fatalf("the refusal was not reported as a pending failure:\n%s", logs.String())
			}
		})
	}
}

func TestTaskProcessFailureWaitsForAnExactExecutionReceipt(t *testing.T) {
	t.Parallel()
	pool, w := providerErrorsRig(t)
	ctx := t.Context()
	const issue = "LEGION-2"
	const session = "ses-failed-worker"
	worker := mustClaimToken(t, issue, claim.RoleImplementer)
	loc := runtime.Locator{Claim: worker, Incarnation: "fixture-incarnation"}
	clock := microClock()
	ended := clock.Now()
	historical := ended.Add(-time.Second)
	insertLaunch := func(task string, retired *time.Time) string {
		t.Helper()
		var binding string
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `insert into task_issue_custody(issue) values ($1) on conflict do nothing`, issue); err != nil {
				return err
			}
			return tx.QueryRow(ctx, `insert into task_agent_launches
				(issue, task_key, attempt, launch, team_run, claim_token, process_generation, process_locator, ended_at, session)
				select issue, $2, gen_random_uuid(), 1, team_run, $3, 1, $4::jsonb, $5, $6 from task_issue_custody where issue = $1
				returning binding_id::text`, issue, task, worker, loc, retired, session).Scan(&binding)
		}); err != nil {
			t.Fatalf("seed a task execution receipt: %v", err)
		}
		return binding
	}
	insertLaunch("default/retired", &historical)
	observation := supervise.RoleFailure{
		Claim: supervise.Claim{Token: worker, Issue: issue, Role: claim.RoleImplementer, Generation: 1, Session: session,
			Locator: &loc, ProcessEnded: supervise.EndedProcess{At: ended, Generation: 1, Incarnation: loc.Incarnation}},
		Kind: supervise.RoleProcessLost, Cause: supervise.CauseDied, Launch: 1, At: ended,
	}
	queue := func() {
		t.Helper()
		if err := w.roleFailuresWith(ctx, []supervise.RoleFailure{observation}, func(context.Context) error { return nil }); err != nil {
			t.Fatal(err)
		}
	}
	client := &roleFailureDispatch{outboxDispatch: &outboxDispatch{}}
	run := func() {
		t.Helper()
		runner := &outbox{pool: pool, dispatchProject: "LEGION", records: w.records, dispatch: client,
			log: quietLogger(), now: clock.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: clock.Now}
		clock.advance(2 * fault.BackoffMost)
		if err := runner.RunOnce(ctx); err != nil {
			t.Fatal(err)
		}
	}
	queue()
	run()
	if posts := client.received(); len(posts) != 1 || posts[0].Failure.Task != "" || posts[0].Failure.TaskBinding != "" {
		t.Fatal("an idle process failure was not reported without its retired task")
	}
	const exact = "default/actual"
	want := insertLaunch(exact, nil)
	insertLaunch("default/uncertain", nil)
	queue()
	run()
	if posts, pending := len(client.received()), outboxRowsOf(t, pool, issue); posts != 1 || pending != 1 {
		t.Fatalf("after the ambiguous observation: %d posts and %d queued records; want one original post and one unsent record", posts, pending)
	}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update task_agent_launches set ended_at = $1 where issue = $2 and task_key = 'default/uncertain'`, historical, issue)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	run()
	if posts := client.received(); len(posts) != 2 || posts[1].Issue != issue || posts[1].Failure.Task != exact || posts[1].Failure.TaskBinding != want {
		t.Fatal("the retry did not report the exact historical execution to its taking issue")
	}
}
