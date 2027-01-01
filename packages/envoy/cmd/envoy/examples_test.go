package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/agentsocket/agentsockettest"
	"github.com/sjawhar/envoy/envoyops/envoyopstest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/listenerclient/listenerclienttest"
	"github.com/sjawhar/envoy/listenerwire"
)

var syntaxReasons = []string{"Shows help without running the command."}

type example struct {
	Command string `json:"command"`
	Class   string `json:"class"`
	Reason  string `json:"reason"`
}

func catalogueExamples(t *testing.T, bin string) map[string][]example {
	t.Helper()
	output, err := frameCall(t, bin, "help", "--json")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Commands []struct {
			Path     []string  `json:"path"`
			Examples []example `json:"examples"`
		} `json:"commands"`
	}
	if err := json.Unmarshal([]byte(output), &doc); err != nil || len(doc.Commands) == 0 {
		t.Fatalf("no catalogue commands: %v", err)
	}
	examples := map[string][]example{}
	for _, row := range doc.Commands {
		examples[strings.Join(row.Path, " ")] = row.Examples
	}
	return examples
}

func exampleWords(command string) ([]string, error) {
	var words []string
	var word strings.Builder
	var quote rune
	started := false
	for _, r := range command {
		switch {
		case quote != 0 && r == quote:
			quote = 0
		case quote == '"' && strings.ContainsRune("$`\\!", r):
			return nil, fmt.Errorf("it holds the shell character %q inside double quotes", r)
		case quote != 0:
			word.WriteRune(r)
		case r == '\'' || r == '"':
			quote, started = r, true
		case r == ' ' || r == '\t':
			if started {
				words, started = append(words, word.String()), false
				word.Reset()
			}
		case strings.ContainsRune("<>|&;$`\\*?()[]{}!#~", r):
			return nil, fmt.Errorf("it holds the shell character %q outside quotes", r)
		default:
			word.WriteRune(r)
			started = true
		}
	}
	if quote != 0 {
		return nil, errors.New("it has an unclosed quote")
	}
	if started {
		words = append(words, word.String())
	}
	return words, nil
}

func exampleRig(t *testing.T) *envoyopstest.Rig {
	t.Helper()
	r := envoyopstest.New(t).WithSocket(t, "", envoyopstest.SocketSession(sessionA, ""))
	written := agentsockettest.Answer{Body: `{"added":[],"already":[],"refused":[],"warnings":[],"removed":[],"kept":[],"role":"example-lead"}`}
	for _, route := range agentsockettest.LocalWrites {
		r.Socket.Script(http.MethodPost, route, written)
	}
	r.Socket.Script(http.MethodGet, "/inbox", agentsockettest.Answer{Body: `{"messages":[{"id":"m-1","at":"2026-12-31T00:00:00Z","from":"agent:` + sessionB + `","topic":"direct","text":"hello there","state":"unread"}]}`})
	r.Listener.Script(http.MethodPost, "/v1/messages/send", listenerclienttest.Answer{Receipt: true})
	r.Listener.Script(http.MethodPost, "/v1/messages/publish", listenerclienttest.Answer{Body: `{"event_id":"e-2","recipients":1}`})
	r.Listener.Script(http.MethodGet, "/v1/sessions", listenerclienttest.Answer{Header: http.Header{listenerwire.SessionsTotalHeader: {"2"}}, Body: `[{"session_id":"` + sessionA + `"},{"session_id":"` + sessionB + `"}]`})
	r.Listener.Script(http.MethodGet, "/v1/roles/example-lead", listenerclienttest.Answer{Body: `{"role":"example-lead","holder":"` + sessionB + `","holder_state":"connected","machine_id":"m","claim_revision":1}`})
	return r
}

type exampleCall struct {
	rig   *envoyopstest.Rig
	slack slackExample
	stdin string
}

func newExampleCall(t *testing.T, work string, configured bool) exampleCall {
	t.Helper()
	r := exampleRig(t)
	slack := slackExampleFixture(t, r)
	if configured {
		if err := os.WriteFile(filepath.Join(work, "envoy.json"), []byte(`{"envoy":{"url":"`+r.Env["ENVOY_URL"]+`"}}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return exampleCall{rig: r, slack: slack, stdin: slack.stdin()}
}

func (c exampleCall) reached() []string {
	var reached []string
	for _, request := range c.rig.Socket.Requests() {
		reached = append(reached, "socket "+request.Method+" "+request.Path+" "+string(request.Body))
	}
	for _, request := range c.rig.Listener.Requests() {
		reached = append(reached, "listener "+request.Method+" "+request.Path+" "+string(request.Body))
	}
	for _, session := range c.rig.Broker.Sessions() {
		reached = append(reached, "broker trade for "+session)
	}
	return append(reached, c.slack.reached()...)
}

type exampleRun struct {
	call
	reached []string
}

func runExample(t *testing.T, args []string) exampleRun {
	t.Helper()
	work, home := t.TempDir(), t.TempDir()
	prepared := newExampleCall(t, work, true)
	cmd := exec.Command(cmdtest.Build(t, "envoy", "testhooks"), args...)
	cmd.Dir = work
	cmd.Env = []string{"PATH=/usr/bin:/bin", "TMPDIR=" + t.TempDir(), "HOME=" + home, "XDG_CONFIG_HOME=" + filepath.Join(home, ".config"),
		"ENVOY_TEST_ANCESTRY=omp", "ENVOY_TEST_SOCKET_TIMEOUT=2s"}
	for name, value := range prepared.rig.Env {
		cmd.Env = append(cmd.Env, name+"="+value)
	}
	cmd.Stdin = strings.NewReader(prepared.stdin)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	run := exampleRun{call: call{stdout: stdout.String(), stderr: stderr.String()}}
	var exit *exec.ExitError
	switch {
	case errors.As(err, &exit):
		run.exit = exit.ExitCode()
	case err != nil:
		t.Fatalf("run envoy: %v", err)
	}
	run.reached = prepared.reached()
	return run
}

var errNotBuilt = errors.New("the command is not built, so whether its example runs is UNKNOWN")

func exampleProblem(t *testing.T, e example) (exampleRun, error) {
	t.Helper()
	words, err := exampleWords(e.Command)
	if err != nil {
		return exampleRun{}, err
	}
	if len(words) < 2 || words[0] != "envoy" {
		return exampleRun{}, errors.New("it does not call envoy")
	}
	switch e.Class {
	case "fake":
	case "dry-run":
		if !slices.Contains(words, "--dry-run") {
			return exampleRun{}, errors.New("a dry-run example that does not give --dry-run")
		}
	case "syntax":
		if !slices.Contains(syntaxReasons, e.Reason) {
			return exampleRun{}, fmt.Errorf("its reason %q is on no allowlist", e.Reason)
		}
	default:
		return exampleRun{}, fmt.Errorf("its class %q is none of fake, dry-run and syntax", e.Class)
	}
	run := runExample(t, words[1:])
	switch {
	case e.Class == "fake" && run.exit == 1 && strings.HasPrefix(run.stderr, "NOT_BUILT: "):
		return run, errNotBuilt
	case run.exit != 0:
		return run, fmt.Errorf("it exited %d, stderr %q; want 0", run.exit, run.stderr)
	case e.Class != "fake" && len(run.reached) != 0:
		return run, fmt.Errorf("as %s it reached %q; want no connection", e.Class, run.reached)
	}
	return run, nil
}

func TestHelpExamplesRunAsTheirClass(t *testing.T) {
	t.Parallel()
	examples := catalogueExamples(t, cmdtest.Build(t, "envoy"))
	for path, list := range examples {
		for _, e := range list {
			t.Run(path+"/"+e.Command, func(t *testing.T) {
				t.Parallel()
				run, err := exampleProblem(t, e)
				if err != nil {
					t.Errorf("%s (%s): %v", e.Command, e.Class, err)
					return
				}
				t.Logf("%s (%s): exit 0, reached %q", e.Command, e.Class, run.reached)
			})
		}
	}
}

func TestHelpExampleRunnerControls(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		example example
		want    string
	}{
		{"an unknown flag", example{Command: "envoy topic follow --no-such-flag notifications.team.example", Class: "fake"}, "exited 2"},
		{"a dry-run that connects", example{Command: "envoy session broadcast --dry-run --all-machines", Class: "dry-run"}, "want no connection"},
		{"a syntax example whose reason is on no allowlist", example{Command: "envoy topic list --help", Class: "syntax", Reason: "Shows the topics."}, "on no allowlist"},
		{"an unclosed quote", example{Command: "envoy topic follow 'notifications.team.example", Class: "fake"}, "unclosed quote"},
		{"an unquoted >", example{Command: "envoy topic follow notifications.team.example.>", Class: "fake"}, "outside quotes"},
		{"another program", example{Command: "legion topic list", Class: "fake"}, "does not call envoy"},
		{"control: a fake example that runs", example{Command: "envoy topic follow 'notifications.team.example.>'", Class: "fake"}, ""},
		{"control: a syntax example on the allowlist", example{Command: "envoy topic --help", Class: "syntax", Reason: syntaxReasons[0]}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			run, err := exampleProblem(t, tc.example)
			if tc.want == "" {
				if err != nil {
					t.Fatalf("%v; want the example to run as %s", err, tc.example.Class)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("%v (reached %q); want a problem that says %q", err, run.reached, tc.want)
			}
		})
	}
}

func TestTopicFollowHelpShowsPullRequestAndIssueTopics(t *testing.T) {
	t.Parallel()
	examples := catalogueExamples(t, cmdtest.Build(t, "envoy"))["topic follow"]
	for _, want := range []string{
		"envoy topic follow 'notifications.github.example-org.example-repo.pr.7.>'",
		"envoy topic follow 'notifications.dispatch.issue.EXAMPLE.EXAMPLE-7.>'",
	} {
		if !slices.ContainsFunc(examples, func(e example) bool { return e.Command == want && e.Class == "fake" }) {
			t.Errorf("topic follow examples %+v; want %s, class fake", examples, want)
		}
	}
	help, err := frameCall(t, cmdtest.Build(t, "envoy"), "topic", "follow", "--help")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(help, "  envoy topic follow 'notifications.github.example-org.example-repo.pr.7.>'\n") ||
		!strings.Contains(help, "  envoy topic follow 'notifications.dispatch.issue.EXAMPLE.EXAMPLE-7.>'\n") {
		t.Errorf("topic follow --help:\n%s\nwant both examples under Examples", help)
	}
}
