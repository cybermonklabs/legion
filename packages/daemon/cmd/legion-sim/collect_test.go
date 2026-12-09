package main

//ci:reads packages/daemon/internal/sim/raw/testdata/raw/r2-complete/** TestTheRemovedCapacityFlagsAreRefused hands the real CLI the existing complete fixture's window, parts and daemon log, so each removed flag is the one fault of its call
//ci:reads packages/daemon/cmd/legion-sim/testdata/capacity-run/traces.json TestTheRemovedCapacityFlagsAreRefused supplies the valid trace manifest to the real CLI

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clitest"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/sim/raw"
)

// `legion-sim collect --resume` carries on the collection its --out holds. A directory of
// another window is refused before any read, by each field of the collection's own marker that
// differs, so an operator who resumes with a command they have changed is told which change
// refuses it rather than collecting a window of two configurations. The collector's own commit
// is no such field: a collection of several days outlives the collector that started it, and a
// resume by another commit of it carries the directory on.
func TestLegionSimCollectResumeRefusesADirectoryOfAnotherWindow(t *testing.T) {
	// The run reads a GitHub token from the environment, which this test sets, so it does not
	// run beside the other tests of this package.
	t.Setenv("LEGION_SIM_TEST_GITHUB_TOKEN", "github-token-of-the-test")
	binary := buildLegionSim(t)
	dir := t.TempDir()
	out := filepath.Join(dir, "raw")
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	// The marker a collection of another window left, which no read of this one is made under.
	marker := `{"project":"ACME","from":"2001-03-05T10:00:00Z","to":"2001-03-05T13:00:00Z","before":"1h","after":"30m",` +
		`"parts":[],"collector":"","skipRepositories":[],"clones":[],"logs":["daemon.jsonl"],"launcherLogs":[],` +
		`"provider":"","manifests":[]}`
	if err := os.WriteFile(filepath.Join(out, "collect.json"), []byte(marker+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	token := filepath.Join(dir, "token")
	if err := os.WriteFile(token, []byte("dispatch-token-of-the-test\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	logs := filepath.Join(dir, "daemon.jsonl")
	if err := os.WriteFile(logs, []byte("\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	out2, code := runLegionSimFailing(t, binary, "collect", "--resume",
		"--project", "ACME", "--from", "2001-03-05T10:00:00Z", "--to", "2001-03-05T14:00:00Z",
		"--before", "1h", "--after", "30m", "--tick-interval", "5m", "--collector", "abc1234",
		"--dispatch-url", "http://127.0.0.1:9", "--dispatch-token-file", token,
		"--github-api", "http://127.0.0.1:9", "--github-token-env", "LEGION_SIM_TEST_GITHUB_TOKEN",
		"--log", logs, "--out", out)
	if code == 0 {
		t.Fatalf("`legion-sim collect --resume` of a directory of another window exited 0:\n%s", out2)
	}
	for _, says := range []string{
		"to (2001-03-05T13:00:00Z in the directory, 2001-03-05T14:00:00Z now)",
		"logs ([daemon.jsonl] in the directory, [" + logs + "] now)",
	} {
		if !strings.Contains(out2, says) {
			t.Errorf("`legion-sim collect --resume` said\n%s\nwant %q among the differences it names", out2, says)
		}
	}
	if strings.Contains(out2, "collector (") {
		t.Errorf("`legion-sim collect --resume` said\n%s\nand the collector of the run that stopped is no field a "+
			"resume is refused by", out2)
	}
}

// `legion-sim collect git-wants --resume` is refused, and the command's help names no such flag:
// git-wants writes no raw directory, so there is nothing of an earlier collection for it to
// carry on.
func TestLegionSimCollectGitWantsTakesNoResume(t *testing.T) {
	t.Parallel()
	binary := buildLegionSim(t)
	out, code := runLegionSimFailing(t, binary, "collect", "git-wants", "--resume")
	if code != 2 || !strings.Contains(out, "--resume") {
		t.Errorf("`legion-sim collect git-wants --resume` exited %d saying\n%s\nwant 2 and a refusal naming --resume",
			code, out)
	}
	// A line of the help's flags begins with the flag it lists; another flag's text may name
	// --resume (--out's does).
	help := runLegionSim(t, binary, "collect", "git-wants", "--help")
	for line := range strings.Lines(help) {
		if fields := strings.Fields(line); len(fields) > 0 && fields[0] == "--resume" {
			t.Errorf("`legion-sim collect git-wants --help` lists --resume, which git-wants refuses:\n%s", help)
		}
	}
}

// `legion-sim collect` and `legion-sim collect git-wants` make no capacity read: the collector's
// census, occupancy and trace-manifest reads are gone with --census-repository,
// --occupancy-repository and --trace-manifest, and no alias keeps any of them. Each is an unknown
// flag of the command: the call exits 2, names the flag on stderr with the line that points at the
// command's help, prints nothing on stdout, writes no raw directory and sends no request, to the
// Dispatch or the GitHub it names or to any other host through the proxies Go's HTTP client takes
// from the environment, which point at a recorder.
//
// Every other flag of each call is one a native collection runs with: the complete raw fixture's
// window, parts and daemon log, a Dispatch token file and a GitHub token variable of the test's.
// The removed flag comes after all of them, so a refusal names it only once each of them has been
// read, and no other usage fault can stand in for it. The trace manifest named is the capacity-run
// fixture's, which `capacity run` reads strictly, so the flag is refused for itself and not for
// its file. The child's environment is built whole, so no Dispatch URL, token file, proxy socket or
// credential of the shell that runs the tests reaches it.
func TestTheRemovedCapacityFlagsAreRefused(t *testing.T) {
	t.Parallel()
	const dispatchToken, githubToken = "dispatch-token-of-the-test", "github-token-of-the-test"
	binary := buildLegionSim(t)
	fixture := filepath.Join("..", "..", "internal", "sim", "raw", "testdata", "raw", "r2-complete")
	manifestBytes, err := os.ReadFile(filepath.Join(fixture, raw.RawManifestFile))
	if err != nil {
		t.Fatal(err)
	}
	var manifest raw.RawManifest
	if err := json.Unmarshal(manifestBytes, &manifest); err != nil {
		t.Fatal(err)
	}
	token := filepath.Join(t.TempDir(), "dispatch-token")
	if err := os.WriteFile(token, []byte(dispatchToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// The flags of a native collection of the fixture's window, but for the Dispatch and the
	// GitHub it reads, which each call names for itself.
	native := []string{
		"--project", manifest.Project,
		"--from", manifest.From.Format(time.RFC3339), "--to", manifest.To.Format(time.RFC3339),
		"--before", time.Duration(manifest.Before).String(), "--after", time.Duration(manifest.After).String(),
		"--tick-interval", time.Duration(manifest.TickInterval).String(), "--collector", manifest.Collector,
		"--log", filepath.Join(fixture, raw.RawLogFile),
		"--dispatch-token-file", token, "--github-token-env", "LEGION_SIM_TEST_GITHUB_TOKEN",
	}
	for _, part := range manifest.Parts {
		native = append(native, "--part",
			fmt.Sprintf("%s,%s,%s,%s", part.Start.Format(time.RFC3339Nano), part.Release, part.Commit, part.Rule))
	}
	// Each call names its command, whether that command writes a raw directory at --out (git-wants
	// writes nothing anywhere and takes no --out), and the removed flag with its value.
	for _, row := range []struct {
		command     []string
		writes      bool
		flag, value string
	}{
		{[]string{"collect"}, true, "--census-repository", "cybermonklabs/legion"},
		{[]string{"collect"}, true, "--occupancy-repository", "cybermonklabs/oh-my-pi"},
		{[]string{"collect"}, true, "--trace-manifest", filepath.Join(runFixture, "traces.json")},
		{[]string{"collect", "git-wants"}, false, "--census-repository", "cybermonklabs/legion"},
	} {
		words := strings.Join(row.command, " ")
		t.Run(words+" "+row.flag, func(t *testing.T) {
			recorder := clitest.NewRecorder(t)
			var githubRequests, dispatchRequests atomic.Int64
			github := githubtest.Server(t, githubtest.Spec{
				Token:  githubToken,
				Record: func(*http.Request) { githubRequests.Add(1) },
				Handle: func(w http.ResponseWriter, r *http.Request) { githubtest.Unexpected(t, w, r) },
			})
			dispatch := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				dispatchRequests.Add(1)
				t.Errorf("unexpected Dispatch request %s %s, with the test's token: %t", r.Method, r.URL.Path,
					r.Header.Get("Authorization") == "Bearer "+dispatchToken)
				http.NotFound(w, r)
			}))
			t.Cleanup(dispatch.Close)
			args := slices.Concat(row.command, native, []string{"--dispatch-url", dispatch.URL, "--github-api", github})
			out := filepath.Join(t.TempDir(), "raw")
			if row.writes {
				args = append(args, "--out", out)
			}
			args = append(args, row.flag, row.value)
			cmd := exec.Command(binary, args...)
			cmd.Env = []string{
				"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir(), "TMPDIR=" + t.TempDir(),
				"HTTP_PROXY=" + recorder.URL(), "HTTPS_PROXY=" + recorder.URL(),
				"LEGION_SIM_TEST_GITHUB_TOKEN=" + githubToken,
			}
			var stdout, stderr bytes.Buffer
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			code := 0
			var exit *exec.ExitError
			if err := cmd.Run(); errors.As(err, &exit) {
				code = exit.ExitCode()
			} else if err != nil {
				t.Fatalf("legion-sim %s: %v", strings.Join(args, " "), err)
			}

			help := "Run 'legion-sim " + words + " --help' for usage."
			if code != 2 || !strings.Contains(stderr.String(), "unknown flag: "+row.flag) ||
				!strings.Contains(stderr.String(), help) || stdout.Len() > 0 {
				t.Errorf("`legion-sim %s ... %s %s` exited %d\nstdout: %q\nstderr: %q\nwant exit 2, stderr naming the "+
					"unknown flag %s and saying %q, and nothing on stdout", words, row.flag, row.value, code,
					stdout.String(), stderr.String(), row.flag, help)
			}
			if proxied := recorder.Requests(); len(proxied) > 0 || githubRequests.Load() > 0 || dispatchRequests.Load() > 0 {
				t.Errorf("`legion-sim %s ... %s` sent %d requests to the Dispatch it names, %d to the GitHub it names "+
					"and %q through the proxies; want none", words, row.flag, dispatchRequests.Load(),
					githubRequests.Load(), proxied)
			}
			if row.writes {
				if _, err := os.Stat(out); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("`legion-sim %s ... %s` left its --out %s (stat: %v); want no raw directory", words,
						row.flag, out, err)
				}
			}
		})
	}
}
