//go:build e2e && linux

package daemon

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/modelfake"
)

const (
	killWorldImageVariable = "KILLTEST_IMAGE"
	killWorldHeldModel     = "before-work"
	killWorldTaskGiven     = "KILLTEST-TASK-GIVEN"
	killWorldTaskReported  = "KILLTEST-TASK-REPORTED"
)

func withTheRealProgram(w *killWorld) {
	t := w.t
	t.Helper()
	image := os.Getenv(killWorldImageVariable)
	if _, err := os.Stat(filepath.Join(image, "claude-code-acp/node_modules")); err != nil {
		t.Fatalf("%s names no directory with the image's programs: %v", killWorldImageVariable, err)
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Fatal(err)
	}
	w.way.model = modelfake.Start(t, modelfake.Options{})
	w.way.model.Script(w.playTheTask()...)
	key := rand.Text()
	route := map[string]string{"ANTHROPIC_BASE_URL": startKillWorldModel(t, w.way.model.URL(), key) + "/anthropic", "ANTHROPIC_API_KEY": key}
	for name := range route {
		w.cfg.ProviderKeys = append(w.cfg.ProviderKeys, config.ProviderKey{Env: name, Secret: name})
	}
	route[killWorldSessionSecret] = w.sessions
	w.putProviders(route)
	agents, began := shellQuote(filepath.Join(w.way.shared, "agents.jsonl")), shellQuote(w.agents.url+killWorldBegan)
	if err := os.WriteFile(filepath.Join(w.way.shared, "trace.cjs"), []byte(killWorldTrace), 0o644); err != nil {
		t.Fatal(err)
	}
	for path, body := range map[string]string{
		"usr/local/bin/node": "#!/bin/sh\nif [ \"$1\" = -e ]; then exec " + shellQuote(node) + " \"$@\"; fi\n" +
			"curl -fsS -d \"{\\\"role\\\":\\\"$LEGION_ROLE\\\",\\\"generation\\\":$LEGION_GENERATION}\" " + began + " >&2\n" +
			"printf '{\"Generation\":%s,\"State\":\"%s\",\"Started\":\"%s\"}\\n' \"$LEGION_GENERATION\" \"$XDG_STATE_HOME\" \"$(date -u +%Y-%m-%dT%H:%M:%SZ)\" >>" + agents + "\n" +
			"export DISABLE_AUTOUPDATER=1 DISABLE_TELEMETRY=1 DISABLE_ERROR_REPORTING=1\nexec " + shellQuote(node) + " -r " + shellQuote(filepath.Join(w.way.shared, "trace.cjs")) + " \"$@\"\n",
		"usr/local/bin/npm":       "#!/bin/sh\nexec cp -r " + shellQuote(filepath.Join(image, "claude-code/node_modules")) + " .\n",
		"opt/legion/bin/dispatch": "#!/bin/sh\nexec " + shellQuote(filepath.Join(w.way.shared, "dispatch")) + " \"$@\"\n",
	} {
		if err := execfile.Write(filepath.Join(w.way.image, path), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"claude-code-acp", "claude-code", "claude-envoy"} {
		at := filepath.Join(w.way.image, "opt/legion", name)
		if err := errors.Join(os.RemoveAll(at), os.Symlink(filepath.Join(image, name), at)); err != nil {
			t.Fatal(err)
		}
	}
}

func startKillWorldModel(t *testing.T, model, key string) string {
	t.Helper()
	target, err := url.Parse(model)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.FlushInterval = -1
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/api/hello"):
		case r.Header.Get("X-Api-Key") != key:
			t.Errorf("the model was asked for %s without the key of the providers secret", r.URL.Path)
			http.Error(w, "no key", http.StatusUnauthorized)
		default:
			proxy.ServeHTTP(w, r)
		}
	}))
	t.Cleanup(server.Close)
	return server.URL
}

func sinceTheAnswer(asked modelfake.Request) string {
	var body struct{ Messages []json.RawMessage }
	if json.Unmarshal(asked.Body, &body) != nil {
		return ""
	}
	var since []string
	for _, message := range slices.Backward(body.Messages) {
		var from struct{ Role string }
		if json.Unmarshal(message, &from) == nil && from.Role == "assistant" {
			break
		}
		since = append(since, string(message))
	}
	slices.Reverse(since)
	return strings.Join(since, "\n")
}

func (w *killWorld) playTheTask() []modelfake.Rule {
	last := func(word string) func(modelfake.Request) bool {
		return func(asked modelfake.Request) bool {
			return len(asked.Tools) > 0 && strings.Contains(sinceTheAnswer(asked), word)
		}
	}
	var calls int
	runs := func(word, text, command, hold string) (rules []modelfake.Rule) {
		input, _ := json.Marshal(map[string]string{"command": command, "description": "Do the task"})
		for n := range 12 {
			calls++
			turn := modelfake.Turn{Text: text, Calls: []modelfake.Call{{ID: fmt.Sprintf("toolu_killtest%04d", calls), Name: "Bash", Input: string(input)}}}
			if n == 0 {
				turn.Hold = hold
			}
			rules = append(rules, modelfake.Rule{Match: last(word), Once: true, Turn: turn})
		}
		return rules
	}
	report, _ := json.Marshal(map[string]any{"summary": "The line of work is written.", "commit": strings.Repeat("a", 40), "body": "{}"})
	works := "{ dispatch agent | tr -d '\\n' && echo; } >>" + shellQuote(filepath.Join(w.way.shared, "work.jsonl")) +
		" && dispatch report --body " + shellQuote(string(report)) + " && echo KILLTEST-TASK-\"REPORTED\""
	start := "dispatch start-task && echo KILLTEST-TASK-\"GIVEN\""
	return slices.Concat(
		[]modelfake.Rule{{Match: last(killWorldCompacts), Turn: modelfake.Turn{Text: "<summary>" + killWorldSummary + "</summary>"}}},
		[]modelfake.Rule{{Match: last(killWorldTaskReported), Turn: modelfake.Turn{Text: "The task is done.", Hold: killWorldAfterReport}}},
		runs("You were started anew", "I get my task again.", start, ""),
		runs(killWorldTaskGiven, "I start the work.", works, killWorldHeldModel),
		[]modelfake.Rule{{Match: last("no task is waiting"), Turn: modelfake.Turn{Text: "No task waits."}}},
		runs("waits for you", "I get my task.", start, ""),
		runs("dispatch start-task", "I get my task.", start, ""),
		runs(killWorldGoOn, "I get my task again.", start, ""),
		runs("interrupted", "I get my task.", start, ""),
		[]modelfake.Rule{{Turn: modelfake.Turn{Text: "OK"}}},
	)
}

func newRealProgram(t *testing.T, tasks int) *killWorld {
	t.Helper()
	w := newKillWorld(t, inTheNewWay, withTheRealProgram)
	t.Cleanup(w.tell)
	t.Cleanup(w.tellTheTask)
	t.Cleanup(func() {
		for _, asked := range w.way.model.Requests() {
			t.Logf("the model was asked by rule %d at %s, %d tools", asked.Rule, asked.Time.UTC().Format(time.TimeOnly), len(asked.Tools))
			if t.Failed() {
				t.Logf("since its last answer: %.1500s", sinceTheAnswer(asked))
			}
		}
	})
	if tasks == 2 {
		w.twoTasksOfOneAgent()
	} else {
		w.way.model.Release(killWorldAfterReport)
	}
	w.openTheTask()
	w.comes("the model holds its answer after the task's text", func() bool { return w.way.model.Held(killWorldHeldModel) == 1 })
	return w
}

func TestTheRealProgramWithoutAFailure(t *testing.T) {
	t.Parallel()
	w := newRealProgram(t, 1)
	w.seeTask()
	w.way.model.Release(killWorldHeldModel)
	w.finish(1, 1)
}

func TestTheRealProgramWhoseLauncherDiesInTheTurn(t *testing.T) {
	t.Parallel()
	w := newRealProgram(t, 1)
	before := w.seeTask()
	w.killInTheTurn(before, before.Launcher)
	w.way.model.Release(killWorldHeldModel)
	w.finish(2, 2)
	w.sameConversation(true)
	w.nothingOldLived(before)
}
