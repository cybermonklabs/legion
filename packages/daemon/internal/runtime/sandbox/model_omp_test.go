package sandbox

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/modelfake"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testbin"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
)

func runOmp(t *testing.T, argv []string, dir string, environ []string, stdin string) (stdout, stderr string, err error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir, cmd.Env, cmd.Stdin = dir, environ, strings.NewReader(stdin)
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err = cmd.Run()
	return out.String(), errOut.String(), err
}

func requestSystem(body []byte) string {
	var request struct {
		System json.RawMessage `json:"system"`
	}
	if json.Unmarshal(body, &request) != nil || len(request.System) == 0 {
		return ""
	}
	var text string
	if json.Unmarshal(request.System, &text) == nil {
		return text
	}
	var blocks []struct {
		Text string `json:"text"`
	}
	if json.Unmarshal(request.System, &blocks) != nil {
		return ""
	}
	var joined strings.Builder
	for _, block := range blocks {
		joined.WriteString(block.Text)
	}
	return joined.String()
}

func TestOhMyPiAppendsTheWholePromptFileItIsNamed(t *testing.T) {
	t.Parallel()
	omp := testbin.OMP(t)
	dir := testtmp.Without(t, "", "?\\")
	home, work := filepath.Join(dir, "home"), filepath.Join(dir, "work")
	if err := os.MkdirAll(work, 0o700); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var systems []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		mu.Lock()
		systems = append(systems, requestSystem(body))
		mu.Unlock()
		modelfake.WriteAnthropicText(w, "configured", "ok")
	}))
	defer server.Close()
	taken := func() []string {
		mu.Lock()
		defer mu.Unlock()
		seen := systems
		systems = nil
		return seen
	}
	testbin.OMPHome(t, omp, home)
	testbin.WriteOMPProfile(t, home,
		"providers:\n  operator:\n    baseUrl: "+server.URL+"\n    auth: apiKey\n    api: anthropic-messages\n"+
			"    apiKey: unused\n    models:\n      - id: configured\n        name: Configured\n",
		"modelRoles:\n  default: operator/configured\n")
	environ := testbin.OMPEnviron(home)

	const size = 200_000
	line, last := "A line of a system prompt longer than one argv string may be.\n", "The prompt's own last line."
	prompt := strings.Repeat(line, size/len(line)+1)[:size-len(last)-1] + "\n" + last
	frames, stderr := promptOnce(t, withPromptFile(t, launch{}.agentArgv([]string{omp}), prompt), work, environ, "Reply ok.")
	if !slices.ContainsFunc(frames, func(frame testbin.OMPFrame) bool { return frame.Type == "message_end" }) {
		t.Fatalf("the turn ended with no answer\nstderr: %s", stderr)
	}
	seen := taken()
	if !slices.ContainsFunc(seen, func(system string) bool { return strings.Contains(system, prompt) }) {
		lengths := make([]int, len(seen))
		for i, system := range seen {
			lengths[i] = len(system)
		}
		t.Errorf("none of the turn's %d requests carries the whole %d-byte prompt in its system text (system texts of %v bytes; its last line reached the model: %t)\nstderr: %s",
			len(seen), len(prompt), lengths, slices.ContainsFunc(seen, func(system string) bool { return strings.Contains(system, last) }), stderr)
	}

	missing := filepath.Join(dir, "absent", "system-prompt.md")
	control := launch{}.agentArgv([]string{omp})
	control[slices.Index(control, "--append-system-prompt")+1] = missing
	_, stderr = promptOnce(t, control, work, environ, "Reply ok.")
	seen = taken()
	if !slices.ContainsFunc(seen, func(system string) bool { return strings.Contains(system, missing) }) {
		t.Errorf("a path to no file did not reach the model as the prompt's own text: no system text of the turn's %d requests names %s\nstderr: %s",
			len(seen), missing, stderr)
	}
	if slices.ContainsFunc(seen, func(system string) bool { return strings.Contains(system, last) }) {
		t.Errorf("the control's turn carries the long prompt's last line, which no file it named holds")
	}
}

func TestTheResumedAgentRunsTheConfiguredModel(t *testing.T) {
	t.Parallel()
	omp := testbin.OMP(t)
	dir := testtmp.Without(t, "", "?\\")
	home, work := filepath.Join(dir, "home"), filepath.Join(dir, "work")
	if err := os.MkdirAll(work, 0o700); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		modelfake.WriteAnthropicText(w, "saved", "ok")
	}))
	defer server.Close()
	testbin.OMPHome(t, omp, home)
	agent := testbin.WriteOMPProfile(t, home,
		"providers:\n  operator:\n    baseUrl: "+server.URL+"\n    auth: apiKey\n    api: anthropic-messages\n"+
			"    apiKey: unused\n    models:\n      - id: saved\n        name: Saved\n      - id: configured\n        name: Configured\n",
		"modelRoles:\n  default: operator/saved\n")
	environ := testbin.OMPEnviron(home)

	if stdout, stderr, err := runOmp(t, []string{omp, "-p", "Reply ok."}, work, environ, ""); err != nil {
		t.Fatalf("saving a session: %v\nstdout: %s\nstderr: %s", err, stdout, stderr)
	}
	sessions := filepath.Join(agent, "sessions")
	saved := testbin.SessionFiles(t, sessions)
	if len(saved) != 1 {
		t.Fatalf("the profile holds %q after one print-mode turn, want one session file", saved)
	}
	before, err := os.ReadFile(saved[0])
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(before, []byte(`"model":"operator/saved"`)) {
		t.Fatalf("the saved session names no model_change on operator/saved:\n%s", before)
	}

	if err := os.WriteFile(filepath.Join(agent, "config.yml"), []byte("modelRoles:\n  default: operator/configured\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	argv := withPromptFile(t, launch{spec: runtime.SpawnSpec{ResumeSessionFile: saved[0]}}.agentArgv([]string{omp}), "The test's system prompt.")

	without := slices.DeleteFunc(slices.Clone(argv), func(word string) bool { return word == "--model" || word == "@default" })
	plain, stderr, err := runOmp(t, without, work, environ, `{"type":"get_state","id":"1"}`+"\n")
	if err != nil {
		t.Fatalf("omp %s: %v\nstdout: %s\nstderr: %s", strings.Join(without[1:], " "), err, plain, stderr)
	}
	if got := testbin.StateModel(t, plain); got != "operator/saved" {
		t.Errorf("without the flag the resumed agent runs %s, want the session's own operator/saved", got)
	}
	if got, want := testbin.ModelChanges(t, saved[0]), []string{"operator/saved"}; !slices.Equal(got, want) {
		t.Errorf("after the plain control, recorded model changes = %q, want %q", got, want)
	}

	stdout, stderr, err := runOmp(t, argv, work, environ, `{"type":"get_state","id":"1"}`+"\n")
	if err != nil {
		t.Fatalf("omp %s: %v\nstdout: %s\nstderr: %s", strings.Join(argv[1:], " "), err, stdout, stderr)
	}
	if got := testbin.StateModel(t, stdout); got != "operator/configured" {
		t.Errorf("the resumed agent runs %s, want the profile's operator/configured\nstderr: %s", got, stderr)
	}
	if got, want := testbin.ModelChanges(t, saved[0]), []string{"operator/saved", "operator/configured"}; !slices.Equal(got, want) {
		t.Errorf("after the role-alias resume, recorded model changes = %q, want %q", got, want)
	}

	if err := os.WriteFile(filepath.Join(agent, "config.yml"), []byte("modelRoles:\n  default: operator/saved\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	plain, stderr, err = runOmp(t, without, work, environ, `{"type":"get_state","id":"1"}`+"\n")
	if err != nil {
		t.Fatalf("omp %s: %v\nstdout: %s\nstderr: %s", strings.Join(without[1:], " "), err, plain, stderr)
	}
	if got, want := testbin.StateModel(t, plain), "operator/configured"; got != want {
		t.Errorf("after the role moves back, the plain resumed agent runs %s, want the durable %s", got, want)
	}

	after, err := os.ReadFile(saved[0])
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(after, before) {
		t.Errorf("the resumed session's earlier bytes changed:\nbefore: %s\nafter:  %s", before, after)
	}
	if files := testbin.SessionFiles(t, sessions); !slices.Equal(files, saved) {
		t.Errorf("the profile holds %q after the resumes, want the one session file %q", files, saved)
	}
}

func TestAResumeNamingItsModelOutlivesADroppedSavedModel(t *testing.T) {
	t.Parallel()
	omp := testbin.OMP(t)
	dir := testtmp.Without(t, "", "?\\")
	home, work := filepath.Join(dir, "home"), filepath.Join(dir, "work")
	if err := os.MkdirAll(work, 0o700); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		modelfake.WriteAnthropicText(w, "saved", "ok")
	}))
	defer server.Close()
	route := func(ids ...string) string {
		models := "providers:\n  operator:\n    baseUrl: " + server.URL + "\n    auth: apiKey\n    api: anthropic-messages\n" +
			"    apiKey: unused\n    models:\n"
		for _, id := range ids {
			models += "      - id: " + id + "\n        name: " + id + "\n"
		}
		return models
	}
	testbin.OMPHome(t, omp, home)
	agent := testbin.WriteOMPProfile(t, home, route("saved", "configured"), "modelRoles:\n  default: operator/saved\n")
	environ := testbin.OMPEnviron(home)

	if stdout, stderr, err := runOmp(t, []string{omp, "-p", "Reply ok."}, work, environ, ""); err != nil {
		t.Fatalf("saving a session: %v\nstdout: %s\nstderr: %s", err, stdout, stderr)
	}
	saved := testbin.SessionFiles(t, filepath.Join(agent, "sessions"))
	if len(saved) != 1 {
		t.Fatalf("the profile holds %q after one print-mode turn, want one session file", saved)
	}
	if got, want := testbin.ModelChanges(t, saved[0]), []string{"operator/saved"}; !slices.Equal(got, want) {
		t.Fatalf("the saved session's model changes = %q, want %q", got, want)
	}

	for name, content := range map[string]string{"models.yml": route("configured"), "config.yml": "modelRoles:\n  default: operator/configured\n"} {
		if err := os.WriteFile(filepath.Join(agent, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	argv := withPromptFile(t, launch{spec: runtime.SpawnSpec{ResumeSessionFile: saved[0]}}.agentArgv([]string{omp}), "The test's system prompt.")
	if at := slices.Index(argv, "--model"); at < 0 || at+1 == len(argv) || argv[at+1] != "@default" {
		t.Errorf("the resumed launch's argv %q names no --model @default", argv)
	}
	const state = `{"type":"get_state","id":"1"}` + "\n"

	without := slices.DeleteFunc(slices.Clone(argv), func(word string) bool { return word == "--model" || word == "@default" })
	if _, stderr, err := runOmp(t, without, work, environ, state); err == nil || !strings.Contains(stderr, "Could not restore model operator/saved") {
		t.Errorf("the resume without the flag ended %v with stderr %q, want a refusal naming Could not restore model operator/saved", err, stderr)
	}

	stdout, stderr, err := runOmp(t, argv, work, environ, state)
	if err != nil {
		t.Fatalf("the resume that names its model: omp %s: %v\nstdout: %s\nstderr: %s", strings.Join(argv[1:], " "), err, stdout, stderr)
	}
	if got := testbin.StateModel(t, stdout); got != "operator/configured" {
		t.Errorf("the resumed agent runs %s, want the profile's operator/configured\nstderr: %s", got, stderr)
	}
}

func TestAnAgentArgvNamingItsRolesModelRunsThatModel(t *testing.T) {
	t.Parallel()
	omp := testbin.OMP(t)
	dir := testtmp.Without(t, "", "?\\")
	home, work := filepath.Join(dir, "home"), filepath.Join(dir, "work")
	if err := os.MkdirAll(work, 0o700); err != nil {
		t.Fatal(err)
	}
	testbin.OMPHome(t, omp, home)
	testbin.WriteOMPProfile(t, home,
		"providers:\n  operator:\n    baseUrl: http://127.0.0.1:9\n    auth: apiKey\n    api: anthropic-messages\n"+
			"    apiKey: unused\n    models:\n      - id: role-default\n        name: Role default\n      - id: checker\n        name: Checker\n",
		"modelRoles:\n  default: operator/role-default\n")
	environ := testbin.OMPEnviron(home)
	for _, tc := range []struct{ model, want string }{
		{"", "operator/role-default"},
		{"operator/checker", "operator/checker"},
	} {
		argv := withPromptFile(t, launch{spec: runtime.SpawnSpec{Model: tc.model}}.agentArgv([]string{omp}), "The test's system prompt.")
		stdout, stderr, err := runOmp(t, argv, work, environ, `{"type":"get_state","id":"1"}`+"\n")
		if err != nil {
			t.Fatalf("omp %s: %v\nstdout: %s\nstderr: %s", strings.Join(argv[1:], " "), err, stdout, stderr)
		}
		if got := testbin.StateModel(t, stdout); got != tc.want {
			t.Errorf("the agent of a spec naming the model %q runs %s, want %s\nstderr: %s", tc.model, got, tc.want, stderr)
		}
	}
}

func TestAFallbackChainStillWalksUnderAnExplicitModel(t *testing.T) {
	t.Parallel()
	omp := testbin.OMP(t)
	dir := testtmp.Without(t, "", "?\\")
	home, work := filepath.Join(dir, "home"), filepath.Join(dir, "work")
	if err := os.MkdirAll(work, 0o700); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	hits := map[string]int{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		first := strings.HasPrefix(r.URL.Path, "/first")
		if first {
			hits["first"]++
		} else {
			hits["second"]++
		}
		mu.Unlock()
		if first {
			w.Header().Set("retry-after", "120")
			w.Header().Set("content-type", "application/json")
			w.WriteHeader(http.StatusTooManyRequests)
			fmt.Fprint(w, `{"type":"error","error":{"type":"rate_limit_error","message":"slow down"}}`)
			return
		}
		modelfake.WriteAnthropicText(w, "second-model", "second-model answered")
	}))
	defer server.Close()
	testbin.OMPHome(t, omp, home)
	testbin.WriteOMPProfile(t, home,
		"providers:\n  first:\n    baseUrl: "+server.URL+"/first\n    auth: apiKey\n    api: anthropic-messages\n"+
			"    apiKey: unused\n    models:\n      - id: first-model\n        name: First\n"+
			"  second:\n    baseUrl: "+server.URL+"/second\n    auth: apiKey\n    api: anthropic-messages\n"+
			"    apiKey: unused\n    models:\n      - id: second-model\n        name: Second\n",
		"modelRoles:\n  default: first/first-model\n"+
			"retry:\n  modelFallback: true\n  maxDelayMs: 1000\n  fallbackChains:\n    first/first-model:\n      - second/second-model\n")

	argv := withPromptFile(t, launch{}.agentArgv([]string{omp}), "The test's system prompt.")
	frames, stderr := promptOnce(t, argv, work, testbin.OMPEnviron(home), "Reply ok.")
	answered := ""
	for _, frame := range frames {
		if frame.Type == "message_end" {
			answered = frame.Message.Provider + "/" + frame.Message.Model
		}
	}
	if answered != "second/second-model" {
		t.Errorf("the turn was answered by %q, want the chain's second/second-model\nstderr: %s", answered, stderr)
	}
	mu.Lock()
	defer mu.Unlock()
	if hits["first"] == 0 || hits["second"] == 0 {
		t.Errorf("the server was called %v, want both the role's model and the chain's next", hits)
	}
}

func promptOnce(t *testing.T, argv []string, dir string, environ []string, message string) ([]testbin.OMPFrame, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir, cmd.Env = dir, environ
	var errOut bytes.Buffer
	cmd.Stderr = &errOut
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(stdin, `{"type":"prompt","id":"r2","message":`+strconv.Quote(message)+"}\n"); err != nil {
		t.Fatal(err)
	}
	var frames []testbin.OMPFrame
	closed := false
	lines := bufio.NewScanner(stdout)
	lines.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for lines.Scan() {
		var frame testbin.OMPFrame
		if json.Unmarshal(lines.Bytes(), &frame) != nil {
			continue
		}
		frames = append(frames, frame)
		if frame.Type == "prompt_result" && frame.ID == "r2" && !closed {
			closed = true
			if err := stdin.Close(); err != nil {
				t.Fatal(err)
			}
		}
	}
	if !closed {
		if err := stdin.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("omp %s: %v\nstderr: %s", strings.Join(argv[1:], " "), err, errOut.String())
	}
	if !closed {
		t.Fatalf("omp %s never answered the prompt\nstderr: %s", strings.Join(argv[1:], " "), errOut.String())
	}
	return frames, errOut.String()
}
