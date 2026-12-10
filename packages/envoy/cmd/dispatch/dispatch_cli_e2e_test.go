//go:build e2e

package main

// What the end-to-end tests that read the real envoy-dispatch process through the dispatch command
// share: one run of the command against a process (runDispatchCLI), which deploys_e2e_test.go,
// switch_e2e_test.go and many_results_e2e_test.go make, and a GitHub stand-in that answers the
// App's installation and its token and records every request it takes with the moment it came
// (startRecordedGitHub), which the last two stand GitHub in with.

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/githubtest"
)

// dispatchCLISession is the agent session the dispatch command runs as (DISPATCH_SESSION_ID).
const dispatchCLISession = "0195d1a0-7389-7000-8000-00000000e2e0"

// dispatchCLIRun is one run of the dispatch command: its exit status, -1 where its bound killed it,
// what it wrote and how long it ran.
type dispatchCLIRun struct {
	code           int
	stdout, stderr string
	took           time.Duration
}

func (r dispatchCLIRun) String() string {
	return fmt.Sprintf("exit %d after %s\nstdout:\n%s\nstderr:\n%s", r.code, r.took.Round(time.Millisecond), r.stdout, r.stderr)
}

// runDispatchCLI runs the dispatch command (packages/envoy-client/bin/dispatch.ts, run with bun)
// with args against process, as dispatchCLISession with the agent token every test process trusts
// (dispatchTestAgentToken), and kills it once bound has passed. Its environment is written here and
// none is inherited, since a Legion pane exports its own Dispatch's URL and token, which the command
// would otherwise use, and its home is a directory of its own, so it reads no developer's
// configuration. A command that could not start fails the test.
func runDispatchCLI(t *testing.T, process *dispatchProcess, bound time.Duration, args ...string) dispatchCLIRun {
	t.Helper()
	cli, err := filepath.Abs("../../../envoy-client/bin/dispatch.ts")
	if err != nil {
		t.Fatal(err)
	}
	bun, err := exec.LookPath("bun")
	if err != nil {
		t.Fatalf("bun runs the dispatch command: %v", err)
	}
	home := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), bound)
	defer cancel()
	cmd := exec.CommandContext(ctx, bun, append([]string{cli}, args...)...)
	cmd.Dir = home
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + home, "XDG_CONFIG_HOME=" + home, "TMPDIR=" + home,
		"DISPATCH_HOST=omp", "DISPATCH_SESSION_ID=" + dispatchCLISession,
		"DISPATCH_URL=" + process.url(""), "DISPATCH_TOKEN=" + dispatchTestAgentToken,
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	started := time.Now()
	err = cmd.Run()
	took := time.Since(started)
	if cmd.ProcessState == nil {
		t.Fatalf("dispatch %s did not run: %v", strings.Join(args, " "), err)
	}
	return dispatchCLIRun{code: cmd.ProcessState.ExitCode(), stdout: stdout.String(), stderr: stderr.String(), took: took}
}

// gitHubCall is one request a recorded GitHub stand-in took: its method and path, and when it came.
type gitHubCall struct {
	method, path string
	at           time.Time
}

func (c gitHubCall) String() string { return c.method + " " + c.path }

// recordedGitHub is every request a GitHub stand-in took, in the order they came. The stand-in's
// goroutines add to it while the test reads it, so it keeps a lock of its own.
type recordedGitHub struct {
	mu    sync.Mutex
	calls []gitHubCall
}

func (g *recordedGitHub) record(r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.calls = append(g.calls, gitHubCall{method: r.Method, path: r.URL.Path, at: time.Now()})
}

// within is each request that came at from or after it and before to; a zero to is no end.
func (g *recordedGitHub) within(from, to time.Time) []gitHubCall {
	g.mu.Lock()
	defer g.mu.Unlock()
	var calls []gitHubCall
	for _, call := range g.calls {
		if !call.at.Before(from) && (to.IsZero() || call.at.Before(to)) {
			calls = append(calls, call)
		}
	}
	return calls
}

// startRecordedGitHub stands in for GitHub: the App's one installation, 1, on every repository, and
// its token, and answer for every other request, which answers whether it wrote the answer. A
// request answer leaves unanswered answers 404, and the test's log names it. The record holds every
// request, the installation's and the token's included, with the moment it came.
func startRecordedGitHub(t *testing.T, answer func(w http.ResponseWriter, r *http.Request) bool) (string, *recordedGitHub) {
	t.Helper()
	record := &recordedGitHub{}
	url := githubtest.Server(t, githubtest.Spec{Record: record.record, Handle: func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/repos/") && strings.HasSuffix(r.URL.Path, "/installation"):
			_, _ = io.WriteString(w, `{"id":1,"app_slug":"dispatch-e2e","permissions":{"checks":"read","contents":"read","pull_requests":"read","statuses":"read"}}`)
		case r.Method == http.MethodPost && r.URL.Path == "/app/installations/1/access_tokens":
			w.WriteHeader(http.StatusCreated)
			_, _ = fmt.Fprintf(w, `{"token":"ghs_dispatch_e2e","expires_at":%q}`, time.Now().Add(time.Hour).Format(time.RFC3339))
		default:
			if !answer(w, r) {
				t.Logf("the GitHub stand-in answered 404 to %s %s", r.Method, r.URL.Path)
				w.WriteHeader(http.StatusNotFound)
				_, _ = io.WriteString(w, `{"message":"Not Found"}`)
			}
		}
	}})
	return url, record
}
