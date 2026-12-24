package workspace

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/envlisting"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
)

func TestWorkspaceCommandsGetNoNATSSeed(t *testing.T) {
	paneSeed, daemonSeed := envlisting.Unique("pane-seed-"), envlisting.Unique("daemon-seed-")
	t.Setenv("NATS_NKEY_SEED", paneSeed)
	t.Setenv("NATS_DAEMON_NKEY_SEED", daemonSeed)
	git := filepath.Join(t.TempDir(), "git")
	if err := execfile.Write(git, []byte("#!/bin/sh\nenv\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	result, err := NewRunner(procgroup.NoReaper, 10*time.Second, map[string]string{"git": git}).Run(context.Background(), Command{Argv: []string{"git", "status"}, Dir: t.TempDir(), Timeout: 10 * time.Second})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	vars := envlisting.Vars(result.Stdout)
	if name, leaked := envlisting.Carrying(vars, paneSeed, daemonSeed); leaked {
		t.Errorf("git's environment carries a NATS seed in %s:\n%s", name, result.Stdout)
	}
	if vars["PATH"] == "" {
		t.Errorf("git's environment is not the daemon's (no PATH):\n%s", result.Stdout)
	}
}

func TestWorkspaceCommandsAppendTheirGitPairs(t *testing.T) {
	t.Parallel()
	env := merge(setupEnvironment(), []string{"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=fixture.setting", "GIT_CONFIG_VALUE_0=pod"})
	run := NewPodRunner(procgroup.NoReaper, env, testTimeout, testTools(t))
	dir := t.TempDir()
	for _, own := range [][]string{nil, {"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=fixture.setting", "GIT_CONFIG_VALUE_0=command"}} {
		result, err := RunChecked(t.Context(), run, []string{"git", "config", "--get-all", "fixture.setting"}, own, dir)
		want := "pod\n"
		if own != nil {
			want += "command\n"
		}
		if err != nil || result.Stdout != want {
			t.Errorf("git config with %s: %q (%v), want %q", strings.Join(own, " "), result.Stdout, err, want)
		}
	}
}

func TestHostProvisioningIgnoresAmbientGitCredentialHelpers(t *testing.T) {
	called := filepath.Join(t.TempDir(), "helper-called")
	helper := recordingScript(t, "ambient", called, "printf 'username=ambient\\npassword=not-the-provisioning-token\\n'")
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_CONFIG_KEY_0", "credential.https://fixture.example.test.helper")
	t.Setenv("GIT_CONFIG_VALUE_0", "!"+shellprefix.Literal(helper))
	credential, err := newProvisioningCredential(t.TempDir(), "fixture-provisioning-token")
	if err != nil {
		t.Fatal(err)
	}
	tools := testTools(t)
	for _, run := range []Runner{
		NewRunner(procgroup.NoReaper, testTimeout, tools),
		NewRunnerIn(procgroup.NoReaper, os.Environ(), testTimeout, tools),
	} {
		result, err := run.Run(t.Context(), Command{
			Argv: []string{"git", "credential", "fill"}, Dir: t.TempDir(), Timeout: testTimeout,
			Stdin: "protocol=https\nhost=fixture.example.test\n\n", Env: credential.env,
		})
		if err != nil || result.ExitCode == 0 {
			t.Errorf("host git credential fill: exit %d, run error %v; want Git to refuse credentials", result.ExitCode, err)
		}
		if _, err := os.Stat(called); !os.IsNotExist(err) {
			t.Errorf("the ambient helper ran or its marker could not be checked: %v", err)
		}
	}
}

func TestAPodsRunnerRecordsEachHTTP429GitHubAnsweredItsGit(t *testing.T) {
	t.Parallel()
	refusing := refusingProxy(t)
	for _, tc := range []struct {
		name, url string
		want      []string
	}{{
		name: "GitHub's refusal", url: "https://github.com/acme/widgets.git",
		want: []string{`{"msg":"github_quota_refusal","source":"git","resource":"git","status":429,"observed_timestamp_seconds":0,"class":"git_transport","owner":"acme","repository":"widgets","role":"tester","issue":"ABC-1"}`},
	}, {
		name: "a refusal by a remote that is not GitHub", url: "https://git-cache.example.test/acme/widgets.git",
	}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var log lockedLines
			run := NewPodRunner(procgroup.NoReaper, append(setupEnvironment(), "LEGION_ROLE=tester", "LEGION_ISSUE=ABC-1"), testTimeout, testTools(t)).(execRunner)
			run.refusals = &log
			result, err := run.Run(t.Context(), Command{Argv: []string{"git", "ls-remote", tc.url}, Dir: t.TempDir(), Timeout: testTimeout,
				Env: []string{"GIT_SSL_NO_VERIFY=1", "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=http.proxy", "GIT_CONFIG_VALUE_0=" + refusing}})
			if err != nil || result.ExitCode != 128 || !strings.Contains(result.Stderr, "returned error: 429") {
				t.Fatalf("run: exit %d, stderr %q, error %v; want git refused with a 429", result.ExitCode, result.Stderr, err)
			}
			var got []string
			for line := range strings.Lines(log.String()) {
				var receipt map[string]any
				if err := json.Unmarshal([]byte(line), &receipt); err != nil {
					t.Fatalf("receipt %q is no JSON line: %v", line, err)
				}
				if at, _ := receipt["observed_timestamp_seconds"].(float64); time.Since(time.Unix(int64(at), 0)) > time.Minute {
					t.Errorf("receipt %q is not stamped with the time git was refused", line)
				}
				got = append(got, observedAtZero.ReplaceAllString(strings.TrimSuffix(line, "\n"), `"observed_timestamp_seconds":0`))
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("the runner recorded\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(tc.want, "\n"))
			}
		})
	}
}

func TestAWatchThatStartsLateReadsTheEventsGitAlreadySent(t *testing.T) {
	t.Parallel()
	listener, dir, target, err := ListenGitTrace("", "/tmp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close(); RemoveGitTrace(dir) })
	git, err := net.Dial("unix", strings.TrimPrefix(target, "af_unix:stream:"))
	if err != nil {
		t.Fatal(err)
	}
	for _, event := range []string{
		`{"event":"start","sid":"a/b","argv":["/usr/lib/git-core/git-remote-https","origin","https://github.com/acme/widgets.git"]}`,
		`{"event":"error","sid":"a/b","msg":"RPC failed; HTTP 429 curl 22 The requested URL returned error: 429"}`,
		`{"event":"error","sid":"c","msg":"rate limited, waiting 1 seconds before retry"}`,
	} {
		if _, err := git.Write([]byte(event + "\n")); err != nil {
			t.Fatal(err)
		}
	}
	if err := git.Close(); err != nil {
		t.Fatal(err)
	}
	// git has exited before the watch took its connection, and the watch's own accept never runs:
	// only the accept by hand of the backlog can read the connection.
	if err := listener.SetDeadline(time.Now().Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	ended := make(chan struct{})
	close(ended)
	var log lockedLines
	(&GitRefusalWatch{Role: "tester", Write: func(line []byte) { _, _ = log.Write(line) }}).Serve(listener, ended)
	got := observedAtZero.ReplaceAllString(log.String(), `"observed_timestamp_seconds":0`)
	want := `{"msg":"github_quota_refusal","source":"git","resource":"git","status":429,"observed_timestamp_seconds":0,"class":"git_transport","owner":"acme","repository":"widgets","role":"tester"}` + "\n" +
		`{"msg":"legion_gh_quota_gap","source":"git","unwatched":1,"why":"a 429 from a git whose remote no event named","role":"tester"}` + "\n"
	if got != want {
		t.Fatalf("a watch that started after git exited wrote\n%s\nwant\n%s", got, want)
	}
}

func TestAWatchThatReadsNothingCannotStallGit(t *testing.T) {
	t.Parallel()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("this test drives a real git: %v", err)
	}
	listener, dir, target, err := ListenGitTrace("", "/tmp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close(); RemoveGitTrace(dir) })
	// 200 child gits send some 1,200 events, past any datagram queue's length, to a watch that
	// never reads, as a stopped or starved one does not.
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	many := exec.CommandContext(ctx, git, "-c", "alias.many=!i=0; while [ $i -lt 200 ]; do git version >/dev/null; i=$((i+1)); done", "many")
	many.WaitDelay = 5 * time.Second
	many.Dir, many.Env = t.TempDir(), append(os.Environ(), GitTraceVariable+"="+target, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull)
	if out, err := many.CombinedOutput(); err != nil || ctx.Err() != nil {
		t.Fatalf("git with a watch that reads nothing: %v (%v): %s", err, ctx.Err(), out)
	}
}

// refusingProxy is an HTTPS proxy that answers every request it tunnels with a 429, under a
// certificate git is told not to check.
func refusingProxy(t *testing.T) string {
	t.Helper()
	tlsServer := httptest.NewUnstartedServer(http.NotFoundHandler())
	tlsServer.StartTLS()
	certificate := tlsServer.TLS.Certificates
	tlsServer.Close()
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect {
			http.Error(w, "CONNECT only", http.StatusMethodNotAllowed)
			return
		}
		conn, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			return
		}
		defer conn.Close()
		_, _ = conn.Write([]byte("HTTP/1.1 200 Connection established\r\n\r\n"))
		tunnel := tls.Server(conn, &tls.Config{Certificates: certificate})
		reader := bufio.NewReader(tunnel)
		for {
			request, err := http.ReadRequest(reader)
			if err != nil {
				return
			}
			_, _ = io.Copy(io.Discard, request.Body)
			_, _ = tunnel.Write([]byte("HTTP/1.1 429 Too Many Requests\r\nRetry-After: 1\r\nContent-Length: 4\r\n\r\nrate"))
		}
	}))
	t.Cleanup(proxy.Close)
	return proxy.URL
}

type lockedLines struct {
	mu    sync.Mutex
	lines strings.Builder
}

func (l *lockedLines) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.lines.Write(p)
}

func (l *lockedLines) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.lines.String()
}

func TestOnlyAPodsRunnerRecordsGitRefusals(t *testing.T) {
	t.Parallel()
	tools := map[string]string{"git": "/bin/false"}
	for name, run := range map[string]Runner{
		"NewRunner":   NewRunner(procgroup.NoReaper, testTimeout, tools),
		"NewRunnerIn": NewRunnerIn(procgroup.NoReaper, nil, testTimeout, tools),
	} {
		if run.(execRunner).refusals != nil {
			t.Errorf("%s records git refusals to a host process's standard error", name)
		}
	}
	for name, run := range map[string]Runner{
		"NewPodRunner":         NewPodRunner(procgroup.NoReaper, nil, testTimeout, tools),
		"NewPodRunnerEntering": NewPodRunnerEntering(procgroup.NoReaper, testTimeout, tools, nil),
	} {
		if run.(execRunner).refusals != os.Stderr {
			t.Errorf("%s does not record git refusals to its pod's container log", name)
		}
	}
}

var observedAtZero = regexp.MustCompile(`"observed_timestamp_seconds":\d+`)
