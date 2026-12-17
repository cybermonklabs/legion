//go:build e2e

// The live proof's driver: the whole daemon, as `legion start` boots it, keeps a prompt that its
// agent parks behind a run of its own as the task's held prompt — no newer task takes its place,
// the send is not recorded as failed, and the held prompt's own turn settles the task — and the
// hold ends with a line that names how it ended.
// scripts/e2e/parked-prompt.sh builds this driver with `-tags e2e` and owns the nats-server and
// the PostgreSQL it runs against; with `--base-commit` it lays this one file over a `git archive`
// of that commit and runs it there, which is the proof's negative control.
//
// Each step runs as a subtest of its own on a daemon of its own, booted as this package's other
// whole-daemon proofs boot it (startDaemonLogging over the fake runtime, liveIssueProof of
// live_issue_proof_test.go), with the machines on the wall clock (overrides.clock nil), so the
// daemon's wait for a held prompt's turn really runs out, and with worker_rpc_timeout_seconds at
// parkedRPCTimeout. A step that fails ends there and the next step still runs, so the negative
// control's one run shows every step's own failure. Each step prints `== <step>`, what it drove and
// read, and `ok <step> (<s>s)`, or `FAIL <step> at <assertion> (<s>s)`, as
// scripts/e2e/lib/live-daemon-proof.sh's checks print theirs; a failed assertion also prints one
// record of its own, `ASSERTION <step>|<assertion>|<words>`, with fmt and no Go source prefix,
// which is what the script's negative control reads (parkedLive.fails).
//
// The steps:
//
//   - the newer task during the send (replaced-during-send): while the pending task's send has
//     no answer, and the agent's own run has started, a newer operator's task is refused behind
//     it and the pending task keeps its id;
//   - the hold (held-line): the send's wait runs out while that run goes on, and the daemon writes
//     the held line, no lost line and no failed send, and still refuses a newer task;
//   - the turn that settles the task (hold-end-result): after the run the agent answers the held
//     prompt and runs its turn, whose result retires the task as served, charged nothing, from one
//     prompt, and the hold ends with the end `result`;
//   - the turn that never starts (sent-at-run-end, release-failed-send, sent-at-release,
//     sent-at-sweep): nothing is sent at the end of the agent's own run; after one wait the daemon
//     asks get_state, and once the agent says it is in no prompt the claim's pending task counts
//     one failed send, nothing goes before the next sweep, and that sweep sends the task again
//     under the same delivery id;
//   - the late busy refusal (hold-end-refusal): the agent refuses the held prompt busy during its
//     run, the hold ends with the end `refusal`, and the task goes again when the run ends, charged
//     nothing;
//   - the lost connection (lost): a prompt whose connection closes before an answer is lost to the
//     transport, and goes again at the shim's next hello.
//
// Steps 1 to 5 start with one setup, which asserts nothing (parkedLive.parked), so that each step
// fails in the negative control's run only at its own assertion; the last step has a setup of its
// own, with no run of the agent's, since a working claim's hello sends nothing.
//
// The claim the steps drive is the architect of a root in accepting, launched by the boot from a
// launch an earlier daemon never recorded, as busy_relaunch_live_test.go seeds its root architect:
// it holds no task of its own, and admission's repair of a slotted worker holding none passes an
// architect over. The pending task and the newer task are operator's tasks (POST
// /legion/v1/operator/claims/{token}/deliver), which name no phase, so no adoption of the working
// copy and no get_state go before their send (supervise's adopts). The agent is a raw shim of this
// driver's own on the daemon's real worker stream (parkedShim): it answers the protocol
// negotiation and get_state as the real shim and Oh My Pi do, never answers a prompt by itself —
// each step decides each answer — and carries a delivery as the real shim's dedupe does
// (shimwire.Dedupe): a second prompt frame of a delivery it holds unanswered is not handed to the
// agent, and the answer the agent gives the first is given to the second too.
//
// The driver builds over the tree `--base-commit` names as well, so it names no Go symbol that
// tree may lack: it reads the daemon's lines by their text (parkedHeldLine and its siblings), never
// by a constant of internal/supervise, and the claim through the operator's claim listing.
package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

// parkedScript is the script that builds this driver and owns its broker.
const parkedScript = "scripts/e2e/parked-prompt.sh"

// parkedRPCTimeout is worker_rpc_timeout_seconds for every daemon of the run (Config.WorkerRPCTimeout):
// the send's wait for the prompt's answer and the daemon's wait for a held prompt's turn are each
// this long. The shipped default is 5 s; 3 s keeps each step short and still leaves the other
// requests that bound bounds on the worker stream — the protocol negotiation, the hello's
// resolution, get_state — far more than a loopback answer takes.
const parkedRPCTimeout = 3 * time.Second

// parkedWait bounds every wait of a step for the daemon to do what it is driven to: a step that
// never sees it fails there, and the next step still runs (testwait.WithinPolling).
const parkedWait = time.Minute

// parkedRefusalWithin is how long step 5 waits for the hold-end line of a late busy refusal. The
// line follows the refusal at once, the stream pushing it to the claim as it reads the frame, so
// the wait is long beside that and short beside parkedWait: over a daemon that writes no such
// line, the step fails at the wait's end and not a minute later.
const parkedRefusalWithin = 20 * time.Second

// parkedRecordWithin is how long step 4 waits, from the get_state question, for the claim's view
// to count the failed send of the release that question makes. The release follows the agent's
// answer at once, so the wait is long beside that and short beside parkedWait: over a daemon that
// records no such failed send, the step fails at the wait's end and not a minute later.
const parkedRecordWithin = 20 * time.Second

// The daemon's lines a step reads, by their text: the held line, which a send whose prompt went
// out and got no answer within its wait writes, the hold-end line, which names how a hold ended
// (its `end`), and the lost line of a send the transport lost. Each names the delivery
// (`delivery`).
const (
	parkedHeldLine    = "supervise: the prompt got no answer within its wait; it is held as the task's prompt"
	parkedHoldEndLine = "supervise: the task's held prompt is no longer held"
	parkedLostLine    = "supervise: the prompt was lost to the transport; the delivery waits"
)

// The two operator's tasks a step gives the claim: the pending task, whose prompt the agent parks,
// and the newer task, which must not take its place.
const (
	parkedPendingTask = "Parked prompt proof: the pending task."
	parkedNewerTask   = "Parked prompt proof: the newer task."
)

// parkedLive is one run of the proof: the test, or the step running now, its name, and the
// assertion it failed at.
type parkedLive struct {
	t    *testing.T
	step string
	at   string
}

// TestParkedPromptLive drives the proof's six steps, each on a daemon of its own.
func TestParkedPromptLive(t *testing.T) {
	// Not parallel: a live proof on the one NATS server LEGION_E2E_NATS_URL names, which writes the
	// file LEGION_E2E_DAEMON_LOG names, and whose steps watch spans for what must not happen.
	if os.Getenv(liveNATSURLEnv) == "" {
		t.Skipf("%s is unset, so there is no broker to drive the daemon's intake through; %s starts a nats-server and sets it", liveNATSURLEnv, parkedScript)
	}
	r := &parkedLive{t: t}
	r.run("the newer task during the send", r.newerTaskDuringTheSend)
	r.run("the hold", r.hold)
	r.run("the turn that settles the task", r.turnThatSettles)
	r.run("the turn that never starts", r.turnThatNeverStarts)
	r.run("the late busy refusal", r.lateBusyRefusal)
	r.run("the lost connection", r.lostConnection)
}

// ---- how a step runs and fails ------------------------------------------------------------------

// run runs one step as a subtest of its own, between its `== name` and `ok name (<s>s)` lines,
// with every read failing that subtest rather than the whole run: r.t is the step's own testing.T
// while it runs. A step that fails prints `FAIL name at <assertion> (<s>s)`, naming the assertion
// it failed at (fails), and the next step runs.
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

// fails ends the running step at its named assertion, which run prints, and prints the record the
// script's negative control reads, `ASSERTION <step>|<assertion>|<words>` on a line of its own:
// the words are the failure's text on one line, every run of white space one space.
func (r *parkedLive) fails(assertion, format string, args ...any) {
	r.t.Helper()
	r.at = assertion
	words := strings.Join(strings.Fields(fmt.Sprintf(format, args...)), " ")
	fmt.Printf("ASSERTION %s|%s|%s\n", r.step, assertion, words)
	r.t.Fatalf("%s: %s", assertion, words)
}

// note prints what a step drove or read, under its heading.
func (r *parkedLive) note(format string, args ...any) {
	fmt.Printf("   "+format+"\n", args...)
}

// ---- one daemon: a root in accepting, whose architect's claim the step drives --------------------

// parkedFixture is one daemon of the run and the root it runs: liveIssueProof, its issue a root in
// accepting, the token of that root's architect, whose claim the step gives its operator's tasks,
// and the daemon's own log, kept in memory as it is written.
type parkedFixture struct {
	liveIssueProof
	r         *parkedLive
	architect claim.Token
	logged    *recordingLog
}

// fixture readies and boots a daemon of the step's own over a fresh project (seed, boot).
func (r *parkedLive) fixture() *parkedFixture {
	r.t.Helper()
	p := newLiveIssueProof(r.t, parkedScript, "main", "the root whose architect is given the operator's tasks")
	p.cfg.WorkerRPCTimeout = parkedRPCTimeout
	f := &parkedFixture{liveIssueProof: p, r: r}
	f.architect = f.token(claim.RoleArchitect)
	f.seed()
	// Registered before the boot, so it runs after the daemon's stop.
	r.t.Cleanup(f.leaveStreamEmpty)
	f.boot()
	return f
}

// seed records the root as busy_relaunch_live_test.go seeds its root architect's issue: handed to
// Legion, in accepting, with an admission slot of its own and its lifecycle open under the
// workflow, and its architect's claim a launch an earlier daemon began and never recorded, which
// the boot relaunches. The claim holds no task, as an architect's start leaves it.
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

// boot starts the whole daemon on the seeded store through this package's whole-daemon harness
// (startDaemonLogging) over the fake runtime, as liveIssueProof.boot does, with the machines on
// the wall clock and the daemon's own log also kept in memory as it is written (recordingLog).
func (f *parkedFixture) boot() {
	f.t.Helper()
	f.rt.InPod = true
	o := fakeRuntime(f.rt, f.built)
	o.workflowTokens = &workflowTokenRecorder{}
	o.clock = nil
	f.logged = newRecordingLog(f.log())
	f.d = startDaemonLogging(f.t, f.cfg, o, slog.New(f.logged))
}

// leaveStreamEmpty leaves the run's ENVOY_NOTIFICATIONS stream as the next step's proof requires
// it at its create (testnats.CreateStream, which fails on any message or consumer it holds), as
// lookIDFixture.leaveStreamEmpty does: once this step's daemon has stopped, the consumers it made
// go and the stream is purged.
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

// claimView is the operator's view of the architect's claim.
func (f *parkedFixture) claimView() api.OperatorClaim {
	f.t.Helper()
	return f.d.claim(f.architect)
}

// sweep stands in for one pass of the runtime's sweep over the architect's process, which the fake
// runtime makes none of, as lookIDFixture.sweep does: it reports the process alive at the claim's
// locator (runtime.Alive). That pass is what sends again a task whose held prompt the daemon
// released with the agent in no prompt (supervise's noTurn).
func (f *parkedFixture) sweep() {
	f.t.Helper()
	held := f.claimView()
	if held.Locator == nil {
		f.t.Fatalf("the architect's claim is %s with no process to sweep", held.State)
	}
	f.rt.Emit(runtime.Observation{Locator: *held.Locator, Kind: runtime.Alive})
}

// deliver gives the architect's claim task as the operator's task (`legion claims deliver`), and
// answers the status and the body.
func (f *parkedFixture) deliver(task string) (int, string) {
	f.t.Helper()
	status, body := f.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(f.architect)+"/deliver",
		api.DeliverRequest{Task: task}, true)
	return status, string(body)
}

// deliverPending gives the claim the pending task, which it must take.
func (f *parkedFixture) deliverPending() {
	f.t.Helper()
	if status, body := f.deliver(parkedPendingTask); status != http.StatusOK && status != http.StatusAccepted {
		f.t.Fatalf("the operator's pending task = %d %s, want 200", status, body)
	}
}

// lines is every line of message the running daemon wrote of the architect's claim naming
// delivery.
func (f *parkedFixture) lines(message, delivery string) []loggedRecord {
	return f.logged.matching(func(kept loggedRecord) bool {
		return kept.Message == message && kept.Attrs["claim"] == string(f.architect) && kept.Attrs["delivery"] == delivery
	})
}

// holdEnds is the end each hold-end line of delivery names, in the order they were written.
func (f *parkedFixture) holdEnds(delivery string) []string {
	var ends []string
	for _, kept := range f.lines(parkedHoldEndLine, delivery) {
		ends = append(ends, fmt.Sprint(kept.Attrs["end"]))
	}
	return ends
}

// sendEnds counts the two lines a send's end writes of the architect's claim naming delivery, the
// held lines and the lost lines, in one pass of the log.
func (f *parkedFixture) sendEnds(delivery string) (held, lost int) {
	for _, kept := range f.logged.matching(func(kept loggedRecord) bool {
		return (kept.Message == parkedHeldLine || kept.Message == parkedLostLine) &&
			kept.Attrs["claim"] == string(f.architect) && kept.Attrs["delivery"] == delivery
	}) {
		if kept.Message == parkedHeldLine {
			held++
		} else {
			lost++
		}
	}
	return held, lost
}

// awaitSendEnd waits for the end of the send of task, the held line or the lost line naming its
// delivery: which of the two the step reads itself.
func (f *parkedFixture) awaitSendEnd(task shimwire.Prompt) {
	f.t.Helper()
	testwait.WithinPolling(f.t, parkedWait, 25*time.Millisecond, "the end of the send of delivery "+task.DeliveryID+", the held line or the lost line naming it", func() bool {
		held, lost := f.sendEnds(task.DeliveryID)
		return held+lost > 0
	})
}

// awaitTaken waits for the daemon to take the shim's turn for the pending task's: the claim
// working, its task confirmed under delivery.
func (f *parkedFixture) awaitTaken(what, delivery string) {
	f.t.Helper()
	testwait.WithinPolling(f.t, parkedWait, 25*time.Millisecond, what, func() bool {
		held := f.claimView()
		return held.State == string(supervise.StateWorking) && held.Pending != nil && held.Pending.ID == delivery && held.Pending.ConfirmedAt != nil
	})
}

// pendingOf is the claim's pending task p as a failure names it: no task, the pending task under
// delivery, the first prompt's, or under another, the newer task, or another task.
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

// sendFailures is how many sends of p, the claim's pending task, failed (0 for no task).
func sendFailures(p *api.DeliveryView) int {
	if p == nil {
		return 0
	}
	return p.SendFailures
}

// lineCount names n lines of what: no line, one line or n lines.
func lineCount(n int, what string) string {
	switch n {
	case 0:
		return "no " + what
	case 1:
		return "one " + what
	default:
		return fmt.Sprintf("%d %ss", n, what)
	}
}

// holdEndsOf names the hold-end lines of a delivery by their ends: no hold-end line, or each end.
func holdEndsOf(ends []string) string {
	if len(ends) == 0 {
		return "no hold-end line"
	}
	return fmt.Sprintf("%d hold-end lines, with the ends %q", len(ends), ends)
}

// noCharge fails the running step at budgets unless the claim's budgets all read 0.
func (r *parkedLive) noCharge(f *parkedFixture) {
	r.t.Helper()
	if b := f.claimView().Budgets; b != (api.BudgetsView{}) {
		r.fails("budgets", "the claim's budgets read %d launch failures, %d deaths, %d prompt failures and %d prompt retirements; want all 0",
			b.LaunchFailures, b.Deaths, b.PromptFailures, b.PromptRetires)
	}
}

// ---- the agent: a raw shim on the worker stream -----------------------------------------------------

// parkedShim is the architect's agent as the step plays it over the worker stream: the registered
// session (liveSession), whether the agent is in a run or a turn, which its answer to get_state
// says, every prompt and get_state frame that reached the connection with the moment it came
// (frames), the delivery it carries as the real shim's dedupe carries one (carried), and each
// prompt the dedupe handed to the agent (agent, and toAgent for the step to read).
type parkedShim struct {
	*liveSession
	f       *parkedFixture
	toAgent chan shimwire.Prompt
	mu      sync.Mutex
	inRun   bool
	// hungUp is set once the step closed the connection itself, so an answer that then fails to
	// write is no failure.
	hungUp  bool
	frames  []parkedFrame
	carried *parkedDelivery
	agent   []shimwire.Prompt
}

// parkedFrame is one frame of the daemon's that reached the connection: a prompt, or get_state.
type parkedFrame struct {
	prompt   shimwire.Prompt
	getState bool
	at       time.Time
}

// parkedDelivery is the delivery the shim carries (shimwire.Dedupe's delivery): its id, every
// request id the daemon asked for it under, and the agent's answer, nil while it gave none. A
// refusal ends the delivery, as it does in the dedupe.
type parkedDelivery struct {
	id       string
	requests []string
	answer   *shimwire.Response
}

// agent registers the architect's launched claim and plays its agent (register, listen), reports
// it ready, and waits for the claim to stand ready or idle holding no task.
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

// listen reads every frame the daemon sends the connection until it closes or the step ends it
// (shim.serve): it answers the protocol negotiation and get_state as the real shim and Oh My Pi
// answer them, records each prompt and get_state frame, and hands a prompt to the agent where the
// dedupe does (carry). An answer that fails to write fails the step unless the daemon has begun to
// stop or the step closed the connection.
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
				forward, replies := a.carry(got)
				for _, answer := range replies {
					reply(answer)
				}
				if !forward {
					continue
				}
				select {
				case a.toAgent <- got:
				case <-sh.stopping:
					return
				}
			}
		}
	})
}

// carry is the real shim's dedupe of a prompt frame (shimwire.Dedupe.DaemonFrame), with the frame
// recorded first: a delivery the shim does not carry is carried from now on and handed to the
// agent; a second frame of the one it carries is not, and where the agent answered the first it
// is answered the same at once, as the dedupe answers a retry of an acknowledged delivery.
func (a *parkedShim) carry(prompt shimwire.Prompt) (bool, []shimwire.Frame) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.frames = append(a.frames, parkedFrame{prompt: prompt, at: time.Now()})
	if a.carried == nil || a.carried.id != prompt.DeliveryID {
		a.carried = &parkedDelivery{id: prompt.DeliveryID, requests: []string{prompt.ID}}
		a.agent = append(a.agent, prompt)
		return true, nil
	}
	if !slices.Contains(a.carried.requests, prompt.ID) {
		a.carried.requests = append(a.carried.requests, prompt.ID)
	}
	if a.carried.answer == nil {
		return false, nil
	}
	again := *a.carried.answer
	again.ID = prompt.ID
	return false, []shimwire.Frame{again}
}

// answer is the agent's answer to a prompt it was handed: it goes to that request and, as the
// dedupe fans Oh My Pi's one answer out, to every other request of the delivery the shim carries.
// A success is kept for a later frame of the delivery; a refusal ends the delivery.
func (a *parkedShim) answer(response shimwire.Response) {
	a.mu.Lock()
	var others []string
	if a.carried != nil && slices.Contains(a.carried.requests, response.ID) {
		for _, id := range a.carried.requests {
			if id != response.ID {
				others = append(others, id)
			}
		}
		if response.Success {
			kept := response
			a.carried.answer = &kept
		} else {
			a.carried = nil
		}
	}
	a.mu.Unlock()
	a.sh.send(response)
	for _, id := range others {
		again := response
		again.ID = id
		a.sh.send(again)
	}
}

// ack is Oh My Pi acknowledging prompt: its admission.
func (a *parkedShim) ack(prompt shimwire.Prompt) {
	a.answer(shimwire.Response{ID: prompt.ID, Command: shimwire.TypePrompt, Success: true})
}

// busy is Oh My Pi refusing prompt because it is busy (busyAnswer: session_busy).
func (a *parkedShim) busy(prompt shimwire.Prompt) {
	a.answer(busyAnswer(prompt))
}

// startRun is the agent beginning a run, a turn of its own or a prompt's: agent_start, which names
// no delivery, as Oh My Pi's own never does. From here get_state is answered streaming. It answers
// the moment before the frame went.
func (a *parkedShim) startRun() time.Time {
	a.mu.Lock()
	a.inRun = true
	a.mu.Unlock()
	at := time.Now()
	a.sh.send(shimwire.AgentStart{})
	return at
}

// endRun is the agent's run ending: agent_end. From here get_state is answered not streaming. It
// answers the moment before the frame went.
func (a *parkedShim) endRun() time.Time {
	a.mu.Lock()
	a.inRun = false
	a.mu.Unlock()
	at := time.Now()
	a.sh.send(shimwire.AgentEnd{})
	return at
}

// endTurn ends the turn of prompt as a pane ends one: the plugin's activity report, agent_end and
// the prompt's result. It answers the moment before agent_end went.
func (a *parkedShim) endTurn(prompt shimwire.Prompt) time.Time {
	if err := a.f.d.reportActivity(a.token, a.session, a.secret, claim.BackgroundWork{}); err != nil {
		a.f.t.Logf("the turn's report of %s was not sent: %v", a.token, err)
	}
	at := a.endRun()
	a.sh.send(shimwire.PromptResult{ID: prompt.ID, AgentInvoked: true})
	return at
}

// hangUp is the shim's connection closing under it, as a pane's does when its network goes.
func (a *parkedShim) hangUp() {
	a.mu.Lock()
	a.hungUp = true
	a.mu.Unlock()
	_ = a.sh.conn.Close()
}

// hungUpNow says whether the step closed the connection itself.
func (a *parkedShim) hungUpNow() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.hungUp
}

// reconnect is the shim's next hello: it dials the worker stream again with the boot token of the
// claim's latest launch, as the pane's shim does, and reads the new connection. The shim's dedupe
// and its record of frames carry over, as they do in the one shim process.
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

// prompt is the next prompt the dedupe handed to the agent, which must be the pending task's: what
// names it.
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

// reached is the moment the frame of the prompt request id reached the connection.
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

// taskFrames is every prompt frame of the pending task that reached the connection after since,
// in the order they came.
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

// firstGetState is the first get_state frame that reached the connection after since, and whether
// one did.
func (a *parkedShim) firstGetState(since time.Time) (parkedFrame, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, frame := range a.frames {
		if frame.getState && frame.at.After(since) {
			return frame, true
		}
	}
	return parkedFrame{}, false
}

// agentPrompts is how many prompts of the pending task the dedupe handed to the agent.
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

// ---- the steps -----------------------------------------------------------------------------------

// parked is the setup steps 1 to 5 share, on a daemon of the step's own, which asserts nothing: the
// operator's pending task goes to the architect's claim, which holds no other task, and its prompt
// reaches the shim, which starts a run of its own at once — agent_start naming no delivery, as
// upstream Oh My Pi's run of its own does when it parks a prompt behind it — and gives the prompt
// no answer. It waits for the daemon to take that run for the task's while the send has no answer
// (the claim working, the task confirmed under the prompt's delivery), and answers the fixture, the
// shim, the prompt and the moment its frame reached the shim.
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

// newerTaskDuringTheSend is step 1, `the newer task during the send`: before the send's wait runs
// out, with the shim's own run started and the prompt unanswered, a newer operator's task is
// answered 409 "a delivery is already pending", and the pending task keeps its id. A daemon that
// takes the run for the pending task's lets the newer task take its place (supervise's queue): it
// answers 200, and the step fails at replaced-during-send.
func (r *parkedLive) newerTaskDuringTheSend() {
	f, _, task, reached := r.parked()
	if waited := time.Since(reached); waited >= parkedRPCTimeout {
		r.t.Fatalf("the setup took %s from the prompt's arrival, past the send's %s wait, so the newer task cannot come during the send", waited.Round(time.Millisecond), parkedRPCTimeout)
	}
	status, body := f.deliver(parkedNewerTask)
	answered := time.Since(reached)
	held := f.claimView()
	if heldLines, lostLines := f.sendEnds(task.DeliveryID); heldLines+lostLines > 0 {
		r.t.Fatalf("the send of delivery %s had ended when the newer task was answered (%s after the prompt came), so it did not come during the send", task.DeliveryID, answered.Round(time.Millisecond))
	}
	r.note("%s after the prompt came, its send unanswered, a newer operator's task was answered %d %s; the claim is %s holding %s",
		answered.Round(time.Millisecond), status, strings.TrimSpace(body), held.State, pendingOf(held.Pending, task.DeliveryID))
	if status != http.StatusConflict || !strings.Contains(body, "a delivery is already pending") || held.Pending == nil || held.Pending.ID != task.DeliveryID {
		r.fails("replaced-during-send", "the newer task was answered %d, and the pending task is %s; want 409 %q, and the pending task kept under its delivery %s",
			status, pendingOf(held.Pending, task.DeliveryID), "a delivery is already pending", task.DeliveryID)
	}
}

// hold is step 2, `the hold`: the send's wait runs out with the shim's run still going. The
// daemon's log holds the held line for the delivery and no lost line, the claim view counts no
// failed send, and a newer operator's task is answered 409 with the pending task kept under its
// id. A daemon that takes the send's end for a lost prompt writes the lost line and counts one
// failed send, and the step fails at held-line.
func (r *parkedLive) hold() {
	f, _, task, _ := r.parked()
	f.awaitSendEnd(task)
	held, lost := f.sendEnds(task.DeliveryID)
	view := f.claimView()
	if lost > 0 {
		// A daemon that writes the lost line counts the failed send in the claim write after that
		// line, so the view waits for that write, and the record names what that daemon did rather
		// than how far its write had got.
		testwait.Holds(parkedRecordWithin, 25*time.Millisecond, func() bool {
			view = f.claimView()
			return sendFailures(view.Pending) > 0
		})
	}
	r.note("the send's %s wait ran out with the shim's run still going: the log holds %s and %s for delivery %s; the claim is %s holding %s, %d failed sends",
		parkedRPCTimeout, lineCount(held, "held line"), lineCount(lost, "lost line"), task.DeliveryID, view.State, pendingOf(view.Pending, task.DeliveryID), sendFailures(view.Pending))
	if held != 1 || lost != 0 || sendFailures(view.Pending) != 0 {
		r.fails("held-line", "at the send's end the log holds %s and %s, and the pending task counts sendFailures %d; want one held line %q for delivery %s, no lost line %q and sendFailures 0",
			lineCount(held, "held line"), lineCount(lost, "lost line"), sendFailures(view.Pending), parkedHeldLine, task.DeliveryID, parkedLostLine)
	}
	status, body := f.deliver(parkedNewerTask)
	after := f.claimView()
	r.note("while the prompt is held, a newer operator's task was answered %d %s; the claim holds %s", status, strings.TrimSpace(body), pendingOf(after.Pending, task.DeliveryID))
	if status != http.StatusConflict || !strings.Contains(body, "a delivery is already pending") || after.Pending == nil || after.Pending.ID != task.DeliveryID {
		r.fails("held-line", "while the prompt is held the newer task was answered %d, and the pending task is %s; want 409 %q, and the pending task kept under its delivery %s",
			status, pendingOf(after.Pending, task.DeliveryID), "a delivery is already pending", task.DeliveryID)
	}
}

// turnThatSettles is step 3, `the turn that settles the task`: once the send's wait has run out,
// the shim's run ends, and the shim answers the prompt, starts its turn, ends it and sends its
// result. The task retires as served at that turn's end and goes no more, the budgets read 0, one
// prompt of it reached the agent, and, the step's last assertion, the hold-end line of the
// delivery names the end `result`. A daemon that holds no prompt settles the task too, sending it
// again at the run's end, acknowledged through the dedupe's fan-out, and the step fails at the
// hold-end line alone.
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
	var ends []string
	testwait.Holds(liveSettle, 50*time.Millisecond, func() bool {
		ends = f.holdEnds(task.DeliveryID)
		return slices.Equal(ends, []string{"result"})
	})
	if !slices.Equal(ends, []string{"result"}) {
		r.fails("hold-end-result", "the log holds %s for delivery %s; want one hold-end line %q with the end result",
			holdEndsOf(ends), task.DeliveryID, parkedHoldEndLine)
	}
	r.note("the log holds one hold-end line for delivery %s, with the end result", task.DeliveryID)
}

// turnThatNeverStarts is step 4, `the turn that never starts`: once the send's wait has run out,
// the shim's run ends and no turn starts. No prompt frame reaches the shim within one wait after
// the run's end; the daemon then asks get_state, which the shim answers not streaming. That
// answer releases the held prompt: the claim's pending task counts one failed send
// (release-failed-send), no prompt frame of the task comes within one wait of it, before any sweep
// (sent-at-release), and the next sweep sends the task again under the same delivery id
// (sent-at-sweep). A daemon that holds no prompt sends a prompt frame at the run's end, before any
// get_state, and the step fails at sent-at-run-end.
func (r *parkedLive) turnThatNeverStarts() {
	f, a, task, _ := r.parked()
	f.awaitSendEnd(task)
	ended := a.endRun()
	r.note("the send's wait ran out; the shim's run then ended, and no turn starts")
	for until := ended.Add(parkedRPCTimeout); time.Now().Before(until); time.Sleep(25 * time.Millisecond) {
		early := a.taskFrames(ended)
		if len(early) == 0 {
			continue
		}
		if asked, ok := a.firstGetState(ended); !ok || asked.at.After(early[0].at) {
			r.fails("sent-at-run-end", "a prompt frame of the task came before any get_state question, %s after the run's end, under delivery %s",
				early[0].at.Sub(ended).Round(time.Millisecond), early[0].prompt.DeliveryID)
		}
		r.fails("sent-at-run-end", "a prompt frame of the task came %s after the run's end, within one wait (%s) of it, under delivery %s",
			early[0].at.Sub(ended).Round(time.Millisecond), parkedRPCTimeout, early[0].prompt.DeliveryID)
	}
	r.note("no prompt frame of the task reached the connection within one wait (%s) of the run's end", parkedRPCTimeout)
	var asked parkedFrame
	if !testwait.Holds(parkedWait, 25*time.Millisecond, func() bool {
		var ok bool
		asked, ok = a.firstGetState(ended)
		return ok
	}) {
		r.fails("sent-at-run-end", "no get_state question came within %s of the run's end", parkedWait)
	}
	r.note("the daemon asked get_state %s after the run's end, and the shim answered not streaming", asked.at.Sub(ended).Round(time.Millisecond))

	var view api.OperatorClaim
	if !testwait.Holds(parkedRecordWithin, 25*time.Millisecond, func() bool {
		view = f.claimView()
		return view.Pending != nil && view.Pending.ID == task.DeliveryID && view.Pending.SendFailures == 1
	}) {
		r.fails("release-failed-send", "%s after the get_state question the claim is %s holding %s, which counts sendFailures %d; want the pending task under its delivery %s counting sendFailures 1, the release of its held prompt with no turn",
			parkedRecordWithin, view.State, pendingOf(view.Pending, task.DeliveryID), sendFailures(view.Pending), task.DeliveryID)
	}
	released := time.Now()
	r.note("the claim's pending task counts one failed send, with the error %q", view.Pending.LastSendError)

	time.Sleep(parkedRPCTimeout)
	if early := a.taskFrames(ended); len(early) > 0 {
		r.fails("sent-at-release", "a prompt frame of the task came %s after the get_state question, before any sweep, under delivery %s; want none until the next sweep",
			early[0].at.Sub(asked.at).Round(time.Millisecond), early[0].prompt.DeliveryID)
	}
	r.note("no prompt frame of the task reached the connection in the %s after the release was counted", time.Since(released).Round(time.Millisecond))

	swept := time.Now()
	f.sweep()
	var again []parkedFrame
	if !testwait.Holds(parkedWait, 25*time.Millisecond, func() bool {
		again = a.taskFrames(swept)
		return len(again) > 0
	}) {
		view = f.claimView()
		r.fails("sent-at-sweep", "no prompt frame of the task came within %s of the sweep; the claim is %s holding %s",
			parkedWait, view.State, pendingOf(view.Pending, task.DeliveryID))
	}
	if again[0].prompt.DeliveryID != task.DeliveryID {
		r.fails("sent-at-sweep", "the task's prompt frame came again under delivery %s at the sweep; want the held prompt's, %s", again[0].prompt.DeliveryID, task.DeliveryID)
	}
	r.note("the next sweep sent the task again %s after it, under the same delivery %s; the log holds %s for it",
		again[0].at.Sub(swept).Round(time.Millisecond), task.DeliveryID, holdEndsOf(f.holdEnds(task.DeliveryID)))
}

// lateBusyRefusal is step 5, `the late busy refusal`: once the send's wait has run out, the shim,
// its run still going, refuses the prompt with code session_busy. The hold-end line names the end
// `refusal`; the task is not sent while the run goes on, and goes again when it ends; the budgets
// read 0. Over a daemon whose connection waits on no answer of that request, the refusal never
// reaches the claim, no hold-end line comes within the step's wait, and the step fails at
// hold-end-refusal.
func (r *parkedLive) lateBusyRefusal() {
	f, a, task, _ := r.parked()
	f.awaitSendEnd(task)
	refused := time.Now()
	a.busy(task)
	r.note("the send's wait ran out; the shim, its run still going, then refused the prompt with code %s", shimwire.CodeSessionBusy)
	var ends []string
	if !testwait.Holds(parkedRefusalWithin, 50*time.Millisecond, func() bool {
		ends = f.holdEnds(task.DeliveryID)
		return len(ends) > 0
	}) {
		r.fails("hold-end-refusal", "no hold-end line with the end refusal came within %s of the busy refusal; the log holds %s for delivery %s",
			parkedRefusalWithin, holdEndsOf(ends), task.DeliveryID)
	}
	if !slices.Equal(ends, []string{"refusal"}) {
		r.fails("hold-end-refusal", "the log holds %s for delivery %s; want one hold-end line %q with the end refusal",
			holdEndsOf(ends), task.DeliveryID, parkedHoldEndLine)
	}
	r.note("the log holds one hold-end line for delivery %s, with the end refusal", task.DeliveryID)
	time.Sleep(parkedRPCTimeout)
	if early := a.taskFrames(refused); len(early) > 0 {
		r.fails("sent-again", "the task was sent again %s after the busy refusal, while the shim's run went on; want it sent when the run ends",
			early[0].at.Sub(refused).Round(time.Millisecond))
	}
	ended := a.endRun()
	var again []parkedFrame
	if !testwait.Holds(parkedWait, 25*time.Millisecond, func() bool {
		again = a.taskFrames(ended)
		return len(again) > 0
	}) {
		view := f.claimView()
		r.fails("sent-again", "no prompt frame of the task came within %s of the run's end; the claim is %s holding %s",
			parkedWait, view.State, pendingOf(view.Pending, task.DeliveryID))
	}
	r.note("nothing of the task came in the %s the run went on after the refusal; the run then ended, and the task went again %s after, under delivery %s",
		parkedRPCTimeout, again[0].at.Sub(ended).Round(time.Millisecond), again[0].prompt.DeliveryID)
	r.noCharge(f)
	r.note("the budgets read 0")
}

// lostConnection is step 6, `the lost connection`, on a setup of its own with no run of the
// agent's, since a working claim's hello sends nothing (supervise's reconnectedMidTurn): the
// pending task's prompt reaches the idle shim, which closes its connection before the send's wait
// runs out. The send's end writes the lost line and no held line and counts one failed send, and
// the task reaches the connection again at the shim's next hello. A daemon that holds no prompt
// passes it too, and the script's negative control requires that pass.
func (r *parkedLive) lostConnection() {
	f := r.fixture()
	a := f.agent()
	f.deliverPending()
	task := a.prompt("the pending task's prompt")
	a.hangUp()
	r.note("the pending task's prompt reached the idle shim (delivery %s), which closed its connection before the send's wait ran out", task.DeliveryID)
	f.awaitSendEnd(task)
	held, lost := f.sendEnds(task.DeliveryID)
	view := f.claimView()
	r.note("the send ended: the log holds %s and %s for delivery %s; the claim is %s holding %s, %d failed sends",
		lineCount(lost, "lost line"), lineCount(held, "held line"), task.DeliveryID, view.State, pendingOf(view.Pending, task.DeliveryID), sendFailures(view.Pending))
	if lost != 1 || held != 0 || sendFailures(view.Pending) != 1 {
		r.fails("lost", "at the send's end the log holds %s and %s, and the pending task counts sendFailures %d; want one lost line %q for delivery %s, no held line and sendFailures 1",
			lineCount(lost, "lost line"), lineCount(held, "held line"), sendFailures(view.Pending), parkedLostLine, task.DeliveryID)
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
