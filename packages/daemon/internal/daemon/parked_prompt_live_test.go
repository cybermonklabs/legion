//go:build e2e

package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

const parkedScript = "scripts/e2e/parked-prompt.sh"

const parkedRPCTimeout = 3 * time.Second

const parkedWait = time.Minute

const parkedRecordWithin = 20 * time.Second

const (
	parkedLostLine     = "supervise: the prompt was lost to the transport; the delivery waits"
	parkedNoPromptLine = "supervise: the agent is in no prompt, so the task's prompt that got no answer will start no turn; it counts as one failed send, and the task goes again under its id"
	parkedNoPromptText = "the prompt got no answer, and the agent says that it is in no prompt"
)

const (
	parkedPendingTask = "Parked prompt proof: the pending task."
	parkedNewerTask   = "Parked prompt proof: the newer task."
)

type parkedLive struct {
	t    *testing.T
	step string
	at   string
}

func TestParkedPromptLive(t *testing.T) {
	if os.Getenv(liveNATSURLEnv) == "" {
		t.Skipf("%s is unset, so there is no broker to drive the daemon's intake through; %s starts a nats-server and sets it", liveNATSURLEnv, parkedScript)
	}
	r := &parkedLive{t: t}
	r.run("the newer task during the send", r.newerTaskDuringTheSend)
	r.run("the send with no answer", r.sendWithNoAnswer)
	r.run("the turn that settles the task", r.turnThatSettles)
	r.run("the turn that never starts", r.turnThatNeverStarts)
	r.run("the lost connection", r.lostConnection)
}

func (r *parkedLive) run(name string, body func()) {
	parent := r.t
	parent.Run(name, func(t *testing.T) {
		r.t, r.step, r.at = t, name, ""
		started := time.Now()
		defer func() {
			r.t = parent
			if t.Failed() {
				at := r.at
				if at == "" {
					at = "none of its named assertions (a wait or a read of its own)"
				}
				fmt.Printf("FAIL %s at %s (%ds)\n", name, at, int(time.Since(started).Seconds()))
			}
		}()
		fmt.Printf("== %s\n", name)
		body()
		if !t.Failed() {
			fmt.Printf("ok %s (%ds)\n", name, int(time.Since(started).Seconds()))
		}
	})
}

func (r *parkedLive) fails(assertion, format string, args ...any) {
	r.t.Helper()
	r.at = assertion
	words := strings.Join(strings.Fields(fmt.Sprintf(format, args...)), " ")
	fmt.Printf("ASSERTION %s|%s|%s\n", r.step, assertion, words)
	r.t.Fatalf("%s: %s", assertion, words)
}

func (r *parkedLive) note(format string, args ...any) {
	fmt.Printf("   "+format+"\n", args...)
}

type parkedFixture struct {
	liveIssueProof
	r         *parkedLive
	architect claim.Token
	logged    *recordingLog
}

func (r *parkedLive) fixture() *parkedFixture {
	r.t.Helper()
	p := newLiveIssueProof(r.t, parkedScript, "main", "the root whose architect is given the operator's tasks")
	p.cfg.WorkerRPCTimeout = parkedRPCTimeout
	f := &parkedFixture{liveIssueProof: p, r: r}
	f.architect = f.token(claim.RoleArchitect)
	f.seed()
	r.t.Cleanup(f.leaveStreamEmpty)
	f.boot()
	return f
}

func (f *parkedFixture) seed() {
	t := f.t
	t.Helper()
	ctx := context.Background()
	f.board.show(f.key, "in_progress")
	f.write("the root and its slot", func(tx pgx.Tx) error {
		if _, err := seedIssueAt(ctx, tx, f.records, record.Issue{
			Key: f.key, Repo: liveRepo, DefaultBranch: f.base, GitHubRepo: liveRepo, Tree: f.key, Project: f.cfg.Project,
			Title: f.title, Phase: phase.Accepting, Generation: 1, Status: "in_progress",
			DispatchStatus: "in_progress", Rank: "U", LastDispatchSeq: 1, HandedOver: true,
		}, phase.Accepting); err != nil {
			return err
		}
		return f.admit(ctx, tx, f.key)
	})
	if _, err := f.st.OpenTreeLifecycle(ctx, f.project, f.key, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatalf("open the lifecycle of %s: %v", f.key, err)
	}
	if _, err := f.st.AdmitClaim(ctx, supervise.Claim{
		Token: f.architect, Project: f.project, Tree: f.key, Issue: f.key, Role: claim.RoleArchitect,
		Generation: 1, State: supervise.StateLaunching,
		BootTokenHash: supervise.HashBootToken("interrupted-" + randomSuffix(t)), ServingGeneration: 1,
	}); err != nil {
		t.Fatalf("record the architect's unfinished launch: %v", err)
	}
	writePrompt(t, f.cfg, f.architect)
}

func (f *parkedFixture) boot() {
	f.t.Helper()
	f.rt.InPod = true
	o := fakeRuntime(f.rt, f.built)
	o.workflowTokens = &workflowTokenRecorder{}
	o.clock = nil
	f.logged = newRecordingLog(f.log())
	f.d = startDaemonLogging(f.t, f.cfg, o, slog.New(f.logged))
}

func (f *parkedFixture) leaveStreamEmpty() {
	ctx := context.Background()
	stream, err := f.js.Stream(ctx, "ENVOY_NOTIFICATIONS")
	if err != nil {
		f.t.Errorf("take the notification stream to leave it empty: %v", err)
		return
	}
	listed := stream.ConsumerNames(ctx)
	var consumers []string
	for name := range listed.Name() {
		consumers = append(consumers, name)
	}
	if err := listed.Err(); err != nil {
		f.t.Errorf("list the notification stream's consumers: %v", err)
	}
	for _, name := range consumers {
		if err := stream.DeleteConsumer(ctx, name); err != nil {
			f.t.Errorf("delete the notification stream's consumer %s: %v", name, err)
		}
	}
	if err := stream.Purge(ctx); err != nil {
		f.t.Errorf("purge the notification stream: %v", err)
	}
}

func (f *parkedFixture) claimView() api.OperatorClaim {
	f.t.Helper()
	return f.d.claim(f.architect)
}

func (f *parkedFixture) deliver(task string) (int, string) {
	f.t.Helper()
	status, body := f.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(f.architect)+"/deliver",
		api.DeliverRequest{Task: task}, true)
	return status, string(body)
}

func (f *parkedFixture) deliverPending() {
	f.t.Helper()
	if status, body := f.deliver(parkedPendingTask); status != http.StatusOK && status != http.StatusAccepted {
		f.t.Fatalf("the operator's pending task = %d %s, want 200", status, body)
	}
}

func (f *parkedFixture) lines(message, delivery string) []loggedRecord {
	return f.logged.matching(func(kept loggedRecord) bool {
		return kept.Message == message && kept.Attrs["claim"] == string(f.architect) && kept.Attrs["delivery"] == delivery
	})
}

func (f *parkedFixture) awaitSendEnd(task shimwire.Prompt) {
	f.t.Helper()
	testwait.WithinPolling(f.t, parkedWait, 25*time.Millisecond, "the end of the send of delivery "+task.DeliveryID+", the lost line naming it", func() bool {
		return len(f.lines(parkedLostLine, task.DeliveryID)) > 0
	})
}

func (f *parkedFixture) awaitTaken(what, delivery string) {
	f.t.Helper()
	testwait.WithinPolling(f.t, parkedWait, 25*time.Millisecond, what, func() bool {
		held := f.claimView()
		return held.State == string(supervise.StateWorking) && held.Pending != nil && held.Pending.ID == delivery && held.Pending.ConfirmedAt != nil
	})
}

func pendingOf(p *api.DeliveryView, delivery string) string {
	switch {
	case p == nil:
		return "no task"
	case strings.Contains(p.Task, parkedNewerTask):
		return fmt.Sprintf("the newer task (%s)", p.ID)
	case strings.Contains(p.Task, parkedPendingTask) && p.ID == delivery:
		return fmt.Sprintf("the pending task under its delivery %s", p.ID)
	case strings.Contains(p.Task, parkedPendingTask):
		return fmt.Sprintf("the pending task under another delivery, %s", p.ID)
	default:
		return fmt.Sprintf("another task, %q (%s)", firstLine(p.Task), p.ID)
	}
}

func sendFailures(p *api.DeliveryView) int {
	if p == nil {
		return 0
	}
	return p.SendFailures
}

func lastSendError(p *api.DeliveryView) string {
	if p == nil {
		return ""
	}
	return p.LastSendError
}

func (r *parkedLive) noCharge(f *parkedFixture) {
	r.t.Helper()
	if b := f.claimView().Budgets; b != (api.BudgetsView{}) {
		r.fails("budgets", "the claim's budgets read %d launch failures, %d deaths, %d prompt failures and %d prompt retirements; want all 0",
			b.LaunchFailures, b.Deaths, b.PromptFailures, b.PromptRetires)
	}
}

type parkedShim struct {
	*liveSession
	f       *parkedFixture
	toAgent chan shimwire.Prompt
	dedupe  shimwire.Dedupe
	mu      sync.Mutex
	inRun   bool
	hungUp  bool
	frames  []parkedFrame
	agent   []shimwire.Prompt
}

type parkedFrame struct {
	prompt   shimwire.Prompt
	getState bool
	at       time.Time
}

func (f *parkedFixture) agent() *parkedShim {
	f.t.Helper()
	a := &parkedShim{liveSession: f.register(claim.RoleArchitect, "ses_architect"), f: f, toAgent: make(chan shimwire.Prompt, 16)}
	a.listen()
	a.ready()
	testwait.WithinPolling(f.t, parkedWait, 50*time.Millisecond, "the architect's claim to stand ready holding no task", func() bool {
		held := f.claimView()
		return (held.State == string(supervise.StateReady) || held.State == string(supervise.StateIdle)) && held.Pending == nil
	})
	f.r.note("the boot relaunched the architect of %s, in accepting; its agent registered and reported ready, and its claim holds no task", f.key)
	return a
}

func (a *parkedShim) listen() {
	sh, d := a.sh, a.f.d
	reply := func(frame shimwire.Frame) {
		if err := sh.writer.WriteFrame(frame); err != nil && !d.stopped.Load() && !sh.ending() && !a.hungUpNow() {
			a.f.t.Errorf("answer %s for the architect: %v", frame.FrameType(), err)
		}
	}
	sh.serve(func() {
		for {
			line, err := sh.lines.ReadBytes('\n')
			if err != nil {
				return
			}
			frame, err := shimwire.Decode(line)
			if err != nil {
				continue
			}
			switch got := frame.(type) {
			case shimwire.NegotiateProtocol:
				reply(shimwire.Response{ID: got.ID, Command: shimwire.TypeNegotiateProtocol, Success: true})
			case shimwire.GetState:
				a.mu.Lock()
				streaming := a.inRun
				a.frames = append(a.frames, parkedFrame{getState: true, at: time.Now()})
				a.mu.Unlock()
				data, _ := json.Marshal(shimwire.StateData{IsStreaming: &streaming})
				reply(shimwire.Response{ID: got.ID, Command: shimwire.TypeGetState, Success: true, Data: data})
			case shimwire.Prompt:
				a.mu.Lock()
				a.frames = append(a.frames, parkedFrame{prompt: got, at: time.Now()})
				a.mu.Unlock()
				forward, replies := a.dedupe.DaemonFrame(got)
				for _, answer := range replies {
					reply(answer)
				}
				if !forward {
					continue
				}
				a.mu.Lock()
				a.agent = append(a.agent, got)
				a.mu.Unlock()
				select {
				case a.toAgent <- got:
				case <-sh.stopping:
					return
				}
			}
		}
	})
}

func (a *parkedShim) emit(frame shimwire.Frame) {
	owed := a.dedupe.AgentFrame(frame)
	a.sh.send(frame)
	for _, again := range owed {
		a.sh.send(again)
	}
}

func (a *parkedShim) ack(prompt shimwire.Prompt) {
	a.emit(shimwire.Response{ID: prompt.ID, Command: shimwire.TypePrompt, Success: true})
}

func (a *parkedShim) startRun() time.Time {
	a.mu.Lock()
	a.inRun = true
	a.mu.Unlock()
	at := time.Now()
	a.emit(shimwire.AgentStart{})
	return at
}

func (a *parkedShim) endRun() time.Time {
	a.mu.Lock()
	a.inRun = false
	a.mu.Unlock()
	at := time.Now()
	a.emit(shimwire.AgentEnd{})
	return at
}

func (a *parkedShim) endTurn(prompt shimwire.Prompt) time.Time {
	if err := a.f.d.reportActivity(a.token, a.session, a.secret, claim.BackgroundWork{}); err != nil {
		a.f.t.Logf("the turn's report of %s was not sent: %v", a.token, err)
	}
	at := a.endRun()
	a.emit(shimwire.PromptResult{ID: prompt.ID, AgentInvoked: true})
	return at
}

func (a *parkedShim) hangUp() {
	a.mu.Lock()
	a.hungUp = true
	a.mu.Unlock()
	_ = a.sh.conn.Close()
}

func (a *parkedShim) hungUpNow() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.hungUp
}

func (a *parkedShim) reconnect() {
	t := a.f.t
	t.Helper()
	a.f.built.mu.Lock()
	address := a.f.built.address
	a.f.built.mu.Unlock()
	sh := dialShimUntilAcked(t, address, lastLaunch(t, a.f.rt, a.token).BootToken)
	a.mu.Lock()
	a.hungUp = false
	a.mu.Unlock()
	a.sh = sh
	a.listen()
}

func (a *parkedShim) prompt(what string) shimwire.Prompt {
	t := a.f.t
	t.Helper()
	select {
	case got := <-a.toAgent:
		if !strings.Contains(got.Message, parkedPendingTask) {
			t.Fatalf("the architect's agent was handed %q, want %s", firstLine(got.Message), what)
		}
		return got
	case <-time.After(parkedWait):
		held := a.f.claimView()
		t.Fatalf("%s did not reach the agent within %s: the claim is %s holding %s", what, parkedWait, held.State, pendingOf(held.Pending, ""))
	}
	return shimwire.Prompt{}
}

func (a *parkedShim) reached(id string) time.Time {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, frame := range a.frames {
		if !frame.getState && frame.prompt.ID == id {
			return frame.at
		}
	}
	return time.Time{}
}

func (a *parkedShim) taskFrames(since time.Time) []parkedFrame {
	a.mu.Lock()
	defer a.mu.Unlock()
	var got []parkedFrame
	for _, frame := range a.frames {
		if !frame.getState && frame.at.After(since) && strings.Contains(frame.prompt.Message, parkedPendingTask) {
			got = append(got, frame)
		}
	}
	return got
}

func (a *parkedShim) getStatesBefore(since, before time.Time) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	asked := 0
	for _, frame := range a.frames {
		if frame.getState && frame.at.After(since) && frame.at.Before(before) {
			asked++
		}
	}
	return asked
}

func (a *parkedShim) agentPrompts() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	handed := 0
	for _, prompt := range a.agent {
		if strings.Contains(prompt.Message, parkedPendingTask) {
			handed++
		}
	}
	return handed
}

func (r *parkedLive) parked() (*parkedFixture, *parkedShim, shimwire.Prompt, time.Time) {
	r.t.Helper()
	f := r.fixture()
	a := f.agent()
	f.deliverPending()
	task := a.prompt("the pending task's prompt")
	a.startRun()
	f.awaitTaken("the daemon to take the shim's own run for the pending task's, its send still unanswered", task.DeliveryID)
	reached := a.reached(task.ID)
	r.note("setup: the pending task's prompt reached the shim (delivery %s), which started a run of its own at once and gave the prompt no answer; the daemon took that run for the task's %s after the prompt came, its send still waiting",
		task.DeliveryID, time.Since(reached).Round(time.Millisecond))
	return f, a, task, reached
}

func (r *parkedLive) newerTaskDuringTheSend() {
	f, _, task, reached := r.parked()
	if waited := time.Since(reached); waited >= parkedRPCTimeout {
		r.t.Fatalf("the setup took %s from the prompt's arrival, past the send's %s wait, so the newer task cannot come during the send", waited.Round(time.Millisecond), parkedRPCTimeout)
	}
	status, body := f.deliver(parkedNewerTask)
	answered := time.Since(reached)
	held := f.claimView()
	if lost := f.lines(parkedLostLine, task.DeliveryID); len(lost) > 0 {
		r.t.Fatalf("the send of delivery %s had ended when the newer task was answered (%s after the prompt came), so it did not come during the send", task.DeliveryID, answered.Round(time.Millisecond))
	}
	r.note("%s after the prompt came, its send unanswered, a newer operator's task was answered %d %s; the claim is %s holding %s",
		answered.Round(time.Millisecond), status, strings.TrimSpace(body), held.State, pendingOf(held.Pending, task.DeliveryID))
	if status != http.StatusConflict || !strings.Contains(body, "a delivery is already pending") || held.Pending == nil || held.Pending.ID != task.DeliveryID {
		r.fails("replaced-during-send", "the newer task was answered %d, and the pending task is %s; want 409 %q, and the pending task kept under its delivery %s",
			status, pendingOf(held.Pending, task.DeliveryID), "a delivery is already pending", task.DeliveryID)
	}
}

func (r *parkedLive) sendWithNoAnswer() {
	f, _, task, _ := r.parked()
	f.awaitSendEnd(task)
	view := f.claimView()
	testwait.Holds(parkedRecordWithin/4, 25*time.Millisecond, func() bool {
		view = f.claimView()
		return sendFailures(view.Pending) > 0
	})
	r.note("the send's %s wait ran out with the shim's run still going: the claim is %s holding %s, %d failed sends",
		parkedRPCTimeout, view.State, pendingOf(view.Pending, task.DeliveryID), sendFailures(view.Pending))
	if sendFailures(view.Pending) != 0 {
		r.fails("no-failed-send", "at the send's end the pending task counts sendFailures %d, the last %q; want sendFailures 0",
			sendFailures(view.Pending), lastSendError(view.Pending))
	}
	status, body := f.deliver(parkedNewerTask)
	after := f.claimView()
	r.note("while the prompt has no answer, a newer operator's task was answered %d %s; the claim holds %s", status, strings.TrimSpace(body), pendingOf(after.Pending, task.DeliveryID))
	if status != http.StatusConflict || !strings.Contains(body, "a delivery is already pending") || after.Pending == nil || after.Pending.ID != task.DeliveryID {
		r.fails("replaced-after-send", "while the prompt has no answer the newer task was answered %d, and the pending task is %s; want 409 %q, and the pending task kept under its delivery %s",
			status, pendingOf(after.Pending, task.DeliveryID), "a delivery is already pending", task.DeliveryID)
	}
}

func (r *parkedLive) turnThatSettles() {
	f, a, task, _ := r.parked()
	f.awaitSendEnd(task)
	a.endRun()
	a.ack(task)
	a.startRun()
	f.awaitTaken("the daemon to take the turn the shim started after its run for the pending task's", task.DeliveryID)
	r.note("the send's wait ran out; the shim's run then ended, the shim answered the prompt and started its turn, which the daemon took for the pending task's")
	ended := a.endTurn(task)
	var view api.OperatorClaim
	if !testwait.Holds(parkedWait, 50*time.Millisecond, func() bool {
		view = f.claimView()
		return view.Pending == nil && (view.State == string(supervise.StateIdle) || view.State == string(supervise.StateReady))
	}) {
		r.fails("served", "the turn of the pending task ended, and the claim is %s holding %s; want it idle with the task retired as served",
			view.State, pendingOf(view.Pending, task.DeliveryID))
	}
	time.Sleep(time.Until(ended.Add(parkedRPCTimeout)))
	if again := a.taskFrames(ended); len(again) > 0 {
		r.fails("served", "the pending task's prompt reached the connection again %s after its turn ended, under delivery %s; want it retired as served and sent no more",
			again[0].at.Sub(ended).Round(time.Millisecond), again[0].prompt.DeliveryID)
	}
	r.note("the turn ended with its result, and the task retired as served: the claim is %s holding no task, and no prompt of the task came in the %s after", view.State, parkedRPCTimeout)
	r.noCharge(f)
	if handed := a.agentPrompts(); handed != 1 {
		r.fails("one-prompt", "%d prompts of the pending task reached the agent; want one", handed)
	}
	r.note("the budgets read 0, and one prompt of the task reached the agent (%d prompt frames of it reached the connection)", len(a.taskFrames(time.Time{})))
}

func (r *parkedLive) turnThatNeverStarts() {
	f, a, task, _ := r.parked()
	f.awaitSendEnd(task)
	ended := a.endRun()
	r.note("the send's wait ran out; the shim's run then ended, and no turn starts")
	var released []loggedRecord
	if !testwait.Holds(parkedRecordWithin+parkedRPCTimeout, 25*time.Millisecond, func() bool {
		released = f.lines(parkedNoPromptLine, task.DeliveryID)
		return len(released) > 0
	}) {
		view := f.claimView()
		r.fails("no-prompt-line", "%s after the run's end the log holds no line %q for delivery %s; the claim is %s holding %s, which counts sendFailures %d, the last %q",
			parkedRecordWithin+parkedRPCTimeout, parkedNoPromptLine, task.DeliveryID, view.State, pendingOf(view.Pending, task.DeliveryID), sendFailures(view.Pending), lastSendError(view.Pending))
	}
	if len(released) != 1 {
		r.fails("no-prompt-line", "the log holds %d lines %q for delivery %s; want one", len(released), parkedNoPromptLine, task.DeliveryID)
	}
	r.note("the agent said it is in no prompt: the log holds one line naming delivery %s, which counts one failed send %q", task.DeliveryID, parkedNoPromptText)
	var again []parkedFrame
	if !testwait.Holds(parkedWait, 25*time.Millisecond, func() bool {
		again = a.taskFrames(ended)
		return len(again) > 0
	}) {
		view := f.claimView()
		r.fails("sent-again", "no prompt frame of the task came within %s of the run's end; the claim is %s holding %s",
			parkedWait, view.State, pendingOf(view.Pending, task.DeliveryID))
	}
	if again[0].prompt.DeliveryID != task.DeliveryID {
		r.fails("sent-again", "the task's prompt frame came again under delivery %s; want %s", again[0].prompt.DeliveryID, task.DeliveryID)
	}
	if asked := a.getStatesBefore(ended, again[0].at); asked == 0 {
		r.fails("sent-again", "the task's prompt frame came again %s after the run's end with no get_state question before it", again[0].at.Sub(ended).Round(time.Millisecond))
	}
	r.note("the task went again %s after the run's end, under the same delivery %s, after a get_state question", again[0].at.Sub(ended).Round(time.Millisecond), task.DeliveryID)
}

func (r *parkedLive) lostConnection() {
	f := r.fixture()
	a := f.agent()
	f.deliverPending()
	task := a.prompt("the pending task's prompt")
	a.hangUp()
	r.note("the pending task's prompt reached the idle shim (delivery %s), which closed its connection before the send's wait ran out", task.DeliveryID)
	f.awaitSendEnd(task)
	lost := len(f.lines(parkedLostLine, task.DeliveryID))
	view := f.claimView()
	testwait.Holds(parkedRecordWithin, 25*time.Millisecond, func() bool {
		view = f.claimView()
		return sendFailures(view.Pending) > 0
	})
	r.note("the send ended: the log holds %d lost lines for delivery %s; the claim is %s holding %s, %d failed sends",
		lost, task.DeliveryID, view.State, pendingOf(view.Pending, task.DeliveryID), sendFailures(view.Pending))
	if lost != 1 || sendFailures(view.Pending) != 1 {
		r.fails("lost", "at the send's end the log holds %d lost lines, and the pending task counts sendFailures %d; want one lost line %q for delivery %s and sendFailures 1",
			lost, sendFailures(view.Pending), parkedLostLine, task.DeliveryID)
	}
	reconnected := time.Now()
	a.reconnect()
	var again []parkedFrame
	if !testwait.Holds(parkedWait, 25*time.Millisecond, func() bool {
		again = a.taskFrames(reconnected)
		return len(again) > 0
	}) {
		view = f.claimView()
		r.fails("lost", "no prompt frame of the task came within %s of the shim's next hello; the claim is %s holding %s",
			parkedWait, view.State, pendingOf(view.Pending, task.DeliveryID))
	}
	r.note("at the shim's next hello the task went again, %s after it, under delivery %s", again[0].at.Sub(reconnected).Round(time.Millisecond), again[0].prompt.DeliveryID)
}
