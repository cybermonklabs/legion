package workspace

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/procgroup"
)

func TestIssueProvisionDistinguishesRepairFromCheckoutFailure(t *testing.T) {
	for _, step := range []string{"edit", "integrate", "update-ref", "unreadable checkout"} {
		t.Run(step, func(t *testing.T) {
			t.Parallel()
			run, req := newLocalRunner(t), provisionRequest(t)
			var logged []string
			req.Log = func(line string) { logged = append(logged, line) }
			req.Source = ForIssuePod(staticToken(testInstallationToken), req.StateDir, "", "", newTestClock(), 0, procgroup.NoReaper, req.Log)
			copy, err := Provision(t.Context(), run, req)
			if err != nil {
				t.Fatal(err)
			}
			var before string
			if step == "update-ref" {
				_, before = resolvedStaleMerge(t, copy)
			} else {
				writer := parentWriter(t, copy)
				before = commitOf(t, copy.Dir, "@")
				rewriteWorkspaceParent(t, writer)
				if step == "integrate" {
					runSetup(t, writer, "jj", "op", "abandon", "..@-")
				}
			}
			writeFiles(t, copy.Dir, map[string]string{"local.txt": "local edit\n"})
			if step == "unreadable checkout" {
				if err := os.Rename(filepath.Join(copy.Dir, ".jj", "repo"), filepath.Join(t.TempDir(), "repo")); err != nil {
					t.Fatal(err)
				}
			}
			files := readRecoveredFiles(t, copy.Dir)
			const refusal = "injected issue working-copy repair refusal"
			logged = nil
			var attempted int
			blocked := answeringRunner{Runner: run, answer: func(command Command) (Result, bool) {
				if !slices.Contains(command.Argv, step) || command.Dir != copy.Dir {
					return Result{}, false
				}
				if step == "update-ref" && !slices.ContainsFunc(command.Argv, func(arg string) bool {
					return strings.HasPrefix(arg, "refs/legion/keep/")
				}) {
					return Result{}, false
				}
				attempted++
				return Result{ExitCode: 1, Stderr: refusal}, true
			}}
			opened, err := Provision(t.Context(), blocked, req)
			assertRecoveredFiles(t, copy.Dir, files)
			if step == "unreadable checkout" {
				if opened.Dir != "" || err == nil || !taskCheckoutLayoutMismatch(err) || !strings.Contains(err.Error(), "checkout mismatch") {
					t.Fatalf("opening the unreadable issue = %q (%v), want a checkout mismatch", opened.Dir, err)
				}
				return
			}
			if attempted != 1 {
				t.Fatalf("the %s injection ran %d times, want once", step, attempted)
			}
			if err != nil || opened.Dir != copy.Dir {
				t.Fatalf("opening the issue after a repair failure = %q (%v), want %s", opened.Dir, err, copy.Dir)
			}
			matches := 0
			for _, line := range logged {
				if strings.Contains(line, refusal) {
					matches++
					for _, value := range []string{req.Issue, copy.Dir, step, before} {
						if !strings.Contains(line, value) || strings.Contains(line, "\n") {
							t.Errorf("repair log %q must name %q on one line", line, value)
						}
					}
				}
			}
			if matches != 1 {
				t.Errorf("found %d repair log lines, want one: %q", matches, logged)
			}
		})
	}
}

func TestIssueProvisionRecordsMaintenanceDecisionBeforeCloneConfiguration(t *testing.T) {
	for _, failure := range []string{"working-copy edit", "migration decision"} {
		t.Run(failure, func(t *testing.T) {
			t.Parallel()
			run, req := newLocalRunner(t), provisionRequest(t)
			req.Source = ForIssuePod(staticToken(testInstallationToken), req.StateDir, "", "", newTestClock(), 0, procgroup.NoReaper, req.Log)
			copy, err := Provision(t.Context(), run, req)
			if err != nil {
				t.Fatal(err)
			}
			writer := parentWriter(t, copy)
			rewriteWorkspaceParent(t, writer)
			if failure == "migration decision" {
				runSetup(t, writer, "jj", "op", "abandon", "..@-")
			}
			const warn = "core.warnAmbiguousRefs"
			for _, key := range []string{agentMaintenanceMigration, warn} {
				runSetup(t, copy.Clone, "git", "config", "--local", "--unset", key)
				checkLocalMaintenance(t, copy.Clone, key, "")
			}
			runSetup(t, copy.Clone, "git", "config", "--local", "gc.auto", "0")
			runSetup(t, copy.Clone, "git", "config", "--local", "maintenance.auto", "false")
			before := commitOf(t, copy.Clone, "main@origin")
			latest := pushRemoteBranch(t, run.remote, "main", "upstream.txt")
			if before == latest {
				t.Fatal("the fixture did not advance the remote branch")
			}
			writeFiles(t, copy.Dir, map[string]string{"local.txt": "local edit\n"})
			files := readRecoveredFiles(t, copy.Dir)

			attempts := 0
			const refusal = "injected failure before recording the maintenance decision"
			blocked := answeringRunner{Runner: run, answer: func(command Command) (Result, bool) {
				if failure == "working-copy edit" {
					if command.Argv[0] != "jj" || command.Dir != copy.Dir || !slices.Contains(command.Argv, "edit") {
						return Result{}, false
					}
				} else if command.Argv[0] != "git" || command.Dir != copy.Clone || !slices.Contains(command.Argv, "--file") ||
					!slices.Contains(command.Argv, agentMaintenanceMigration) || command.Argv[len(command.Argv)-1] != "preserved" {
					return Result{}, false
				}
				attempts++
				return Result{ExitCode: 1, Stderr: refusal}, attempts == 1
			}}
			opened, err := Provision(t.Context(), blocked, req)
			assertRecoveredFiles(t, copy.Dir, files)
			if attempts != 1 {
				t.Errorf("injected point was reached %d times, want once", attempts)
			}
			if failure == "migration decision" {
				if opened.Dir != "" || !errors.Is(err, ErrAgentMaintenanceMigration) || !strings.Contains(err.Error(), refusal) {
					t.Errorf("provision after the migration refusal = %q (%v), want ErrAgentMaintenanceMigration", opened.Dir, err)
				}
				checkLocalMaintenance(t, copy.Clone, agentMaintenanceMigration, "")
				checkLocalMaintenance(t, copy.Clone, warn, "")
				if got := commitOf(t, copy.Clone, "main@origin"); got != before {
					t.Errorf("clone updated after a failed maintenance decision: main@origin = %s, want %s", got, before)
				}
			} else {
				if opened.Dir != copy.Dir || err != nil {
					t.Fatalf("provision after the refused edit = %q (%v), want %s", opened.Dir, err, copy.Dir)
				}
				checkLocalMaintenance(t, copy.Clone, agentMaintenanceMigration, "preserved\n")
				checkLocalMaintenance(t, copy.Clone, warn, "false\n")
				if got := commitOf(t, copy.Clone, "main@origin"); got != latest {
					t.Errorf("main@origin after the refused edit = %s, want %s", got, latest)
				}
				if _, err := Provision(t.Context(), run, req); err != nil {
					t.Fatalf("provision again after preserving role settings: %v", err)
				}
				checkLocalMaintenance(t, copy.Clone, agentMaintenanceMigration, "preserved\n")
			}
			checkLocalMaintenance(t, copy.Clone, "gc.auto", "0\n")
			checkLocalMaintenance(t, copy.Clone, "maintenance.auto", "false\n")
		})
	}
}

func TestStaleIssueCopyKeepsItsFiles(t *testing.T) {
	for _, state := range []string{"plain", "immutable", "forgotten", "resolved merge"} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			run, req := newLocalRunner(t), provisionRequest(t)
			copy, err := Provision(t.Context(), run, req)
			if err != nil {
				t.Fatal(err)
			}
			writeFiles(t, copy.Dir, map[string]string{
				".gitignore":  "ignored.txt\n",
				"tracked.txt": "before\n", "deleted.txt": "delete me\n", "mode.txt": "change my mode\n",
			})
			parentsOf := func(rev string) []string {
				return strings.Fields(runSetup(t, copy.Dir, "jj", "--ignore-working-copy", "log", "--no-graph", "-r", rev,
					"-T", `parents.map(|p| p.commit_id()).join(" ")`))
			}
			var writer, before string
			if state == "resolved merge" {
				writer, before = resolvedStaleMerge(t, copy)
			} else {
				writer = parentWriter(t, copy)
				before = commitOf(t, copy.Dir, "@")
				rewriteWorkspaceParent(t, writer)
			}
			parents := parentsOf(byCommitID(before))
			if state == "resolved merge" && len(parents) != 2 {
				t.Fatalf("the resolved merge has parents %v, want two", parents)
			}
			if got := commitOf(t, copy.Dir, "@"); got == before {
				t.Fatal("the rewrite did not make the working copy stale")
			}
			if state == "immutable" {
				runSetup(t, writer, "jj", "config", "set", "--repo", "revset-aliases.'immutable_heads()'", byCommitID(before))
			} else if state == "forgotten" {
				runSetup(t, writer, "jj", "workspace", "forget", filepath.Base(copy.Dir))
				if got := commitOf(t, copy.Dir, "present(@)"); got != "" {
					t.Fatalf("the forgotten working copy still names %s", got)
				}
			}
			writeFiles(t, copy.Dir, map[string]string{
				"tracked.txt": "edited after the rewrite\n", "added.txt": "new file\n", "ignored.txt": "ignored content\n",
			})
			if err := os.Remove(filepath.Join(copy.Dir, "deleted.txt")); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(filepath.Join(copy.Dir, "mode.txt"), 0o755); err != nil {
				t.Fatal(err)
			}
			tracked := filepath.Join(copy.Dir, "tracked.txt")
			openFile, err := os.OpenFile(tracked, os.O_WRONLY|os.O_APPEND, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer openFile.Close()
			files := readRecoveredFiles(t, copy.Dir)
			at := len(run.Calls())
			if opened, err := Provision(t.Context(), run, req); err != nil || opened.Dir != copy.Dir {
				t.Fatalf("reopening the stale copy = %q (%v), want %s", opened.Dir, err, copy.Dir)
			}
			assertRecoveredFiles(t, copy.Dir, files)
			if state == "immutable" {
				if got := parentsOf("@"); !slices.Equal(got, []string{before}) || commitOf(t, copy.Dir, "@") == before {
					t.Errorf("the immutable revision %s must be the parent of a new working-copy commit, got parents %v", before, got)
				}
				var edits, news int
				for _, call := range run.Calls()[at:] {
					if !slices.Contains(call.Argv, "--ignore-working-copy") {
						continue
					}
					if slices.Contains(call.Argv, "edit") {
						edits++
					}
					if slices.Contains(call.Argv, "new") {
						news++
					}
				}
				if edits != 1 || news != 1 {
					t.Errorf("found %d metadata edits and %d new revisions, want one of each", edits, news)
				}
			} else {
				if got := commitOf(t, copy.Dir, "@"); got != before {
					t.Errorf("reopened revision = %s, want %s", got, before)
				}
				if got := parentsOf("@"); !slices.Equal(got, parents) {
					t.Errorf("reopened parents = %v, want %v", got, parents)
				}
			}
			if state == "resolved merge" {
				want := "resolved by the role\n"
				if got, err := os.ReadFile(filepath.Join(copy.Dir, "conflict.txt")); string(got) != want || err != nil {
					t.Errorf("the resolved file holds %q (%v), want %q", got, err, want)
				}
				for name := range files {
					if strings.HasPrefix(filepath.Base(name), ".jjconflict-") {
						t.Errorf("unexpected conflict file %s", name)
					}
				}
				if status := runSetup(t, copy.Dir, "jj", "--ignore-working-copy", "log", "--no-graph", "-r", "@ & conflicts()", "-T", "commit_id"); strings.TrimSpace(status) != "" {
					t.Errorf("the reopened merge still has conflicts at %s", status)
				}
			}
			if _, err := openFile.WriteString("from the open file descriptor\n"); err != nil {
				t.Fatal(err)
			}
			if got, err := os.ReadFile(tracked); string(got) != "edited after the rewrite\nfrom the open file descriptor\n" || err != nil {
				t.Errorf("the open descriptor's write is absent from %q (%v)", got, err)
			}
			runSetup(t, copy.Dir, "jj", "status")
			diff := runSetup(t, copy.Dir, "jj", "--ignore-working-copy", "diff", "--summary", "-r", "@")
			for _, name := range []string{"tracked.txt", "added.txt", "deleted.txt", "mode.txt"} {
				if !strings.Contains(diff, name) {
					t.Errorf("the next snapshot did not record %s: %s", name, diff)
				}
			}
			if strings.Contains(diff, "ignored.txt") {
				t.Errorf("the next snapshot captured an ignored file: %s", diff)
			}
		})
	}
}

func resolvedStaleMerge(t *testing.T, copy Workspace) (writer, merge string) {
	t.Helper()
	writeFiles(t, copy.Dir, map[string]string{"conflict.txt": "base\n"})
	runSetup(t, copy.Dir, "jj", "commit", "-m", "merge base")
	base := commitOf(t, copy.Dir, "@-")
	writeFiles(t, copy.Dir, map[string]string{"conflict.txt": "left\n"})
	runSetup(t, copy.Dir, "jj", "commit", "-m", "left")
	left := commitOf(t, copy.Dir, "@-")
	writer = filepath.Join(t.TempDir(), "merge-writer")
	runSetup(t, copy.Dir, "jj", "workspace", "add", "--name", "merge-writer", "-r", base, writer)
	writeFiles(t, writer, map[string]string{"conflict.txt": "right\n"})
	runSetup(t, writer, "jj", "commit", "-m", "right")
	right := commitOf(t, writer, "@-")
	runSetup(t, copy.Dir, "jj", "new", left, right)
	writeFiles(t, copy.Dir, map[string]string{"conflict.txt": "resolved by the role\n"})
	runSetup(t, copy.Dir, "jj", "status")
	merge = commitOf(t, copy.Dir, "@")
	runSetup(t, writer, "jj", "edit", left)
	rewriteWorkspaceParent(t, writer)
	return writer, merge
}

func assertRecoveredFiles(t *testing.T, dir string, files map[string]recoveredFile) {
	t.Helper()
	after := readRecoveredFiles(t, dir)
	if len(after) != len(files) {
		t.Errorf("the working copy has %d files after launch, want %d", len(after), len(files))
	}
	for path, want := range files {
		got, ok := after[path]
		if !ok || got.body != want.body || got.info.Mode() != want.info.Mode() || !os.SameFile(want.info, got.info) {
			t.Errorf("the launch changed the bytes, inode, or mode of %s", path)
		}
	}
}
