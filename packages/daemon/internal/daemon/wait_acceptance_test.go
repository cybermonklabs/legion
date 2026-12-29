package daemon

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/listenerwire"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

type acceptedTaskWaits struct {
	board        *scratchDispatch
	runtime      *fake.Runtime
	mounted      *built
	envoy        string
	t            *testing.T
	d            *daemon
	client       *dispatch.HTTPClient
	pool         *store.Pool
	issue        string
	held         outboxHold
	sent         chan acceptedWaitDelivery
	workers      map[string]waitWorker
	watchSession atomic.Pointer[string]
	watchReady   atomic.Bool
}

type acceptedWaitDelivery struct {
	request listenerwire.SendRequest
	at      time.Time
}

type waitWorker struct {
	request api.WaitRequest
	launch  store.SavedTaskLaunch
	shim    *shim
	prompt  shimwire.Prompt
}

func newAcceptedTaskWaits(t *testing.T, ids ...string) *acceptedTaskWaits {
	t.Helper()
	var tasks []dispatch.WorkflowTask
	for _, id := range ids {
		tasks = append(tasks, dispatch.WorkflowTask{ID: id, Role: "tester", Type: "testing", Agent: "tester-" + id, Needs: []string{}, Merges: new(false)})
	}
	walk := newAcceptedTaskWorkflow(t, dispatch.TaskPlanWrite{Generation: 1, Source: "default", Group: "owner", Tasks: tasks}, true)
	walk.start()
	for _, id := range ids {
		walk.startWorker(id)
	}
	return walk
}

func newAcceptedTaskWorkflow(t *testing.T, plan dispatch.TaskPlanWrite, inPod bool) *acceptedTaskWaits {
	t.Helper()
	ctx := t.Context()
	natsURL := testnats.URL(t)
	github := blockersGitHub(t)
	board := startScratchDispatchOn(t, scratchDispatchOptions{natsURL: natsURL, github: github})
	cfg := workflowConfigOn(t, natsURL, func(*testing.T, string) string { return board.base })
	cfg.Gates.Design = config.DesignGateOff.Steps()
	rt, mounted := fake.NewRuntime(), &built{}
	rt.InPod = inPod
	walk := &acceptedTaskWaits{t: t, board: board, runtime: rt, mounted: mounted,
		sent: make(chan acceptedWaitDelivery, 8), workers: make(map[string]waitWorker)}
	listener := newNoticeListener()
	envoy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/messages/send" {
			listener.ServeHTTP(w, r)
			return
		}
		var message listenerwire.SendRequest
		if err := json.NewDecoder(r.Body).Decode(&message); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		session := walk.watchSession.Load()
		watching := session != nil && message.TargetSession == *session
		if watching || strings.HasPrefix(message.Message, "The time of your wait ") {
			token := claim.Token(strings.TrimPrefix(message.TargetSession, "ses_"))
			if !mounted.connected(token) || watching && !walk.watchReady.Load() {
				http.Error(w, `{"error":"no live session","state":"gone"}`, http.StatusNotFound)
				return
			}
			walk.sent <- acceptedWaitDelivery{request: message, at: time.Now()}
		}
		_, _ = io.WriteString(w, `{}`)
	}))
	t.Cleanup(envoy.Close)
	cfg.EnvoyURL = envoy.URL
	walk.envoy = envoy.URL
	scratchProject(t, board.base, cfg.Project, "acme/widgets")
	var issue scratchIssue
	dispatchCall(t, board.base, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": cfg.Project, "title": "Independent checks with deadlines", "labels": []string{"legion"}}, &issue)
	walk.issue = issue.Key
	walk.held.hold(walk.issue, record.OutboxKindWaitDue)
	identity := sharedScratchBroker().withDaemonIdentity(nil)
	transport, err := settledDispatch(ctx, cfg, func(key string) string {
		value, _ := envValue(identity, key)
		return value
	}, quietLogger())
	if err != nil {
		t.Fatal(err)
	}
	walk.client = daemonDispatchClient(cfg, transport, "", quietLogger())
	if err := os.WriteFile(cfg.DispatchTokenFile, []byte(board.token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := walk.client.PutTaskPlan(ctx, walk.issue, workflow.PlanID(walk.issue, 1), plan); err != nil {
		t.Fatalf("select the typed plan for %s: %v", walk.issue, err)
	}
	rt.InPod = true
	o := fakeRuntime(rt, mounted)
	o.githubAPI, o.workflowTokens = github, &workflowTokenRecorder{}
	o.holdOutbox = walk.held.holds
	o.outboxSweep = 100 * time.Millisecond
	walk.d = startDaemon(t, cfg, o)
	walk.pool = openGuardedPool(t, cfg.PostgresDSN)
	recordOutboxWrites(t, walk.pool)
	return walk
}

func (w *acceptedTaskWaits) start() {
	w.t.Helper()
	setDispatchStatus(w.t, w.board.base, w.issue, "todo")
}

func (w *acceptedTaskWaits) startWorker(id string) waitWorker {
	t := w.t
	t.Helper()
	ctx := t.Context()
	var saved store.SavedTaskLaunch
	testwait.Eventually(t, "confirmed Dispatch custody and a live process for task "+id, func() bool {
		snapshot, err := w.client.WorkflowSnapshot(ctx, w.issue)
		if err != nil {
			t.Fatal(err)
		}
		for _, slot := range snapshot.Tasks {
			if slot.ID != id || slot.Attempt == "" {
				continue
			}
			launch, found, err := w.mounted.store.LatestTaskLaunch(ctx, w.issue, slot.Key, slot.Attempt)
			if err != nil {
				t.Fatal(err)
			}
			if found && launch.ProcessLocator != nil && slices.ContainsFunc(launchesOf(w.runtime, launch.Claim), func(call fake.Call) bool {
				return call.Spec.Generation == launch.ProcessGeneration
			}) {
				saved = launch
				return true
			}
		}
		return false
	})
	launch := lastLaunch(t, w.runtime, saved.Claim)
	sh := dialShim(t, w.mounted.address, launch.BootToken)
	session, secret := registerLaunch(t, w.d, launch)
	w.readyWorker(saved.Claim, session, secret, launch.Generation)
	prompt := sh.prompt()
	sh.send(shimwire.Response{ID: prompt.ID, Command: shimwire.TypePrompt, Success: true})
	sh.send(shimwire.AgentStart{DeliveryID: prompt.DeliveryID})
	testwait.Eventually(t, "the working claim of task "+id, func() bool {
		worker, found, err := w.mounted.store.ReadClaim(ctx, saved.Claim)
		if err != nil {
			t.Fatal(err)
		}
		return found && worker.State == supervise.StateWorking
	})
	saved.Session = session
	worker := waitWorker{launch: saved, request: api.WaitRequest{ClaimToken: saved.Claim, SessionID: session, Secret: secret},
		shim: sh, prompt: prompt}
	w.workers[id] = worker
	return worker
}

func (w *acceptedTaskWaits) readyWorker(token claim.Token, session, secret string, generation uint64) {
	w.t.Helper()
	status, body := w.d.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
		ClaimToken: token, SessionID: session, Secret: secret, Generation: generation,
	}, false)
	if status != http.StatusNoContent {
		w.t.Fatalf("ready %s = %d %s", token, status, body)
	}
}

func (w *acceptedTaskWaits) declare(worker, reason string, deadline time.Time) report.TaskWait {
	t := w.t
	t.Helper()
	holder := w.workers[worker]
	req := holder.request
	req.WaitingOn, req.WakeAt = reason, deadline.Format(time.RFC3339Nano)
	wakeOn := w.signalOf(worker)
	req.WakeOn = &wakeOn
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
	if wait.WakeOn == nil || *wait.WakeOn != wakeOn {
		t.Fatalf("wait signal = %+v, want %+v", wait.WakeOn, wakeOn)
	}
	standing := w.read(wait.ID)
	if !standing.Current || standing.EndedAt != nil || standing.Session != req.SessionID || standing.Task != wait.Task ||
		standing.Attempt != wait.TaskAttempt || standing.Launch != wait.TaskLaunch || standing.WaitingOn != reason ||
		!standing.WakeAt.Equal(deadline) || !standing.DeclaredAt.Equal(wait.DeclaredAt) ||
		standing.WakeOn == nil || *standing.WakeOn != wakeOn {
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

func (w *acceptedTaskWaits) signalOf(worker string) report.TaskWaitSignal {
	return report.TaskWaitSignal{Topic: "notifications.dispatch.issue." + w.issue + "." + worker + ".changed"}
}

func (w *acceptedTaskWaits) news(worker, id string, want bool) {
	w.newsWithSignal(worker, id, &api.WaitNewsSignal{TaskWaitSignal: w.signalOf(worker), IssuedAt: time.Now().UnixMilli()}, want)
}

func (w *acceptedTaskWaits) newsWithSignal(worker, id string, signal *api.WaitNewsSignal, want bool) {
	t := w.t
	t.Helper()
	req := w.workers[worker].request
	status, body := w.d.request(http.MethodPost, "/legion/v1/claims/wait-news", api.WaitNewsRequest{
		ClaimToken: req.ClaimToken, SessionID: req.SessionID, Secret: req.Secret, WaitID: id,
		DeliveryKey: "event-" + id, Signal: signal,
	}, false)
	var response api.WaitNewsResponse
	if err := json.Unmarshal(body, &response); err != nil || status != http.StatusOK || response.Ended != want {
		t.Fatalf("news from %s for wait %q = %d %s (%v), want ended %t", worker, id, status, body, err, want)
	}
}

func (w *acceptedTaskWaits) snapshot() dispatch.WorkflowSnapshot {
	w.t.Helper()
	snapshot, err := w.client.WorkflowSnapshot(w.t.Context(), w.issue)
	if err != nil {
		w.t.Fatal(err)
	}
	return snapshot
}

func (w *acceptedTaskWaits) read(id string) report.TaskWait {
	t := w.t
	t.Helper()
	for _, wait := range w.snapshot().TaskWaits() {
		if wait.ID == id {
			return wait
		}
	}
	t.Fatalf("Dispatch workflow of %s has no wait %q", w.issue, id)
	return report.TaskWait{}
}

func (w *acceptedTaskWaits) standing(wait report.TaskWait) {
	w.t.Helper()
	if got := w.read(wait.ID); !reflect.DeepEqual(got, wait) {
		w.t.Fatalf("wait changed from %+v to %+v", wait, got)
	}
}

func (w *acceptedTaskWaits) ended(wait report.TaskWait) {
	w.t.Helper()
	testwait.Eventually(w.t, "Dispatch to end exact wait "+wait.ID, func() bool {
		got := w.read(wait.ID)
		return !got.Current && got.EndedAt != nil && got.Task == wait.Task && got.Attempt == wait.Attempt &&
			got.Launch == wait.Launch && got.Session == wait.Session && got.WakeAt.Equal(wait.WakeAt)
	})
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
	deadline := testwait.ReceiveWithin(t, max(0, time.Until(wait.WakeAt))+taskCutoverObservation,
		"the deadline for wait "+wait.ID, "Dispatch recorded the original deadline", w.sent)
	message := deadline.request
	if deadline.at.Before(wait.WakeAt) || message.TargetSession != wait.Session || !strings.Contains(message.Message, "The time of your wait "+wait.ID+" came.") ||
		!strings.Contains(message.Message, wait.WaitingOn) || message.IdempotencyKey == "" || message.Handoff == nil || *message.Handoff {
		t.Fatalf("deadline delivery = %+v at %v, want wait %s directly to %s at or after %v", message, deadline.at, wait.ID, wait.Session, wait.WakeAt)
	}
	w.ended(wait)
	w.timerFinished(wait)
}

func TestAWaitDueThirtySecondsAfterItsDeclarationIsTakenAndEndsAtItsTime(t *testing.T) {
	t.Parallel()
	w := newAcceptedTaskWaits(t, "ci")
	wakeAt := time.Now().UTC().Add(30 * time.Second).Truncate(time.Microsecond)
	wait := w.declare("ci", "the continuous integration run of the checked revision", wakeAt)
	if span := wait.WakeAt.Sub(wait.DeclaredAt); span <= 0 || span >= time.Minute {
		t.Fatalf("wait span = %s, want a future deadline under a minute", span)
	}
	w.noDelivery()
	if tag, err := w.pool.Exec(t.Context(), `update outbox set next_at = $3
		where issue = $1 and kind = 'wait_due' and payload->>'id' = $2`, w.issue, wait.ID, wait.DeclaredAt.Add(20*time.Second)); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("schedule wait %s's early timer: %d rows, %v", wait.ID, tag.RowsAffected(), err)
	}
	w.held.release(w.issue)
	testwait.Eventually(t, "the early timer to return to its original deadline", func() bool {
		var retried bool
		if err := w.pool.QueryRow(t.Context(), `select exists (select 1 from outbox where issue = $1 and kind = 'wait_due'
			and payload->>'id' = $2 and attempts > 0 and next_at = $3 and last_error like '%task wait deadline has not arrived%')`, w.issue, wait.ID, wakeAt).Scan(&retried); err != nil {
			t.Fatal(err)
		}
		return retried
	})
	w.standing(wait)
	w.noDelivery()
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
}

func TestNewsAndTheTimeOfAWaitWhoseIDHoldsASlashEndExactlyThatWait(t *testing.T) {
	t.Parallel()
	w := newAcceptedTaskWaits(t, "news", "timer")
	now := time.Now().UTC().Truncate(time.Microsecond)
	news := w.declare("news", "the result that will be brought to the session", now.Add(12*time.Second))
	timer := w.declare("timer", "the result due earlier", now.Add(5*time.Second))
	w.newsWithSignal("news", news.ID, nil, false)
	w.newsWithSignal("news", news.ID, &api.WaitNewsSignal{
		TaskWaitSignal: w.signalOf("timer"), IssuedAt: time.Now().UnixMilli(),
	}, false)
	w.newsWithSignal("news", news.ID, &api.WaitNewsSignal{
		TaskWaitSignal: w.signalOf("news"), IssuedAt: news.DeclaredAt.UnixMilli() - 1,
	}, false)
	w.standing(news)
	for _, id := range []string{news.ID[:8], news.ID + "/other", "news/for-a"} {
		w.news("news", id, false)
		w.standing(news)
		w.standing(timer)
	}
	w.news("news", news.ID, true)
	w.ended(news)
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
	w.ended(second)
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

func requireNoAdditionalWorkerPrompt(t *testing.T, sh *shim, why string) {
	t.Helper()
	if err := sh.conn.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	for {
		line, err := sh.lines.ReadBytes('\n')
		if errors.Is(err, os.ErrDeadlineExceeded) {
			return
		}
		if err != nil {
			t.Fatalf("%s: worker stream ended: %v", why, err)
		}
		frame, err := shimwire.Decode(line)
		if err != nil {
			t.Fatal(err)
		}
		switch f := frame.(type) {
		case shimwire.NegotiateProtocol:
			sh.send(shimwire.Response{ID: f.ID, Command: shimwire.TypeNegotiateProtocol, Success: true})
		case shimwire.GetState:
			sh.answerState(f.ID, sh.inTurn.Load())
		case shimwire.Prompt:
			t.Fatalf("%s: worker received prompt %q", why, f.Message)
		}
	}
}
