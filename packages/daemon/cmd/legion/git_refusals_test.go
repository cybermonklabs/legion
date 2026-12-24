package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
)

// git 2.56.1's own words for two 429s from GitHub, one retried and one past the retries.
const gitRetriedRefusals = "warning: rate limited, waiting 1 seconds before retry\n" +
	"fatal: rate limited by 'https://github.com/acme/widgets.git/', please try again in 1 seconds\n"

func gitRefusingStandIn(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "git")
	script := "#!/bin/sh\nprintf 'refs\\n'\nprintf '%s' " + shellprefix.Literal(gitRetriedRefusals) + " >&2\nexit 128\n"
	if err := execfile.Write(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLegionGitRecordsEachHTTP429GitHubAnsweredInTheShimsLog(t *testing.T) {
	t.Parallel()
	owners := t.TempDir()
	acme := filepath.Join(owners, "acme")
	if err := os.Mkdir(acme, 0o700); err != nil {
		t.Fatal(err)
	}
	writeQuotaFixtureHosts(t, acme, "101", "ghs_git_refusal_fixture", "ghs_git_refusal_fixture")
	env := map[string]string{"LEGION_TEST_SHIM_GIT": "1", "LEGION_ROLE": "tester", "LEGION_GH_OWNERS_DIR": owners}
	_, wait := ghShim(t, t.TempDir(), "", env, "", "--real", gitRefusingStandIn(t), "--", "ls-remote", "origin")
	run := wait()
	if run.code != 128 || run.stdout != "refs\n" || run.stderr != gitRetriedRefusals {
		t.Fatalf("legion git: exit %d, stdout %q, stderr %q; want git's own exit and output", run.code, run.stdout, run.stderr)
	}
	var receipts []map[string]any
	for line := range strings.Lines(run.log.String()) {
		var receipt map[string]any
		if err := json.Unmarshal([]byte(line), &receipt); err != nil {
			t.Fatalf("a line of the shim's log is no JSON object: %q: %v", line, err)
		}
		receipts = append(receipts, receipt)
	}
	if len(receipts) != 2 {
		t.Fatalf("the shim's log holds %d lines, want a refusal receipt for each of git's two 429s:\n%s", len(receipts), run.log.String())
	}
	for i, extra := range []map[string]any{{}, {"installation": "101", "owner": "acme", "repository": "widgets"}} {
		want := map[string]any{"msg": "github_quota_refusal", "source": "git", "resource": "git", "status": float64(429), "class": "git_transport"}
		for name, value := range extra {
			want[name] = value
		}
		at, _ := receipts[i]["observed_timestamp_seconds"].(float64)
		if since := time.Since(time.Unix(int64(at), 0)); since < 0 || since > time.Minute {
			t.Errorf("receipt %d is stamped %v, want the time git answered", i, at)
		}
		delete(receipts[i], "observed_timestamp_seconds")
		if !jsonMapsEqual(receipts[i], want) {
			t.Errorf("receipt %d = %v, want %v", i, receipts[i], want)
		}
	}
}

func TestLegionGitOutsideAShimRunsGitAloneAndRecordsNothing(t *testing.T) {
	t.Parallel()
	env := map[string]string{"LEGION_TEST_SHIM_GIT": "1", "LEGION_ROLE": "tester", "LEGION_TEST_SHIM_UNNAMED": "1"}
	_, wait := ghShim(t, t.TempDir(), "", env, "", "--real", gitRefusingStandIn(t), "--", "ls-remote", "origin")
	run := wait()
	if run.code != 128 || run.stdout != "refs\n" || run.stderr != gitRetriedRefusals || run.log.String() != "" {
		t.Fatalf("legion git: exit %d, stdout %q, stderr %q, shim's log %q; want git's own exit and output and no receipt", run.code, run.stdout, run.stderr, run.log.String())
	}
}

func jsonMapsEqual(a, b map[string]any) bool {
	left, errA := json.Marshal(a)
	right, errB := json.Marshal(b)
	return errA == nil && errB == nil && string(left) == string(right)
}
