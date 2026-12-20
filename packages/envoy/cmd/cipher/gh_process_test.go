// packages/envoy/cmd/cipher/gh_process_test.go
//
// How agent-secrets gh runs the real gh (gh_process.go): a read run once more after a refused
// airlock connection, and no other call; and each forwarded signal reaching gh, with gh's own
// status as the step's.
package main

import (
	"os"
	"os/exec"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

// TestReadIsRetriedOnceAfterARefusedProxyConnection: a read-only call whose gh failed on a refused
// or reset proxy connection before it wrote anything to stdout is run once more, under the same
// invocation, and the step exits with the second run's status and output. A failure that is
// GitHub's answer, not the proxy's refusal, is not run again.
func TestReadIsRetriedOnceAfterARefusedProxyConnection(t *testing.T) {
	t.Parallel()
	binary, broker, keyDir := buildAgentSecrets(t), newGhStandIn(t), newKeyDir(t)
	for _, words := range [][]string{
		{"api", "repos/acme/a"},
		{"api", "-X", "GET", "repos/acme/a"},
		{"api", "--method=get", "repos/acme/a", "--paginate"},
		{"pr", "view", "7", "-R", "acme/a"},
		{"pr", "checks", "7", "-R", "acme/a"},
		{"pr", "diff", "7", "-R", "acme/a"},
		{"run", "watch", "9", "-R", "acme/a"},
		{"issue", "list", "-R", "acme/a"},
		{"pr", "status"},
		{"status"},
	} {
		gh := newFakeGh(t)
		stdout, _ := runGhStep(t, binary, broker.URL(), keyDir, ghStepEnv(gh, "proxyconnect"), 0, ghStepArgs(gh, "/invented/gh-shim", ghTestProfiles, words...)...)
		runs := gh.runs(t)
		if len(runs) != 2 || stdout != "{\"full_name\":\"acme/a\"}\n" {
			t.Errorf("%q: gh ran %d times and the step printed %q; want two runs and the second's output", words, len(runs), stdout)
			continue
		}
		if !slices.Equal(runs[0].args, words) || !slices.Equal(runs[1].args, words) || runs[0].env["HTTPS_PROXY"] != runs[1].env["HTTPS_PROXY"] {
			t.Errorf("%q: the two runs had args %q and %q and one proxy: %v; want the same call twice", words, runs[0].args, runs[1].args, runs[0].env["HTTPS_PROXY"] == runs[1].env["HTTPS_PROXY"])
		}
	}
	gh := newFakeGh(t)
	runGhStep(t, binary, broker.URL(), keyDir, ghStepEnv(gh, "other-failure"), 1, ghStepArgs(gh, "/invented/gh-shim", ghTestProfiles, "api", "repos/acme/a")...)
	if runs := gh.runs(t); len(runs) != 1 {
		t.Errorf("a read GitHub answered 502 ran %d times, want once", len(runs))
	}
}

// TestWriteIsNotRetried: the same refused proxy connection on a call that can write, or that
// writes files, is not run again, and the step exits with gh's status.
func TestWriteIsNotRetried(t *testing.T) {
	t.Parallel()
	binary, broker, keyDir := buildAgentSecrets(t), newGhStandIn(t), newKeyDir(t)
	for _, words := range [][]string{
		{"pr", "comment", "7", "-R", "acme/a", "-b", "hi"},
		{"api", "-X", "POST", "repos/acme/a/issues"},
		{"api", "-XPOST", "repos/acme/a/issues"},
		{"api", "--method=PATCH", "repos/acme/a"},
		{"api", "repos/acme/a/issues", "-f", "title=x"},
		{"api", "repos/acme/a/issues", "-Ftitle=x"},
		{"api", "repos/acme/a/issues", "--raw-field", "title=x"},
		{"api", "repos/acme/a/issues", "--input", "body.json"},
		{"api", "graphql", "-f", "query=query{viewer{login}}"},
		{"run", "download", "9", "-R", "acme/a"},
		{"workflow", "run", "ci.yaml", "-R", "acme/a"},
	} {
		gh := newFakeGh(t)
		_, stderr := runGhStep(t, binary, broker.URL(), keyDir, ghStepEnv(gh, "proxyconnect"), 1, ghStepArgs(gh, "/invented/gh-shim", ghTestProfiles, words...)...)
		if runs := gh.runs(t); len(runs) != 1 || !strings.Contains(stderr, "proxyconnect") {
			t.Errorf("%q: gh ran %d times, and its error reached stderr: %v; want once, its error shown", words, len(runs), strings.Contains(stderr, "proxyconnect"))
		}
	}
}

// TestOutputAlreadyWrittenIsNotRetried: a read whose gh wrote to stdout before its proxy
// connection was reset is not run again: what it wrote has reached the caller.
func TestOutputAlreadyWrittenIsNotRetried(t *testing.T) {
	t.Parallel()
	binary, broker, keyDir, gh := buildAgentSecrets(t), newGhStandIn(t), newKeyDir(t), newFakeGh(t)
	stdout, _ := runGhStep(t, binary, broker.URL(), keyDir, ghStepEnv(gh, "written-then-proxyconnect"), 1, ghStepArgs(gh, "/invented/gh-shim", ghTestProfiles, "api", "repos/acme/a")...)
	if runs := gh.runs(t); len(runs) != 1 || stdout != "partial\n" {
		t.Errorf("gh ran %d times and the step printed %q; want once, and what it wrote", len(runs), stdout)
	}
}

// startGhStepWithDefaultSignals starts `agent-secrets gh` with args as startAgentSecrets does, its
// four forwarded signals at their default action whatever this test binary inherited (env
// --default-signal), so a signal the test sends acts as it would on an agent's call.
func startGhStepWithDefaultSignals(t *testing.T, binary, broker, keyDir string, env []string, args ...string) *call {
	t.Helper()
	cmd := exec.Command("env", append([]string{"--default-signal=HUP,INT,QUIT,TERM", binary}, args...)...)
	cmd.Env = append(append(append(os.Environ(), hostIsolation(t)...), "AGENT_SECRETS_URL="+broker, "AGENT_SECRETS_KEY_DIR="+keyDir), env...)
	return startCall(t, cmd)
}

// TestSignalReachesGhAndTheStatusIsGhs: with stdout and stderr not terminals, the step stays gh's
// parent. Each of SIGINT, SIGTERM, SIGHUP and SIGQUIT sent to the step reaches gh, and the step
// exits with gh's status: 128+n where gh died of signal n, and gh's own status where gh caught it.
func TestSignalReachesGhAndTheStatusIsGhs(t *testing.T) {
	t.Parallel()
	binary, broker, keyDir := buildAgentSecrets(t), newGhStandIn(t), newKeyDir(t)
	for _, row := range []struct {
		mode   string
		signal syscall.Signal
		exit   int
	}{
		{"sleep", syscall.SIGTERM, 143},
		{"sleep", syscall.SIGINT, 130},
		{"sleep", syscall.SIGHUP, 129},
		{"sleep", syscall.SIGQUIT, 131},
		{"trap", syscall.SIGTERM, 7},
	} {
		gh := newFakeGh(t)
		c := startGhStepWithDefaultSignals(t, binary, broker.URL(), keyDir, ghStepEnv(gh, row.mode), ghStepArgs(gh, "/invented/gh-shim", ghTestProfiles, "run", "watch", "9")...)
		testwait.Until(t, "the fake gh to say it started (what it recorded so far)", func() (string, bool) {
			said := gh.file("signals")
			return said, strings.Contains(said, "started") || c.ended()
		})
		if c.ended() {
			t.Fatalf("%s %v: the step ended before gh started: stderr %q", row.mode, row.signal, c.stderr.String())
		}
		if err := c.cmd.Process.Signal(row.signal); err != nil {
			t.Fatal(err)
		}
		if exit := c.end(t); exit != row.exit {
			t.Errorf("%s %v: the step exited %d (%v), want %d", row.mode, row.signal, exit, c.cmd.ProcessState, row.exit)
		}
		if row.mode == "trap" && !strings.Contains(gh.file("signals"), "term") {
			t.Errorf("trap %v: gh recorded %q, want the signal it caught", row.signal, gh.file("signals"))
		}
	}
}
