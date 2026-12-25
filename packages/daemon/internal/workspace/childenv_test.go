package workspace

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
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
	mark := GitCredentialMark("101", "", "github.com", "/acme/private.git")
	helper := filepath.Join(t.TempDir(), "helper")
	if err := os.WriteFile(helper, []byte("#!/bin/sh\n[ \"$1\" = get ] || exit 0\n"+
		"if [ \"${"+GitCredentialMarkVariable+"-}\" = 1 ] && [ -p /dev/stderr ]; then echo '"+mark+"' >&2; fi\n"+
		"printf 'username=x-access-token\\npassword=fixture\\n'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	refusing := refusingProxy(t)
	for _, tc := range []struct {
		name, url string
		want      []string
	}{{
		name: "GitHub's refusal of a request that carried no credential", url: "https://github.com/acme/widgets.git",
		want: []string{`{"msg":"github_quota_refusal","source":"git","credential":"anonymous","resource":"git","status":429,"observed_timestamp_seconds":0,"class":"git_transport","owner":"acme","repository":"widgets","role":"tester","issue":"ABC-1"}`},
	}, {
		name: "GitHub's refusal of the credential a helper marked", url: "https://github.com/acme/private.git",
		want: []string{`{"msg":"github_quota_refusal","source":"git","installation":"101","resource":"git","status":429,"observed_timestamp_seconds":0,"class":"git_transport","owner":"acme","repository":"private","role":"tester","issue":"ABC-1"}`},
	}, {
		name: "a refusal by a remote that is not GitHub", url: "https://git-cache.example.test/acme/widgets.git",
	}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var log lockedLines
			run := NewPodRunner(procgroup.NoReaper, append(setupEnvironment(), "LEGION_ROLE=tester", "LEGION_ISSUE=ABC-1"), testTimeout, testTools(t)).(execRunner)
			run.refusals = &log
			result, err := run.Run(t.Context(), Command{Argv: []string{"git", "ls-remote", tc.url}, Dir: t.TempDir(), Timeout: testTimeout,
				Env: []string{"GIT_SSL_NO_VERIFY=1", "GIT_CONFIG_COUNT=3", "GIT_CONFIG_KEY_0=http.proxy", "GIT_CONFIG_VALUE_0=" + refusing,
					"GIT_CONFIG_KEY_1=credential.helper", "GIT_CONFIG_VALUE_1=", "GIT_CONFIG_KEY_2=credential.helper", "GIT_CONFIG_VALUE_2=!" + helper}})
			if err != nil || result.ExitCode != 128 || !strings.Contains(result.Stderr, "returned error: 429") || strings.Contains(result.Stderr, gitCredentialMarkPrefix) {
				t.Fatalf("run: exit %d, stderr %q, error %v; want git refused with a 429, and no credential mark in what the runner answers", result.ExitCode, result.Stderr, err)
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

// refusingProxy is an HTTPS proxy that answers each request it tunnels with a 429, under a
// certificate git is told not to check; a request for acme/private that carries no credential it
// answers with a 401 that asks for one.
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
			if strings.Contains(request.URL.Path, "/acme/private.git/") && request.Header.Get("Authorization") == "" {
				_, _ = tunnel.Write([]byte("HTTP/1.1 401 Unauthorized\r\nWWW-Authenticate: Basic realm=\"GitHub\"\r\nContent-Length: 0\r\n\r\n"))
				continue
			}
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

// A runner records git's refusals only where it is told: an agent's tool or a person reads every
// other standard error.
func TestARunnerRecordsGitRefusalsOnlyWhereItIsTold(t *testing.T) {
	t.Parallel()
	tools := map[string]string{"git": "/bin/false"}
	for name, run := range map[string]Runner{
		"NewRunner":    NewRunner(procgroup.NoReaper, testTimeout, tools),
		"NewRunnerIn":  NewRunnerIn(procgroup.NoReaper, nil, testTimeout, tools),
		"NewPodRunner": NewPodRunner(procgroup.NoReaper, nil, testTimeout, tools),
	} {
		if run.(execRunner).refusals != nil {
			t.Errorf("%s records git refusals no one asked for", name)
		}
	}
	var told lockedLines
	for name, run := range map[string]Runner{
		"RecordingGitRefusals": RecordingGitRefusals(NewPodRunner(procgroup.NoReaper, nil, testTimeout, tools), &told),
		"NewPodRunnerEntering": NewPodRunnerEntering(procgroup.NoReaper, testTimeout, tools, nil, &told),
	} {
		if run.(execRunner).refusals != &told {
			t.Errorf("%s does not record git refusals where it was told to", name)
		}
	}
}

var observedAtZero = regexp.MustCompile(`"observed_timestamp_seconds":\d+`)
