package daemon

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/launcherwire"

	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/agentrun/agentruntest"
	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type startAgainRig struct {
	*taskNoticeRig
	*roleDaemon
	t       *testing.T
	running *workerRun

	mu         sync.Mutex
	up         *taskwayRuns
	dead       bool
	loses      bool
	unanswered bool
	silent     chan struct{}
	said       agentrun.State
	orders     agentrun.Orders
	ended      string
	connection uint64
}

func newStartAgainRig(t *testing.T, rows ...store.SavedTaskLaunch) *startAgainRig {
	t.Helper()
	notices := newTaskNoticeRig(t, givesWork, rows)
	r := &startAgainRig{taskNoticeRig: notices, t: t, roleDaemon: &roleDaemon{role: notices.token, open: make(chan struct{})}}
	notices.authority.textRead, notices.authority.current = true, rows
	r.daemonStarts()
	r.running = runWorker(t, r)
	return r
}

func (r *startAgainRig) daemonStarts() {
	r.t.Helper()
	r.newDaemon(r.notices.launches, givesWork)
	runs := newTaskwayRuns()
	runs.serve(r.notices.agents, r.notices.registry, func(claim.Token, supervise.Event) bool { return true }, r.ends, time.Now, quietLogger())
	runs.decide(r.notices.launches, func(claim.Token) (supervise.Claim, bool) { return workingClaim(), true }, givesWork, r.authority)
	r.notices.refusals = runs.refusals
	runs.tellAgain(r.notices.shorten)
	r.connects(runs)
}

func (r *startAgainRig) connects(runs *taskwayRuns) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.up = runs
	r.connection++
	r.tellState()
}

func (r *startAgainRig) daemonStops() (back func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	runs := r.up
	r.up = nil
	return func() { r.connects(runs) }
}

func (r *startAgainRig) tellState() {
	if r.up == nil || r.dead || r.said.Conversation == "" {
		return
	}
	r.up.AgentStateTold(r.token, "pod-8", r.connection, shimwire.LauncherChild{Generation: startTaskGeneration, PID: 42,
		Agent: &shimwire.LauncherAgent{Session: startTaskSession, Conversation: r.said.Conversation, Turn: r.said.Turn, Ended: r.said.Ended,
			Compacting: r.said.Compacting}})
}

func (r *startAgainRig) Changed(state agentrun.State) {
	r.mu.Lock()
	r.said = state
	r.tellState()
	r.mu.Unlock()
	r.roleDaemon.Changed(state)
}

func (r *startAgainRig) Opened(orders agentrun.Orders) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.orders = orders
}

func (r *startAgainRig) StartTask(ctx context.Context) (agentrun.StartAnswer, error) {
	r.mu.Lock()
	runs, loses, silent := r.up, r.loses, r.silent
	r.mu.Unlock()
	if silent != nil {
		close(silent)
		<-ctx.Done()
		return agentrun.StartAnswer{}, ctx.Err()
	}
	if runs == nil {
		return agentrun.StartAnswer{}, errors.New("no daemon connection is up to carry it")
	}
	answer := runs.StartTask(ctx, r.token, "pod-8", shimwire.LauncherStartTask{ID: "ask-1", Generation: startTaskGeneration, Session: startTaskSession})
	switch {
	case loses:
		return agentrun.StartAnswer{}, errors.New("the connection broke before the answer")
	case answer.State == shimwire.StartTaskMayStart:
		return agentrun.StartAnswer{Launch: journal.Launch{Issue: answer.Launch.Issue, Task: answer.Launch.Task,
			Attempt: answer.Launch.Attempt, Number: answer.Launch.Launch, BindingID: answer.Launch.BindingID}}, nil
	}
	return agentrun.StartAnswer{Wait: answer.Reason}, nil
}

func (r *startAgainRig) TurnEnded(ctx context.Context, end journal.End) error {
	r.mu.Lock()
	runs, dead := r.up, r.dead
	r.mu.Unlock()
	switch {
	case dead:
		return nil
	case runs == nil:
		return errors.New("no daemon connection is up to carry it")
	}
	line := shimwire.LauncherTurnEnd{Turn: end.Turn, Number: end.Number, Reason: end.Reason, At: end.At, NextTry: end.NextTry, Compaction: end.Compaction, Cancelled: end.Cancelled}
	if end.Error != (journal.TurnError{}) {
		line.Error = &shimwire.LauncherTurnError{Code: end.Error.Code, Message: end.Error.Message}
	}
	if end.Launch != (journal.Launch{}) {
		line.Launch = &shimwire.LauncherTaskLaunch{BindingID: end.Launch.BindingID, TaskLaunch: claim.TaskLaunch{
			Issue: end.Launch.Issue, Task: end.Launch.Task, Attempt: end.Launch.Attempt, Launch: end.Launch.Number}}
	}
	if err := runs.TurnEnded(ctx, r.token, "pod-8", shimwire.LauncherTurnEnded{ID: end.Turn, Generation: startTaskGeneration,
		Session: startTaskSession, End: line}); err != nil {
		return err
	}
	if end.Reason == launcherwire.EndReasonInterrupted {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ended = end.Turn
	return nil
}

func (r *startAgainRig) SendReport(context.Context, string, json.RawMessage) (int, string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.unanswered {
		return 0, "", errors.New("Dispatch does not answer")
	}
	return http.StatusConflict, `{"code":"RUN_REPORT_CONFLICT"}`, nil
}

func (r *startAgainRig) dials(says any) net.Conn {
	r.t.Helper()
	conn, err := net.Dial("unix", filepath.Join(filepath.Dir(r.running.saved), "agent.sock"))
	if err != nil {
		r.t.Fatal(err)
	}
	line, err := json.Marshal(says)
	if err != nil {
		r.t.Fatal(err)
	}
	if _, err := conn.Write(append(line, '\n')); err != nil {
		r.t.Fatal(err)
	}
	return conn
}

func (r *startAgainRig) asks() launcherwire.StartTaskAnswer {
	r.t.Helper()
	conn := r.dials(launcherwire.StartTaskRequest{ID: uuid.NewString()})
	defer func() { _ = conn.Close() }()
	said, err := bufio.NewReader(conn).ReadBytes('\n')
	if err != nil {
		r.t.Fatal(err)
	}
	answer, err := launcherwire.DecodeStartTaskAnswer(said)
	if err != nil {
		r.t.Fatal(err)
	}
	return answer
}

func (r *startAgainRig) starts() {
	r.t.Helper()
	if answer, may := r.asks().(launcherwire.MayStart); !may {
		r.t.Fatalf("got the answer %+v, want may-start", answer)
	}
}

func (r *startAgainRig) startsUnheard() {
	r.t.Helper()
	conn := r.dials(launcherwire.StartTaskRequest{ID: uuid.NewString()})
	r.t.Cleanup(func() { _ = conn.Close() })
	testwait.Eventually(r.t, "the launcher saves that the agent may start", func() bool {
		state, err := os.ReadFile(filepath.Join(r.running.journal, "state.json"))
		return err == nil && strings.Contains(string(state), "binding-1")
	})
}

func (r *startAgainRig) waits() {
	r.t.Helper()
	if answer, may := r.asks().(launcherwire.MayStart); may {
		r.t.Fatalf("got the answer %+v, want no start", answer)
	}
}

func (r *startAgainRig) asksASilentDaemon() {
	r.t.Helper()
	asked := make(chan struct{})
	r.mu.Lock()
	r.silent = asked
	r.mu.Unlock()
	conn := r.dials(launcherwire.StartTaskRequest{ID: uuid.NewString()})
	r.t.Cleanup(func() { _ = conn.Close() })
	testwait.Receive(r.t, "the launcher asks the daemon", asked)
	r.mu.Lock()
	r.silent = nil
	r.mu.Unlock()
}

func (r *startAgainRig) asksWithAFullDisk() {
	r.t.Helper()
	if err := os.Mkdir(filepath.Join(r.running.journal, "state.json.new"), 0o700); err != nil {
		r.t.Fatal(err)
	}
	r.waits()
}

func (r *startAgainRig) turn(does func()) (before string) {
	r.t.Helper()
	r.mu.Lock()
	before = r.said.Ended
	r.mu.Unlock()
	r.running.host.agent.Work(func(turn *agentruntest.Turn) agentruntest.Outcome {
		testwait.Eventually(r.t, "the launcher sees the turn", func() bool {
			r.mu.Lock()
			defer r.mu.Unlock()
			return r.said.Turn != ""
		})
		does()
		return turn.Reply("Done.")
	})
	return before
}

func (r *startAgainRig) rests(before string) {
	r.t.Helper()
	testwait.Eventually(r.t, "the daemon has the end of the turn, and the agent rests", func() bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		return r.said.Turn == "" && r.said.Ended != before && r.said.Ended == r.ended
	})
}

func (r *startAgainRig) works(does func()) {
	r.t.Helper()
	r.rests(r.turn(does))
}

func (r *startAgainRig) dies(does func()) {
	r.t.Helper()
	died := r.running.journal + ".died"
	before := r.turn(func() {
		does()
		r.mu.Lock()
		r.dead = true
		r.mu.Unlock()
		if err := os.CopyFS(died, os.DirFS(r.running.journal)); err != nil {
			r.t.Error(err)
		}
		r.running.kill()
	})
	if err := testwait.Receive(r.t, "the launcher's run ends", r.running.returned); err == nil {
		r.t.Fatal("the run of a program that was killed ended without an error")
	}
	if err := errors.Join(os.RemoveAll(r.running.journal), os.Rename(died, r.running.journal)); err != nil {
		r.t.Fatal(err)
	}
	r.mu.Lock()
	conversation := r.said.Conversation
	r.said, r.dead = agentrun.State{}, false
	r.mu.Unlock()
	r.running.start(conversation)
	r.rests(before)
}

func (r *startAgainRig) dispatchSays(err error) { r.authority.err = err }

func TestAnAgentThatReadItsTaskAndCouldNotStartHearsWhenItCan(t *testing.T) {
	t.Parallel()
	forbidden := &dispatch.Error{Status: http.StatusForbidden, Code: "RUN_REPORT_FORBIDDEN"}
	held := &dispatch.Error{Status: http.StatusConflict, Code: "RUN_REPORT_CONFLICT"}
	for name, order := range map[string]func(r *startAgainRig){
		"Dispatch refused the start": func(r *startAgainRig) {
			r.dispatchSays(forbidden)
			r.waits()
		},
		"the daemon starts again after the refusal": func(r *startAgainRig) {
			r.dispatchSays(forbidden)
			r.waits()
			r.passes(time.Minute)
			r.daemonStarts()
			r.passes(time.Minute)
		},
		"the daemon is away when the agent asks after the message": func(r *startAgainRig) {
			r.dispatchSays(forbidden)
			r.waits()
			r.dispatchSays(nil)
			r.passes(time.Minute)
			back := r.daemonStops()
			r.waits()
			back()
		},
		"the daemon is away at the first question after it was read": func(r *startAgainRig) {
			back := r.daemonStops()
			r.waits()
			back()
		},
		"the answer that it may start gets lost": func(r *startAgainRig) {
			r.dispatchSays(forbidden)
			r.waits()
			r.dispatchSays(nil)
			r.loses = true
			r.waits()
			r.loses = false
		},
		"Dispatch held the launch, so no task was there": func(r *startAgainRig) {
			r.dispatchSays(held)
			r.waits()
			r.passes(time.Minute)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newStartAgainRig(t)
			r.works(func() {
				r.starts()
				r.passes(10 * time.Minute)
				r.wantHeard(t, "while the agent works at its task", 0, 0)
				order(r)
				r.dispatchSays(nil)
			})
			r.passes(6 * time.Minute)
			r.wantHeard(t, "when the agent may start its task", 1, 0)
			r.works(func() {
				r.starts()
				r.passes(time.Hour)
			})
			r.wantHeard(t, "while the agent works at its task again", 1, 0)
			r.passes(time.Hour)
			r.wantHeard(t, "after a second turn without a report", 1, 1)
		})
	}
}

func TestAnAgentHearsOfItsTaskHoweverItsLauncherDies(t *testing.T) {
	t.Parallel()
	for name, does := range map[string]func(*startAgainRig){
		"the agent has the answer that it may start":         (*startAgainRig).starts,
		"the agent did not get the answer that it may start": (*startAgainRig).startsUnheard,
		"it waits for the daemon's answer":                   (*startAgainRig).asksASilentDaemon,
		"its disk took no answer":                            (*startAgainRig).asksWithAFullDisk,
	} {
		t.Run(name+", and the agent had read its task", func(t *testing.T) {
			t.Parallel()
			r := newStartAgainRig(t)
			r.dies(func() { does(r) })
			r.passes(time.Hour)
			r.wantHeard(t, "an hour after the launcher's end", 1, 0)
			if kinds := r.kinds(t); kinds[0] != "report-missing" {
				t.Errorf("the agent got the message %q, want report-missing", kinds[0])
			}
			r.works(func() {})
			r.passes(time.Hour)
			r.wantHeard(t, "after one more turn", 1, 1)
		})
		t.Run(name+", and the agent had not read its task", func(t *testing.T) {
			t.Parallel()
			r := newStartAgainRig(t)
			r.authority.textRead = false
			r.dies(func() { does(r) })
			r.passes(time.Hour)
			told := r.kinds(t)
			if len(told) < 2 || slices.Contains(told, "report-missing") {
				t.Fatalf("nobody read the task, and the agent got the messages %q, want each time that its task waits", told)
			}
			r.works(r.starts)
			r.passes(time.Hour)
			if later := strings.Join(r.kinds(t)[len(told):], " "); later != "report-missing" {
				t.Errorf("the agent might start, ended its turn and got the messages %q, want one question for its report", later)
			}
			r.works(func() {})
			r.passes(time.Hour)
			r.wantHeard(t, "after one more turn", len(told)+1, 1)
		})
	}
}

func TestAnAgentIsAskedWhenItsReportCommandGotTheRefusalItself(t *testing.T) {
	t.Parallel()
	r := newStartAgainRig(t)
	r.works(func() {
		r.starts()
		path := r.running.save(savedReportFile(t, func(saved *launcherwire.SavedReport) {
			saved.Issue, saved.Attempt, saved.Launch = startTaskIssue, startTaskAttempt, 1
		}))
		if answer, waits := r.asks().(launcherwire.MustWait); !waits || !strings.Contains(answer.Reason, "A message about it comes") {
			t.Fatalf("got the answer %+v, want that a message about the refusal comes", answer)
		}
		answer, err := json.Marshal(launcherwire.SavedAnswer{Status: http.StatusConflict, Body: `{"code":"RUN_REPORT_CONFLICT"}`, At: time.Now().UTC()})
		if err := errors.Join(err, os.WriteFile(path, answer, 0o600)); err != nil {
			t.Fatal(err)
		}
	})
	r.passes(time.Hour)
	r.wantHeard(t, "an hour after the turn of the report", 1, 0)
	if kinds := r.kinds(t); kinds[0] != "report-missing" {
		t.Errorf("the agent got the message %q, want report-missing", kinds[0])
	}
}

func TestTheStartOfASecondTaskDoesNotEndTheWordAboutTheFirst(t *testing.T) {
	t.Parallel()
	first := startTaskLaunchRow(mustClaimToken(t, startTaskIssue, claim.RoleImplementer), startTaskSession, startTaskGeneration)
	second := first
	second.Task, second.Attempt, second.BindingID = "test", "attempt-2", "binding-2"
	r := newStartAgainRig(t, first, second)
	r.authority.errOf = map[string]error{first.BindingID: &dispatch.Error{Status: http.StatusForbidden, Code: "RUN_REPORT_FORBIDDEN"}}
	r.works(r.starts)
	r.board.Attempts[1].Report = &report.Receipt{ID: "report-2", Issue: startTaskIssue, Run: second.Attempt, Launch: 1,
		Session: startTaskSession, Status: report.Applied}
	r.passes(10 * time.Minute)
	r.wantHeard(t, "while Dispatch refuses the first task", 0, 0)
	r.authority.errOf = nil
	r.passes(10 * time.Minute)
	r.wantHeard(t, "when the first task may start", 1, 0)
	if !strings.Contains(r.sent[0].Text, first.Attempt) {
		t.Errorf("the message does not name the first task:\n%s", r.sent[0].Text)
	}
}

func TestAnAgentIsToldOfNoTaskWhileDispatchHoldsItsLaunch(t *testing.T) {
	t.Parallel()
	for name, refused := range map[string]*dispatch.Error{
		"forbidden": {Status: http.StatusForbidden, Code: "RUN_REPORT_FORBIDDEN"},
		"conflict":  {Status: http.StatusConflict, Code: "RUN_REPORT_CONFLICT"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newStartAgainRig(t)
			r.works(func() {
				r.starts()
				r.dispatchSays(refused)
				r.waits()
			})
			asked := r.authority.asked
			r.passes(10 * time.Minute)
			if len(r.sent) != 0 {
				t.Errorf("Dispatch refuses the launch, and the agent got %d messages about it", len(r.sent))
			}
			if got := r.authority.asked - asked; got == 0 || got > 21 {
				t.Errorf("Dispatch was asked %d times in 10 minutes, want once every 30 seconds", got)
			}
		})
	}
}

func TestAnAgentWhoseReportHasNoAnswerYetIsNotAskedForIt(t *testing.T) {
	t.Parallel()
	r := newStartAgainRig(t)
	r.unanswered = true
	r.works(r.starts)
	before := r.turn(func() {
		r.running.save(savedReportFile(t, func(saved *launcherwire.SavedReport) {
			saved.Issue, saved.Attempt, saved.Launch = startTaskIssue, startTaskAttempt, 1
		}))
	})
	testwait.Eventually(t, "the daemon hears that the turn is over", func() bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		return r.said.Turn == "" && r.said.Ended != before
	})
	r.passes(10 * time.Minute)
	r.wantHeard(t, "ten minutes after a turn whose report has no answer", 0, 0)
	if ends := r.ends.ends(); len(ends) != 1 {
		t.Fatalf("the daemon has the ends of %d turns, want only the one before the report", len(ends))
	}
}

func (r *startAgainRig) personStops(conversation, turn string) {
	conn := r.dials(launcherwire.StopRequest{ID: uuid.NewString(), Conversation: conversation, Turn: turn})
	r.t.Cleanup(func() { _ = conn.Close() })
}

func (r *startAgainRig) controllerCancels(conversation, turn string) {
	r.mu.Lock()
	orders := r.orders
	r.mu.Unlock()
	go func() { _, _ = orders.CancelTurn(context.Background(), conversation, turn) }()
}

func (r *startAgainRig) isStopped(stop func(conversation, turn string)) (turn string) {
	r.t.Helper()
	open := make(chan string, 1)
	r.running.host.agent.Work(func(turn *agentruntest.Turn) agentruntest.Outcome {
		var said agentrun.State
		testwait.Eventually(r.t, "the launcher sees the turn", func() bool {
			r.mu.Lock()
			defer r.mu.Unlock()
			said = r.said
			return said.Turn != ""
		})
		stop(said.Conversation, said.Turn)
		open <- said.Turn
		return turn.Hold()
	})
	turn = testwait.Receive(r.t, "the turn is stopped", open)
	testwait.Eventually(r.t, "the daemon has the end of the stopped turn", func() bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		return r.ended == turn && r.said == agentrun.State{Conversation: r.said.Conversation, Ended: turn}
	})
	return turn
}

func TestAnAgentWhoseTurnTheControllerCancelledIsAskedForItsReport(t *testing.T) {
	t.Parallel()
	r := newStartAgainRig(t)
	r.isStopped(r.controllerCancels)
	r.passes(time.Hour)
	r.wantHeard(t, "an hour after the controller cancelled its turn", 1, 0)
	r.isStopped(r.controllerCancels)
	r.passes(time.Hour)
	r.wantHeard(t, "an hour after the controller cancelled its next turn", 1, 1)
	r.isStopped(r.personStops)
	r.passes(time.Hour)
	r.wantHeard(t, "an hour after a person stopped its third turn", 1, 1)
}

func (r *startAgainRig) compacts() {
	r.t.Helper()
	r.running.host.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
		turn.Compaction("completed")
		return agentruntest.Outcome{}
	}
	r.mu.Lock()
	orders, conversation, before := r.orders, r.said.Conversation, r.ended
	r.mu.Unlock()
	if done, err := orders.Compact(r.t.Context(), conversation, "Keep the task."); err != nil || !done.Done {
		r.t.Fatalf("the compaction gave %+v, %v, want that it is done", done, err)
	}
	testwait.Eventually(r.t, "the daemon has the end of the compaction", func() bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		return r.said.Turn == "" && r.ended != before
	})
}

func (r *startAgainRig) namesNoEndedTurn() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.said.Ended = ""
	r.tellState()
}

func TestTheArchitectHearsOfAModelErrorAfterWhichTheAgentCompacts(t *testing.T) {
	t.Parallel()
	r := newStartAgainRig(t)
	r.running.host.agent.Work(func(*agentruntest.Turn) agentruntest.Outcome { return agentruntest.Overloaded() })
	testwait.Eventually(t, "the daemon has the end of the failed turn, and the agent rests", func() bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		return r.said.Turn == "" && r.said.Ended != "" && len(r.ends.ends()) == 1
	})
	r.compacts()
	r.passes(time.Hour)
	r.wantHeard(t, "an hour after the compaction that followed the failed turn", 0, 1)
	r.wantArchitectReads(t, startTaskAttempt, "ended in a model error", "529 Overloaded")
	r.namesNoEndedTurn()
	r.passes(time.Hour)
	r.wantHeard(t, "an hour after a launcher on a new disk, which knows no ended turn", 0, 1)
}

func TestNobodyHearsOfAnAgentThatCompactsAfterAPersonsStop(t *testing.T) {
	t.Parallel()
	r := newStartAgainRig(t)
	r.isStopped(r.personStops)
	r.passes(time.Hour)
	r.wantHeard(t, "an hour after a person stopped the agent", 0, 0)

	r.compacts()
	r.passes(time.Hour)
	r.wantHeard(t, "an hour after the compaction of the stopped agent", 0, 0)
	r.namesNoEndedTurn()
	r.passes(time.Hour)
	r.wantHeard(t, "an hour after a launcher on a new disk, which knows no ended turn", 0, 0)

	r.works(func() {})
	r.passes(time.Hour)
	r.wantHeard(t, "an hour after its next turn", 1, 0)
}
