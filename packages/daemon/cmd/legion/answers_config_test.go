package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testexec"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
)

func TestConfigCheckSaysTheLoopIsOffWithNoOhMyPiOnTheHost(t *testing.T) {
	// Not parallel: the fixture sets the process's environment for config check.
	path, omp := runnerCheckConfig(t)
	t.Setenv("PATH", filepath.Dir(omp))
	check := func(want string) {
		t.Helper()
		var out, errOut bytes.Buffer
		code := run(context.Background(), []string{"legion", "config", "check", "--config", path}, &out, &errOut)
		if code != 0 || !strings.Contains(out.String(), want) {
			t.Fatalf("config check = %d, stdout %q, stderr %q; want %q with exit 0", code, out.String(), errOut.String(), want)
		}
	}
	check("answers: off: ")
	if err := testexec.WriteFile(omp, []byte("#!/bin/sh\n[ \"$1\" = --version ] && printf '%s\\n' '17.2.3-cli-fixture'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	check("answers: Oh My Pi 17.2.3-cli-fixture (")
}

// runnerCheckConfig stages a config check with an answers block and no Oh My Pi executable yet.
func runnerCheckConfig(t *testing.T) (path, omp string) {
	t.Helper()
	fixtureenv.Unset(t, "KUBERNETES_SERVICE_HOST")
	legionState(t)
	path = kubernetesCheckConfig(t, `leak_check:
  repository: example-org/deployment
  manifest_sha256: `+strings.Repeat("5e", 32)+`
answers:
  routes_file: ./models.yml
  providers:
    openai: {base_url: https://gateway.internal.example/openai, api_key_command: "exit 1"}
  prices:
    openai/gpt-6.1: {input: 1, output: 1, cache_write: 1, cache_read: 1}
  conversation_store:
    dsn_file: ./session-dsn
`)
	dir := filepath.Dir(path)
	for name, body := range map[string]string{
		"models.yml":  "providers:\n  openai: {api: openai-responses}\n",
		"session-dsn": "postgres://legion@127.0.0.1:1/sessions\n",
		"gh":          "\x7fELF\x02\x01\x01\x00",
	} {
		mode := os.FileMode(0o600)
		if name == "gh" {
			mode = 0o700
		}
		if err := testexec.WriteFile(filepath.Join(dir, name), []byte(body), mode); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("LEGION_GH_PATH", filepath.Join(dir, "gh"))
	t.Setenv(leakguard.TagVariable, "leak-check-v15")
	omp = filepath.Join(dir, "test-omp")
	t.Setenv("LEGION_OMP_PATH", omp)
	return path, omp
}

// TestAProbeThatFailsOrReadsAnotherValueRunsOhMyPiWithNoScopeAndSaysSo drives the public config
// check command for the same failed and ineffective probes as internal/daemon's boot test.
func TestAProbeThatFailsOrReadsAnotherValueRunsOhMyPiWithNoScopeAndSaysSo(t *testing.T) {
	// Not parallel: the fixture puts its systemd-run command on the process's PATH.
	path, omp := runnerCheckConfig(t)
	if err := testexec.WriteFile(omp, []byte("#!/bin/sh\nprintf '%s\\n' '17.2.3-cli-fixture'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	for _, row := range []struct{ name, probe, why string }{
		{"fails", "echo 'fixture: no user manager' >&2; exit 12", "fixture: no user manager"},
		{"max", "echo max", `memory.max is "max"`},
		{"another_number", "echo 3145728", `memory.max is "3145728"`},
	} {
		t.Run(row.name, func(t *testing.T) {
			// Not parallel: config check reads the process environment set by the parent test.
			if err := testexec.WriteFile(filepath.Join(dir, "systemd-run"), []byte("#!/bin/sh\n"+row.probe+"\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), []string{"legion", "config", "check", "--config", path}, &stdout, &stderr)
			const line = "answers: each answer's Oh My Pi shares the daemon's memory: "
			if text := stdout.String(); code != 0 || strings.Count(text, line) != 1 || !strings.Contains(text, row.why) {
				t.Fatalf("config check = %d, stdout %q, stderr %q; want one %q with %q", code, text, stderr.String(), line, row.why)
			}
		})
	}
}

// TestAPodWithNoRunnerOffersNoAnswerLoopAndSaysItNeedsTheRunner checks the public command
// prints the pod refusal without running the host release check or probing systemd.
func TestAPodWithNoRunnerOffersNoAnswerLoopAndSaysItNeedsTheRunner(t *testing.T) {
	// Not parallel: the fixture sets the process's environment for config check.
	path, omp := runnerCheckConfig(t)
	t.Setenv("KUBERNETES_SERVICE_HOST", "fixture")
	dir := t.TempDir()
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	for _, executable := range []string{omp, filepath.Join(dir, "systemd-run")} {
		body := "#!/bin/sh\nprintf '%s\\n' started > \"$0.started\"\nexit 1\n"
		if err := testexec.WriteFile(executable, []byte(body), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	var stdout, stderr bytes.Buffer
	code := run(t.Context(), []string{"legion", "config", "check", "--config", path}, &stdout, &stderr)
	const line = "answers: off: the daemon runs in a Kubernetes pod and needs the answer runner (set answers.runner_socket)"
	if code != 0 || strings.Count(stdout.String(), line+"\n") != 1 {
		t.Fatalf("config check = %d, stdout %q, stderr %q; want one %q", code, stdout.String(), stderr.String(), line)
	}
	for _, marker := range []string{omp + ".started", filepath.Join(dir, "systemd-run.started")} {
		if _, err := os.Stat(marker); !os.IsNotExist(err) {
			t.Fatalf("config check started an answer process: %s: %v", marker, err)
		}
	}
}
