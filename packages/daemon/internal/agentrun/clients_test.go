package agentrun_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/acpclient"
	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/agentrun/agentruntest"
)

type viewer struct {
	r    *rig
	conn net.Conn
	log  string
	last int64
	held []string
	from string

	commands []string
	joined   json.RawMessage

	mu      sync.Mutex
	asked   int
	answers map[string]json.RawMessage
	refused map[string]*acp.RequestError
	lines   []string
	kinds   []string
	states  []string
	set     []string
	cursors map[string]string
	head    int64
	closed  bool
}

func (r *rig) view(access string) *viewer {
	r.t.Helper()
	return r.viewAs("", access)
}

func (r *rig) viewAs(person, access string) *viewer {
	r.t.Helper()
	v := &viewer{r: r, conn: r.clients.dial(), answers: make(map[string]json.RawMessage), refused: make(map[string]*acp.RequestError), cursors: make(map[string]string)}
	go v.listen()
	var joined struct {
		Meta struct {
			Log  string          `json:"dev.theorem.legion/log"`
			Last int64           `json:"dev.theorem.legion/last"`
			From json.RawMessage `json:"dev.theorem.legion/sources"`
			Held []struct {
				Update struct {
					Options []struct {
						Value string `json:"currentValue"`
					} `json:"configOptions"`
					Commands []struct {
						Name string `json:"name"`
					} `json:"availableCommands"`
				} `json:"update"`
			} `json:"dev.theorem.legion/state"`
		} `json:"_meta"`
	}
	meta := map[string]any{legionacp.KeyAccess: access}
	if person != "" {
		meta[legionacp.KeyActingFor] = person
	}
	v.call(&joined, legionacp.MethodAttach, map[string]any{"_meta": meta})
	v.log, v.last, v.from = joined.Meta.Log, joined.Meta.Last, string(joined.Meta.From)
	v.joined = r.stateAt(v)
	for _, line := range joined.Meta.Held {
		for _, option := range line.Update.Options {
			v.held = append(v.held, option.Value)
		}
		for _, command := range line.Update.Commands {
			v.commands = append(v.commands, command.Name)
		}
	}
	return v
}

func (v *viewer) listen() {
	lines := bufio.NewScanner(v.conn)
	lines.Buffer(nil, 4<<20)
	for lines.Scan() {
		var message struct {
			ID     json.RawMessage   `json:"id"`
			Params json.RawMessage   `json:"params"`
			Result json.RawMessage   `json:"result"`
			Error  *acp.RequestError `json:"error"`
		}
		if err := json.Unmarshal(lines.Bytes(), &message); err != nil {
			v.r.t.Errorf("the hub sent %s (%v)", lines.Text(), err)
			continue
		}
		v.mu.Lock()
		switch {
		case message.Error != nil:
			v.refused[string(message.ID)] = message.Error
		case message.ID != nil:
			v.answers[string(message.ID)] = message.Result
			v.states = append(v.states, "answer "+string(message.ID))
		default:
			v.kinds = append(v.kinds, kindOf(v.r.t, message.Params))
			if text := told(v.r.t, message.Params); text != "" {
				v.lines = append(v.lines, text)
			}
			if text := stateOf(v.r.t, message.Params); text != "" {
				v.states = append(v.states, text)
			}
			if text := settingOf(message.Params); text != "" {
				v.set = append(v.set, text)
			}
			v.reads(message.Params)
		}
		v.mu.Unlock()
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	v.closed = true
}

func kindOf(t *testing.T, params json.RawMessage) string {
	t.Helper()
	var line struct {
		Update struct {
			Kind string `json:"sessionUpdate"`
		} `json:"update"`
	}
	if err := json.Unmarshal(params, &line); err != nil {
		t.Error(err)
	}
	return line.Update.Kind
}

func told(t *testing.T, params json.RawMessage) string {
	t.Helper()
	var line struct {
		Update struct {
			Kind    string          `json:"sessionUpdate"`
			Call    string          `json:"toolCallId"`
			Turn    string          `json:"turn"`
			Message string          `json:"messageId"`
			Stop    string          `json:"stopReason"`
			Reason  string          `json:"reason"`
			State   json.RawMessage `json:"state"`
			Status  string          `json:"status"`
			Since   string          `json:"since"`
			Command string          `json:"command"`
			Output  string          `json:"output"`
			Exit    *int            `json:"exitCode"`
			Ended   string          `json:"ended"`
			Content json.RawMessage `json:"content"`
			Meta    struct {
				Turn  string `json:"dev.theorem.legion/turn"`
				Actor string `json:"dev.theorem.legion/actingFor"`
				From  int64  `json:"dev.theorem.legion/from"`
				Ended string `json:"dev.theorem.legion/taskEnded"`
			} `json:"_meta"`
		} `json:"update"`
	}
	if err := json.Unmarshal(params, &line); err != nil {
		t.Errorf("the line %s: %v", params, err)
	}
	if ended := line.Update.Meta.Ended; ended != "" {
		return fmt.Sprintf("the task of %s ended: %s", line.Update.Call, ended)
	}
	var content struct {
		Text string `json:"text"`
	}
	if strings.HasSuffix(line.Update.Kind, "_message_chunk") {
		if err := json.Unmarshal(line.Update.Content, &content); err != nil {
			t.Errorf("the line %s: %v", params, err)
		}
	}
	switch update := line.Update; update.Kind {
	case "user_message_chunk":
		if update.Meta.Actor != "" {
			return "in from " + update.Meta.Actor + ": " + content.Text
		}
		return "in: " + content.Text
	case "agent_message_chunk":
		return "out: " + content.Text
	case legionacp.UpdateTurnStarted:
		return fmt.Sprintf("begins %s for %q", update.Turn, update.Message)
	case legionacp.UpdateTurnComplete:
		return fmt.Sprintf("ends %s with %s", update.Meta.Turn, update.Stop)
	case legionacp.UpdateSessionEnded:
		return "over: " + update.Reason
	case legionacp.UpdateProgramState:
		return "the program: " + strings.Trim(string(update.State), `"`) + " since " + update.Since
	case "compaction_update":
		return "compaction " + update.Status
	case "usage_update", legionacp.UpdateMessageState, legionacp.UpdateCursor:
		return ""
	case legionacp.UpdateSessionRewound:
		return fmt.Sprintf("%s took back all from line %d on", update.Meta.Actor, update.Meta.From)
	case legionacp.UpdateShellStarted:
		return fmt.Sprintf("%s runs %q by %s", update.Message, update.Command, update.Meta.Actor)
	case legionacp.UpdateShellEnded:
		return fmt.Sprintf("%s ran %q by %s: %s", update.Message, update.Command, update.Meta.Actor, shellText(update.Output, update.Exit, update.Ended))
	default:
		return update.Kind
	}
}

func (v *viewer) send(request map[string]any) {
	v.r.t.Helper()
	v.write(request)
	synctest.Wait()
}

func (v *viewer) write(request map[string]any) {
	v.r.t.Helper()
	request["jsonrpc"] = "2.0"
	data, err := json.Marshal(request)
	if err != nil {
		v.r.t.Fatal(err)
	}
	if _, err := v.conn.Write(append(data, '\n')); err != nil {
		v.r.t.Fatal(err)
	}
}

func (v *viewer) call(result any, method string, params map[string]any) {
	v.r.t.Helper()
	v.asked++
	v.send(map[string]any{"id": v.asked, "method": method, "params": params})
	v.mu.Lock()
	answer, given := v.answers[fmt.Sprint(v.asked)]
	v.mu.Unlock()
	if !given {
		v.r.t.Fatalf("%s got no answer, or the error %v", method, v.refused[fmt.Sprint(v.asked)])
	}
	if err := json.Unmarshal(answer, result); err != nil {
		v.r.t.Fatal(err)
	}
}

func (v *viewer) stop(turn string) {
	v.r.t.Helper()
	v.send(map[string]any{"method": acp.AgentMethodSessionCancel, "params": map[string]any{
		"sessionId": v.r.opened, "_meta": map[string]any{legionacp.KeyTurn: turn},
	}})
}

func (v *viewer) earlier() (lines []string) {
	v.r.t.Helper()
	var part legionacp.SessionHistoryResult[json.RawMessage]
	v.call(&part, legionacp.MethodSessionHistory, map[string]any{"sessionId": v.r.opened, "from": 1, "to": v.last})
	for _, line := range part.Updates {
		v.reads(line)
		if text := told(v.r.t, line); text != "" {
			lines = append(lines, text)
		}
	}
	return lines
}

func (v *viewer) wants(want ...string) {
	v.r.t.Helper()
	synctest.Wait()
	v.mu.Lock()
	defer v.mu.Unlock()
	wantLines(v.r.t, v.lines, want...)
}

func wantLines(t *testing.T, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Fatalf("the client has the lines\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestEachClientSeesTheTurnsOfTheAgent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := start(t)
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			if turn.Text() == "Fail." {
				turn.Show()
				return agentruntest.Overloaded()
			}
			if turn.Text() == "Say much." {
				turn.Show()
				return agentruntest.Outcome{Stop: acp.StopReasonMaxTokens}
			}
			return turn.Reply("Done.")
		}
		first, second := r.view("write"), r.view("watch")
		began := r.turn("m-1", "Do it.").next().(launcherwire.TurnStarted)
		r.agent.Work(func(turn *agentruntest.Turn) agentruntest.Outcome { return turn.Reply("The job ended.") })
		synctest.Wait()
		own := r.daemon.ends()[1].Turn
		cut := r.turn("m-3", "Say much.").next().(launcherwire.TurnStarted)
		failed := r.turn("m-2", "Fail.").next().(launcherwire.TurnStarted)
		synctest.Wait()
		for _, v := range []*viewer{first, second} {
			v.mu.Lock()
			if len(v.lines) > 5 && strings.HasPrefix(v.lines[4], "out: ") {
				v.lines[4], v.lines[5] = v.lines[5], v.lines[4]
			}
			v.mu.Unlock()
			v.wants(
				`begins `+began.Turn+` for "m-1"`, "in: Do it.", "out: Done.", "ends "+began.Turn+" with end_turn",
				`begins `+own+` for ""`, "out: The job ended.", "ends "+own+" with end_turn",
				`begins `+cut.Turn+` for "m-3"`, "in: Say much.", "ends "+cut.Turn+" with max_tokens",
				`begins `+failed.Turn+` for "m-2"`, "in: Fail.", "ends "+failed.Turn+" with _failed",
			)
		}
	})
}

func TestTheClientsHearWhatClaudeCodeSaysOfTheEndOfABackgroundTask(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := start(t)
		v := r.view("watch")
		r.agent.Raw(map[string]any{"type": "system", "subtype": "background_tasks_changed", "uuid": "u", "tasks": []map[string]any{
			{"task_id": "b1", "task_type": "local_bash", "description": "Add"},
			{"task_id": "b2", "task_type": "local_bash", "description": "Of a subagent", "parent_task_id": "a1"},
			{"task_id": "b3", "task_type": "local_bash", "description": "From before the start"},
			{"task_id": "m1", "task_type": "monitor_mcp", "description": "Watch", "ambient": true},
			{"task_id": "b4", "task_type": "local_bash", "description": "Sleep"},
			{"task_id": "b5", "task_type": "local_bash", "description": "Fail"},
			{"task_id": "a1", "task_type": "local_agent", "description": "Wait for a command"},
			{"task_id": "a2", "task_type": "local_agent", "description": "Look"},
			{"task_id": "a3", "task_type": "local_agent", "description": "Look again"},
			{"task_id": "a4", "task_type": "local_agent", "description": "Break"},
			{"task_id": "w1", "task_type": "local_workflow", "description": "Check all"},
			{"task_id": "a5", "task_type": "local_agent", "description": "Ask another"},
			{"task_id": "a6", "task_type": "local_agent", "description": "Of a subagent", "parent_task_id": "a5"},
		}})
		for _, ended := range []map[string]any{
			{"task_id": "b1", "tool_use_id": "toolu_1", "summary": `Background command "Add" completed (exit code 0)`},
			{"task_id": "b2", "tool_use_id": "toolu_2", "summary": "A command of a subagent ended"},
			{"task_id": "b3", "tool_use_id": "toolu_3", "summary": "A command was lost", "reason": "worker_restart"},
			{"task_id": "m1", "tool_use_id": "toolu_4", "summary": "A watcher ended", "ambient": true},
			{"task_id": "f1", "tool_use_id": "toolu_5", "summary": "A command that the agent waited for ended"},
			{"task_id": "b4", "tool_use_id": "toolu_6", "summary": "Sleep", "status": "stopped"},
			{"task_id": "b5", "tool_use_id": "toolu_7", "summary": `Background command "Fail" failed with exit code 3`, "status": "failed"},
			{"task_id": "a1", "tool_use_id": "toolu_8", "summary": "I started it.", "summary_is_report": true},
			{"task_id": "a2", "tool_use_id": "toolu_9", "summary": "E42", "summary_is_report": true},
			{"task_id": "a3", "tool_use_id": "toolu_10", "summary": "Look again", "status": "stopped"},
			{"task_id": "a4", "tool_use_id": "toolu_11", "summary": "Break", "status": "failed"},
			{"task_id": "w1", "tool_use_id": "toolu_12", "summary": "All is well."},
			{"task_id": "a5", "tool_use_id": "toolu_13", "summary": "I asked.", "summary_is_report": true},
			{"task_id": "a6", "tool_use_id": "toolu_14", "summary": "I answered.", "summary_is_report": true},
		} {
			message := map[string]any{"type": "system", "subtype": "task_notification", "status": "completed", "output_file": "/tmp/o", "uuid": "u"}
			maps.Copy(message, ended)
			r.agent.Raw(message)
		}
		r.agent.Raw(map[string]any{"type": "system", "subtype": "background_tasks_changed", "uuid": "u", "tasks": []map[string]any{}})
		r.agent.Raw(map[string]any{"type": "system", "subtype": "task_notification", "status": "completed", "output_file": "/tmp/o", "uuid": "u",
			"task_id": "a1", "summary": "It is 1523.", "summary_is_report": true})
		v.wants(
			`the task of toolu_1 ended: Background command "Add" completed (exit code 0)`,
			`the task of toolu_6 ended: Background command "Sleep" was stopped`,
			`the task of toolu_7 ended: Background command "Fail" failed with exit code 3`,
			`the task of toolu_8 ended: Agent "Wait for a command" is waiting on its own background work`,
			`the task of toolu_9 ended: Agent "Look" finished`,
			`the task of toolu_10 ended: Agent "Look again" was stopped`,
			`the task of toolu_11 ended: Agent "Break" failed`,
			`the task of toolu_12 ended: Background task "Check all" finished`,
			`the task of toolu_13 ended: Agent "Ask another" finished`,
			`the task of toolu_8 ended: Agent "Wait for a command" finished`,
		)
	})
}

type namesNoPrompt struct{ agentrun.Program }

func (p namesNoPrompt) Update(update acpclient.Update) agentrun.Signal {
	p.Program.Update(update)
	return agentrun.Signal{}
}

func (p namesNoPrompt) Extension(method string, params json.RawMessage) agentrun.Signal {
	p.Program.Extension(method, params)
	return agentrun.Signal{}
}

func TestAnOldMessageWithTheSameTextProvesNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome { return turn.Reply("Done.") }
		r.launch()
		r.turn("m-1", "Do it.").next()
		if err := r.end(); err != nil {
			t.Fatal(err)
		}
		if err := os.RemoveAll(r.settings.Journal); err != nil {
			t.Fatal(err)
		}
		pass(time.Minute)
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome { return turn.Hold() }
		r.launch()
		if answer := r.turn("m-2", "Do it.").within(time.Minute); answer != nil {
			t.Fatalf("the answer is %+v, and the program did not write the message", answer)
		}
	})
}

func TestALaterMessageWithTheSameTextProvesNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.wrap = func(program agentrun.Program) agentrun.Program { return namesNoPrompt{program} }
		turns := 0
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			time.Sleep(time.Second)
			if turns++; turns > 1 {
				turn.Show()
			}
			time.Sleep(time.Second)
			return agentruntest.Outcome{}.WithoutRow()
		}
		r.launch()
		r.turn("m-1", "Do it.")
		pass(3 * time.Second)
		over := r.daemon.ends()[0].Turn
		for _, message := range []string{"m-2", "m-1"} {
			if answer, ok := r.turn(message, "Do it.").next().(launcherwire.TurnStarted); !ok || answer.Turn == over {
				t.Fatalf("%s got the answer %+v, want a turn after %s, whose prompt the program never wrote", message, answer, over)
			}
			pass(3 * time.Second)
		}
		wantPrompts(t, r, "Do it.", "Do it.", "Its ID is `m-1`")
	})
}

func TestAMessageIsProvenDuringTheTurnOfAProgramThatNamesNoPrompt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.wrap = func(program agentrun.Program) agentrun.Program { return namesNoPrompt{program} }
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			return turn.Hold()
		}
		r.launch()
		view, began := r.view("write"), time.Now()
		started, ok := r.turn("m-1", "Do it.").next().(launcherwire.TurnStarted)
		if waited := time.Since(began); !ok || waited > 3*time.Second {
			t.Fatalf("after %s the answer to the message is %+v, want that its turn started, while it runs", waited, started)
		}
		view.wants(`begins `+started.Turn+` for "m-1"`, "in: Do it.")
	})
}

func TestAClientStopsATurnThatTheProgramBegan(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := start(t)
		v := r.view("write")
		ended := make(chan struct{})
		go func() {
			defer close(ended)
			r.agent.Work((*agentruntest.Turn).Hold)
		}()
		synctest.Wait()
		turn := r.running()
		if turn == "" {
			t.Fatal("no turn runs")
		}
		v.stop(turn)
		<-ended
		pass(time.Second)
		v.wants(`begins `+turn+` for ""`, "ends "+turn+" with cancelled")
		wantReasons(t, r, launcherwire.EndReasonStopped)
	})
}

func TestAClientStopsTheTurnThatItNames(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := start(t)
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			return turn.Hold()
		}
		v := r.view("write")
		turn := r.turn("m-1", "Do it.").next().(launcherwire.TurnStarted).Turn
		v.stop("another turn")
		if r.running() != turn {
			t.Fatal("a stop that names another turn ended the one that runs")
		}
		v.stop(turn)
		v.wants(`begins `+turn+` for "m-1"`, "in: Do it.", "ends "+turn+" with cancelled")
		wantReasons(t, r, launcherwire.EndReasonStopped)
	})
}

func TestAClientSeesACompactionAndStopsTheNextOne(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			if len(r.prompts()) == 1 {
				return compacts("in_progress", "completed")(turn)
			}
			turn.Compaction("in_progress")
			outcome := turn.Hold()
			turn.Compaction("cancelled")
			return outcome
		}
		r.launch()
		v := r.view("write")
		r.wantCompaction(r.compact(), true, "")
		done := r.compact()
		first, second := r.daemon.ends()[0].Turn, r.running()
		v.stop(first)
		if r.running() != second {
			t.Fatal("a stop that names the compaction before ended the one that runs")
		}
		v.stop(second)
		r.wantCompaction(done, false, "cancelled")
		v.wants(
			fmt.Sprintf("begins %s for %q", first, first), "in from legion: /compact "+keep, "compaction in_progress", "compaction completed", "ends "+first+" with end_turn",
			fmt.Sprintf("begins %s for %q", second, second), "in from legion: /compact "+keep, "compaction in_progress", "compaction cancelled", "ends "+second+" with cancelled",
		)
	})
}

func TestAClientSeesTheModelOfAnAgentThatHasNotChangedIt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.agent.Model = "fast"
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome { return turn.Reply("Done.") }
		r.launch()
		if got := r.view("watch").held; !slices.Equal(got, []string{"fast"}) {
			t.Fatalf("a new conversation shows the models %q, want fast", got)
		}
		r.turn("m-1", "Do it.").next()
		r.crash()
		r.agent.Model = "deep"
		r.launch()
		if got := r.view("watch").held; !slices.Equal(got, []string{"deep"}) {
			t.Fatalf("the loaded conversation shows the models %q, want deep", got)
		}
	})
}

func TestAClientReadsTheConversationFromBeforeARestart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := start(t)
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			if turn.Text() == "Do it." {
				return turn.Reply("Done.")
			}
			turn.Show()
			return turn.Hold()
		}
		before := r.view("watch")
		done := r.turn("m-1", "Do it.").next().(launcherwire.TurnStarted).Turn
		if err := r.end(); err != nil {
			t.Fatal(err)
		}
		before.wants(`begins `+done+` for "m-1"`, "in: Do it.", "out: Done.", "ends "+done+" with end_turn", "over: stopped")
		if !before.closed {
			t.Error("the connection is still open after the end of the agent")
		}

		r.launch()
		again := r.view("watch")
		if again.log == before.log {
			t.Error("the lines of the new start have the name of the old ones")
		}
		wantLines(t, again.earlier(), "in: Do it.", "out: Done.")

		cut := r.turn("m-2", "Go on.").next().(launcherwire.TurnStarted).Turn
		r.crash()
		again.wants(`begins `+cut+` for "m-2"`, "in: Go on.", "ends "+cut+" with _interrupted", "over: program_ended")

		r.launch()
		lines := r.view("watch").earlier()
		text := slices.IndexFunc(lines, func(line string) bool {
			return strings.HasPrefix(line, "in from legion: A turn of yours was interrupted")
		})
		if text < 0 {
			t.Fatalf("the client has the lines\n%s\nwant the launcher's own message with its writer", strings.Join(lines, "\n"))
		}
		lines[text] = "in from legion"
		killed := r.running()
		wantLines(t, lines, "in: Do it.", "out: Done.", "in: Go on.", fmt.Sprintf("begins %s for %q", killed, killed), "in from legion")
		r.dies()
		if lines := r.view("watch").earlier(); slices.ContainsFunc(lines, func(line string) bool { return strings.Contains(line, killed) }) {
			t.Fatalf("the client has the lines\n%s\nwant none of the turn %s, whose start they do not have", strings.Join(lines, "\n"), killed)
		}
	})
}

func TestTheEndOfATurnComesOnceWhenItIsSavedLate(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := start(t)
		finish := make(chan struct{})
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			<-finish
			return turn.Reply("Done.")
		}
		v := r.view("watch")
		turn := r.turn("m-1", "Do it.").next().(launcherwire.TurnStarted).Turn
		back := r.journalAway()
		defer back()
		close(finish)
		pass(time.Minute)
		if ends := r.daemon.ends(); len(ends) != 0 {
			t.Fatalf("the daemon has the ends %+v, so the journal could be saved and this shows nothing", ends)
		}
		back()
		pass(time.Minute)
		wantReasons(t, r, launcherwire.EndReasonCompleted)
		v.wants(`begins `+turn+` for "m-1"`, "in: Do it.", "out: Done.", "ends "+turn+" with end_turn")
	})
}

func TestTheClientsHaveTheEndAlsoWhenTheJournalCannotSave(t *testing.T) {
	for name, tc := range map[string]struct {
		ends func(*rig)
		last string
	}{
		"a stop":                 {func(r *rig) { r.stop() }, "over: stopped"},
		"the end of the program": {func(r *rig) { r.host.die() }, "over: program_ended"},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := start(t)
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Show()
					return turn.Hold()
				}
				v := r.view("watch")
				turn := r.turn("m-1", "Do it.").next().(launcherwire.TurnStarted).Turn
				pass(time.Second)
				defer r.journalAway()()
				began := time.Now()
				tc.ends(r)
				pass(5 * time.Second)
				v.wants(`begins `+turn+` for "m-1"`, "in: Do it.", "ends "+turn+" with _interrupted", tc.last)
				if err := r.over(); err == nil {
					t.Fatal("the end was saved, so this shows nothing")
				}
				if took := time.Since(began); took < 9*time.Second || took > 10*time.Second {
					t.Fatalf("the end took %v, want 10 s, in which the journal can come back", took)
				}
			})
		})
	}
}

func TestAClientThatReadsNothingDoesNotHoldTheEnd(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := start(t)
		stuck := r.clients.dial()
		if _, err := fmt.Fprintf(stuck, `{"jsonrpc":"2.0","id":1,"method":%q,"params":{}}`+"\n", legionacp.MethodAttach); err != nil {
			t.Fatal(err)
		}
		asked := time.Now()
		if err := r.end(); err != nil {
			t.Fatal(err)
		}
		if took := time.Since(asked); took > 5*time.Second {
			t.Errorf("the end of the agent took %v, want at most 5 seconds", took)
		}
	})
}

func TestAClientThatReadsNothingHasFiveSecondsAfterALateEnd(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := start(t)
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			return turn.Hold()
		}
		v := r.view("watch")
		stuck := r.clients.dial()
		if _, err := fmt.Fprintf(stuck, `{"jsonrpc":"2.0","id":1,"method":%q,"params":{}}`+"\n", legionacp.MethodAttach); err != nil {
			t.Fatal(err)
		}
		r.turn("m-1", "Do it.").next()
		pass(time.Second)
		back := r.journalAway()
		r.stop()
		pass(2 * time.Second)
		back()
		for told := false; !told; time.Sleep(time.Millisecond) {
			v.mu.Lock()
			told = v.closed
			v.mu.Unlock()
		}
		told := time.Now()
		if err := r.over(); err != nil {
			t.Fatal(err)
		}
		if had := time.Since(told); had < 4900*time.Millisecond || had > 5*time.Second {
			t.Errorf("a client that reads nothing had %v after the end, want 5 s", had)
		}
	})
}

func TestAJoinSaysHowTheConversationBegan(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := start(t)
		wants := func(when, want string) {
			t.Helper()
			if got := r.view("watch").from; got != want {
				t.Fatalf("%s: a join says %s, want %s", when, got, want)
			}
		}
		wants("a new conversation", `{"kind":"none"}`)
		r.turn("m-1", "Do it.").next()
		pass(time.Second)
		r.dies()
		wants("after the launcher died", `{"kind":"none"}`)
		if err := r.end(); err != nil {
			t.Fatal(err)
		}
		if err := os.RemoveAll(r.settings.Journal); err != nil {
			t.Fatal(err)
		}
		r.launch()
		wants("a conversation that the journal does not know", `{"kind":"incomplete","sessions":[]}`)
		r.dies()
		wants("the same conversation later", `{"kind":"incomplete","sessions":[]}`)
	})
}

func TestAConnectionThatAdmitRefusesDoesNotJoin(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		var asked atomic.Int32
		r.settings.Admit = func(net.Conn) error {
			if asked.Add(1) == 1 {
				return errors.New("the process did not start beside the agent")
			}
			return nil
		}
		r.launch()
		refused := r.clients.dial()
		if err := refused.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
			t.Fatal(err)
		}
		if _, err := refused.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
			t.Fatalf("a connection that Admit refused reads %v, want the end that its close gives", err)
		}
		if got := r.view("watch").from; got != `{"kind":"none"}` {
			t.Errorf("the connection that Admit let in joins with %s, want the start of a new conversation", got)
		}
		if got := asked.Load(); got != 2 {
			t.Errorf("Admit was asked %d times, want once for each connection", got)
		}
	})
}

func TestRefusedConnectionsGiveAtMostOneWarningAMinute(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		var said logged
		r.settings.Log = slog.New(slog.NewTextHandler(&said, nil))
		r.settings.Admit = func(net.Conn) error { return errors.New("the process did not start beside the agent") }
		r.launch()
		refuse := func(times int) {
			for range times {
				if _, err := r.clients.dial().Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
					t.Fatalf("a refused connection reads %v, want the end that its close gives", err)
				}
			}
		}
		warnings := func() []string {
			var lines []string
			for line := range strings.Lines(said.String()) {
				if strings.Contains(line, "refused connections") {
					lines = append(lines, line)
				}
			}
			return lines
		}
		refuse(5)
		if got := warnings(); len(got) != 1 || !strings.Contains(got[0], "refused=1") {
			t.Fatalf("five refusals in a row give the warnings %q, want one, for the first", got)
		}
		time.Sleep(time.Minute)
		refuse(1)
		if got := warnings(); len(got) != 2 || !strings.Contains(got[1], "refused=5") {
			t.Errorf("a refusal a minute later gives the warnings %q, want a second one that counts it and the four before it", got)
		}
	})
}

func TestAClientThatReadsSlowlyHasFiveSecondsAfterTheEnd(t *testing.T) {
	for name, tc := range map[string]struct {
		lines int
		gets  bool
	}{
		"which are enough":     {100, true},
		"which are not enough": {2_000, false},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := start(t)
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Show()
					for range tc.lines {
						turn.Say("word")
					}
					return agentruntest.Outcome{}
				}
				slow := r.clients.dial()
				if _, err := fmt.Fprintf(slow, `{"jsonrpc":"2.0","id":1,"method":%q,"params":{}}`+"\n", legionacp.MethodAttach); err != nil {
					t.Fatal(err)
				}
				read := make(chan string, 1)
				go func() {
					var got strings.Builder
					for part := make([]byte, 1024); ; time.Sleep(100 * time.Millisecond) {
						n, err := slow.Read(part)
						got.Write(part[:n])
						if err != nil {
							read <- got.String()
							return
						}
					}
				}()
				r.turn("m-1", "Do it.").next()
				asked := time.Now()
				if err := r.end(); err != nil {
					t.Fatal(err)
				}
				if took := time.Since(asked); took < 2*time.Second || took > 6*time.Second {
					t.Errorf("the end of the agent took %v, want the time of the client, and at most five seconds", took)
				}
				if got := strings.Contains(<-read, "_session_ended"); got != tc.gets {
					t.Errorf("the client got the end: %t, want %t", got, tc.gets)
				}
			})
		})
	}
}

func TestAnAgentThatNoClientCanJoinStillWorks(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.settings.Clients = ""
		r.launch()
		r.turn("m-1", "Do it.")
		synctest.Wait()
		wantReasons(t, r, launcherwire.EndReasonCompleted)
		if err := r.end(); err != nil {
			t.Fatal(err)
		}
	})
}

func TestAProgramThatHangsShowsWithinAMinute(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.agent.Model = "one"
		works, stuck := make(chan struct{}), make(chan struct{})
		close(works)
		var hang atomic.Bool
		r.agent.Hang = func() <-chan struct{} {
			if hang.Load() {
				return stuck
			}
			return works
		}
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			time.Sleep(time.Hour)
			return turn.Reply("Done.")
		}
		r.launch()
		v := r.view("watch")
		began := r.turn("m-1", "Do it.").next().(launcherwire.TurnStarted)
		pass(2 * time.Hour)
		lines := []string{"begins " + began.Turn + ` for "m-1"`, "in: Do it.", "out: Done.", "ends " + began.Turn + " with end_turn"}
		v.wants(lines...)

		hung := time.Now()
		hang.Store(true)
		pass(time.Minute)
		v.mu.Lock()
		last := v.lines[len(v.lines)-1]
		v.mu.Unlock()
		since, err := time.Parse(time.RFC3339Nano, strings.TrimPrefix(last, "the program: silent since "))
		if err != nil || since.Before(hung) || since.After(hung.Add(20*time.Second)) {
			t.Fatalf("a minute after the program hung at %s, the last line is %q, want the time of the first question after it", hung, last)
		}
		lines = append(lines, last)
		pass(time.Hour)
		v.wants(lines...)
		hang.Store(false)
		close(stuck)
		lines = append(lines, "the program: answers since "+time.Now().UTC().Format(time.RFC3339Nano))
		v.wants(lines...)

		r.turn("m-2", "And again.").next()
		pass(time.Minute)
		stuck = make(chan struct{})
		hang.Store(true)
		pass(time.Minute)
		hang.Store(false)
		close(stuck)
		synctest.Wait()
		v.mu.Lock()
		defer v.mu.Unlock()
		if again := slices.DeleteFunc(slices.Clone(v.lines[len(lines):]), func(line string) bool { return !strings.HasPrefix(line, "the program: ") }); len(again) != 2 || !strings.HasPrefix(again[0], "the program: silent") || !strings.HasPrefix(again[1], "the program: answers") {
			t.Fatalf("after the program hung in a turn, the client has the new lines %q", again)
		}
	})
}

type asks struct {
	agentrun.Program
	ask func() error
}

func (a asks) Ask(context.Context, *acpclient.Conn, *acpclient.Session) error { return a.ask() }

func answersAtOnce(program agentrun.Program) agentrun.Program {
	asked := asks{program, func() error { return nil }}
	if forker, forks := program.(agentrun.Forker); forks {
		return struct {
			asks
			agentrun.Forker
		}{asked, forker}
	}
	return asked
}

func TestEachAnswerShowsThatTheProgramAnswers(t *testing.T) {
	const silent, answers = "the program: silent", "the program: answers"
	for name, tc := range map[string]struct {
		first time.Duration
		err   error
		want  []string
	}{
		"after 25 seconds":                         {25 * time.Second, nil, nil},
		"after 40 seconds":                         {40 * time.Second, nil, []string{silent, answers}},
		"a refusal after 40 seconds":               {40 * time.Second, acp.NewInvalidRequest(nil), []string{silent, answers}},
		"after 40 seconds, and nobody can read it": {40 * time.Second, errors.New("json: cannot unmarshal"), []string{silent, answers}},
		"at once, and nobody can read any of them": {0, errors.New("json: cannot unmarshal"), nil},
		"none, because the program ended":          {40 * time.Second, acpclient.ErrLost, []string{silent}},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				var asked atomic.Int64
				r.wrap = func(program agentrun.Program) agentrun.Program {
					return asks{program, func() error {
						if asked.Add(1) == 1 {
							time.Sleep(tc.first)
						}
						return tc.err
					}}
				}
				r.launch()
				v := r.view("watch")
				pass(10 * time.Minute)
				if n := asked.Load(); n < 25 && !errors.Is(tc.err, acpclient.ErrLost) {
					t.Errorf("the program was asked %d times in ten minutes, want a question every 20 seconds", n)
				}
				v.mu.Lock()
				defer v.mu.Unlock()
				if !slices.EqualFunc(v.lines, tc.want, strings.HasPrefix) {
					t.Errorf("the client has the lines %q, want %q", v.lines, tc.want)
				}
			})
		})
	}
}

func TestEachBlockOfAMessageComes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := start(t)
		v := r.view("watch")
		began := ask(r, launcherwire.TurnRequest{
			ID: "q-1", Conversation: r.opened, Message: "m-1", Blocks: []acp.ContentBlock{acp.TextBlock("First."), acp.TextBlock("Second.")},
		}, launcherwire.DecodeTurnAnswer).next().(launcherwire.TurnStarted)
		v.wants("begins "+began.Turn+` for "m-1"`, "in: First.", "in: Second.", "out: OK", "ends "+began.Turn+" with end_turn")
	})
}

func TestTheClientsHaveTheEndWhileAReportWaits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := start(t)
		v := r.view("watch")
		r.daemon.dispatchAway(true)
		r.save(report())
		pass(time.Second)
		r.host.die()
		pass(time.Second)
		if v.wants("over: program_ended"); !v.closed {
			t.Error("the connection is still open a second after the end of the program")
		}
		pass(time.Hour)
		select {
		case err := <-r.ended:
			t.Fatalf("the run ended with %v before its report had an answer, so this shows nothing", err)
		default:
		}
		r.daemon.dispatchAway(false)
		if err := r.over(); !errors.Is(err, agentrun.ErrProgramEnded) {
			t.Fatalf("the runner returned %v, want ErrProgramEnded", err)
		}
	})
}

func TestTheLastLinesOfAProgramCome(t *testing.T) {
	for name, tc := range map[string]struct{ idle, holds bool }{
		"in a turn":      {},
		"without a turn": {idle: true},
		"while a process that nobody ends has its output": {holds: true},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				if tc.holds {
					r.host.holds = make(chan struct{})
					defer close(r.host.holds)
				}
				var said []string
				ends := func() {
					var last strings.Builder
					for i := range 1500 {
						said = append(said, fmt.Sprint("out: ", i))
						fmt.Fprintf(&last, `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":%q,"update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"%d"}}}}`+"\n", r.opened, i)
					}
					r.host.writes(last.String())
					r.host.die()
				}
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Show()
					time.Sleep(time.Second)
					ends()
					return turn.Hold()
				}
				r.launch()
				v := r.view("watch")
				from := time.Now()
				var before, after []string
				if tc.idle {
					ends()
				} else {
					began := r.turn("m-1", "Do it.").next().(launcherwire.TurnStarted)
					before = []string{"begins " + began.Turn + ` for "m-1"`, "in: Do it."}
					after = []string{"ends " + began.Turn + " with _interrupted"}
				}
				if err := r.over(); !errors.Is(err, agentrun.ErrProgramEnded) {
					t.Fatalf("the runner returned %v, want ErrProgramEnded", err)
				}
				if took := time.Since(from); took > 10*time.Second {
					t.Errorf("the run ended after %s, want a few seconds", took)
				}
				if !tc.idle {
					v.wants(slices.Concat(before, said, after, []string{"over: program_ended"})...)
					return
				}
				synctest.Wait()
				v.mu.Lock()
				defer v.mu.Unlock()
				got := slices.DeleteFunc(slices.Clone(v.lines), func(line string) bool { return !strings.HasPrefix(line, "out: ") })
				if !slices.Equal(got, said) {
					t.Fatalf("the client has %d of the last %d lines", len(got), len(said))
				}
			})
		})
	}
}

func TestTheRunEndsWhenOnlyTheAdapterIsLeft(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		var gone atomic.Bool
		r.agent.Answer = func() *acp.RequestError {
			if gone.Load() {
				return agentruntest.Gone()
			}
			return nil
		}
		r.launch()
		v := r.view("watch")
		pass(time.Hour)
		if v.wants(); v.closed {
			t.Fatal("the agent ended while its program answered")
		}
		gone.Store(true)
		pass(20 * time.Second)
		v.wants("over: program_ended")
		if err := r.over(); !errors.Is(err, agentrun.ErrProgramEnded) {
			t.Fatalf("the runner returned %v, want ErrProgramEnded", err)
		}
	})
}

func TestAMessageThatNeedsANewTryComesOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		refusals := 2
		r.agent.Refuse = func(string) *acp.RequestError {
			if refusals == 0 {
				return nil
			}
			refusals--
			return &acp.RequestError{Code: -32603, Message: "API Error: 529 Overloaded"}
		}
		r.launch()
		v := r.view("watch")
		r.turn("m-1", "Do it.")
		pass(time.Hour)
		v.mu.Lock()
		defer v.mu.Unlock()
		var kinds []string
		for _, line := range v.lines {
			kinds = append(kinds, strings.Fields(line)[0])
		}
		want := []string{"begins", "in:", "ends", "begins", "ends", "begins", "out:", "ends"}
		if !slices.Equal(kinds, want) {
			t.Fatalf("the client has the lines\n%s\nwant them to begin with %q", strings.Join(v.lines, "\n"), want)
		}
	})
}
