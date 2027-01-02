package agentrun_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/agentrun/agentruntest"
)

func (r *rig) got(method string) (requests []agentruntest.Request) {
	for _, request := range r.agent.Requests() {
		if request.Method == method {
			requests = append(requests, request)
		}
	}
	return requests
}

func (v *viewer) forks() string {
	v.r.t.Helper()
	var answer struct {
		Session string `json:"sessionId"`
	}
	v.call(&answer, acp.AgentMethodSessionFork, map[string]any{"sessionId": v.r.opened, "cwd": "/"})
	return answer.Session
}

func (v *viewer) asksCopy(copied, text string) (answer string, refusal *acp.RequestError) {
	v.r.t.Helper()
	v.asked++
	v.send(map[string]any{"id": v.asked, "method": acp.AgentMethodSessionPrompt, "params": map[string]any{
		"sessionId": copied, "prompt": []acp.ContentBlock{acp.TextBlock(text)},
	}})
	v.mu.Lock()
	defer v.mu.Unlock()
	return string(v.answers[fmt.Sprint(v.asked)]), v.refused[fmt.Sprint(v.asked)]
}

func TestNoSideQuestionBeginsWhileTurnAdmissionIsClosed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.agent.Copies = func(*agentruntest.Copy) {}
		r.launch()
		asker := r.viewAs(ana, "write")
		closeAdmission(t, r)
		asker.asked++
		asker.send(map[string]any{"id": asker.asked, "method": acp.AgentMethodSessionFork, "params": map[string]any{"sessionId": r.opened, "cwd": "/"}})
		wantAdmissionClosed(t, asker, fmt.Sprint(asker.asked))
		inputCame(t, r)
		if got := r.got(acp.AgentMethodSessionFork); len(got) != 0 {
			t.Fatalf("the program got %s while turn admission was closed", got)
		}
		openAdmission(t, r)
		if asker.forks() == "" {
			t.Fatal("after the open no side question begins")
		}
	})
}

func TestASideQuestionChangesNothingInTheAgent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.agent.Settings = map[string]string{"model": "haiku", "mode": "auto"}
		r.agent.Commands = []string{"compact"}
		r.agent.Steering, r.agent.Unshown = true, true
		r.agent.Copies = func(copied *agentruntest.Copy) {
			copied.Send(map[string]any{"sessionUpdate": "available_commands_update", "availableCommands": []any{}})
			copied.Send(map[string]any{"sessionUpdate": "config_option_update", "configOptions": []any{map[string]any{
				"id": "mode", "name": "mode", "category": "mode", "type": "select", "currentValue": "default", "options": []any{},
			}}})
			if copied.Prompt != "" {
				copied.Send(map[string]any{"sessionUpdate": "tool_call", "toolCallId": "t-1", "status": "pending", "title": "Look"})
				copied.Send(map[string]any{"sessionUpdate": "agent_message_chunk", "content": acp.TextBlock("Because of " + copied.Prompt)})
			}
		}
		r.launch()
		watcher, asker := r.view("watch"), r.view("write")
		copied := asker.forks()
		if got, refusal := asker.asksCopy(copied, "the plan?"); got != `{"stopReason":"end_turn"}` {
			t.Fatalf("the copy answered %s (%v)", got, refusal)
		}
		pass(time.Hour)
		if state := r.daemon.last(); state.Turn != "" || len(r.daemon.ends()) != 0 {
			t.Errorf("a side question began the turn %+v and ended %+v", state, r.daemon.ends())
		}
		asker.wants("available_commands_update", "config_option_update", "available_commands_update", "config_option_update", "tool_call", "out: Because of the plan?")
		watcher.wants()
		for _, request := range r.got(acp.AgentMethodSessionSetConfigOption) {
			if !strings.Contains(string(request.Params), "bypassPermissions") {
				t.Errorf("the launcher's own question took the mode of the copy: %s", request.Params)
			}
		}
		r.agent.Play = (*agentruntest.Turn).Hold
		writer := r.viewAs(ana, "write")
		writer.prompt("m-1", "Do it.")
		writer.steer("m-2", "/compact", "promptRequired command")
		during := asker.forks()
		_ = asker.conn.Close()
		synctest.Wait()
		var deleted []string
		for _, request := range r.got(acp.AgentMethodSessionDelete) {
			var named acp.DeleteSessionRequest
			if err := json.Unmarshal(request.Params, &named); err != nil {
				t.Fatal(err)
			}
			deleted = append(deleted, string(named.SessionId))
		}
		if !slices.Equal(deleted, []string{copied, during}) {
			t.Fatalf("after the end of the connection the program got %q to delete, want %q and %q", deleted, copied, during)
		}
		if r.running() == "" {
			t.Error("the end of a side question ended the agent's turn")
		}
	})
}

func TestASubagentOfACopyTakesNoQuestion(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.agent.Copies = func(copied *agentruntest.Copy) {
			if copied.Prompt != "" {
				copied.Send(map[string]any{"sessionUpdate": "subagent_update", "sessionId": "child-1", "status": "running"})
			}
		}
		r.launch()
		asker := r.view("write")
		copied := asker.forks()
		asker.asksCopy(copied, "the plan?")
		if got, refusal := asker.asksCopy("child-1", "the plan?"); refusal == nil || refusal.Code != legionacp.CodeSessionNotFound {
			t.Errorf("the subagent of the copy answered %q (%v), want that there is no such session", got, refusal)
		}
		asker.send(map[string]any{"method": acp.AgentMethodSessionCancel, "params": map[string]any{"sessionId": "child-1"}})
		if got, refusal := asker.asksCopy(copied, "the plan?"); got != `{"stopReason":"end_turn"}` {
			t.Errorf("the copy then answered %q (%v)", got, refusal)
		}
	})
}

func TestACopyDoesNotOfferThePlanMode(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.agent.Settings = map[string]string{"model": "haiku", "mode": "auto"}
		r.agent.Copies = func(*agentruntest.Copy) {}
		r.launch()
		asker := r.view("write")
		asker.forks()
		answer := asker.answers[fmt.Sprint(asker.asked)]
		var offered struct {
			Modes acp.SessionModeState `json:"modes"`
		}
		if err := json.Unmarshal(answer, &offered); err != nil {
			t.Fatal(err)
		}
		if mode, _, _ := strings.Cut(settingsIn(answer), ", "); !strings.HasPrefix(mode, "mode=") || strings.Contains(mode, "plan") {
			t.Errorf("the copy offers the setting %q", mode)
		}
		if modes := offered.Modes.AvailableModes; len(modes) != 1 || modes[0].Id == "plan" {
			t.Errorf("the copy offers the modes %+v", modes)
		}
	})
}

func TestAProgramWithoutForkOffersNoSideQuestion(t *testing.T) {
	for name, wrap := range map[string]func(agentrun.Program) agentrun.Program{
		"the launcher cannot limit its copies": func(program agentrun.Program) agentrun.Program { return withholds{program} },
		"its version makes another kind of copy": func(program agentrun.Program) agentrun.Program {
			return older{withholdsAndForks{withholds{program}, program.(agentrun.Forker)}}
		},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				r.agent.Copies = func(*agentruntest.Copy) { t.Error("the program made a copy") }
				r.wrap = wrap
				r.launch()
				asker := r.view("write")
				var hello acp.InitializeResponse
				asker.call(&hello, acp.AgentMethodInitialize, map[string]any{"protocolVersion": 1})
				if hello.AgentCapabilities.SessionCapabilities.Fork != nil {
					t.Error("initialize offers session/fork for a program whose copies nobody limits")
				}
				asker.asked++
				asker.send(map[string]any{"id": asker.asked, "method": acp.AgentMethodSessionFork, "params": map[string]any{"sessionId": r.opened, "cwd": "/"}})
				asker.mu.Lock()
				defer asker.mu.Unlock()
				if refusal := asker.refused[fmt.Sprint(asker.asked)]; refusal == nil || refusal.Code != -32601 {
					t.Errorf("session/fork got the error %v, want -32601", refusal)
				}
			})
		})
	}
}

type older struct{ withholdsAndForks }

func (older) Forks(*acp.SessionForkCapabilities) bool { return false }

func TestACopyOfAProgramThatDeletesNothingIsClosed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.agent.Copies, r.agent.CopyMeta = func(*agentruntest.Copy) {}, map[string]any{"omp": map[string]any{"aside": true}}
		r.launch()
		asker := r.view("write")
		copied := asker.forks()
		_ = asker.conn.Close()
		synctest.Wait()
		closed := r.got(acp.AgentMethodSessionClose)
		if len(closed) != 1 || string(closed[0].Params) != fmt.Sprintf(`{"sessionId":%q}`, copied) {
			t.Errorf("after the end of the connection the program got %s to close, want only %s", closed, copied)
		}
	})
}

type withholdsAndForks struct {
	withholds
	agentrun.Forker
}

func TestAWithheldCommandDoesNotGoIntoACopy(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.agent.Copies = func(copied *agentruntest.Copy) {
			if copied.Prompt != "" {
				t.Errorf("the copy got %q", copied.Prompt)
			}
		}
		r.wrap = func(program agentrun.Program) agentrun.Program {
			return withholdsAndForks{withholds{program}, program.(agentrun.Forker)}
		}
		r.launch()
		watcher, asker := r.view("watch"), r.view("write")
		if _, refusal := asker.asksCopy(asker.forks(), "/plan it"); refusal == nil || refusal.Code != -32600 || !strings.Contains(string(refusal.Data), legionacp.ReasonPlanMode) {
			t.Errorf("/plan to a copy got the error %v, want -32600 with plan_mode", refusal)
		}
		watcher.saw()
	})
}
