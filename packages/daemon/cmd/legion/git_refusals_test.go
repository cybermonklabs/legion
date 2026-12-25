package main

import (
	"encoding/json"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// A pod's git refusal record names the installation whose token `legion git-credential` gave the
// refused request, whatever the URL: the same repository refused under two installations is one
// receipt under each, and a request that carried no credential names none.
func TestARefusalReceiptNamesTheInstallationLegionsHelperGaveGit(t *testing.T) {
	t.Parallel()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("this test drives a real git: %v", err)
	}
	served := fixturegit.ServeBehindProxy(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "" && !strings.HasPrefix(r.URL.Path, "/acme/public.git/") {
			w.Header().Set("WWW-Authenticate", `Basic realm="GitHub"`)
			http.Error(w, "credentials needed", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Retry-After", "1")
		http.Error(w, "rate limited", http.StatusTooManyRequests)
	}), "github.com")
	owners := t.TempDir()
	acme := filepath.Join(owners, "acme")
	if err := os.Mkdir(acme, 0o700); err != nil {
		t.Fatal(err)
	}
	helper := "!" + shellprefix.Literal(legionCopy(t)) + " git-credential"
	receipt := func(repository string, given map[string]any) map[string]any {
		r := map[string]any{"msg": "github_quota_refusal", "source": "git", "resource": "git", "status": float64(429),
			"class": "git_transport", "owner": "acme", "repository": repository, "role": "tester"}
		maps.Copy(r, given)
		return r
	}
	for _, tc := range []struct {
		installation, token, repository string
		want                            map[string]any
	}{
		{"101", "ghs_first_fixture", "widgets", receipt("widgets", map[string]any{"installation": "101"})},
		{"202", "ghs_second_fixture", "widgets", receipt("widgets", map[string]any{"installation": "202"})},
		{"202", "ghs_second_fixture", "public", receipt("public", map[string]any{"credential": "anonymous"})},
	} {
		writeQuotaFixtureHosts(t, acme, tc.installation, tc.token, tc.token)
		tmp := t.TempDir()
		env := append(append(append(os.Environ(), served...), legionCopyEnviron()...), testMainEnv+"=1", testRoleStateEnv+"="+t.TempDir(),
			"LEGION_GH_OWNERS_DIR="+owners, "LEGION_ROLE=tester", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull,
			"GIT_ALLOW_PROTOCOL=https", "GIT_TERMINAL_PROMPT=0", "HOME="+tmp, "TMPDIR="+tmp)
		log := &testlog.Buffer{}
		traced, stop := workspace.StartGitRefusals(env, log)
		run := exec.Command(git, "-c", "credential.https://github.com.helper=", "-c", "credential.https://github.com.helper="+helper,
			"-c", "credential.useHttpPath=true", "ls-remote", "https://github.com/acme/"+tc.repository+".git")
		run.Dir, run.Env = t.TempDir(), traced
		out, _ := run.CombinedOutput()
		stop()
		if !strings.Contains(string(out), "returned error: 429") {
			t.Fatalf("git ls-remote of acme/%s under installation %s said %q, want a 429", tc.repository, tc.installation, out)
		}
		lines := strings.Split(strings.TrimSuffix(log.String(), "\n"), "\n")
		var got map[string]any
		if len(lines) != 1 || json.Unmarshal([]byte(lines[0]), &got) != nil {
			t.Fatalf("the record wrote %q, want one receipt", log.String())
		}
		delete(got, "observed_timestamp_seconds")
		if !maps.Equal(got, tc.want) {
			t.Errorf("acme/%s refused under installation %s: the record wrote %v, want %v", tc.repository, tc.installation, got, tc.want)
		}
	}
}
