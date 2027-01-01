package agentrun_test

import (
	"encoding/json"
	"fmt"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentrun/agentruntest"
)

func settingsIn(raw json.RawMessage) string {
	var held struct {
		Options []struct {
			ID      string `json:"id"`
			Value   string `json:"currentValue"`
			Options []struct {
				Value   string `json:"value"`
				Options []struct {
					Value string `json:"value"`
				} `json:"options"`
			} `json:"options"`
		} `json:"configOptions"`
	}
	if err := json.Unmarshal(raw, &held); err != nil {
		return err.Error()
	}
	var texts []string
	for _, option := range held.Options {
		text := option.ID + "=" + option.Value
		for _, value := range option.Options {
			if value.Value == "plan" {
				text += " or plan"
			}
			for _, grouped := range value.Options {
				if grouped.Value == "plan" {
					text += " or plan"
				}
			}
		}
		texts = append(texts, text)
	}
	return strings.Join(texts, ", ")
}

func settingOf(params json.RawMessage) string {
	var line struct {
		Update json.RawMessage `json:"update"`
	}
	var update struct {
		Kind string `json:"sessionUpdate"`
		Mode string `json:"currentModeId"`
	}
	if json.Unmarshal(params, &line) != nil || json.Unmarshal(line.Update, &update) != nil {
		return ""
	}
	switch update.Kind {
	case "config_option_update":
		return settingsIn(line.Update)
	case "current_mode_update":
		return "mode " + update.Mode
	default:
		return ""
	}
}

func (r *rig) stateAt(v *viewer) json.RawMessage {
	var answer struct {
		Meta struct {
			Held []struct {
				Update json.RawMessage `json:"update"`
			} `json:"dev.theorem.legion/state"`
		} `json:"_meta"`
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if err := json.Unmarshal(v.answers["1"], &answer); err != nil {
		r.t.Fatal(err)
	}
	for _, line := range answer.Meta.Held {
		if strings.Contains(string(line.Update), `"configOptions"`) {
			return line.Update
		}
	}
	return nil
}

func (v *viewer) sets(method, name, value string) string {
	v.r.t.Helper()
	params := map[string]any{"sessionId": v.r.opened, "configId": name, "value": value}
	if method == acp.AgentMethodSessionSetMode {
		params = map[string]any{"sessionId": v.r.opened, "modeId": value}
	}
	v.asked++
	v.send(map[string]any{"id": v.asked, "method": method, "params": params})
	v.mu.Lock()
	defer v.mu.Unlock()
	if refusal := v.refused[fmt.Sprint(v.asked)]; refusal != nil {
		return fmt.Sprintf("%d %s", refusal.Code, refusal.Data)
	}
	return settingsIn(v.answers[fmt.Sprint(v.asked)])
}

func (v *viewer) settings() []string {
	synctest.Wait()
	v.mu.Lock()
	defer v.mu.Unlock()
	return slices.Clone(v.set)
}

func settingsAre(effort, mode, model string) string {
	return fmt.Sprintf("effort=%s or plan, mode=%s, model=%s or plan", effort, mode, model)
}

func settable(t *testing.T) *rig {
	t.Helper()
	r := newRig(t)
	r.agent.Settings = map[string]string{"model": "haiku", "effort": "low", "mode": "auto"}
	r.launch()
	return r
}

func TestASettingChangesAlsoDuringATurnAndAllClientsSeeIt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := settable(t)
		r.agent.Play = (*agentruntest.Turn).Hold
		r.turn("m-1", "Do it.")
		writer, watcher := r.viewAs(ana, "write"), r.view("watch")
		for _, step := range []struct{ name, value, want string }{
			{"model", "opus", settingsAre("low", "bypassPermissions", "opus")},
			{"effort", "max", settingsAre("max", "bypassPermissions", "opus")},
			{"mode", "default", settingsAre("max", "default", "opus")},
		} {
			if got := writer.sets(acp.AgentMethodSessionSetConfigOption, step.name, step.value); got != step.want {
				t.Fatalf("the answer to %s=%s has the settings %q, want %q", step.name, step.value, got, step.want)
			}
		}
		want := []string{
			settingsAre("low", "bypassPermissions", "opus"), settingsAre("max", "bypassPermissions", "opus"),
			"mode default", settingsAre("max", "default", "opus"),
		}
		if got := watcher.settings(); !slices.Equal(got, want) {
			t.Fatalf("another client saw\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
		if got := writer.sets(acp.AgentMethodSessionSetMode, "", "acceptEdits"); got != "" {
			t.Fatalf("session/set_mode answered %q", got)
		}
		want = append(want, settingsAre("max", "acceptEdits", "opus"), "mode acceptEdits")
		if got := watcher.settings(); !slices.Equal(got, want) {
			t.Fatalf("after session/set_mode another client saw\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
		pass(5 * time.Minute)
		if got := watcher.settings(); !slices.Equal(got, want) {
			t.Fatalf("the launcher's own question changed a setting: %q", got[len(want):])
		}
		if got := writer.sets(acp.AgentMethodSessionSetConfigOption, "colour", "red"); !strings.HasPrefix(got, "-32602") {
			t.Fatalf("an unknown setting got %q, want the program's own error", got)
		}
	})
}

func TestAClientSeesTheSettingsAsTheStartLeftThem(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.agent.Settings, r.agent.InAnswer = map[string]string{"model": "haiku", "effort": "low", "mode": "auto"}, true
		r.launch()
		if got := settingsIn(r.view("watch").joined); got != settingsAre("low", "bypassPermissions", "haiku") {
			t.Errorf("the state at the join has the settings %q, want the mode that the launcher set at the start", got)
		}
	})
}

func TestNoClientChoosesThePlanMode(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := settable(t)
		writer := r.viewAs(ana, "write")
		if got := settingsIn(writer.joined); got != settingsAre("low", "bypassPermissions", "haiku") {
			t.Errorf("the state at the join has the settings %q", got)
		}
		for method, want := range map[string]string{
			acp.AgentMethodSessionSetConfigOption: legionacp.ReasonPlanMode, acp.AgentMethodSessionSetMode: legionacp.ReasonPlanMode,
		} {
			before := len(r.agent.Requests())
			if got := writer.sets(method, "mode", "plan"); !strings.HasPrefix(got, "-32600") || !strings.Contains(got, want) {
				t.Errorf("%s to plan got %q, want -32600 with %s", method, got, want)
			}
			if got := r.agent.Requests()[before:]; len(got) != 0 {
				t.Errorf("%s to plan reached the program: %+v", method, got)
			}
		}
		if got := writer.sets(acp.AgentMethodSessionSetConfigOption, "effort", "plan"); got != settingsAre("plan or plan", "bypassPermissions", "haiku") {
			t.Errorf("another setting with a value of that name got %q", got)
		}
		r.agent.Send(map[string]any{"sessionUpdate": "config_option_update", "configOptions": []any{map[string]any{
			"id": "mode", "name": "mode", "category": "mode", "type": "select", "currentValue": "auto",
			"options": []any{map[string]any{"group": "g-1", "name": "Modes", "options": []any{
				map[string]any{"name": "Auto", "value": "auto"}, map[string]any{"name": "Plan", "value": "plan"},
			}}},
		}}})
		if got := writer.settings(); !slices.Contains(got, "mode=auto") {
			t.Errorf("a list in groups came as %q", got)
		}
	})
}

func TestASettingThatAClientChoseHoldsAfterANewStart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := settable(t)
		writer := r.viewAs(ana, "write")
		writer.sends("m-1")
		for _, step := range []struct{ method, name, value string }{
			{acp.AgentMethodSessionSetConfigOption, "effort", "low"},
			{acp.AgentMethodSessionSetMode, "", "default"},
			{acp.AgentMethodSessionSetConfigOption, "model", "opus"},
			{acp.AgentMethodSessionSetConfigOption, "effort", "max"},
			{acp.AgentMethodSessionSetMode, "", "acceptEdits"},
		} {
			writer.sets(step.method, step.name, step.value)
		}
		if err := r.end(); err != nil {
			t.Fatal(err)
		}
		before := len(r.agent.Requests())
		r.launch()
		if got, want := settingsIn(r.view("watch").joined), settingsAre("max", "acceptEdits", "opus"); got != want {
			t.Errorf("after a new start the settings are %q, want %q", got, want)
		}
		var again []string
		for _, request := range r.agent.Requests()[before:] {
			if request.Method == acp.AgentMethodSessionSetConfigOption || request.Method == acp.AgentMethodSessionSetMode {
				var asked struct {
					Option string `json:"configId"`
					Value  string `json:"value"`
					Mode   string `json:"modeId"`
				}
				if err := json.Unmarshal(request.Params, &asked); err != nil {
					t.Fatal(err)
				}
				again = append(again, asked.Option+"="+asked.Value+asked.Mode)
			}
		}
		if want := []string{"mode=bypassPermissions", "model=opus", "effort=max", "=acceptEdits"}; !slices.Equal(again, want) {
			t.Errorf("at the new start the program got %q, want %q", again, want)
		}
		watcher := r.view("watch")
		pass(time.Minute)
		if got := watcher.settings(); slices.ContainsFunc(got, func(line string) bool { return line != "mode acceptEdits" }) {
			t.Errorf("the launcher's own question changed the settings to %q", got)
		}
		if err := r.end(); err != nil {
			t.Fatal(err)
		}
		r.agent.Settings = map[string]string{"model": "haiku", "mode": "auto"}
		r.launch()
		if got, want := settingsIn(r.view("watch").joined), "mode=acceptEdits, model=opus or plan"; got != want {
			t.Errorf("with a program that does not have one of the settings they are %q, want %q", got, want)
		}
		if err := r.end(); err != nil {
			t.Fatal(err)
		}
		r.opened = ""
		r.launch()
		if got, want := settingsIn(r.view("watch").joined), "mode=bypassPermissions, model=haiku or plan"; got != want {
			t.Errorf("in another conversation the settings are %q, want those of the start, %q", got, want)
		}
	})
}

func TestTheLaunchersQuestionWaitsForAChange(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.agent.Settings = map[string]string{"model": "haiku", "effort": "low", "mode": "auto"}
		var asked struct {
			sync.Mutex
			at []time.Time
		}
		var changing atomic.Bool
		goes := make(chan struct{})
		release := sync.OnceFunc(func() { close(goes) })
		defer release()
		r.agent.Answer = func() *acp.RequestError {
			if changing.Load() {
				<-goes
				return nil
			}
			asked.Lock()
			defer asked.Unlock()
			asked.at = append(asked.at, time.Now())
			return nil
		}
		r.launch()
		writer, watcher := r.viewAs(ana, "write"), r.view("watch")
		pass(time.Minute)
		asked.Lock()
		before, last := asked.at[len(asked.at)-2], asked.at[len(asked.at)-1]
		asked.Unlock()
		changing.Store(true)
		writer.sets(acp.AgentMethodSessionSetConfigOption, "mode", "default")
		time.Sleep(time.Until(last.Add(last.Sub(before))))
		for !waitsIn(t, "ask.func1", "sync.Mutex.Lock") {
			for _, stack := range stacksOf(t, "ask.func1") {
				if strings.Contains(stack, "acpclient.(*Session)") {
					t.Fatal("the launcher asks the program in the middle of a change")
				}
			}
			runtime.Gosched()
		}
		release()
		pass(time.Second)
		if got := watcher.settings(); len(got) == 0 || got[len(got)-1] != settingsAre("low", "default", "haiku") {
			t.Fatalf("a question during the change left the settings %q", got)
		}
	})
}

func TestTheLaunchersQuestionDoesNotUndoAModeThatOnlyTheAnswerNamed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.agent.Settings = map[string]string{"model": "haiku", "effort": "low", "mode": "auto"}
		r.agent.InAnswer = true
		r.agent.Answer = func() *acp.RequestError { return nil }
		r.launch()
		writer, watcher := r.viewAs(ana, "write"), r.view("watch")
		before := len(r.got(acp.AgentMethodSessionSetConfigOption))
		writer.sets(acp.AgentMethodSessionSetConfigOption, "mode", "default")
		pass(time.Minute)
		want := []string{"mode default", settingsAre("low", "default", "haiku")}
		if got := watcher.settings(); !slices.Equal(got, want) {
			t.Fatalf("another client saw\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
		asked := r.got(acp.AgentMethodSessionSetConfigOption)[before:]
		if len(asked) < 2 {
			t.Fatalf("the program got %d requests, want the change and at least one question", len(asked))
		}
		for _, request := range asked {
			if !strings.Contains(string(request.Params), `"value":"default"`) {
				t.Fatalf("after the change to default the program got %s", request.Params)
			}
		}
	})
}
