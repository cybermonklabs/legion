package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
)

const gitRefusalAdvertised = "1111111111111111111111111111111111111111"

// gitRefusingGitHub stands in for GitHub behind git's http.proxy: it answers every request with a
// 429, except the ref advertisement of acme/gadgets, so that git's next request, its pack's POST,
// is the one refused.
func gitRefusingGitHub(t *testing.T) string {
	t.Helper()
	pkt := func(line string) string { return fmt.Sprintf("%04x%s", len(line)+4, line) }
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.Host == "github.com" && r.URL.Path == "/acme/gadgets.git/info/refs" {
			w.Header().Set("Content-Type", "application/x-git-upload-pack-advertisement")
			_, _ = fmt.Fprint(w, pkt("# service=git-upload-pack\n")+"0000"+
				pkt(gitRefusalAdvertised+" HEAD\x00multi_ack_detailed side-band-64k ofs-delta\n")+
				pkt(gitRefusalAdvertised+" refs/heads/main\n")+"0000")
			return
		}
		w.Header().Set("Retry-After", "1")
		http.Error(w, "rate limited", http.StatusTooManyRequests)
	}))
	t.Cleanup(server.Close)
	return server.URL
}

func gitRefusalEnv(t *testing.T, proxy string) (env map[string]string, tmp string) {
	t.Helper()
	owners := t.TempDir()
	acme := filepath.Join(owners, "acme")
	if err := os.Mkdir(acme, 0o700); err != nil {
		t.Fatal(err)
	}
	writeQuotaFixtureHosts(t, acme, "101", "ghs_git_refusal_fixture", "ghs_git_refusal_fixture")
	tmp = testtmp.Dir(t, "legion-git-0123456789/trace2")
	return map[string]string{
		"LEGION_TEST_SHIM_GIT": "1", "LEGION_ROLE": "tester", "LEGION_GH_OWNERS_DIR": owners, "TMPDIR": tmp,
		"GIT_TERMINAL_PROMPT": "0", "GIT_CONFIG_COUNT": "1", "GIT_CONFIG_KEY_0": "http.proxy", "GIT_CONFIG_VALUE_0": proxy,
	}, tmp
}

func gitRefusalReceipts(t *testing.T, log string) []map[string]any {
	t.Helper()
	var receipts []map[string]any
	for line := range strings.Lines(log) {
		var receipt map[string]any
		if err := json.Unmarshal([]byte(line), &receipt); err != nil {
			t.Fatalf("a line of the shim's log is no JSON object: %q: %v", line, err)
		}
		at, _ := receipt["observed_timestamp_seconds"].(float64)
		if since := time.Since(time.Unix(int64(at), 0)); since < 0 || since > time.Minute {
			t.Errorf("receipt %q is not stamped with the time git was refused", line)
		}
		delete(receipt, "observed_timestamp_seconds")
		receipts = append(receipts, receipt)
	}
	return receipts
}

func TestLegionGitRecordsEachHTTP429GitHubAnsweredInTheShimsLog(t *testing.T) {
	t.Parallel()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("legion git's tests drive a real git: %v", err)
	}
	proxy := gitRefusingGitHub(t)
	refusal := func(repository string) map[string]any {
		return map[string]any{"msg": "github_quota_refusal", "source": "git", "installation": "101", "resource": "git",
			"status": float64(429), "class": "git_transport", "owner": "acme", "repository": repository, "role": "tester"}
	}
	for _, tc := range []struct {
		name, says string
		args       []string
		outside    bool
		retries    bool
		want       []map[string]any
	}{
		{name: "a refused read of the refs", says: "returned error: 429",
			args: []string{"ls-remote", "http://github.com/acme/widgets.git"}, want: []map[string]any{refusal("widgets")}},
		{name: "a refused pack, whose message names no URL", says: "RPC failed; HTTP 429",
			args: []string{"fetch", "http://github.com/acme/gadgets.git", "main"}, want: []map[string]any{refusal("gadgets")}},
		{name: "a retried refusal, whose warning names no URL", says: "rate limited, waiting 1 seconds before retry", retries: true,
			args: []string{"-c", "http.maxRetries=2", "ls-remote", "http://github.com/acme/widgets.git"},
			want: []map[string]any{refusal("widgets"), refusal("widgets")}},
		{name: "a refusal by a remote that is not GitHub", says: "returned error: 429",
			args: []string{"ls-remote", "http://git-cache.example.test/acme/widgets.git"}},
		{name: "a git outside a worker shim", says: "returned error: 429", outside: true,
			args: []string{"ls-remote", "http://github.com/acme/widgets.git"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if tc.retries && !gitRetriesOn429(t, git) {
				t.Skip("this git does not retry a 429: git 2.54 began to")
			}
			env, tmp := gitRefusalEnv(t, proxy)
			if tc.outside {
				env["LEGION_TEST_SHIM_UNNAMED"] = "1"
			}
			dir := t.TempDir()
			alone := exec.Command(git, "init", "-q", dir)
			if out, err := alone.CombinedOutput(); err != nil {
				t.Fatalf("git init: %v: %s", err, out)
			}
			_, wait := ghShim(t, dir, "", env, "", append([]string{"--real", git, "--"}, tc.args...)...)
			run := wait()

			plain := exec.Command(git, tc.args...)
			plain.Dir, plain.Env = dir, legionCommand(t, dir, env).Env
			var said strings.Builder
			plain.Stderr = &said
			_ = plain.Run()
			if run.code != plain.ProcessState.ExitCode() || run.stderr != said.String() || !strings.Contains(run.stderr, tc.says) {
				t.Fatalf("legion git: exit %d, stderr %q; want git's own exit %d and stderr %q, which says %q",
					run.code, run.stderr, plain.ProcessState.ExitCode(), said.String(), tc.says)
			}
			if got := gitRefusalReceipts(t, run.log.String()); !slices.EqualFunc(got, tc.want, func(a, b map[string]any) bool { return maps.Equal(a, b) }) {
				t.Fatalf("the shim's log holds %v, want %v", got, tc.want)
			}
			if left, _ := filepath.Glob(filepath.Join(tmp, "legion-git-*")); len(left) != 0 {
				t.Errorf("git-refusals left %v behind", left)
			}
		})
	}
}

func gitRetriesOn429(t *testing.T, git string) bool {
	t.Helper()
	out, err := exec.Command(git, "version").Output()
	if err != nil {
		t.Fatalf("git version: %v", err)
	}
	var major, minor int
	if _, err := fmt.Sscanf(string(out), "git version %d.%d", &major, &minor); err != nil {
		t.Fatalf("git version printed %q: %v", out, err)
	}
	return major > 2 || major == 2 && minor >= 54
}

func TestLegionGitRunsGitInItsOwnPlace(t *testing.T) {
	t.Parallel()
	standIn := filepath.Join(t.TempDir(), "git")
	script := "#!/bin/sh\n[ \"$PPID\" = \"$" + testGhShimPIDEnv + "\" ] && echo parent=shim\necho \"trace=${GIT_TRACE2_EVENT-unset}\"\n"
	if err := execfile.Write(standIn, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		set  map[string]string
		want func(stdout string) bool
	}{
		{"in a worker shim", nil, func(stdout string) bool {
			return strings.HasPrefix(stdout, "parent=shim\ntrace=af_unix:stream:")
		}},
		{"traced by its caller", map[string]string{"GIT_TRACE2_EVENT": os.DevNull}, func(stdout string) bool {
			return stdout == "parent=shim\ntrace="+os.DevNull+"\n"
		}},
		{"outside a worker shim", map[string]string{"LEGION_TEST_SHIM_UNNAMED": "1"}, func(stdout string) bool {
			return stdout == "trace=unset\n"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			env, _ := gitRefusalEnv(t, "http://127.0.0.1:1")
			maps.Copy(env, tc.set)
			_, wait := ghShim(t, t.TempDir(), "", env, "", "--real", standIn, "--", "status")
			run := wait()
			if run.code != 0 || !tc.want(run.stdout) || run.log.String() != "" {
				t.Fatalf("legion git: exit %d, stdout %q, shim's log %q", run.code, run.stdout, run.log.String())
			}
		})
	}
}
