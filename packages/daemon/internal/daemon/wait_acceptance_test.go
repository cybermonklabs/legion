package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
	"github.com/cybermonklabs/legion/packages/envoy/launcherwire"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testnats"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
)

type acceptedTaskWaits struct {
	t          *testing.T
	d          *daemon
	client     *dispatch.HTTPClient
	pool       *store.Pool
	project    string
	issue      string
	dispatchDB string
	held       outboxHold
	now        func() time.Time
	listener   *noticeListener
	sent       chan acceptedWaitDelivery
	workers    map[string]waitWorker
}

type acceptedWaitDelivery struct {
	request listenerwire.SendRequest
	at      time.Time
}

type waitWorker struct {
	request api.WaitRequest
	launch  store.SavedTaskLaunch
}

func newAcceptedTaskWaits(t *testing.T, ids ...string) *acceptedTaskWaits {
	t.Helper()
	return newAcceptedTaskWaitsWithClock(t, time.Now, ids...)
}

func newAcceptedTaskWaitsWithClock(t *testing.T, now func() time.Time, ids ...string) *acceptedTaskWaits {
	t.Helper()
	ctx := t.Context()
	natsURL := testnats.URL(t)
	github := blockersGitHub(t)
	board := startScratchDispatchOn(t, scratchDispatchOptions{natsURL: natsURL, github: github})
	cfg := workflowConfigOn(t, natsURL, func(*testing.T, string) string { return board.base })
	cfg.Gates.Design = config.DesignGateOff.Steps()
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	walk := &acceptedTaskWaits{t: t, project: project, listener: newNoticeListener(), now: now, sent: make(chan acceptedWaitDelivery, 8),
		workers: make(map[string]waitWorker)}
	envoy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/messages/send" {
			walk.listener.ServeHTTP(w, r)
			return
		}
		var message listenerwire.SendRequest
		if err := json.NewDecoder(r.Body).Decode(&message); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if strings.HasPrefix(message.Message, "The time of your wait ") {
			walk.sent <- acceptedWaitDelivery{request: message, at: now()}
		}
		_, _ = io.WriteString(w, `{}`)
	}))
	t.Cleanup(envoy.Close)
	cfg.EnvoyURL = envoy.URL
	scratchProject(t, board.base, cfg.Project, "acme/widgets")
	var issue scratchIssue
	dispatchCall(t, board.base, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": cfg.Project, "title": "Independent checks with deadlines", "labels": []string{"legion"}}, &issue)
	walk.issue = issue.Key
	walk.dispatchDB = board.database
	walk.held.hold(walk.issue, record.OutboxKindWaitDue)
	identity := sharedScratchBroker().withDaemonIdentity(nil)
	transport, err := settledDispatch(ctx, cfg, func(key string) string {
		value, _ := envValue(identity, key)
		return value
	}, quietLogger())
	if err != nil {
		t.Fatal(err)
	}
	walk.client = daemonDispatchClient(cfg, transport, "")
	if err := os.WriteFile(cfg.DispatchTokenFile, []byte(board.token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var tasks []dispatch.WorkflowTask
	for _, id := range ids {
		tasks = append(tasks, dispatch.WorkflowTask{ID: id, Role: "tester", Type: "testing", Agent: "tester-" + id, Needs: []string{}, Merges: new(false)})
	}
	if _, err := walk.client.PutTaskPlan(ctx, walk.issue, workflow.PlanID(walk.issue, 1), dispatch.TaskPlanWrite{
		Generation: 1, Source: "default", Group: "owner", Tasks: tasks,
	}); err != nil {
		t.Fatalf("select the typed plan for %s: %v", walk.issue, err)
	}
	rt, mounted := fake.NewRuntime(), &built{}
	rt.InPod = true
	o := fakeRuntime(rt, mounted)
	o.githubAPI, o.workflowTokens = github, &workflowTokenRecorder{}
	o.holdOutbox = walk.held.holds
	o.outboxSweep = 100 * time.Millisecond
	o.outboxNow = now
	walk.d = startDaemon(t, cfg, o)
	// The daemon's own pool is gated: it sends a statement only inside a transaction. The fixture's
	// trigger, timer schedule and reads are raw statements, so they take a pool of their own.
	walk.pool = openGuardedPool(t, cfg.PostgresDSN)
	recordOutboxWrites(t, walk.pool)
	setDispatchStatus(t, board.base, walk.issue, "todo")
	for _, id := range ids {
		var saved store.SavedTaskLaunch
		testwait.Eventually(t, "confirmed Dispatch custody and a live process for task "+id, func() bool {
			snapshot, err := walk.client.WorkflowSnapshot(ctx, walk.issue)
			if err != nil {
				t.Fatal(err)
			}
			for _, slot := range snapshot.Tasks {
				if slot.ID != id || slot.Attempt == "" {
					continue
				}
				launch, found, err := mounted.store.LatestTaskLaunch(ctx, walk.issue, slot.Key, slot.Attempt)
				if err != nil {
					t.Fatal(err)
				}
				if found && launch.ProcessGeneration != 0 && slices.ContainsFunc(rt.CallsOf("Spawn"), func(call fake.Call) bool { return call.Spec.Claim == launch.Claim }) {
					saved = launch
					return true
				}
			}
			return false
		})
		launch := lastLaunch(t, rt, saved.Claim)
		sh := dialShim(t, mounted.address, launch.BootToken)
		session, secret := registerLaunch(t, walk.d, launch)
		status, body := walk.d.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
			ClaimToken: saved.Claim, SessionID: session, Secret: secret, Generation: launch.Generation,
		}, false)
		if status != http.StatusNoContent {
			t.Fatalf("ready %s = %d %s", saved.Claim, status, body)
		}
		prompt := sh.prompt()
		sh.send(shimwire.Response{ID: prompt.ID, Command: shimwire.TypePrompt, Success: true})
		sh.send(shimwire.AgentStart{DeliveryID: prompt.DeliveryID})
		testwait.Eventually(t, "the working claim of task "+id, func() bool {
			worker, found, err := mounted.store.ReadClaim(ctx, saved.Claim)
			if err != nil {
				t.Fatal(err)
			}
			return found && worker.State == supervise.StateWorking
		})
		saved.Session = session
		walk.workers[id] = waitWorker{launch: saved, request: api.WaitRequest{ClaimToken: saved.Claim, SessionID: session, Secret: secret}}
	}
	return walk
}

func (w *acceptedTaskWaits) declare(worker, reason string, deadline time.Time) report.TaskWait {
	t := w.t
	t.Helper()
	holder := w.workers[worker]
	req := holder.request
	req.WaitingOn, req.WakeAt = reason, deadline.Format(time.RFC3339Nano)
	status, body := w.d.request(http.MethodPost, "/legion/v1/claims/wait", req, false)
	var response api.WaitResponse
	if err := json.Unmarshal(body, &response); err != nil || status != http.StatusOK || response.Wait == nil {
		t.Fatalf("declare %s's wait = %d %s (%v)", worker, status, body, err)
	}
	wait := response.Wait
	if _, err := uuid.Parse(wait.ID); err != nil || wait.Kind != "task" || wait.Issue != w.issue || wait.Claim != holder.launch.Claim ||
		wait.Task != holder.launch.Task || wait.TaskAttempt != holder.launch.Attempt || wait.TaskLaunch != holder.launch.Launch ||
		wait.WaitingOn != reason || !wait.WakeAt.Equal(deadline) {
		t.Fatalf("wait declaration = %+v, want %s's exact launch and deadline %s", wait, worker, deadline)
	}
	standing := w.read(wait.ID)
	if !standing.Current || standing.EndedAt != nil || standing.Session != req.SessionID || standing.Task != wait.Task ||
		standing.Attempt != wait.TaskAttempt || standing.Launch != wait.TaskLaunch || standing.WaitingOn != reason ||
		!standing.WakeAt.Equal(deadline) || !standing.DeclaredAt.Equal(wait.DeclaredAt) {
		t.Fatalf("Dispatch's wait = %+v, want its current declaration %+v for %s", standing, wait, req.SessionID)
	}
	var timers int
	var due *time.Time
	testwait.Eventually(t, "the original deadline to be written", func() bool {
		if err := w.pool.QueryRow(t.Context(), `select count(*), min(next_at) from outbox_written
			where issue = $1 and kind = 'wait_due' and payload->>'id' = $2`, w.issue, wait.ID).Scan(&timers, &due); err != nil {
			t.Fatal(err)
		}
		return timers > 0
	})
	if timers != 1 || due == nil || !due.Equal(deadline) {
		t.Fatalf("wait %s has %d deadline rows due at %v, want one at %s", wait.ID, timers, due, deadline)
	}
	return standing
}

func (w *acceptedTaskWaits) news(worker, id string, want bool) {
	t := w.t
	t.Helper()
	req := w.workers[worker].request
	status, body := w.d.request(http.MethodPost, "/legion/v1/claims/wait-news", api.WaitNewsRequest{
		ClaimToken: req.ClaimToken, SessionID: req.SessionID, Secret: req.Secret, WaitID: id,
	}, false)
	var response api.WaitNewsResponse
	if err := json.Unmarshal(body, &response); err != nil || status != http.StatusOK || response.Ended != want {
		t.Fatalf("news from %s for wait %q = %d %s (%v), want ended %t", worker, id, status, body, err, want)
	}
}

func (w *acceptedTaskWaits) read(id string) report.TaskWait {
	t := w.t
	t.Helper()
	snapshot, err := w.client.WorkflowSnapshot(t.Context(), w.issue)
	if err != nil {
		t.Fatal(err)
	}
	for _, wait := range snapshot.TaskWaits() {
		if wait.ID == id {
			return wait
		}
	}
	t.Fatalf("Dispatch workflow of %s has no wait %q", w.issue, id)
	return report.TaskWait{}
}

func (w *acceptedTaskWaits) standing(wait report.TaskWait) {
	w.t.Helper()
	if got := w.read(wait.ID); got != wait {
		w.t.Fatalf("wait changed from %+v to %+v", wait, got)
	}
}

func (w *acceptedTaskWaits) ended(wait report.TaskWait, reason report.WaitEndReason) {
	w.t.Helper()
	testwait.Eventually(w.t, fmt.Sprintf("Dispatch to end exact wait %s as %q", wait.ID, reason), func() bool {
		got := w.read(wait.ID)
		return !got.Current && got.EndedAt != nil && got.Task == wait.Task && got.Attempt == wait.Attempt &&
			got.Launch == wait.Launch && got.Session == wait.Session && got.WakeAt.Equal(wait.WakeAt) && got.EndReason == reason
	})
}

func (w *acceptedTaskWaits) endedByNews(wait report.TaskWait) {
	w.t.Helper()
	if got := w.read(wait.ID); got.EndedAt != nil && !got.EndedAt.Before(wait.WakeAt) {
		w.ended(wait, "deadline")
		return
	}
	w.ended(wait, "interrupted")
}

func (w *acceptedTaskWaits) noDelivery() {
	w.t.Helper()
	select {
	case got := <-w.sent:
		w.t.Fatalf("unexpected deadline delivery %+v", got)
	default:
	}
}

func (w *acceptedTaskWaits) applyTimer(wait report.TaskWait) {
	t := w.t
	t.Helper()
	w.held.release(w.issue)
	deadline := testwait.ReceiveWithin(t, max(0, wait.WakeAt.Sub(w.now()))+taskCutoverObservation,
		"the deadline for wait "+wait.ID, "Dispatch recorded the original deadline", w.sent)
	message := deadline.request
	if deadline.at.Before(wait.WakeAt) || message.TargetSession != wait.Session || !strings.Contains(message.Message, "The time of your wait "+wait.ID+" came.") ||
		!strings.Contains(message.Message, wait.WaitingOn) || message.IdempotencyKey == "" || message.Handoff == nil || *message.Handoff {
		t.Fatalf("deadline delivery = %+v at %v, want wait %s directly to %s at or after %v", message, deadline.at, wait.ID, wait.Session, wait.WakeAt)
	}
	w.ended(wait, "deadline")
	w.timerFinished(wait)
}

func TestAWaitDueThirtySecondsAfterItsDeclarationIsTakenAndEndsAtItsTime(t *testing.T) {
	t.Parallel()
	clock := new(hourClock)
	w := newAcceptedTaskWaitsWithClock(t, clock.Now, "ci")
	wakeAt := clock.Now().UTC().Add(30 * time.Second).Truncate(time.Microsecond)
	wait := w.declare("ci", "the continuous integration run of the checked revision", wakeAt)
	if span := wait.WakeAt.Sub(wait.DeclaredAt); span <= 0 || span >= time.Minute {
		t.Fatalf("wait span = %s, want a future deadline under a minute", span)
	}
	w.noDelivery()
	early := wait.DeclaredAt.Add(20 * time.Second)
	if tag, err := w.pool.Exec(t.Context(), `update outbox set next_at = $3
		where issue = $1 and kind = 'wait_due' and payload->>'id' = $2`, w.issue, wait.ID, early); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("schedule wait %s's early timer: %d rows, %v", wait.ID, tag.RowsAffected(), err)
	}
	w.held.release(w.issue)
	clock.pass(max(0, early.Sub(clock.Now())))
	testwait.Eventually(t, "the early timer to return to its original deadline", func() bool {
		w.noDelivery()
		var retried bool
		if err := w.pool.QueryRow(t.Context(), `select exists (select 1 from outbox where issue = $1 and kind = 'wait_due'
			and payload->>'id' = $2 and attempts > 0 and next_at = $3 and last_error like '%task wait deadline has not arrived%')`, w.issue, wait.ID, wakeAt).Scan(&retried); err != nil {
			t.Fatal(err)
		}
		return retried
	})
	w.standing(wait)
	w.noDelivery()
	clock.pass(max(0, wakeAt.Sub(clock.Now())))
	w.applyTimer(wait)
	w.noDelivery()
}

func TestAWaitWhoseTimeHadPassedIsTakenAndIsDueAtOnce(t *testing.T) {
	t.Parallel()
	w := newAcceptedTaskWaits(t, "ci")
	deadline := time.Now().UTC().Add(-time.Minute).Truncate(time.Microsecond)
	wait := w.declare("ci", "the review that was due a minute ago", deadline)
	if !wait.WakeAt.Before(wait.DeclaredAt) {
		t.Fatalf("wait %+v did not keep its past deadline", wait)
	}
	w.applyTimer(wait)
	w.noDelivery()
	requireNoReportHolds(t, w.pool, w.project, wait.WaitingOn, w.listener.acceptedOn)
}

func TestADelayedTaskWaitCommitIsInterruptedBeforeItsDeadline(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Second)
	defer cancel()
	clock := new(hourClock)
	w := newAcceptedTaskWaitsWithClock(t, clock.Now, "ci")
	launch := w.workers["ci"].launch
	dispatchDB := openGuardedPool(t, w.dispatchDB)
	lock, err := dispatchDB.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Rollback(context.Background())
	// Hold writers at the actual Dispatch transaction while its readers can still see the previous state.
	if _, err := lock.Exec(ctx, `lock table workflow_task_waits in share mode`); err != nil {
		t.Fatal(err)
	}
	var holder int32
	if err := lock.QueryRow(ctx, `select pg_backend_pid()`).Scan(&holder); err != nil {
		t.Fatal(err)
	}

	id := uuid.NewString()
	deadline := clock.Now().UTC().Add(time.Hour).Truncate(time.Microsecond)
	declaration := report.TaskWaitDeclaration{TaskWaitProof: launch.TaskWaitProof(), WaitingOn: "a check result", WakeAt: deadline}
	type answer struct {
		wait report.TaskWait
		err  error
	}
	answered := make(chan answer, 1)
	go func() {
		wait, err := w.client.DeclareTaskWait(ctx, w.issue, id, declaration)
		answered <- answer{wait, err}
	}()
	testwait.WithinPolling(t, 5*time.Second, testwait.Poll, "the declaration to reach the Dispatch write barrier", func() bool {
		var blocked bool
		if err := dispatchDB.QueryRow(ctx, `select exists (select 1 from pg_stat_activity
			where datname = current_database() and $1 = any(pg_blocking_pids(pid))
			  and query like 'update workflow_task_waits set ended_at%')`, holder).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		return blocked
	})
	daemonDB := w.d.storePool()
	finishTurn := func(number uint64, turn string, saved ...string) {
		t.Helper()
		end := shimwire.LauncherTurnEnded{ID: turn, Generation: launch.ProcessGeneration, Session: launch.Session,
			End: shimwire.LauncherTurnEnd{Turn: turn, Number: number, Reason: launcherwire.EndReasonCompleted, At: clock.Now(), Saved: saved}}
		if fresh, err := w.d.st.SaveTurnEnd(ctx, launch.Claim, end, clock.Now()); !fresh || err != nil {
			t.Fatalf("persist turn %s = %t, %v", turn, fresh, err)
		}
	}
	finishTurn(1, "declaring-turn", id)
	finishTurn(2, "next-turn")
	if interrupted, err := store.TurnStartedAfterRequest(ctx, daemonDB, launch.Session, id, ""); err != nil || !interrupted {
		t.Fatalf("read interruption of wait %s while its declaration is held = %t, %v", id, interrupted, err)
	}
	snapshot, err := w.client.WorkflowSnapshot(ctx, w.issue)
	if err != nil || slices.ContainsFunc(snapshot.TaskWaits(), func(wait report.TaskWait) bool { return wait.ID == id }) {
		t.Fatalf("read Dispatch while declaration %s is held = %v, %v, want it absent", id, snapshot.TaskWaits(), err)
	}

	if err := lock.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	committed := testwait.ReceiveWithin(t, 5*time.Second, "the declaration's response", "the Dispatch lock was released", answered)
	if committed.err != nil || committed.wait.ID != id || !committed.wait.Current {
		t.Fatalf("the delayed declaration = %+v, want Dispatch to accept the exact wait", committed)
	}
	var observed report.TaskWait
	if !testwait.Holds(8*time.Second, testwait.Poll, func() bool {
		observed = w.read(id)
		return !observed.Current && observed.EndedAt != nil && observed.EndReason == report.WaitEndInterrupted &&
			observed.Session == launch.Session && observed.Attempt == launch.Attempt && observed.Launch == launch.Launch && observed.WakeAt.Equal(deadline)
	}) {
		t.Fatalf("after the late commit Dispatch shows wait %+v, want it ended as interrupted by the next turn", observed)
	}
	clock.pass(time.Hour)
	w.held.release(w.issue)
	w.timerFinished(committed.wait)
	replayed, err := w.client.DeclareTaskWait(ctx, w.issue, id, declaration)
	if err != nil || replayed.ID != id || replayed.Current || replayed.EndReason != report.WaitEndInterrupted {
		t.Fatalf("the replay after the deadline returned %+v, %v, want the same interrupted wait", replayed, err)
	}
	w.noDelivery()
}

func TestNewsAndTheTimeOfAWaitWhoseIDHoldsASlashEndExactlyThatWait(t *testing.T) {
	t.Parallel()
	w := newAcceptedTaskWaits(t, "news", "timer")
	now := time.Now().UTC().Truncate(time.Microsecond)
	news := w.declare("news", "the result that will be brought to the session", now.Add(12*time.Second))
	timer := w.declare("timer", "the result due earlier", now.Add(5*time.Second))
	for _, id := range []string{news.ID[:8], news.ID + "/other", "news/for-a"} {
		w.news("news", id, false)
		w.standing(news)
		w.standing(timer)
	}
	w.news("news", news.ID, true)
	w.endedByNews(news)
	w.standing(timer)
	w.noDelivery()
	w.applyTimer(timer)
	w.timerFinished(news)
	w.noDelivery()
}

func TestAnotherClaimsNewsAndTimeEndAndDeliverNothingOfAWaitTheirKeysCouldBeConfusedWith(t *testing.T) {
	t.Parallel()
	w := newAcceptedTaskWaits(t, "ci", "other")
	now := time.Now().UTC().Truncate(time.Microsecond)
	first := w.declare("ci", "the first continuous integration run", now.Add(5*time.Second))
	second := w.declare("other", "the other check's continuous integration run", now.Add(12*time.Second))
	for _, id := range []string{"2/ci", second.ID} {
		w.news("ci", id, false)
		w.standing(first)
		w.standing(second)
	}
	w.noDelivery()
	w.applyTimer(first)
	w.standing(second)
	w.news("ci", first.ID, false)
	w.standing(second)
	w.news("other", second.ID, true)
	w.endedByNews(second)
	w.timerFinished(second)
	w.noDelivery()
}

func (w *acceptedTaskWaits) timerFinished(wait report.TaskWait) {
	w.t.Helper()
	testwait.Eventually(w.t, "the queued timer for the ended wait to be consumed", func() bool {
		var queued bool
		if err := w.pool.QueryRow(w.t.Context(), `select exists (select 1 from outbox
			where issue = $1 and kind = 'wait_due' and payload->>'id' = $2)`, w.issue, wait.ID).Scan(&queued); err != nil {
			w.t.Fatal(err)
		}
		return !queued
	})
}
