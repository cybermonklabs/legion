package main

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

var stepLine = regexp.MustCompile(`^workspace-init: (?:step ([a-z]+(?:-[a-z]+)*) (took|failed after) ([0-9]+\.[0-9])s|steps took ([0-9]+\.[0-9])s)$`)

func withoutStepLines(stdout string) string {
	var kept strings.Builder
	for _, line := range strings.SplitAfter(stdout, "\n") {
		if !stepLine.MatchString(strings.TrimSuffix(line, "\n")) {
			kept.WriteString(line)
		}
	}
	return kept.String()
}

func stepTenths(t *testing.T, seconds string) int {
	t.Helper()
	tenths, err := strconv.Atoi(strings.Replace(seconds, ".", "", 1))
	if err != nil {
		t.Fatal(err)
	}
	return tenths
}

// provisionLog runs `provision` for issue on the volume inside this test process, its standard
// output and its standard error written to one log in the order they come, as an init container's
// log takes them, and answers its exit, that log, and the wall time from before the run started to
// after it ended. The test binary's deadline is the wait's only bound (testwait.Receive).
func (v *issueVolume) provisionLog(t *testing.T, issue string) (code int, log string, wall time.Duration) {
	t.Helper()
	var output testlog.Buffer
	ran := make(chan int, 1)
	started := time.Now()
	go func() { ran <- v.runContext(context.Background(), v.args(issue), &output, &output) }()
	code = testwait.Receive(t, "the provisioning of "+issue, ran)
	return code, output.String(), time.Since(started)
}

func requireSteps(t *testing.T, log string, wall time.Duration, names []string, last string, failed bool) {
	t.Helper()
	lines := strings.Split(strings.TrimSuffix(log, "\n"), "\n")
	var got []string
	sum, total, ended, failedAt := 0, -1, -1, -1
	for i, line := range lines {
		if !strings.HasPrefix(line, "workspace-init: step") {
			continue
		}
		match := stepLine.FindStringSubmatch(line)
		switch {
		case match == nil:
			t.Errorf("the log's line %q is not a step line's form, `workspace-init: step <name> took <seconds>s`, `… failed after <seconds>s` or `workspace-init: steps took <seconds>s`", line)
			continue
		case ended >= 0 || failedAt >= 0:
			t.Errorf("the log's line %q comes after the steps ended", line)
		}
		if match[1] == "" {
			total, ended = stepTenths(t, match[4]), i
			continue
		}
		got = append(got, match[1])
		sum += stepTenths(t, match[3])
		if match[2] == "failed after" {
			failedAt = i
		}
	}
	if !slices.Equal(got, names) {
		t.Fatalf("the log names the steps %q, want %q; the log:\n%s", got, names, log)
	}
	// Each duration is printed to the nearest tenth, so each strays from its step's by 0.05 s at
	// most, and so does the total.
	rounding := time.Duration(len(names)+1) * 50 * time.Millisecond
	if failed {
		switch {
		case failedAt < 0 || ended >= 0:
			t.Fatalf("the log's steps end with no failed step, or with a total; the log:\n%s", log)
		case !strings.HasPrefix(strings.Join(lines[failedAt+1:], "\n"), "legion workspace-init provision: "):
			t.Fatalf("the failed step's line is followed by %q, want the provision's error; the log:\n%s", lines[failedAt+1:], log)
		case slices.ContainsFunc(lines[failedAt+1:], func(line string) bool { return strings.HasPrefix(line, "workspace-init: ") }):
			t.Fatalf("the log goes on after the provision's error; the log:\n%s", log)
		case time.Duration(sum)*100*time.Millisecond > wall+rounding:
			t.Fatalf("the steps took %d tenths of a second together, more than the run's %s; the log:\n%s", sum, wall, log)
		}
		return
	}
	switch {
	case failedAt >= 0 || ended < 0:
		t.Fatalf("the log's steps end with a failed step, or with no total; the log:\n%s", log)
	case ended != len(lines)-2 || lines[len(lines)-1] != last:
		t.Fatalf("the log ends %q, want the total and then %q; the log:\n%s", lines[ended:], last, log)
	case sum-total > len(names) || total-sum > len(names):
		t.Fatalf("the steps took %d tenths of a second together and the run %d, more than 0.1 s apart for each of the %d steps; the log:\n%s", sum, total, len(names), log)
	case time.Duration(total)*100*time.Millisecond > wall+50*time.Millisecond:
		t.Fatalf("the steps took %d tenths of a second, more than the run's %s; the log:\n%s", total, wall, log)
	}
}

type wallClockWithNoWaits struct{}

func (wallClockWithNoWaits) Now() time.Time { return time.Now() }

func (wallClockWithNoWaits) Sleep(ctx context.Context, _ time.Duration) error { return ctx.Err() }

var freshCloneSteps = []string{
	"github-delta", "ref-pruning", "jj-init", "jj-clone-working-copy", "jj-track", "jj-configuration",
	"workspace-registration", "configuration", "checkout",
}

var keptCloneSteps = []string{"jj-configuration", "github-delta", "ref-pruning", "jj-import", "jj-track"}

func TestWorkspaceInitLogsEachStepItRuns(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		path string
		// prepare readies the volume the row's provision of LEGION-42 runs on.
		prepare func(t *testing.T, v *issueVolume)
		steps   []string
		failed  bool
	}{
		{
			path:  "a. a new clone fetched from GitHub",
			steps: slices.Concat([]string{"inputs", "stale-locks", "clone-stage"}, freshCloneSteps),
		},
		{
			path: "a2. a new clone where a stopped removal left the workspace's directory aside",
			prepare: func(t *testing.T, v *issueVolume) {
				aside := v.workspace("LEGION-42") + ".removing"
				if err := os.MkdirAll(filepath.Join(aside, ".jj"), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(aside, "half.txt"), []byte("partial"), 0o600); err != nil {
					t.Fatal(err)
				}
			},
			steps: slices.Concat([]string{"inputs", "stale-locks", "workspace-delete", "clone-stage"}, freshCloneSteps),
		},
		{
			path:    "e0. a kept clone with no workspace of the issue's",
			prepare: func(t *testing.T, v *issueVolume) { v.provisioned(t, "LEGION-41") },
			steps:   slices.Concat([]string{"inputs", "stale-locks"}, keptCloneSteps, []string{"workspace-registration", "configuration", "checkout"}),
		},
		{
			path:    "e. a kept clone with the issue's workspace checked out",
			prepare: func(t *testing.T, v *issueVolume) { v.provisioned(t, "LEGION-42") },
			steps:   slices.Concat([]string{"inputs", "stale-locks", "update-stale"}, keptCloneSteps, []string{"checkout-check", "workspace-registration", "configuration"}),
		},
		{
			path: "e1. a kept clone with the issue's workspace not checked out",
			prepare: func(t *testing.T, v *issueVolume) {
				v.provisioned(t, "LEGION-42")
				v.jj(t, "sparse", "set", "--clear", "-R", v.workspace("LEGION-42"))
			},
			steps: slices.Concat([]string{"inputs", "stale-locks", "update-stale"}, keptCloneSteps, []string{"checkout-check", "workspace-registration", "configuration", "checkout"}),
		},
		{
			path: "f. a kept clone with a checkout cut short",
			prepare: func(t *testing.T, v *issueVolume) {
				script := filepath.Join(t.TempDir(), "cut.sh")
				if err := execfile.Write(script, []byte("#!/bin/sh\nprintf partial > half.txt\nexit 137\n"), 0o700); err != nil {
					t.Fatal(err)
				}
				v.env["WINIT_CUT_CHECKOUT"] = script
				code, stdout, stderr := v.answered(t, "cut-short first provision", v.args("LEGION-42"))
				if code == 0 {
					t.Fatalf("first provision succeeded despite cut-short checkout stand-in:\nstdout:\n%s\nstderr:\n%s", stdout, stderr)
				}
				v.env["WINIT_CUT_CHECKOUT"] = ""
			},
			steps: slices.Concat([]string{"inputs", "stale-locks", "update-stale"}, keptCloneSteps, []string{"checkout-check", "workspace-reset", "workspace-registration", "configuration", "workspace-delete", "checkout"}),
		},
		{
			path: "g. a fetch from GitHub that fails after its retries",
			prepare: func(t *testing.T, v *issueVolume) {
				v.failFetches(t, 128, slices.Repeat([]string{curl92Failure}, 5)...)
				v.proc.clock = wallClockWithNoWaits{}
			},
			steps:  []string{"inputs", "stale-locks", "clone-stage", "github-delta"},
			failed: true,
		},
	} {
		t.Run(tc.path, func(t *testing.T) {
			t.Parallel()
			v := newIssueVolume(t).withRemote(t, "main")
			v.provisionEnv()
			if tc.prepare != nil {
				tc.prepare(t, v)
			}
			code, log, wall := v.provisionLog(t, "LEGION-42")
			t.Logf("the provision exited %d in %s and logged:\n%s", code, wall, log)
			if tc.failed != (code != 0) {
				t.Fatalf("the provision exited %d; the log:\n%s", code, log)
			}
			last := "workspace-init: " + v.workspace("LEGION-42") + " on legion/LEGION-42 from main"
			// Every provision that succeeds turns watchman on as its last step, whatever path it took.
			steps := tc.steps
			if !tc.failed {
				steps = append(slices.Clone(tc.steps), "jj-fsmonitor")
			}
			requireSteps(t, log, wall, steps, last, tc.failed)
		})
	}

	t.Run("h. a refusal before the volume", func(t *testing.T) {
		t.Parallel()
		v := newIssueVolume(t).withRemote(t, "main")
		code, stdout, stderr := v.run(v.args("LEGION-42"))
		if code != workspace.InitExitOutsideVolume || stdout != "" || !strings.Contains(stderr, provisionTokenFileEnv+" is not set") {
			t.Fatalf("exit %d, stdout %q, stderr %q; want exit %d, nothing on stdout, and the refusal", code, stdout, stderr, workspace.InitExitOutsideVolume)
		}
	})
}
