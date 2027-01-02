package workspace

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"golang.org/x/sys/unix"
)

type answeringRunner struct {
	Runner
	answer func(Command) (Result, bool)
}

func (r answeringRunner) Run(ctx context.Context, command Command) (Result, error) {
	if result, ok := r.answer(command); ok {
		return result, nil
	}
	return r.Runner.Run(ctx, command)
}

func loseACommitOfMain(t *testing.T, run *recordingRunner, clone string) (lost string) {
	t.Helper()
	lost = pushRemoteBranch(t, run.remote, "main", "lost.txt")
	pushRemoteBranch(t, run.remote, "main", "after.txt")
	fromOrigin(t, run, clone, "git", "fetch", "--quiet", "--no-tags", GitHubURL(provisionRequest(t).Repo), "+refs/heads/main:refs/remotes/origin/main")
	for _, name := range []string{lost + ":lost.txt", lost + "^{tree}", lost} {
		object := strings.TrimSpace(runSetup(t, clone, "git", "rev-parse", name))
		if err := os.Remove(filepath.Join(clone, ".git", "objects", object[:2], object[2:])); err != nil {
			t.Fatalf("take %s out of the clone: %v", name, err)
		}
	}
	return lost
}

func TestProvisionRepairsACloneThatLacksACommitOfMain(t *testing.T) {
	t.Parallel()
	whole := []string{"inputs", "jj-configuration", "github-delta", "ref-pruning", "jj-import", "jj-track", "checkout-check", "workspace-registration"}
	importRetry := slices.Concat(whole[:5], whole[1:])
	fetchRetry := slices.Concat(whole[:3], whole[1:])
	for _, tc := range []struct {
		name                  string
		whole, moved, partial bool
		fetches               int
		refetched             bool
		steps                 []string
	}{
		{name: "main as the clone's ref names it", fetches: 2, refetched: true, steps: importRetry},
		{name: "main moved on", moved: true, fetches: 2, refetched: true, steps: fetchRetry},
		{name: "a partial clone", partial: true, fetches: 2, refetched: true, steps: importRetry},
		{name: "control: a whole clone", whole: true, moved: true, fetches: 1, steps: whole},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			run := newLocalRunner(t)
			req := provisionRequest(t)
			var logged []string
			req.Log = func(line string) { logged = append(logged, line) }
			req.Source = ForIssuePod(staticToken(testInstallationToken), req.StateDir, "", "", newTestClock(), 0, procgroup.NoReaper, req.Log)
			first, err := Provision(t.Context(), run, req)
			if err != nil {
				t.Fatalf("first provision: %v", err)
			}
			writeFiles(t, first.Dir, map[string]string{"unpushed.txt": "committed, not pushed\n"})
			runSetup(t, first.Dir, "jj", "commit", "-m", "work not pushed")
			unpushed := commitOf(t, first.Dir, "@-")
			writeFiles(t, first.Dir, map[string]string{"unrecorded.txt": "no jj command has read this\n"})
			if tc.partial {
				runSetup(t, run.remote, "git", "config", "uploadpack.allowFilter", "true")
				runSetup(t, first.Clone, "git", "config", "remote.origin.promisor", "true")
				runSetup(t, first.Clone, "git", "config", "remote.origin.partialclonefilter", "blob:none")
			}
			lost := ""
			if !tc.whole {
				lost = loseACommitOfMain(t, run, first.Clone)
			}
			if tc.moved {
				pushRemoteBranch(t, run.remote, "main", "moved.txt")
			}

			logged = nil
			req.Steps = NewSteps(newTestClock(), req.Log)
			before := len(run.Calls())
			probe := &tokenProbe{Runner: run, dir: req.StateDir}
			second, err := Provision(t.Context(), probe, req)
			if err != nil {
				t.Fatalf("second provision: %v\nit logged:\n%s", err, strings.Join(logged, "\n"))
			}

			if !tc.whole {
				if !slices.ContainsFunc(logged, func(line string) bool {
					return strings.HasPrefix(line, "the shared clone lacks an object; ") && strings.Contains(line, lost)
				}) {
					t.Errorf("the provision logged %q, want the failed object read on %s", logged, lost)
				}
				runSetup(t, second.Clone, "git", "fsck", "--connectivity-only")
				if held := commitOf(t, second.Clone, lost+" & ::main@origin"); held != lost {
					t.Errorf("jj finds %q for the lost commit under main@origin, want %s", held, lost)
				}
			}
			head := strings.TrimSpace(runSetup(t, run.remote, "git", "rev-parse", "refs/heads/main"))
			if at := commitOf(t, second.Clone, "main@origin"); at != head {
				t.Errorf("main@origin is at %s after the provision, want origin's %s", at, head)
			}
			if at := commitOf(t, second.Dir, "@-"); at != unpushed {
				t.Errorf("the working copy's parent is %s, want the unpushed commit %s", at, unpushed)
			}
			if files := strings.Fields(runSetup(t, second.Dir, "jj", "diff", "--name-only", "-r", "@", "--ignore-working-copy")); len(files) != 0 {
				t.Errorf("provision snapshotted unrecorded files into @: %q", files)
			}
			if got, err := os.ReadFile(filepath.Join(second.Dir, "unrecorded.txt")); err != nil || string(got) != "no jj command has read this\n" {
				t.Errorf("the unrecorded file on disk = %q, %v", got, err)
			}

			var stale, fetches, refetches int
			for _, call := range run.Calls()[before:] {
				switch {
				case commandWith(call.Argv, "jj", "workspace", "update-stale"):
					stale++
				case commandWith(call.Argv, "git") && slices.Contains(call.Argv, "fetch"):
					fetches++
					if slices.Contains(call.Argv, "--refetch") {
						refetches++
					}
					if call.Timeout > FetchTimeout {
						t.Errorf("the fetch was given %s, want at most FetchTimeout %s", call.Timeout, FetchTimeout)
					}
				}
			}
			if stale != 0 || fetches != tc.fetches || (refetches == 1) != tc.refetched {
				t.Errorf("the provision ran update-stale %d times and %d fetches, %d of them whole; want zero updates, %d fetches, whole=%t", stale, fetches, refetches, tc.fetches, tc.refetched)
			}
			for _, ran := range probe.ran {
				if strings.HasPrefix(ran, "jj workspace update-stale ") && !strings.HasSuffix(ran, "token=false") {
					t.Errorf("%s: the provisioning token's file was there", ran)
				}
			}
			if steps := stepNames(logged); !slices.Equal(steps, tc.steps) {
				t.Errorf("the provision ran the steps %q, want %q", steps, tc.steps)
			}
		})
	}
}

func TestProvisionRetriesOnlyWhenItCannotReadAFullObject(t *testing.T) {
	t.Parallel()
	const (
		lacked       = "Object 78cbc203fcf97a365733b4404838bb8e7a9d976c of type commit not found"
		lackedSHA256 = "Object 9f2c4e6a8b0d1f3e5a7c9b1d3f5e7a9c0b2d4f6e8a1c3e5b7d9f0a2c4e6b8d0f of type commit not found"
		lackedPrefix = "Object 78cbc203fcf9 of type commit not found"
	)
	for _, tc := range []struct {
		name      string
		answers   []string
		fetch     string
		want      []string
		refetched bool
		outside   bool
	}{
		{
			name:      "the second try fails",
			answers:   []string{lacked, "Error: the second cause"},
			want:      []string{lacked, "the second try, with the clone up to date, failed", "Error: the second cause"},
			refetched: true,
		},
		{
			name:      "the fetch fails outside the volume",
			answers:   []string{lacked},
			fetch:     "fatal: Authentication failed for 'https://github.com/acme/widgets/'",
			want:      []string{lacked, "bringing the clone up to date for a second try failed", "fatal: Authentication failed"},
			refetched: true,
			outside:   true,
		},
		{
			name:      "a SHA-256 clone lacks a commit",
			answers:   []string{lackedSHA256},
			fetch:     "fatal: Authentication failed for 'https://github.com/acme/widgets/'",
			want:      []string{lackedSHA256, "bringing the clone up to date for a second try failed", "fatal: Authentication failed"},
			refetched: true,
			outside:   true,
		},
		{
			name:    "control: the id is not whole",
			answers: []string{lackedPrefix},
			want:    []string{lackedPrefix},
		},
		{
			name:    "control: a different Jujutsu refusal",
			answers: []string{"Error: sibling operation"},
			want:    []string{"Error: sibling operation"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			run := newLocalRunner(t)
			req := provisionRequest(t)
			req.Source = ForIssuePod(staticToken(testInstallationToken), t.TempDir(), "", "", newTestClock(), 0, procgroup.NoReaper, req.Log)
			if _, err := Provision(t.Context(), run, req); err != nil {
				t.Fatalf("first provision: %v", err)
			}
			tries, fetched, refetched := 0, false, false
			_, err := Provision(t.Context(), answeringRunner{Runner: run, answer: func(command Command) (Result, bool) {
				switch {
				case slices.Contains(command.Argv, "debug") && slices.Contains(command.Argv, "working-copy") && tries < len(tc.answers):
					tries++
					return Result{ExitCode: 1, Stderr: tc.answers[tries-1]}, true
				case commandWith(command.Argv, "git") && slices.Contains(command.Argv, "fetch"):
					fetched = true
					refetched = slices.Contains(command.Argv, "--refetch")
					return Result{ExitCode: 128, Stderr: tc.fetch}, tc.fetch != ""
				}
				return Result{}, false
			}}, req)
			if err == nil {
				t.Fatal("the second provision succeeded")
			}
			said, from := err.Error(), 0
			for _, want := range tc.want {
				at := strings.Index(said[from:], want)
				if at < 0 {
					t.Fatalf("the second provision = %q, want %q in that order", said, tc.want)
				}
				from += at + len(want)
			}
			if tries != len(tc.answers) {
				t.Errorf("the provision read freshness %d times, want %d", tries, len(tc.answers))
			}
			if fetched != tc.refetched || refetched != tc.refetched {
				t.Errorf("the provision attempted a fetch=%t, whole history=%t, want both %t", fetched, refetched, tc.refetched)
			}
			if outside := errors.Is(err, ErrOutsideVolume); outside != tc.outside {
				t.Errorf("the failure is outside the volume: %t, want %t", outside, tc.outside)
			}
		})
	}
}

func TestProvisionMakesNoNewCloneForACopyWhoseCloneIsGone(t *testing.T) {
	t.Parallel()
	run := newLocalRunner(t)
	req := provisionRequest(t)
	first, err := Provision(t.Context(), run, req)
	if err != nil {
		t.Fatalf("first provision: %v", err)
	}
	if err := os.Rename(first.Clone, first.Clone+".gone"); err != nil {
		t.Fatal(err)
	}
	before := len(run.Calls())
	if _, err := Provision(t.Context(), run, req); err == nil || !strings.Contains(err.Error(), "is not the shared clone's own .jj directory") {
		t.Fatalf("the second provision = %v, want the refusal of a copy with no clone", err)
	}
	if calls := run.Calls()[before:]; len(calls) != 1 || !slices.Contains(calls[0].Argv, "working-copy") || !slices.Contains(calls[0].Argv, "--ignore-working-copy") {
		t.Errorf("the second provision ran %#v, want the one refused read of the working copy", calls)
	}
	if _, err := os.Lstat(first.Clone); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the second provision made %s (%v), want no new clone", first.Clone, err)
	}
}

func TestExistingProvisionProtectsUnrecordedWorkspaceEdits(t *testing.T) {
	t.Parallel()
	for _, route := range []string{"issue", "task", "native task"} {
		for _, state := range []string{"fresh", "same tree", "stale", "overlapping stale", "snapshotted overlap", "rebased parent"} {
			t.Run(route+"/"+state, func(t *testing.T) {
				t.Parallel()
				ctx := t.Context()
				run, req := newLocalRunner(t), provisionRequest(t)
				var logs []string
				req.Log = func(line string) { logs = append(logs, line) }
				issue, err := Provision(ctx, run, req)
				if err != nil {
					t.Fatal(err)
				}
				reprovision := func() (Workspace, error) { return Provision(ctx, run, req) }
				copy := issue
				switch route {
				case "task":
					const branch = "legion/WIDGETS-42.edit"
					pushRemoteBranch(t, run.remote, branch, "branch.txt")
					taskRun := fetchesAtLocalRemote{recordingRunner: run, urls: []string{GitHubURL(req.Repo)}}
					reprovision = func() (Workspace, error) {
						return ProvisionTask(ctx, ctx, taskRun, issue.Dir, branch, req.Log)
					}
				case "native task":
					branch := NativeTaskWorktree(req.Issue, "workspace-recovery")
					head := commitOf(t, issue.Clone, "main@origin")
					reprovision = func() (Workspace, error) {
						return ProvisionTaskAt(ctx, run, issue, branch, head, req.Log, nil, ReviewOrigin{})
					}
				}
				if route != "issue" {
					copy, err = reprovision()
					if err != nil {
						t.Fatal(err)
					}
				}
				writeFiles(t, copy.Dir, map[string]string{"tracked.txt": "original\n"})
				runSetup(t, copy.Dir, "jj", "commit", "-m", "fixture parent")
				changes := map[string]string{"tracked.txt": "edited on disk\n", "new.txt": "added on disk\n"}
				snapshotted := state == "snapshotted overlap"
				if snapshotted {
					writeFiles(t, copy.Dir, changes)
					runSetup(t, copy.Dir, "jj", "status")
				}
				previous := commitOf(t, copy.Dir, "@")
				previousParent := commitOf(t, copy.Dir, "@-")
				overlap := state == "overlapping stale" || snapshotted
				rebasedParent := state == "rebased parent"
				legacy := ""
				if rebasedParent {
					legacy = commitOf(t, copy.Dir, "main@origin")
					runSetup(t, copy.Clone, "git", "update-ref", "refs/legion/workspace-recovery/"+legacy, legacy)
					writeFiles(t, copy.Dir, map[string]string{".jj/legion-stale-recovery-" + legacy: legacy + "\n"})
				}
				stale := state != "fresh"
				if state != "fresh" {
					writer := filepath.Join(t.TempDir(), "writer")
					parent := commitOf(t, copy.Dir, "@-")
					runSetup(t, copy.Dir, "jj", "workspace", "add", "--name", "parent-writer", "-r", parent, writer)
					if rebasedParent {
						runSetup(t, writer, "jj", "new", "main@origin")
						writeFiles(t, writer, map[string]string{"destination.txt": "sibling rebase destination\n"})
						runSetup(t, writer, "jj", "commit", "-m", "sibling rebase destination")
						runSetup(t, writer, "jj", "rebase", "-r", parent, "-d", "@-")
						if commitOf(t, copy.Dir, "@") == previous || commitOf(t, copy.Dir, "@-") == previousParent {
							t.Fatal("rebasing only the parent did not rewrite the retained change and its parent")
						}
					} else {
						runSetup(t, writer, "jj", "edit", parent)
						if state != "same tree" {
							writeFiles(t, writer, map[string]string{"parent.txt": "changed upstream\n"})
						}
						if overlap {
							writeFiles(t, writer, map[string]string{"tracked.txt": "changed upstream\n"})
						}
						runSetup(t, writer, "jj", "describe", "-m", "rewritten parent")
					}
				}
				if stale && state != "same tree" {
					cmd := exec.CommandContext(ctx, "jj", "--color=never", "status")
					cmd.Dir, cmd.Env = copy.Dir, setupEnvironment()
					if output, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(output), "working copy is stale") {
						t.Fatalf("the fixture must be stale before provision, got %s (%v)", output, err)
					}
				}
				if !snapshotted {
					writeFiles(t, copy.Dir, changes)
				}
				before := commitOf(t, copy.Dir, "@")
				if state == "same tree" {
					priorTree := runSetup(t, copy.Clone, "git", "rev-parse", previous+"^{tree}")
					rewrittenTree := runSetup(t, copy.Clone, "git", "rev-parse", before+"^{tree}")
					if before == previous || priorTree != rewrittenTree {
						t.Fatalf("the fixture should change the revision without changing its tree: %s (%s) -> %s (%s)", previous, priorTree, before, rewrittenTree)
					}
				}
				logs = nil
				start := len(run.Calls())
				got, err := reprovision()
				if err != nil || got.Dir != copy.Dir {
					t.Fatalf("reprovision = %s, %v, want %s", got.Dir, err, copy.Dir)
				}
				calls := run.Calls()[start:]
				updated := slices.ContainsFunc(calls, func(call Command) bool {
					return commandWith(call.Argv, "jj", "workspace", "update-stale")
				})
				if updated != stale {
					t.Errorf("provision ran update-stale = %t, want %t", updated, stale)
				}
				if state == "fresh" && commitOf(t, copy.Dir, "@") != before {
					t.Error("provision snapshotted a fresh working copy")
				}
				if stale {
					if parent := commitOf(t, copy.Dir, "@-"); parent != previousParent {
						t.Errorf("the copy moved from unpublished parent %s to %s", previousParent, parent)
					}
					revisions := strings.Fields(runSetup(t, copy.Clone, "git", "for-each-ref", "--format=%(objectname)", "refs/legion/workspace-recovery/"))
					if legacy != "" {
						if !slices.Contains(revisions, legacy) {
							t.Fatalf("the existing recovery ref for %s was lost: %q", legacy, revisions)
						}
						revisions = slices.DeleteFunc(revisions, func(revision string) bool { return revision == legacy })
					}
					if len(revisions) != 1 {
						t.Fatalf("retained commits = %q, want the one recovery commit", revisions)
					}
					recovered := revisions[0]
					if snapshotted && recovered != previous {
						t.Errorf("the retained commit is %s, want the existing snapshot %s", recovered, previous)
					}
					notices, err := RecoveryNotices(copy.Dir, req.Issue)
					if legacy == "" {
						if err != nil || len(notices) != 0 {
							t.Errorf("the edits stayed on disk, but the next role would see %q (%v)", notices, err)
						}
					} else if err != nil || len(notices) != 1 || !strings.Contains(notices[0], legacy) {
						t.Errorf("the next role's legacy recovery notice for %s = %q (%v)", legacy, notices, err)
					}
					if snapshotted && commitOf(t, copy.Dir, "@") != previous {
						t.Errorf("the existing snapshot %s is not the working revision", previous)
					}
					if next, err := reprovision(); err != nil || next.Dir != copy.Dir {
						t.Fatalf("reopen = %s, %v, want %s", next.Dir, err, copy.Dir)
					}
					if parent := commitOf(t, copy.Dir, "@-"); parent != previousParent {
						t.Errorf("reopen moved the copy from unpublished parent %s to %s", previousParent, parent)
					}
					if snapshotted && commitOf(t, copy.Dir, "@") != previous {
						t.Errorf("reopen changed the existing snapshot %s", previous)
					}
					for path, want := range changes {
						if got := runSetup(t, copy.Dir, "jj", "--ignore-working-copy", "file", "show", "-r", recovered, path); got != want {
							t.Errorf("%s at %s = %q, want %q", path, recovered, got, want)
						}
						if got, err := os.ReadFile(filepath.Join(copy.Dir, path)); err != nil || string(got) != want {
							t.Errorf("%s on disk = %q (%v), want %q", path, got, err, want)
						}
					}
				} else {
					if notices, err := RecoveryNotices(copy.Dir, req.Issue); err != nil || len(notices) != 0 {
						t.Errorf("the edits stayed on disk, but the next role would see %q (%v)", notices, err)
					}
					for path, want := range changes {
						if got, err := os.ReadFile(filepath.Join(copy.Dir, path)); err != nil || string(got) != want {
							t.Errorf("%s on disk = %q (%v), want %q", path, got, err, want)
						}
					}
				}
			})
		}
	}
}

func TestProvisionRetriesAfterAnEmptyPendingStaleRecord(t *testing.T) {
	t.Parallel()
	run, req := newLocalRunner(t), provisionRequest(t)
	run.tools["jj"] = fileTransportWrapper(t, t.TempDir(), "jj", fixturegit.PinnedJJ(t))
	working, err := Provision(t.Context(), run, req)
	if err != nil {
		t.Fatal(err)
	}
	writeFiles(t, working.Dir, map[string]string{"tracked.txt": "the original parent\n"})
	writer := parentWriter(t, working)
	rewriteWorkspaceParent(t, writer)
	const edit = "local work after the interrupted marker creation\n"
	writeFiles(t, working.Dir, map[string]string{
		"tracked.txt":              edit,
		".jj/legion-stale-pending": "",
	})
	if reopened, err := Provision(t.Context(), run, req); err != nil || reopened.Dir != working.Dir {
		t.Fatalf("reopen after the empty pending record: %q (%v), want %q", reopened.Dir, err, working.Dir)
	}
	if got, err := os.ReadFile(filepath.Join(working.Dir, "tracked.txt")); err != nil || string(got) != edit {
		t.Errorf("the local edit after retry = %q (%v), want %q", got, err, edit)
	}
	if _, err := os.Lstat(filepath.Join(working.Dir, ".jj", pendingWorkspaceRecovery)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a pending record remains after retry: %v", err)
	}
}

func TestProvisionFinishesAnInterruptedStaleUpdate(t *testing.T) {
	t.Parallel()
	for _, cut := range []struct {
		name                                            string
		integrated, afterEdit, afterPublish             bool
		afterSnapshot, beforeEdit, later                bool
		committed, afterUpdate, afterApply              bool
		beforeApply, duringApply, laterCommitAfterApply bool
		commitDuringReplay, inheritedFile               bool
		rawAfterSecondStop                              string
		emptyUpdated                                    bool
	}{
		{name: "integrated=false"},
		{name: "integrated=true", integrated: true},
		{name: "after-snapshot-publish", afterSnapshot: true},
		{name: "after-snapshot-publish-later-edit", afterSnapshot: true, later: true},
		{name: "after-second-published-stop-add", afterSnapshot: true, later: true, rawAfterSecondStop: "add"},
		{name: "after-second-published-stop-delete", afterSnapshot: true, later: true, rawAfterSecondStop: "delete"},
		{name: "after-second-published-stop-modify", afterSnapshot: true, later: true, rawAfterSecondStop: "modify"},
		{name: "after-update-later-edit", integrated: true, beforeEdit: true, later: true},
		{name: "after-update-later-commit", integrated: true, beforeEdit: true, later: true, committed: true},
		{name: "after-update-later-commit-with-inherited-file", integrated: true, beforeEdit: true, later: true, committed: true, inheritedFile: true},
		{name: "after-update-before-checkpoint-later-commit", integrated: true, afterUpdate: true, later: true, committed: true},
		{name: "empty-post-update-record", integrated: true, afterUpdate: true, later: true, emptyUpdated: true},
		{name: "after-repeated-interruption-with-later-removal", integrated: true, beforeEdit: true, later: true, committed: true, afterApply: true, laterCommitAfterApply: true},
		{name: "after-repeated-interruption-with-raw-undo", integrated: true, beforeEdit: true, later: true, committed: true, afterApply: true},
		{name: "after-first-replay-write-with-raw-undo", integrated: true, beforeEdit: true, later: true, committed: true, afterApply: true, duringApply: true},
		{name: "after-first-replay-write-with-unrelated-commit", integrated: true, beforeEdit: true, later: true, committed: true, afterApply: true, duringApply: true, commitDuringReplay: true},
		{name: "before-replay-apply", integrated: true, beforeEdit: true, later: true, committed: true, beforeApply: true},
		{name: "after-edit", integrated: true, afterEdit: true},
		{name: "after-edit-publish", integrated: true, afterEdit: true, afterPublish: true},
		{name: "after-edit-publish-later-edit", integrated: true, afterEdit: true, afterPublish: true, later: true},
		{name: "after-edit-next-snapshot", integrated: true, afterEdit: true},
	} {
		t.Run(cut.name, func(t *testing.T) {
			t.Parallel()
			run, req := newLocalRunner(t), provisionRequest(t)
			run.tools["jj"] = fileTransportWrapper(t, t.TempDir(), "jj", fixturegit.PinnedJJ(t))
			working, err := Provision(t.Context(), run, req)
			if err != nil {
				t.Fatal(err)
			}
			writeFiles(t, working.Dir, map[string]string{"tracked.txt": "before\n"})
			writer := parentWriter(t, working)
			debug := runSetup(t, working.Dir, "jj", "--ignore-working-copy", "debug", "working-copy")
			old := recordedWorkspaceOperation.FindStringSubmatch(debug)
			if len(old) != 2 {
				t.Fatalf("the fixture's old operation is missing: %s", debug)
			}
			previous := strings.TrimSpace(runSetup(t, working.Dir, "jj", "--ignore-working-copy", "--at-op", old[1], "log", "--no-graph", "-r", "@", "-T", "commit_id"))
			if cut.inheritedFile {
				writeFiles(t, writer, map[string]string{"parent.txt": "new sibling content\n"})
			} else {
				writeFiles(t, writer, map[string]string{"tracked.txt": "new parent\n"})
			}
			runSetup(t, writer, "jj", "describe", "-m", "overlapping parent")
			head := strings.TrimSpace(runSetup(t, writer, "jj", "--ignore-working-copy", "op", "log", "--no-graph", "--limit=1", "-T", "id"))
			heads := filepath.Join(working.Clone, ".jj", "repo", "op_heads", "heads")
			if head == old[1] || !operationIDPattern.MatchString(head) {
				t.Fatalf("the fixture needs a different head operation, got %q", head)
			}
			if err := os.Rename(filepath.Join(heads, head), filepath.Join(heads, old[1])); err != nil {
				t.Fatal(err)
			}
			const nonce = "ABCDEFGHIJKLMNOPQRSTUVWXYZ"
			writeFiles(t, working.Dir, map[string]string{
				"tracked.txt":              "unrecorded local edit\n",
				"new.txt":                  "unrecorded added file\n",
				".jj/legion-stale-pending": old[1] + "\n" + previous + "\n" + nonce + "\n",
			})
			priorCheckout := map[string]string{}
			if cut.afterSnapshot {
				for _, name := range []string{".jj/working_copy/checkout", ".jj/working_copy/tree_state"} {
					body, err := os.ReadFile(filepath.Join(working.Dir, name))
					if err != nil {
						t.Fatal(err)
					}
					priorCheckout[name] = string(body)
				}
			}
			runSetup(t, working.Dir, "jj", "--config=legion.recovery="+TOMLString(nonce), "status")
			kept := commitOf(t, working.Dir, "@")
			if kept == previous {
				t.Fatal("the fixture must snapshot the interrupted edit")
			}
			if cut.afterSnapshot {
				writeFiles(t, working.Dir, priorCheckout)
				t.Logf("published snapshot %s from %s with the original checkout metadata restored", kept, previous)
			}
			if err := os.WriteFile(filepath.Join(heads, head), nil, 0o644); err != nil {
				t.Fatal(err)
			}
			if cut.integrated {
				runSetup(t, working.Dir, "jj", "--ignore-working-copy", "op", "log", "--no-graph", "--limit=1", "-T", "id")
			}
			if cut.afterUpdate || cut.beforeEdit || cut.afterEdit {
				const stopped = "provisioning stopped before recording the retained checkout"
				interrupted := answeringRunner{Runner: run, answer: func(command Command) (Result, bool) {
					if cut.afterUpdate {
						if !commandWith(command.Argv, "jj", "workspace", "update-stale") {
							return Result{}, false
						}
						if result, err := run.Run(t.Context(), command); err != nil || result.ExitCode != 0 {
							t.Fatalf("update the stale workspace before interruption: %+v (%v)", result, err)
						}
						if cut.emptyUpdated {
							writeFiles(t, working.Dir, map[string]string{".jj/" + updatedWorkspaceRecovery + nonce: ""})
						}
						return Result{ExitCode: 1, Stderr: stopped}, true
					}
					if !commandWith(command.Argv, "jj", "edit") {
						return Result{}, false
					}
					if cut.beforeEdit {
						return Result{ExitCode: 1, Stderr: stopped}, true
					}
					priorFiles := map[string]string{}
					if cut.afterPublish {
						for _, name := range []string{"tracked.txt", ".jj/working_copy/checkout", ".jj/working_copy/tree_state"} {
							body, err := os.ReadFile(filepath.Join(working.Dir, name))
							if err != nil {
								t.Fatal(err)
							}
							priorFiles[name] = string(body)
						}
					}
					if result, err := run.Run(t.Context(), command); err != nil || result.ExitCode != 0 {
						t.Fatalf("reopen before the interruption: %+v (%v)", result, err)
					}
					if cut.afterPublish {
						writeFiles(t, working.Dir, priorFiles)
						if err := os.Remove(filepath.Join(working.Dir, "new.txt")); err != nil {
							t.Fatal(err)
						}
					}
					return Result{ExitCode: 1, Stderr: stopped}, true
				}}
				if _, err := Provision(t.Context(), interrupted, req); err == nil || !strings.Contains(err.Error(), stopped) {
					t.Fatalf("the first provision should stop at the selected interruption: %v", err)
				}
				if cut.inheritedFile {
					if body, err := os.ReadFile(filepath.Join(working.Dir, "parent.txt")); err != nil || string(body) != "new sibling content\n" {
						t.Fatalf("native Jujutsu did not check out the sibling's file: %q (%v)", body, err)
					}
				}
			}
			wantTracked := "unrecorded local edit\n"
			const laterText = "a file written after the interruption\n"
			laterCommit := ""
			if cut.later {
				writeFiles(t, working.Dir, map[string]string{"later.txt": laterText})
				if cut.committed {
					runSetup(t, working.Dir, "jj", "commit", "-m", "later user work")
					laterCommit = commitOf(t, working.Dir, "@-")
					if got := runSetup(t, working.Dir, "jj", "--ignore-working-copy", "file", "show", "-r", laterCommit, "later.txt"); got != laterText {
						t.Fatalf("the later commit %s does not contain the later file: %q", laterCommit, got)
					}
				}
			}
			wantLater := laterText
			if cut.rawAfterSecondStop != "" {
				interruptStaleRetryAfterOperation(t, run, req, working, nonce)
				switch cut.rawAfterSecondStop {
				case "delete":
					if err := os.Remove(filepath.Join(working.Dir, "later.txt")); err != nil {
						t.Fatal(err)
					}
				case "modify":
					wantLater = "replacement after second stop\n"
					writeFiles(t, working.Dir, map[string]string{"later.txt": wantLater})
				}
				if cut.rawAfterSecondStop != "modify" {
					writeFiles(t, working.Dir, map[string]string{"later2.txt": "new after second stop\n"})
				}
			}
			if cut.afterApply || cut.beforeApply {
				baseline, err := os.ReadFile(filepath.Join(working.Dir, "tracked.txt"))
				if err != nil {
					t.Fatal(err)
				}
				ctx, stop := context.WithCancel(t.Context())
				defer stop()
				interrupted := replayInterruption{Context: ctx, stop: stop, reached: func() bool {
					if cut.beforeApply {
						jj := filepath.Join(working.Dir, ".jj")
						names, _ := os.ReadDir(jj)
						for _, name := range names {
							if !name.IsDir() || !strings.HasPrefix(name.Name(), replayWorkspaceRecovery+nonce+"-") || strings.Contains(name.Name(), "-preparing-") {
								continue
							}
							_, err := os.Stat(filepath.Join(jj, name.Name(), "replay.json"))
							return err == nil
						}
						return false
					}
					added, addErr := os.ReadFile(filepath.Join(working.Dir, "new.txt"))
					tracked, trackedErr := os.ReadFile(filepath.Join(working.Dir, "tracked.txt"))
					expectedTracked := wantTracked
					if cut.duringApply {
						expectedTracked = string(baseline)
					}
					return addErr == nil && string(added) == "unrecorded added file\n" && trackedErr == nil && string(tracked) == expectedTracked
				}}
				if _, err := Provision(interrupted, run, req); t.Context().Err() != nil || !errors.Is(err, context.Canceled) {
					t.Fatalf("the first retry must stop at the selected live replay state: %v", err)
				}
				if cut.beforeApply || cut.duringApply {
					writeFiles(t, working.Dir, map[string]string{"outside-patch.txt": "later unrelated file\n"})
				}
				if cut.commitDuringReplay {
					copy := staleWorkspace{t.Context(), run, working}
					beforeCommit, err := copy.checkoutOperation()
					if err != nil {
						t.Fatal(err)
					}
					runSetup(t, working.Dir, "jj", "commit", "-m", "unrelated work during replay")
					laterCommit = commitOf(t, working.Dir, "@-")
					if after, err := copy.checkoutOperation(); err != nil || after == beforeCommit {
						t.Fatalf("the real commit did not change the checkout operation %s: %s (%v)", beforeCommit, after, err)
					}
					for path, want := range map[string]string{"tracked.txt": string(baseline), "new.txt": "unrecorded added file\n", "outside-patch.txt": "later unrelated file\n"} {
						body, err := os.ReadFile(filepath.Join(working.Dir, path))
						if err != nil || string(body) != want {
							t.Fatalf("%s between replay attempts = %q (%v), want %q", path, body, err, want)
						}
					}
				}
				if cut.afterApply && !cut.commitDuringReplay {
					if cut.laterCommitAfterApply {
						runSetup(t, working.Dir, "jj", "commit", "-m", "record restored files")
					}
					if err := os.Remove(filepath.Join(working.Dir, "new.txt")); err != nil {
						t.Fatal(err)
					}
					if !cut.duringApply {
						wantTracked = string(baseline)
						writeFiles(t, working.Dir, map[string]string{"tracked.txt": wantTracked})
					}
					if cut.laterCommitAfterApply {
						runSetup(t, working.Dir, "jj", "commit", "-m", "remove recovered edits")
						laterCommit = commitOf(t, working.Dir, "@-")
					}
				}
			}
			if cut.name == "after-edit-next-snapshot" {
				wantTracked = "an edit made after recovery\n"
				writeFiles(t, working.Dir, map[string]string{"tracked.txt": wantTracked})
				runSetup(t, working.Dir, "jj", "status")
				next := commitOf(t, working.Dir, "@")
				if next == kept {
					t.Fatal("ordinary Jujutsu did not snapshot the subsequent edit")
				}
				kept = next
			}
			if _, err := Provision(t.Context(), run, req); err != nil {
				t.Fatalf("resume the interrupted stale update: %v", err)
			}
			if cut.rawAfterSecondStop != "" {
				filter := fmt.Sprintf(`if(attributes.contains(%q), id.short(12) ++ " " ++ parents.map(|p| p.id().short(12)).join(",") ++ " " ++ time.end().utc().format("%%Y-%%m-%%dT%%H:%%M:%%S%%.3fZ") ++ " " ++ description ++ " " ++ attributes ++ "\n")`, nonce)
				t.Logf("recovery operations after reopening:\n%s", runSetup(t, working.Dir, "jj", "--ignore-working-copy", "op", "log", "--no-graph", "-T", filter))
			}
			if laterCommit == "" {
				if actual := commitOf(t, working.Dir, "@"); actual != kept {
					t.Errorf("the recovered working copy is at %s, want the retained commit %s", actual, kept)
				}
			}
			if cut.later {
				got, err := os.ReadFile(filepath.Join(working.Dir, "later.txt"))
				if cut.rawAfterSecondStop == "delete" {
					if !errors.Is(err, fs.ErrNotExist) {
						t.Errorf("raw deletion of later.txt was undone after the second stop: %q (%v)", got, err)
					}
				} else if err != nil || string(got) != wantLater {
					t.Errorf("post-interruption later.txt on disk = %q (%v), want %q", got, err, wantLater)
				}
				if cut.rawAfterSecondStop == "add" || cut.rawAfterSecondStop == "delete" {
					if got, err := os.ReadFile(filepath.Join(working.Dir, "later2.txt")); err != nil || string(got) != "new after second stop\n" {
						t.Errorf("later2.txt on disk = %q (%v)", got, err)
					}
				}
				if laterCommit != "" {
					got := runSetup(t, working.Dir, "jj", "--ignore-working-copy", "log", "--no-graph",
						"-r", laterCommit+" & ::@", "-T", "commit_id")
					if got != laterCommit {
						t.Errorf("the recovered working copy no longer descends from the later user's commit %s", laterCommit)
					}
				}
			}
			if cut.beforeApply || cut.duringApply {
				if body, err := os.ReadFile(filepath.Join(working.Dir, "outside-patch.txt")); err != nil || string(body) != "later unrelated file\n" {
					t.Errorf("outside-patch.txt after reopening = %q (%v)", body, err)
				}
			}
			if cut.inheritedFile {
				if body, err := os.ReadFile(filepath.Join(working.Dir, "parent.txt")); err != nil || string(body) != "new sibling content\n" {
					t.Errorf("the inherited parent.txt on disk = %q (%v)", body, err)
				}
			}
			if got, err := os.ReadFile(filepath.Join(working.Dir, "tracked.txt")); err != nil || string(got) != wantTracked {
				t.Errorf("recovered tracked.txt on disk = %q (%v)", got, err)
			}
			if got, err := os.ReadFile(filepath.Join(working.Dir, "new.txt")); cut.afterApply && !cut.commitDuringReplay {
				if !errors.Is(err, fs.ErrNotExist) {
					t.Errorf("recovery restored a file the user later removed: %q (%v)", got, err)
				}
			} else if err != nil || string(got) != "unrecorded added file\n" {
				t.Errorf("recovered new.txt on disk = %q (%v)", got, err)
			}
			notices, err := RecoveryNotices(working.Dir, req.Issue)
			if cut.afterApply && !cut.commitDuringReplay {
				if err != nil || len(notices) != 1 || !strings.Contains(notices[0], kept) {
					t.Errorf("the displaced older snapshot %s has no recovery notice: %q (%v)", kept, notices, err)
				}
				ref := "refs/legion/workspace-recovery/" + kept
				if got := strings.TrimSpace(runSetup(t, working.Clone, "git", "rev-parse", ref)); got != kept {
					t.Errorf("the recovery ref points to %s, want %s", got, kept)
				}
			} else if err != nil || len(notices) != 0 {
				t.Errorf("the resumed copy has its edits on disk but reports %q (%v)", notices, err)
			}
		})
	}
}

func interruptStaleRetryAfterOperation(t *testing.T, run Runner, req Request, working Workspace, nonce string) {
	t.Helper()
	const stopped = "stopped after publishing the retry operation and before publishing the checkout"
	interrupted := answeringRunner{Runner: run, answer: func(command Command) (Result, bool) {
		if !commandWith(command.Argv, "jj", "workspace", "update-stale") {
			return Result{}, false
		}
		before := make(map[string]string)
		for _, path := range []string{"tracked.txt", "new.txt", "later.txt", ".jj/working_copy/checkout", ".jj/working_copy/tree_state"} {
			body, err := os.ReadFile(filepath.Join(working.Dir, path))
			if err != nil {
				t.Fatal(err)
			}
			before[path] = string(body)
		}
		if result, err := run.Run(t.Context(), command); err != nil || result.ExitCode != 0 {
			t.Fatalf("run the real repeated native update: %+v (%v)", result, err)
		}
		writeFiles(t, working.Dir, before)
		return Result{ExitCode: 1, Stderr: stopped}, true
	}}
	if _, err := Provision(t.Context(), interrupted, req); err == nil || !strings.Contains(err.Error(), stopped) {
		t.Fatalf("the second interrupted attempt did not reach update publication: %v", err)
	}
	filter := fmt.Sprintf(`if(description == "snapshot working copy" && attributes.contains(%q), id ++ "\n")`, nonce+retrySnapshotSuffix)
	if ops := runSetup(t, working.Dir, "jj", "--ignore-working-copy", "op", "log", "--no-graph", "-T", filter); !operationIDPattern.MatchString(strings.TrimSpace(ops)) {
		t.Fatalf("the second stop did not publish one real retry snapshot: %s", ops)
	}
}

type replayInterruption struct {
	context.Context
	stop    context.CancelFunc
	reached func() bool
}

func (ctx replayInterruption) Err() error {
	if ctx.Context.Err() == nil && ctx.reached() {
		ctx.stop()
	}
	return ctx.Context.Err()
}

func TestRestoreEditsKeepsIndependentFileBesideConflict(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, later string
		cancel      bool
	}{
		{name: "all paths apply"},
		{name: "preserve independent input beside one conflict", later: "later overlapping edit\n"},
		{name: "resume after cancellation during independent staging", later: "later overlapping edit\n", cancel: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			run, req := newLocalRunner(t), provisionRequest(t)
			pin := fixturegit.PinnedJJ(t)
			run.tools["jj"] = fileTransportWrapper(t, t.TempDir(), "jj", pin)
			working, err := Provision(t.Context(), run, req)
			if err != nil {
				t.Fatal(err)
			}
			writeFiles(t, working.Dir, map[string]string{"tracked.txt": "common line\n", "nested/tracked.txt": "common line\n"})
			runSetup(t, working.Dir, pin, "commit", "-m", "base of the saved work")
			before := commitOf(t, working.Dir, "@-")
			snapshot := filepath.Join(t.TempDir(), "lost-snapshot")
			runSetup(t, working.Dir, pin, "workspace", "add", "--name", "lost-snapshot", "-r", before, snapshot)
			const lost = "independent unpublished file\n"
			saved := "saved overlapping edit\n"
			writeFiles(t, snapshot, map[string]string{
				"tracked.txt": saved, "nested/tracked.txt": saved, "independent.txt": lost, "nested/independent[copy].txt": lost,
			})
			runSetup(t, snapshot, pin, "commit", "-m", "capture unpublished changes")
			kept := commitOf(t, snapshot, "@-")
			wantTracked := saved
			if tc.later != "" {
				wantTracked = tc.later
				writeFiles(t, working.Dir, map[string]string{"tracked.txt": tc.later, "nested/tracked.txt": tc.later})
			}
			jj, err := openJJ(working.Dir, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer jj.Close()
			pending := pendingStaleUpdate{nonce: "ABCDEFGHIJKLMNOPQRSTUVWXYZ"}
			if tc.cancel {
				ctx, stop := context.WithCancel(t.Context())
				defer stop()
				interrupted := answeringRunner{Runner: run, answer: func(command Command) (Result, bool) {
					if !slices.Contains(command.Argv, "apply") || slices.Contains(command.Argv, "--check") ||
						!strings.Contains(command.Dir, "-preparing-") ||
						!strings.HasPrefix(command.Stdin, "diff --git a/independent.txt b/independent.txt\n") ||
						strings.Contains(command.Stdin, "nested/") {
						return Result{}, false
					}
					result, err := run.Run(t.Context(), command)
					if err != nil || result.ExitCode != 0 {
						t.Fatalf("stage the first independent file before interruption: %+v (%v)", result, err)
					}
					stop()
					return result, true
				}}
				copy := staleWorkspace{ctx, interrupted, working}
				if err := copy.restoreEdits(jj, pending, before, kept); !errors.Is(err, context.Canceled) {
					t.Fatalf("stop between independent staging operations: %v", err)
				}
			}
			copy := staleWorkspace{t.Context(), run, working}
			if err := copy.restoreEdits(jj, pending, before, kept); err != nil {
				t.Fatal(err)
			}
			for path, want := range map[string]string{
				"tracked.txt": wantTracked, "nested/tracked.txt": wantTracked, "independent.txt": lost, "nested/independent[copy].txt": lost,
			} {
				if got, err := os.ReadFile(filepath.Join(working.Dir, path)); err != nil || string(got) != want {
					t.Errorf("%s on disk = %q (%v), want %q", path, got, err, want)
				}
			}
			notices, err := RecoveryNotices(working.Dir, req.Issue)
			if tc.later == "" {
				if err != nil || len(notices) != 0 {
					t.Errorf("edits already on disk have recovery notices %q (%v)", notices, err)
				}
			} else {
				if err != nil || len(notices) != 1 || !strings.Contains(notices[0], kept) {
					t.Errorf("the conflicted edit has no notice for %s: %q (%v)", kept, notices, err)
				}
				if got := strings.TrimSpace(runSetup(t, working.Clone, "git", "rev-parse", "refs/legion/workspace-recovery/"+kept)); got != kept {
					t.Errorf("the conflicted edit has no ref at %s: %s", kept, got)
				}
			}
		})
	}
}

func TestRestoreEditsKeepsIndependentPathBesideSymlinkAncestor(t *testing.T) {
	t.Parallel()
	run, req := newLocalRunner(t), provisionRequest(t)
	pin := fixturegit.PinnedJJ(t)
	run.tools["jj"] = fileTransportWrapper(t, t.TempDir(), "jj", pin)
	working, err := Provision(t.Context(), run, req)
	if err != nil {
		t.Fatal(err)
	}
	writeFiles(t, working.Dir, map[string]string{"a/nested/child": "old child\n"})
	runSetup(t, working.Dir, pin, "commit", "-m", "base before recovery")
	before := commitOf(t, working.Dir, "@-")
	snapshot := filepath.Join(t.TempDir(), "recovery-snapshot")
	runSetup(t, working.Dir, pin, "workspace", "add", "--name", "recovery-snapshot", "-r", before, snapshot)
	if err := os.RemoveAll(filepath.Join(snapshot, "a")); err != nil {
		t.Fatal(err)
	}
	writeFiles(t, snapshot, map[string]string{"a": "recovered replacement\n", "safe.txt": "independent unpublished file\n"})
	runSetup(t, snapshot, pin, "commit", "-m", "save the replacement and independent file")
	kept := commitOf(t, snapshot, "@-")
	outside := t.TempDir()
	writeFiles(t, outside, map[string]string{"nested/child": "unrelated symlink target\n"})
	if err := os.RemoveAll(filepath.Join(working.Dir, "a")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(working.Dir, "a")); err != nil {
		t.Fatal(err)
	}
	jj, err := openJJ(working.Dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer jj.Close()
	copy := staleWorkspace{t.Context(), run, working}
	if err := copy.restoreEdits(jj, pendingStaleUpdate{nonce: "ABCDEFGHIJKLMNOPQRSTUVWXYZ"}, before, kept); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(filepath.Join(working.Dir, "safe.txt")); err != nil || string(got) != "independent unpublished file\n" {
		t.Errorf("independent safe.txt on disk = %q (%v)", got, err)
	}
	if link, err := os.Readlink(filepath.Join(working.Dir, "a")); err != nil || link != outside {
		t.Errorf("the conflicting symlink was replaced: %q (%v)", link, err)
	}
	if got, err := os.ReadFile(filepath.Join(outside, "nested/child")); err != nil || string(got) != "unrelated symlink target\n" {
		t.Errorf("the symlink target changed: %q (%v)", got, err)
	}
	if notices, err := RecoveryNotices(working.Dir, req.Issue); err != nil || len(notices) != 1 || !strings.Contains(notices[0], kept) {
		t.Errorf("the blocked replacement has no notice for %s: %q (%v)", kept, notices, err)
	}
}

func TestRestoreEditsReplacesDirectoryWithoutDroppingLaterFiles(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, removed, later string
		beforeStage          bool
	}{
		{name: "direct child", removed: "a/b"},
		{name: "nested child", removed: "a/sub/b"},
		{name: "unrelated retained child", removed: "a/b", later: "a/retained", beforeStage: true},
		{name: "child added after staging", removed: "a/sub/b", later: "a/sub/later"},
		{name: "child edited after staging", removed: "a/b", later: "a/b"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			run, req := newLocalRunner(t), provisionRequest(t)
			pin := fixturegit.PinnedJJ(t)
			run.tools["jj"] = fileTransportWrapper(t, t.TempDir(), "jj", pin)
			working, err := Provision(t.Context(), run, req)
			if err != nil {
				t.Fatal(err)
			}
			writeFiles(t, working.Dir, map[string]string{tc.removed: "old child\n"})
			runSetup(t, working.Dir, pin, "commit", "-m", "directory before recovery")
			before := commitOf(t, working.Dir, "@-")
			writer := filepath.Join(t.TempDir(), "recovery-snapshot")
			runSetup(t, working.Dir, pin, "workspace", "add", "--name", "recovery-snapshot", "-r", before, writer)
			if err := os.RemoveAll(filepath.Join(writer, "a")); err != nil {
				t.Fatal(err)
			}
			writeFiles(t, writer, map[string]string{"a": "replacement file\n"})
			runSetup(t, writer, pin, "commit", "-m", "directory replacement")
			kept := commitOf(t, writer, "@-")
			if tc.beforeStage {
				writeFiles(t, working.Dir, map[string]string{tc.later: "keep this child\n"})
			}
			pending := pendingStaleUpdate{nonce: "ABCDEFGHIJKLMNOPQRSTUVWXYZ"}
			jj, err := openJJ(working.Dir, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer jj.Close()
			injected := false
			ctx := replayInterruption{Context: t.Context(), reached: func() bool {
				if injected || tc.later == "" || tc.beforeStage {
					return false
				}
				manifest := filepath.Join(jj.Name(), replayWorkspaceRecovery+pending.nonce+"-"+before+"-"+kept, "replay.json")
				if _, err := os.Stat(manifest); err == nil {
					writeFiles(t, working.Dir, map[string]string{tc.later: "keep this child\n"})
					injected = true
				}
				return false
			}}
			copy := staleWorkspace{ctx, run, working}
			if err := copy.restoreEdits(jj, pending, before, kept); err != nil {
				t.Fatal(err)
			}
			if tc.later != "" && !tc.beforeStage && !injected {
				t.Fatal("the later write never ran after publication of the stage")
			}
			notices, err := RecoveryNotices(working.Dir, req.Issue)
			if tc.later == "" {
				if body, err := os.ReadFile(filepath.Join(working.Dir, "a")); err != nil || string(body) != "replacement file\n" {
					t.Errorf("recovered a = %q (%v), want the replacement file", body, err)
				}
				if err != nil || len(notices) != 0 {
					t.Errorf("a published replacement has recovery notices %q (%v)", notices, err)
				}
				return
			}
			if body, err := os.ReadFile(filepath.Join(working.Dir, tc.later)); err != nil || string(body) != "keep this child\n" {
				t.Errorf("%s was displaced by the replacement: %q (%v)", tc.later, body, err)
			}
			if err != nil || len(notices) != 1 || !strings.Contains(notices[0], kept) {
				t.Errorf("the blocked replacement has no notice for %s: %q (%v)", kept, notices, err)
			}
			if actual := strings.TrimSpace(runSetup(t, working.Clone, "git", "rev-parse", "refs/legion/workspace-recovery/"+kept)); actual != kept {
				t.Errorf("the blocked replacement was pinned as %s, want %s", actual, kept)
			}
		})
	}
}

func TestProvisionKeepsAnExistingCopyWhenUnrelatedOperationsDiverge(t *testing.T) {
	t.Parallel()
	t.Run("before initial read", func(t *testing.T) { checkUnrelatedOperationHeads(t, false) })
	t.Run("after initial read", func(t *testing.T) { checkUnrelatedOperationHeads(t, true) })
}

func checkUnrelatedOperationHeads(t *testing.T, late bool) {
	t.Helper()
	t.Parallel()
	run, req := newLocalRunner(t), provisionRequest(t)
	pin := fixturegit.PinnedJJ(t)
	run.tools["jj"] = fileTransportWrapper(t, t.TempDir(), "jj", pin)
	copy, err := Provision(t.Context(), run, req)
	if err != nil {
		t.Fatal(err)
	}
	writeFiles(t, copy.Dir, map[string]string{"tracked.txt": "unpushed parent\n"})
	runSetup(t, copy.Dir, pin, "commit", "-m", "unpushed parent")
	revision, parent := commitOf(t, copy.Dir, "@"), commitOf(t, copy.Dir, "@-")
	diverge := func() {
		head := strings.TrimSpace(runSetup(t, copy.Clone, pin, "--ignore-working-copy", "op", "log", "--limit=1", "--no-graph", "-T", "id"))
		runSetup(t, copy.Clone, pin, "--ignore-working-copy", "bookmark", "create", "first", "-r", "main@origin")
		runSetup(t, copy.Clone, pin, "--ignore-working-copy", "--at-op", head, "bookmark", "create", "second", "-r", "main@origin")
		probe := exec.CommandContext(t.Context(), pin, "--ignore-working-copy", "--at-op=@", "op", "log", "--limit=1")
		probe.Dir, probe.Env = copy.Dir, setupEnvironment()
		if output, err := probe.CombinedOutput(); err == nil || !strings.Contains(string(output), `The "@" expression resolved to more than one operation`) {
			t.Fatalf("the fixture must present two operation heads to this copy, got %s (%v)", output, err)
		}
	}
	runner := Runner(run)
	if late {
		readCheckout, created := false, false
		runner = answeringRunner{Runner: run, answer: func(cmd Command) (Result, bool) {
			if readCheckout && !created && slices.Contains(cmd.Argv, "op") && slices.Contains(cmd.Argv, "log") {
				diverge()
				created = true
			}
			readCheckout = readCheckout || slices.Contains(cmd.Argv, "working-copy")
			return Result{}, false
		}}
		t.Cleanup(func() {
			if !created {
				t.Error("no operation heads were injected after the first read")
			}
		})
	} else {
		diverge()
	}
	if _, err := os.Stat(filepath.Join(copy.Dir, ".jj", pendingWorkspaceRecovery)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the existing copy should have no pending recovery, got %v", err)
	}
	edits := map[string]string{"tracked.txt": "later on disk\n", "added.txt": "new file on disk\n"}
	writeFiles(t, copy.Dir, edits)
	reopened, err := Provision(t.Context(), runner, req)
	if err != nil || reopened.Dir != copy.Dir {
		t.Fatalf("reopen = %s (%v), want %s", reopened.Dir, err, copy.Dir)
	}
	if got, gotParent := commitOf(t, copy.Dir, "@"), commitOf(t, copy.Dir, "@-"); got != revision || gotParent != parent {
		t.Errorf("reopened revision and parent are %s and %s, want %s and %s", got, gotParent, revision, parent)
	}
	for path, want := range edits {
		if body, err := os.ReadFile(filepath.Join(copy.Dir, path)); err != nil || string(body) != want {
			t.Errorf("%s in the reopened copy is %q (%v), want %q", path, body, err, want)
		}
	}
}

func TestProvisionKeepsLaterCommitAfterUntaggedStaleCheckout(t *testing.T) {
	t.Parallel()
	checkUntaggedStaleCheckout(t, "", false)
}

func TestProvisionRetainsTheCopyAfterAnotherUntaggedSiblingRewrite(t *testing.T) {
	t.Parallel()
	for _, operation := range []string{"snapshot", "squash"} {
		t.Run(operation+"/saved target", func(t *testing.T) { checkUntaggedStaleCheckout(t, operation, false) })
		t.Run(operation+"/legacy marker", func(t *testing.T) { checkUntaggedStaleCheckout(t, operation, true) })
	}
}

func checkUntaggedStaleCheckout(t *testing.T, siblingRewrite string, legacyMarker bool) {
	t.Helper()
	run, req := newLocalRunner(t), provisionRequest(t)
	pin := fixturegit.PinnedJJ(t)
	run.tools["jj"] = fileTransportWrapper(t, t.TempDir(), "jj", pin)
	working, err := Provision(t.Context(), run, req)
	if err != nil {
		t.Fatal(err)
	}
	writeFiles(t, working.Dir, map[string]string{"first.txt": "first parent\n"})
	runSetup(t, working.Dir, pin, "commit", "-m", "first parent")
	first := commitOf(t, working.Dir, "@-")
	writer := filepath.Join(t.TempDir(), "second-parent")
	runSetup(t, working.Dir, pin, "workspace", "add", "--name", "second-parent", "-r", "main@origin", writer)
	writeFiles(t, writer, map[string]string{"second.txt": "second parent\n"})
	runSetup(t, writer, pin, "commit", "-m", "second parent")
	second := commitOf(t, writer, "@-")
	runSetup(t, working.Dir, pin, "new", first, second)
	writeFiles(t, working.Dir, map[string]string{"original.txt": "original task work\n"})
	runSetup(t, working.Dir, pin, "status")
	previous := commitOf(t, working.Dir, "@")
	gitHead := runSetup(t, working.Dir, "git", "rev-parse", "HEAD")
	runSetup(t, writer, pin, "describe", "-r", second, "-m", "rewritten second parent")
	if rewritten := commitOf(t, working.Dir, "@"); rewritten == previous {
		t.Fatal("the sibling's change did not rewrite the task")
	}
	const stopped = "provision stopped after the untagged checkout"
	interrupted := answeringRunner{Runner: run, answer: func(cmd Command) (Result, bool) {
		if !commandWith(cmd.Argv, "jj", "workspace", "update-stale") {
			return Result{}, false
		}
		if siblingRewrite != "" {
			prior := commitOf(t, working.Dir, "@")
			latestSecond := commitOf(t, writer, "@-")
			if legacyMarker {
				path := filepath.Join(working.Dir, ".jj", pendingWorkspaceRecovery)
				body, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				fields := strings.Fields(string(body))
				if len(fields) != 5 {
					t.Fatalf("missing frozen update target in %q", body)
				}
				writeFiles(t, working.Dir, map[string]string{filepath.Join(".jj", pendingWorkspaceRecovery): strings.Join(fields[:3], "\n") + "\n"})
			}
			if siblingRewrite == "squash" {
				runSetup(t, writer, pin, "new", latestSecond)
			} else {
				runSetup(t, writer, pin, "edit", latestSecond)
			}
			writeFiles(t, writer, map[string]string{"from-sibling.txt": "present only in the second sibling rewrite\n"})
			if siblingRewrite == "squash" {
				runSetup(t, writer, pin, "squash", "--use-destination-message")
			} else {
				runSetup(t, writer, pin, "status")
			}
			if after := commitOf(t, working.Dir, "@"); after == prior || after == previous {
				t.Fatalf("the second sibling operation did not rewrite the task: %s -> %s", prior, after)
			}
		}
		if result, err := run.Run(t.Context(), cmd); err != nil || result.ExitCode != 0 {
			t.Fatalf("update the stale checkout: %+v (%v)", result, err)
		}
		return Result{ExitCode: 1, Stderr: stopped}, true
	}}
	if _, err := Provision(t.Context(), interrupted, req); err == nil || !strings.Contains(err.Error(), stopped) {
		t.Fatalf("the repair must stop after the real stale update: %v", err)
	}
	pending, err := os.ReadFile(filepath.Join(working.Dir, ".jj", pendingWorkspaceRecovery))
	if err != nil {
		t.Fatal(err)
	}
	fields := strings.Fields(string(pending))
	if len(fields) < 3 {
		t.Fatalf("the pending update has no recovery nonce: %q", pending)
	}
	nonce := fields[2]
	template := fmt.Sprintf(`if((description == "reset git head" || description == "reconcile divergent operations") && attributes.contains(%q), id ++ "\n")`, nonce)
	if tagged := runSetup(t, working.Dir, pin, "--ignore-working-copy", "op", "log", "--no-graph", "-T", template); tagged != "" {
		t.Fatalf("this checkout must finish without a tagged reset or reconciliation: %s", tagged)
	}
	if got := runSetup(t, working.Dir, "git", "rev-parse", "HEAD"); got != gitHead {
		t.Fatalf("the first Git parent changed from %s to %s", gitHead, got)
	}
	if siblingRewrite != "" {
		if body, err := os.ReadFile(filepath.Join(working.Dir, "from-sibling.txt")); err != nil || string(body) != "present only in the second sibling rewrite\n" {
			t.Fatalf("native Jujutsu did not check out the sibling's tree before interruption: %q (%v)", body, err)
		}
		if reopened, err := Provision(t.Context(), run, req); err != nil || reopened.Dir != working.Dir {
			t.Fatalf("reopen the same workspace: %s (%v)", reopened.Dir, err)
		}
		if actual := commitOf(t, working.Dir, "@"); actual != previous {
			t.Errorf("the sibling's inherited rewrite moved the retained task from %s to %s", previous, actual)
		}
		if _, err := os.Stat(filepath.Join(working.Dir, "from-sibling.txt")); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("sibling file remained in the retained checkout: %v", err)
		}
		if body, err := os.ReadFile(filepath.Join(working.Dir, "original.txt")); err != nil || string(body) != "original task work\n" {
			t.Errorf("original.txt after reopening = %q (%v)", body, err)
		}
		return
	}
	writeFiles(t, working.Dir, map[string]string{"later.txt": "later committed work\n"})
	runSetup(t, working.Dir, pin, "commit", "-m", "later user work")
	later := commitOf(t, working.Dir, "@-")
	if reopened, err := Provision(t.Context(), run, req); err != nil || reopened.Dir != working.Dir {
		t.Fatalf("reopen the same workspace: %s (%v)", reopened.Dir, err)
	}
	if got := commitOf(t, working.Dir, "@-"); got != later {
		t.Errorf("reopening moved the workspace off the later commit %s to %s", later, got)
	}
	for file, want := range map[string]string{"original.txt": "original task work\n", "later.txt": "later committed work\n"} {
		if body, err := os.ReadFile(filepath.Join(working.Dir, file)); err != nil || string(body) != want {
			t.Errorf("%s after reopening = %q (%v), want %q", file, body, err, want)
		}
	}
}

func TestProvisionRetainsTheExplicitRewriteBeforeAnInheritedRewrite(t *testing.T) {
	t.Parallel()
	run, req := newLocalRunner(t), provisionRequest(t)
	pin := fixturegit.PinnedJJ(t)
	run.tools["jj"] = fileTransportWrapper(t, t.TempDir(), "jj", pin)
	working, err := Provision(t.Context(), run, req)
	if err != nil {
		t.Fatal(err)
	}
	writeFiles(t, working.Dir, map[string]string{"first.txt": "previous parent\n"})
	writer := parentWriter(t, working)
	writeFiles(t, working.Dir, map[string]string{"original.txt": "snapshotted task edit\n"})
	runSetup(t, working.Dir, pin, "status")
	before := commitOf(t, working.Dir, "@")
	runSetup(t, writer, pin, "new", "main@origin")
	writeFiles(t, writer, map[string]string{"destination.txt": "explicit destination\n"})
	runSetup(t, writer, pin, "commit", "-m", "explicit destination")
	destination := commitOf(t, writer, "@-")
	runSetup(t, writer, pin, "rebase", "-r", before, "-d", destination)
	directed := commitOf(t, working.Dir, "@")
	if directed == before || commitOf(t, working.Dir, "@-") != destination {
		t.Fatalf("the direct rebase did not move the task from %s to %s", before, destination)
	}
	runSetup(t, writer, pin, "describe", "-r", destination, "-m", "sibling rewrite of the destination")
	if changed := commitOf(t, working.Dir, "@"); changed == directed || commitOf(t, working.Dir, "@-") == destination {
		t.Fatalf("the ancestor rewrite did not change the task revision and parent after %s", directed)
	}
	writeFiles(t, working.Dir, map[string]string{"later.txt": "later edit on disk\n"})
	for range 2 {
		if reopened, err := Provision(t.Context(), run, req); err != nil || reopened.Dir != working.Dir {
			t.Fatalf("reopen the same workspace: %s (%v)", reopened.Dir, err)
		}
		if got, parent := commitOf(t, working.Dir, "@"), commitOf(t, working.Dir, "@-"); got != directed || parent != destination {
			t.Errorf("reopening selected %s with parent %s, want the explicit rewrite %s and parent %s", got, parent, directed, destination)
		}
		for file, want := range map[string]string{
			"original.txt": "snapshotted task edit\n", "later.txt": "later edit on disk\n", "destination.txt": "explicit destination\n",
		} {
			if body, err := os.ReadFile(filepath.Join(working.Dir, file)); err != nil || string(body) != want {
				t.Errorf("%s after reopening = %q (%v), want %q", file, body, err, want)
			}
		}
	}
}

func TestProvisionRetainsTheExplicitRewriteAfterFreezingAnInheritedTarget(t *testing.T) {
	t.Parallel()
	run, req := newLocalRunner(t), provisionRequest(t)
	pin := fixturegit.PinnedJJ(t)
	run.tools["jj"] = fileTransportWrapper(t, t.TempDir(), "jj", pin)
	issue, err := Provision(t.Context(), run, req)
	if err != nil {
		t.Fatal(err)
	}
	name := NativeTaskWorktree(req.Issue, "late-rebase")
	open := func(runner Runner, start string) (Workspace, error) {
		return ProvisionTaskAt(t.Context(), runner, issue, name, start, req.Log, nil, ReviewOrigin{})
	}
	working, err := open(run, commitOf(t, issue.Clone, "main@origin"))
	if err != nil {
		t.Fatal(err)
	}
	writeFiles(t, working.Dir, map[string]string{"first.txt": "first parent\n"})
	runSetup(t, working.Dir, pin, "commit", "-m", "first parent")
	first := commitOf(t, working.Dir, "@-")
	writer := filepath.Join(t.TempDir(), "second-parent")
	runSetup(t, working.Dir, pin, "workspace", "add", "--name", "second-parent", "-r", "main@origin", writer)
	writeFiles(t, writer, map[string]string{"second.txt": "initial second parent\n"})
	runSetup(t, writer, pin, "commit", "-m", "second parent")
	second := commitOf(t, writer, "@-")
	runSetup(t, working.Dir, pin, "new", first, second)
	writeFiles(t, working.Dir, map[string]string{"original.txt": "snapshotted task edit\n"})
	runSetup(t, working.Dir, pin, "status")
	before := commitOf(t, working.Dir, "@")
	runSetup(t, writer, pin, "describe", "-r", second, "-m", "metadata only")
	frozen := commitOf(t, working.Dir, "@")
	if gitHead := strings.TrimSpace(runSetup(t, working.Dir, "git", "rev-parse", "HEAD")); frozen == before || gitHead != first {
		t.Fatalf("metadata-only rewrite %s -> %s has Git HEAD %s, want %s", before, frozen, gitHead, first)
	}
	const stopped = "provision stopped after the late untagged checkout"
	var selected, latest, destination, nonce string
	interrupted := answeringRunner{Runner: run, answer: func(cmd Command) (Result, bool) {
		if !commandWith(cmd.Argv, "jj", "workspace", "update-stale") {
			return Result{}, false
		}
		body, err := os.ReadFile(filepath.Join(working.Dir, ".jj", pendingWorkspaceRecovery))
		fields := strings.Fields(string(body))
		if err != nil || len(fields) != 5 || fields[1] != before || fields[4] != frozen {
			t.Fatalf("the update did not freeze the inherited revision %s from %s: %q (%v)", frozen, before, body, err)
		}
		nonce = fields[2]
		runSetup(t, writer, pin, "new", "main@origin")
		writeFiles(t, writer, map[string]string{"destination.txt": "chosen second parent\n"})
		runSetup(t, writer, pin, "commit", "-m", "chosen second parent")
		destination = commitOf(t, writer, "@-")
		runSetup(t, writer, pin, "rebase", "-r", frozen, "-d", first, "-d", destination)
		selected = commitOf(t, working.Dir, "@")
		parents := strings.TrimSpace(runSetup(t, working.Dir, pin, "--ignore-working-copy", "log", "-r", "@", "--no-graph", "-T", `parents.map(|p| p.commit_id()).join(" ")`))
		if selected == frozen || parents != first+" "+destination {
			t.Fatalf("direct rebase selected %s with parents %s, want %s then %s", selected, parents, first, destination)
		}
		runSetup(t, writer, pin, "edit", destination)
		writeFiles(t, writer, map[string]string{"from-sibling.txt": "only in the inherited successor\n"})
		runSetup(t, writer, pin, "status")
		latest = commitOf(t, working.Dir, "@")
		if latest == selected || latest == frozen {
			t.Fatalf("the new second parent did not rewrite %s: %s", selected, latest)
		}
		if result, err := run.Run(t.Context(), cmd); err != nil || result.ExitCode != 0 {
			t.Fatalf("native update-stale: %+v (%v)", result, err)
		}
		return Result{ExitCode: 1, Stderr: stopped}, true
	}}
	if _, err := open(interrupted, ""); err == nil || !strings.Contains(err.Error(), stopped) {
		t.Fatalf("the first reopen must stop after native checkout: %v", err)
	}
	tagged := fmt.Sprintf(`if((description == "reset git head" || description == "reconcile divergent operations" || description == "import git head" || description == "import git refs") && attributes.contains(%q), id ++ "\n")`, nonce)
	if ops := runSetup(t, working.Dir, pin, "--ignore-working-copy", "op", "log", "--no-graph", "-T", tagged); ops != "" {
		t.Fatalf("the late checkout created tagged Git or reconciliation operations: %s", ops)
	}
	if body, err := os.ReadFile(filepath.Join(working.Dir, "from-sibling.txt")); err != nil || string(body) != "only in the inherited successor\n" {
		t.Fatalf("native Jujutsu did not put the inherited successor on disk: %q (%v)", body, err)
	}
	if got := strings.TrimSpace(runSetup(t, working.Dir, "git", "rev-parse", "HEAD")); got != first {
		t.Fatalf("native checkout moved the first Git parent from %s to %s", first, got)
	}
	t.Logf("retained %s, frozen %s, explicit %s, inherited successor %s", before, frozen, selected, latest)
	writeFiles(t, working.Dir, map[string]string{"later.txt": "a later edit on disk\n"})
	for range 2 {
		if reopened, err := open(run, ""); err != nil || reopened.Dir != working.Dir {
			t.Fatalf("reopen the same task: %q (%v), want %q", reopened.Dir, err, working.Dir)
		}
		if got := commitOf(t, working.Dir, "@"); got != selected {
			t.Errorf("the task reopened at %s, want the explicit revision %s", got, selected)
		}
		if _, err := os.Stat(filepath.Join(working.Dir, "from-sibling.txt")); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("the inherited sibling file is still on disk: %v", err)
		}
		for path, want := range map[string]string{"original.txt": "snapshotted task edit\n", "destination.txt": "chosen second parent\n", "later.txt": "a later edit on disk\n"} {
			if body, err := os.ReadFile(filepath.Join(working.Dir, path)); err != nil || string(body) != want {
				t.Errorf("%s after reopening = %q (%v), want %q", path, body, err, want)
			}
		}
	}
}

func TestProvisionFollowsAnExplicitRewriteWithUnrecordedEdits(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"describe", "rebase"} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			run, req := newLocalRunner(t), provisionRequest(t)
			pin := fixturegit.PinnedJJ(t)
			run.tools["jj"] = fileTransportWrapper(t, t.TempDir(), "jj", pin)
			working, err := Provision(t.Context(), run, req)
			if err != nil {
				t.Fatal(err)
			}
			writeFiles(t, working.Dir, map[string]string{"tracked.txt": "original tracked file\n"})
			writer := parentWriter(t, working)
			writeFiles(t, working.Dir, map[string]string{"original.txt": "snapshotted task edit\n"})
			runSetup(t, working.Dir, pin, "status")
			before := commitOf(t, working.Dir, "@")
			if action == "describe" {
				runSetup(t, writer, pin, "describe", "-r", before, "-m", "chosen task description")
			} else {
				runSetup(t, writer, pin, "new", "main@origin")
				writeFiles(t, writer, map[string]string{"destination.txt": "chosen parent\n", "tracked.txt": "original tracked file\n"})
				runSetup(t, writer, pin, "commit", "-m", "chosen parent")
				runSetup(t, writer, pin, "rebase", "-r", before, "-d", commitOf(t, writer, "@-"))
			}
			selected := commitOf(t, working.Dir, "@")
			if selected == before {
				t.Fatal("the sibling did not explicitly rewrite the task revision")
			}
			edits := map[string]string{"tracked.txt": "unrecorded tracked edit\n", "new.txt": "unrecorded added file\n"}
			writeFiles(t, working.Dir, edits)
			if reopened, err := Provision(t.Context(), run, req); err != nil || reopened.Dir != working.Dir {
				t.Fatalf("reopen = %q (%v), want %q", reopened.Dir, err, working.Dir)
			}
			if got := commitOf(t, working.Dir, "@"); got != selected {
				t.Errorf("the task reopened at %s, want the explicit revision %s", got, selected)
			}
			for path, want := range edits {
				if actual, err := os.ReadFile(filepath.Join(working.Dir, path)); err != nil || string(actual) != want {
					t.Errorf("%s after reopening = %q (%v), want %q", path, actual, err, want)
				}
			}
			if notices, err := RecoveryNotices(working.Dir, req.Issue); err != nil || len(notices) != 0 {
				t.Errorf("the explicitly rewritten task has recovery notices %q (%v)", notices, err)
			}
		})
	}
}

func TestProvisionRecoversAnExpiredWorkingCopyOperation(t *testing.T) {
	t.Parallel()
	run, req := newLocalRunner(t), provisionRequest(t)
	working, err := Provision(t.Context(), run, req)
	if err != nil {
		t.Fatal(err)
	}
	writeFiles(t, working.Dir, map[string]string{"tracked.txt": "before\n"})
	writer := parentWriter(t, working)
	rewriteWorkspaceParent(t, writer)
	runSetup(t, writer, "jj", "op", "abandon", "..@-")
	runSetup(t, writer, "jj", "util", "gc", "--expire=now")
	cmd := exec.CommandContext(t.Context(), "jj", "--color=never", "status")
	cmd.Dir, cmd.Env = working.Dir, setupEnvironment()
	if out, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(out), "Could not read working copy's operation") {
		t.Fatalf("the fixture must have an expired working-copy operation, got %s (%v)", out, err)
	}
	edits := map[string]string{"tracked.txt": "edited after expiry\n", "new.txt": "added after expiry\n"}
	writeFiles(t, working.Dir, edits)
	start := len(run.Calls())
	if _, err := Provision(t.Context(), run, req); err != nil {
		t.Fatalf("provision the expired copy: %v", err)
	}
	if !slices.ContainsFunc(run.Calls()[start:], func(call Command) bool {
		return commandWith(call.Argv, "jj", "workspace", "update-stale")
	}) {
		t.Fatal("provision did not run native recovery for the expired operation")
	}
	for path, want := range edits {
		body, err := os.ReadFile(filepath.Join(working.Dir, path))
		if err != nil || string(body) != want {
			t.Errorf("the recovered workspace holds %s as %q (%v), want %q", path, body, err, want)
		}
	}
	if notices, err := RecoveryNotices(working.Dir, req.Issue); err != nil || len(notices) != 0 {
		t.Errorf("recovery left the edits on disk, so the next role needs no displaced-commit notice, got %q (%v)", notices, err)
	}
}

func parentWriter(t *testing.T, working Workspace) string {
	t.Helper()
	runSetup(t, working.Dir, "jj", "commit", "-m", "fixture parent")
	parent := commitOf(t, working.Dir, "@-")
	writer := filepath.Join(t.TempDir(), "parent-writer")
	runSetup(t, working.Dir, "jj", "workspace", "add", "--name", "parent-writer", "-r", parent, writer)
	runSetup(t, writer, "jj", "edit", parent)
	return writer
}

func rewriteWorkspaceParent(t *testing.T, writer string) {
	t.Helper()
	writeFiles(t, writer, map[string]string{"parent.txt": "changed upstream\n"})
	runSetup(t, writer, "jj", "describe", "-m", "rewritten parent")
}

func TestReplayCleanupKeepsWritesThroughTheDisplacedFile(t *testing.T) {
	t.Parallel()
	copy, jj, issue := recoveryReplayFixture(t, map[string]string{"tracked.txt": "original tracked file\n"})
	before := commitOf(t, copy.ws.Dir, "@")
	const replayed = "the restored edit\n"
	kept := recoveryReplaySnapshot(t, copy.ws, before, func(dir string) {
		writeFiles(t, dir, map[string]string{"tracked.txt": replayed})
	})
	pending := pendingStaleUpdate{nonce: "ABCDEFGHIJKLMNOPQRSTUVWXYZ"}
	replay := stageRecoveryTestPatch(t, copy, jj, pending, before, kept)
	live := filepath.Join(copy.ws.Dir, "tracked.txt")
	writer, err := os.OpenFile(live, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	original, err := writer.Stat()
	if err != nil {
		t.Fatal(err)
	}
	if err := copy.restoreEdits(jj, pending, before, kept); err != nil {
		t.Fatal(err)
	}
	archived := filepath.Join(replay, "removed", "0")
	if moved, err := os.Stat(archived); err != nil || !os.SameFile(original, moved) {
		t.Fatalf("replay did not move the writer's file to %s: %v", archived, err)
	}
	if err := clearPendingStaleUpdate(jj, pending); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(copy.ws.Dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	relative, err := filepath.Rel(copy.ws.Dir, replay)
	if err != nil {
		t.Fatal(err)
	}
	checkArchive := func(want replayArchiveState, noticesFor func(string, string) ([]string, error)) {
		t.Helper()
		if state, err := inspectReplayArchive(root, relative); err != nil || state != want {
			t.Errorf("archive state %d (%v), want %d", state, err, want)
		}
		notices, err := noticesFor(copy.ws.Dir, issue)
		if err != nil || len(notices) != 1 || !strings.Contains(notices[0], filepath.Dir(archived)) {
			t.Errorf("archive state %d must expose the retained path %s: %q (%v)", want, archived, notices, err)
		}
	}
	if notices, err := RecoveryNotices(copy.ws.Dir, issue); err != nil || len(notices) != 0 {
		t.Errorf("before the late write the ordinary replay reports %q (%v)", notices, err)
	}
	checkArchive(archiveUnchanged, RecoveryPromptNotices)
	extra := filepath.Join(filepath.Dir(archived), "unindexed")
	if err := os.WriteFile(extra, []byte("unverifiable entry\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	checkArchive(archiveUnverified, RecoveryNotices)
	if err := os.Remove(extra); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(archived, original.Mode().Perm()^0o100); err != nil {
		t.Fatal(err)
	}
	checkArchive(archiveDifferent, RecoveryNotices)
	if body, err := os.ReadFile(archived); err != nil || string(body) != "original tracked file\n" {
		t.Errorf("the permission-only change also changed archive bytes: %q (%v)", body, err)
	}
	if err := os.Chmod(archived, original.Mode().Perm()); err != nil {
		t.Fatal(err)
	}
	checkArchive(archiveUnchanged, RecoveryPromptNotices)
	const late = "the editor wrote after cleanup through its open file\n"
	if _, err := writer.WriteAt([]byte(late), 0); err != nil {
		t.Fatal(err)
	}
	if err := writer.Sync(); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(archived); err != nil || string(got) != late {
		t.Fatalf("the late write is missing from the displaced file: %q (%v)", got, err)
	}
	if got, err := os.ReadFile(live); err != nil || string(got) != replayed {
		t.Errorf("the live file after the write to the original = %q (%v), want %q", got, err, replayed)
	}
	checkArchive(archiveDifferent, RecoveryNotices)
}

func TestRecoveryNoticesFindsPinnedCommitAfterAnEmptyRecord(t *testing.T) {
	t.Parallel()
	copy, jj, issue := recoveryReplayFixture(t, map[string]string{"tracked.txt": "original tracked file\n"})
	before := commitOf(t, copy.ws.Dir, "@")
	kept := recoveryReplaySnapshot(t, copy.ws, before, func(dir string) {
		writeFiles(t, dir, map[string]string{"tracked.txt": "edit available only in the recovery commit\n"})
	})
	if err := copy.pinRecoveryCommit(kept); err != nil {
		t.Fatal(err)
	}
	writeFiles(t, jj.Name(), map[string]string{workspaceRecoveryPrefix + kept: ""})
	checkNotice := func(phase string) {
		t.Helper()
		notices, err := RecoveryNotices(copy.ws.Dir, issue)
		if err != nil || len(notices) != 1 || !strings.Contains(notices[0], "jj diff -r "+kept) {
			t.Errorf("%s cannot locate the pinned recovery commit %s: %q (%v)", phase, kept, notices, err)
		}
	}
	checkNotice("next launch")
	if err := copy.saveRecoveryNotice(jj, kept); err != nil {
		t.Fatal(err)
	}
	checkNotice("repeated notice save")
}

func TestRestoreEditsPreservesOldJournalEditorSave(t *testing.T) {
	t.Parallel()
	copy, jj, issue := recoveryReplayFixture(t, map[string]string{"tracked.txt": "original tracked file\n"})
	before := commitOf(t, copy.ws.Dir, "@")
	kept := recoveryReplaySnapshot(t, copy.ws, before, func(dir string) {
		if err := os.Remove(filepath.Join(dir, "tracked.txt")); err != nil {
			t.Fatal(err)
		}
		writeFiles(t, dir, map[string]string{"added.txt": "published by the old writer\n"})
	})
	pending := pendingStaleUpdate{nonce: "ABCDEFGHIJKLMNOPQRSTUVWXYZ"}
	replay := filepath.Join(jj.Name(), replayWorkspaceRecovery+pending.nonce+"-"+before+"-"+kept)
	operation, err := copy.checkoutOperation()
	if err != nil {
		t.Fatal(err)
	}
	preimage, err := replayPathIdentity(copy.ws.Dir, "tracked.txt")
	if err != nil || preimage == "" {
		t.Fatalf("read the pre-rename identity: %q (%v)", preimage, err)
	}
	manifest := fmt.Sprintf(`{"Operation":%q,"Files":[{"Path":"YWRkZWQudHh0","Preimage":"","Remove":false},{"Path":"dHJhY2tlZC50eHQ=","Preimage":%q,"Remove":true}]}`, operation, preimage)
	writeFiles(t, replay, map[string]string{"replay.json": manifest, "tree/added.txt": "published by the old writer\n"})
	if err := os.Mkdir(filepath.Join(replay, "removed"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(filepath.Join(replay, "tree", "added.txt"), filepath.Join(copy.ws.Dir, "added.txt")); err != nil {
		t.Fatal(err)
	}
	const later = "editor save after the old preimage check\n"
	saveRecoveryEditorFile(t, copy.ws.Dir, "tracked.txt", later)
	archived := filepath.Join(replay, "removed", "1")
	if err := os.Rename(filepath.Join(copy.ws.Dir, "tracked.txt"), archived); err != nil {
		t.Fatal(err)
	}
	if err := copy.restoreEdits(jj, pending, before, kept); err != nil {
		t.Fatalf("reopen the old journal and continue the workspace: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(replay, "tree", "added.txt")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("ordinary old hard-link publication did not finish: %v", err)
	}
	if got, err := os.ReadFile(archived); err != nil || string(got) != later {
		t.Fatalf("the old removal archive before cleanup has %q (%v)", got, err)
	}
	if err := clearPendingStaleUpdate(jj, pending); err != nil {
		t.Fatalf("finish old journal cleanup: %v", err)
	}
	if got, err := os.ReadFile(archived); err != nil || string(got) != later {
		t.Fatalf("cleanup deleted the only copy of the editor save in the old removal archive: %q (%v)", got, err)
	}
	notices, err := RecoveryNotices(copy.ws.Dir, issue)
	if err != nil || !strings.Contains(strings.Join(notices, "\n"), replay) {
		t.Errorf("the next role has no notice locating %s: %q (%v)", replay, notices, err)
	}
}

func TestRetryDiffFailurePreservesDisplacedEditorSave(t *testing.T) {
	t.Parallel()
	copy, jj, issue := recoveryReplayFixture(t, map[string]string{"tracked.txt": "original tracked file\n"})
	original, err := copy.checkoutOperation()
	if err != nil {
		t.Fatal(err)
	}
	runSetup(t, copy.ws.Dir, "jj", "new")
	before := commitOf(t, copy.ws.Dir, "@")
	const nonce = "ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	saveRecoveryEditorFile(t, copy.ws.Dir, "tracked.txt", "saved retry snapshot\n")
	runSetup(t, copy.ws.Dir, "jj", "--config=legion.recovery="+TOMLString(nonce+retrySnapshotSuffix), "status")
	kept := commitOf(t, copy.ws.Dir, "@")
	if before == kept {
		t.Fatal("the retry snapshot did not record a different commit")
	}
	pending := pendingStaleUpdate{operation: original, before: kept, nonce: nonce}
	if err := writeRecoveryFile(jj, pendingWorkspaceRecovery, original+"\n"+kept+"\n"+nonce+"\n"); err != nil {
		t.Fatal(err)
	}
	saveRecoveryEditorFile(t, copy.ws.Dir, "tracked.txt", "original tracked file\n")
	replay := stageRecoveryTestPatch(t, copy, jj, pending, before, kept)
	const first = "first editor save after staging\n"
	const second = "second editor save after displacement\n"
	saveRecoveryEditorFile(t, copy.ws.Dir, "tracked.txt", first)
	archived := filepath.Join(replay, "removed", "0")
	if err := copy.renameReplayNoReplace("tracked.txt", filepath.Join(".jj", filepath.Base(replay), "removed", "0")); err != nil {
		t.Fatal(err)
	}
	saveRecoveryEditorFile(t, copy.ws.Dir, "tracked.txt", second)
	failedDiff := false
	run := answeringRunner{Runner: copy.run, answer: func(command Command) (Result, bool) {
		baseIndex := slices.Index(command.Argv, before)
		if command.Argv[0] != "git" || !slices.Contains(command.Argv, "--binary") || !slices.Contains(command.Argv, kept) || baseIndex < 0 {
			return Result{}, false
		}
		command.Argv = slices.Clone(command.Argv)
		command.Argv[baseIndex] = "refs/heads/nonexistent-retry-base"
		result, err := copy.run.Run(t.Context(), command)
		if err != nil || result.ExitCode == 0 || !strings.Contains(result.Stderr, "nonexistent-retry-base") {
			t.Fatalf("the retry diff did not fail on a missing Git revision: %+v (%v)", result, err)
		}
		failedDiff = true
		return result, true
	}}
	if err := updateRetainedWorkspace(t.Context(), run, copy.ws, StepsOf(nil)); err != nil {
		t.Fatalf("continue the existing workspace after the retry diff fails: %v", err)
	}
	if !failedDiff {
		t.Fatal("no Git diff failed on the retry")
	}
	if _, err := os.Lstat(filepath.Join(jj.Name(), pendingWorkspaceRecovery)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the completed retry still has a pending marker: %v", err)
	}
	if got := commitOf(t, copy.ws.Dir, "@"); got != kept {
		t.Errorf("the retry moved the workspace from %s to %s", kept, got)
	}
	if got, err := os.ReadFile(filepath.Join(copy.ws.Dir, "tracked.txt")); err != nil || string(got) != second {
		t.Errorf("the later live save changed: %q (%v)", got, err)
	}
	if got, err := os.ReadFile(archived); err != nil || string(got) != first {
		t.Fatalf("retry cleanup deleted the first editor save after Git diff failed: %q (%v)", got, err)
	}
	notices, err := RecoveryNotices(copy.ws.Dir, issue)
	if err != nil || !strings.Contains(strings.Join(notices, "\n"), replay) {
		t.Errorf("the next role has no notice locating %s: %q (%v)", replay, notices, err)
	}
}

func TestRestoreEditsPublishesBesideLateSymlinkAncestor(t *testing.T) {
	t.Parallel()
	copy, jj, issue := recoveryReplayFixture(t, map[string]string{"target/blocked.txt": "original target contents\n"})
	before := commitOf(t, copy.ws.Dir, "@")
	const blocked = "recovered blocked content\n"
	const safe = "independent safe content\n"
	kept := recoveryReplaySnapshot(t, copy.ws, before, func(dir string) {
		writeFiles(t, dir, map[string]string{"a/blocked.txt": blocked, "a/new-parent/blocked.txt": blocked, "z-safe.txt": safe})
	})
	pending := pendingStaleUpdate{nonce: "ABCDEFGHIJKLMNOPQRSTUVWXYZ"}
	replay := stageRecoveryTestPatch(t, copy, jj, pending, before, kept)
	if got, err := os.ReadFile(filepath.Join(replay, "tree", "a", "blocked.txt")); err != nil || string(got) != blocked {
		t.Fatalf("the blocked file was not staged before the symlink: %q (%v)", got, err)
	}
	if err := os.Symlink("target", filepath.Join(copy.ws.Dir, "a")); err != nil {
		t.Fatal(err)
	}
	err := copy.restoreEdits(jj, pending, before, kept)
	if got, readErr := os.ReadFile(filepath.Join(copy.ws.Dir, "z-safe.txt")); readErr != nil || string(got) != safe {
		t.Fatalf("the late symlink stopped publication of independent z-safe.txt: %q (%v), replay: %v", got, readErr, err)
	}
	if err != nil {
		t.Fatalf("the late symlink prevented workspace continuation: %v", err)
	}
	if link, err := os.Readlink(filepath.Join(copy.ws.Dir, "a")); err != nil || link != "target" {
		t.Errorf("the late symlink changed: %q (%v)", link, err)
	}
	if got, err := os.ReadFile(filepath.Join(copy.ws.Dir, "target", "blocked.txt")); err != nil || string(got) != "original target contents\n" {
		t.Errorf("the symlink target changed: %q (%v)", got, err)
	}
	if _, err := os.Lstat(filepath.Join(copy.ws.Dir, "target", "new-parent")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("publication made a directory through the symlink: %v", err)
	}
	if err := clearPendingStaleUpdate(jj, pending); err != nil {
		t.Fatalf("cleanup after the late symlink: %v", err)
	}
	notices, err := RecoveryNotices(copy.ws.Dir, issue)
	if err != nil || !strings.Contains(strings.Join(notices, "\n"), kept) {
		t.Errorf("the next role has no notice locating snapshot %s: %q (%v)", kept, notices, err)
	}
	ref := "refs/legion/workspace-recovery/" + kept
	if got := runSetup(t, copy.ws.Clone, "git", "show", ref+":a/blocked.txt"); got != blocked {
		t.Errorf("the recovery ref lost the blocked bytes: %q", got)
	}
}

func recoveryReplayFixture(t *testing.T, files map[string]string) (staleWorkspace, *os.File, string) {
	t.Helper()
	run, req := newLocalRunner(t), provisionRequest(t)
	run.tools["jj"] = fileTransportWrapper(t, t.TempDir(), "jj", fixturegit.PinnedJJ(t))
	ws, err := Provision(t.Context(), run, req)
	if err != nil {
		t.Fatal(err)
	}
	writeFiles(t, ws.Dir, files)
	runSetup(t, ws.Dir, "jj", "commit", "-m", "record the replay preimages")
	jj, err := openJJ(ws.Dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { jj.Close() })
	return staleWorkspace{t.Context(), run, ws}, jj, req.Issue
}

func recoveryReplaySnapshot(t *testing.T, ws Workspace, before string, edit func(string)) string {
	t.Helper()
	snapshot := filepath.Join(t.TempDir(), "recovery-snapshot")
	runSetup(t, ws.Dir, "jj", "workspace", "add", "--name", "recovery-snapshot", "-r", before, snapshot)
	edit(snapshot)
	runSetup(t, snapshot, "jj", "commit", "-m", "snapshot unpublished edits")
	return commitOf(t, snapshot, "@-")
}

func stageRecoveryTestPatch(t *testing.T, copy staleWorkspace, jj *os.File, pending pendingStaleUpdate, before, kept string) string {
	t.Helper()
	name := replayWorkspaceRecovery + pending.nonce + "-" + before + "-" + kept
	operation, err := copy.checkoutOperation()
	if err != nil {
		t.Fatal(err)
	}
	body, err := copy.replayDiff(before, kept, nil)
	if err != nil || body == "" {
		t.Fatalf("read the recovery patch: %q (%v)", body, err)
	}
	root, err := os.OpenRoot(copy.ws.Dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := copy.stageReplay(root, jj, pending, name, operation, before, kept, body, nil); err != nil {
		t.Fatalf("stage the recovery journal: %v", err)
	}
	return filepath.Join(jj.Name(), name)
}

func saveRecoveryEditorFile(t *testing.T, dir, path, body string) {
	t.Helper()
	file, err := os.CreateTemp(dir, "editor-save-")
	if err != nil {
		t.Fatal(err)
	}
	_, writeErr := file.WriteString(body)
	if err := errors.Join(writeErr, file.Sync(), file.Close()); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(file.Name(), filepath.Join(dir, path)); err != nil {
		t.Fatal(err)
	}
}

func TestRecoveryNoticesFindsArchiveAfterInterruptedMarkerWrite(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name           string
		body           func(string) string
		pendingCleared bool
	}{
		{name: "empty", body: func(string) string { return "" }},
		{name: "partial", body: func(name string) string { return name[:len(name)/2] }},
		{name: "empty after an earlier retry cleared pending", body: func(string) string { return "" }, pendingCleared: true},
		{name: "complete", body: func(name string) string { return name + "\n" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			copy, jj, issue := recoveryReplayFixture(t, map[string]string{"tracked.txt": "original tracked file\n"})
			before := commitOf(t, copy.ws.Dir, "@")
			kept := recoveryReplaySnapshot(t, copy.ws, before, func(dir string) {
				writeFiles(t, dir, map[string]string{"tracked.txt": "saved recovery snapshot\n"})
			})
			operation, err := copy.checkoutOperation()
			if err != nil {
				t.Fatal(err)
			}
			pending := pendingStaleUpdate{operation: operation, before: before, nonce: "ABCDEFGHIJKLMNOPQRSTUVWXYZ"}
			if !tc.pendingCleared {
				body := pending.operation + "\n" + pending.before + "\n" + pending.nonce + "\n"
				if err := writeRecoveryFile(jj, pendingWorkspaceRecovery, body); err != nil {
					t.Fatal(err)
				}
			}
			replay := stageRecoveryTestPatch(t, copy, jj, pending, before, kept)
			journal := filepath.Base(replay)
			archived := filepath.Join(replay, "removed", "0")
			const first = "first editor save, available only in the archive\n"
			const second = "second editor save, at the live path\n"
			live := filepath.Join(copy.ws.Dir, "tracked.txt")
			saveRecoveryEditorFile(t, copy.ws.Dir, "tracked.txt", first)
			if err := os.Rename(live, archived); err != nil {
				t.Fatal(err)
			}
			saveRecoveryEditorFile(t, copy.ws.Dir, "tracked.txt", second)
			if err := syncReplayTree(replay); err != nil {
				t.Fatal(err)
			}
			marker := workspaceArchivePrefix + strings.TrimPrefix(journal, replayWorkspaceRecovery)
			if err := writeRecoveryFile(jj, marker, tc.body(journal)); err != nil {
				t.Fatal(err)
			}
			if err := updateRetainedWorkspace(t.Context(), copy.run, copy.ws, StepsOf(nil)); err != nil {
				t.Fatalf("retry refused the existing workspace: %v", err)
			}
			if actual := commitOf(t, copy.ws.Dir, "@"); actual != before {
				t.Errorf("retry moved the checkout from %s to %s", before, actual)
			}
			if _, err := os.Lstat(filepath.Join(jj.Name(), pendingWorkspaceRecovery)); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("recovery left a pending marker: %v", err)
			}
			for path, want := range map[string]string{live: second, archived: first} {
				if got, err := os.ReadFile(path); err != nil || string(got) != want {
					t.Errorf("%s contains %q (%v), want %q", path, got, err, want)
				}
			}
			notices, err := RecoveryNotices(copy.ws.Dir, issue)
			if err != nil || len(notices) != 1 || !strings.Contains(notices[0], filepath.Dir(archived)) {
				t.Errorf("the next role cannot locate the surviving editor save in %s: %q (%v)", archived, notices, err)
			}
		})
	}
}

func mergedTaskFixture(t *testing.T, run *recordingRunner, req Request, pin string) (working Workspace, writer, first, second, before string) {
	t.Helper()
	working, err := Provision(t.Context(), run, req)
	if err != nil {
		t.Fatal(err)
	}
	writeFiles(t, working.Dir, map[string]string{"first.txt": "first parent\n"})
	runSetup(t, working.Dir, pin, "commit", "-m", "first parent")
	first = commitOf(t, working.Dir, "@-")
	writer = filepath.Join(t.TempDir(), "second-parent")
	runSetup(t, working.Dir, pin, "workspace", "add", "--name", "second-parent", "-r", "main@origin", writer)
	writeFiles(t, writer, map[string]string{"second.txt": "second parent\n"})
	runSetup(t, writer, pin, "commit", "-m", "second parent")
	second = commitOf(t, writer, "@-")
	runSetup(t, working.Dir, pin, "new", first, second)
	writeFiles(t, working.Dir, map[string]string{"original.txt": "original task work\n"})
	runSetup(t, working.Dir, pin, "status")
	return working, writer, first, second, commitOf(t, working.Dir, "@")
}

func workspaceParents(t *testing.T, dir, pin string) []string {
	t.Helper()
	return strings.Fields(runSetup(t, dir, pin, "--ignore-working-copy", "log", "--no-graph", "-r", "@", "-T", `parents.map(|p| p.commit_id()).join(" ")`))
}

func TestProvisionRestoresTheMergeOfACollectedOperation(t *testing.T) {
	t.Parallel()
	run, req := newLocalRunner(t), provisionRequest(t)
	pin := fixturegit.PinnedJJ(t)
	run.tools["jj"] = fileTransportWrapper(t, t.TempDir(), "jj", pin)
	working, writer, first, second, before := mergedTaskFixture(t, run, req, pin)
	runSetup(t, writer, pin, "describe", "-r", second, "-m", "rewritten second parent")
	runSetup(t, writer, pin, "op", "abandon", "..@-")
	runSetup(t, writer, pin, "util", "gc", "--expire=now")
	probe := exec.CommandContext(t.Context(), pin, "--color=never", "status")
	probe.Dir, probe.Env = working.Dir, setupEnvironment()
	if out, err := probe.CombinedOutput(); err == nil || !strings.Contains(string(out), "Could not read working copy's operation") {
		t.Fatalf("the fixture must have a collected working-copy operation, got %s (%v)", out, err)
	}
	if kind := strings.TrimSpace(runSetup(t, working.Clone, "git", "cat-file", "-t", before)); kind != "commit" {
		t.Fatalf("the fixture's merge %s is no longer readable through Git: %q", before, kind)
	}
	edits := map[string]string{"original.txt": "edited after the operation was collected\n", "added.txt": "added after the operation was collected\n"}
	writeFiles(t, working.Dir, edits)
	if _, err := Provision(t.Context(), run, req); err != nil {
		t.Fatalf("provision the copy of the collected operation: %v", err)
	}
	if got := commitOf(t, working.Dir, "@"); got != before {
		t.Errorf("the copy reopened at %s, want the recorded merge %s", got, before)
	}
	if parents := workspaceParents(t, working.Dir, pin); len(parents) != 2 || parents[0] != first || parents[1] != second {
		t.Errorf("the reopened parents are %q, want %s and %s", parents, first, second)
	}
	for path, want := range edits {
		if body, err := os.ReadFile(filepath.Join(working.Dir, path)); err != nil || string(body) != want {
			t.Errorf("%s after reopening = %q (%v), want %q", path, body, err, want)
		}
	}
	if notices, err := RecoveryNotices(working.Dir, req.Issue); err != nil || len(notices) != 0 {
		t.Errorf("the restored merge reports %q (%v), want the edits on disk alone", notices, err)
	}
	if status := runSetup(t, working.Dir, pin, "status"); !strings.Contains(status, "A added.txt") {
		t.Errorf("the next ordinary status reported %q", status)
	}
}

func TestProvisionReopensACopyBesideTheOperationLog(t *testing.T) {
	t.Parallel()
	run, req := newLocalRunner(t), provisionRequest(t)
	pin := fixturegit.PinnedJJ(t)
	run.tools["jj"] = fileTransportWrapper(t, t.TempDir(), "jj", pin)
	working, writer, first, second, before := mergedTaskFixture(t, run, req, pin)
	runSetup(t, working.Dir, pin, "bookmark", "create", "shared", "-r", first)
	runSetup(t, writer, pin, "describe", "-r", second, "-m", "rewritten second parent")
	runSetup(t, writer, pin, "bookmark", "set", "shared", "-r", second, "--allow-backwards")
	runSetup(t, writer, pin, "op", "abandon", "..@-")
	shared := commitOf(t, working.Dir, "shared")
	if shared != second {
		t.Fatalf("the shared bookmark is at %s, want the sibling's target %s", shared, second)
	}
	copy := staleWorkspace{t.Context(), run, working}
	recorded, err := copy.checkoutOperation()
	if err != nil {
		t.Fatal(err)
	}
	ops, err := copy.read("op", "log", "--no-graph", "-T", `id ++ "\n"`)
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(strings.Fields(ops), recorded) {
		t.Fatalf("the fixture must leave the recorded operation %s outside the operation log", recorded)
	}
	if got, err := copy.commitAt(recorded); err != nil || got != before {
		t.Fatalf("the recorded operation must stay readable at %s, got %s (%v)", before, got, err)
	}
	edits := map[string]string{"original.txt": "edited beside the operation log\n", "added.txt": "added beside the operation log\n"}
	writeFiles(t, working.Dir, edits)
	if _, err := Provision(t.Context(), run, req); err != nil {
		t.Fatalf("provision the copy beside the operation log: %v", err)
	}
	if parents := workspaceParents(t, working.Dir, pin); len(parents) != 2 || parents[0] != first || parents[1] != second {
		t.Errorf("the reopened parents are %q, want the retained %s and %s", parents, first, second)
	}
	if got := commitOf(t, working.Dir, "shared"); got != shared {
		t.Errorf("recovery moved the shared bookmark from %s to %s", shared, got)
	}
	for path, want := range edits {
		if body, err := os.ReadFile(filepath.Join(working.Dir, path)); err != nil || string(body) != want {
			t.Errorf("%s after reopening = %q (%v), want %q", path, body, err, want)
		}
	}
	if body, err := os.ReadFile(filepath.Join(working.Dir, "first.txt")); err != nil || string(body) != "first parent\n" {
		t.Errorf("first.txt after reopening = %q (%v)", body, err)
	}
	status := exec.CommandContext(t.Context(), pin, "--color=never", "status")
	status.Dir, status.Env = working.Dir, setupEnvironment()
	if out, err := status.CombinedOutput(); err != nil || !strings.Contains(string(out), "A added.txt") {
		t.Errorf("the next ordinary status reported %s (%v)", out, err)
	}
}

func TestProvisionKeepsAWriteThatRacesTheNativeCheckout(t *testing.T) {
	t.Parallel()
	run, req := newLocalRunner(t), provisionRequest(t)
	pin := fixturegit.PinnedJJ(t)
	run.tools["jj"] = fileTransportWrapper(t, t.TempDir(), "jj", pin)
	working, err := Provision(t.Context(), run, req)
	if err != nil {
		t.Fatal(err)
	}
	writeFiles(t, working.Dir, map[string]string{"tracked.txt": "the original parent\n"})
	writer := parentWriter(t, working)
	rewriteWorkspaceParent(t, writer)
	const saved = "the edit the snapshot recorded\n"
	const late = "the write that raced the checkout\n"
	writeFiles(t, working.Dir, map[string]string{"tracked.txt": saved})
	racing := answeringRunner{Runner: run, answer: func(command Command) (Result, bool) {
		if !commandWith(command.Argv, "jj", "workspace", "update-stale") {
			return Result{}, false
		}
		command.Argv = append(slices.Clone(command.Argv), signingWriter(t, working.Dir, "tracked.txt", late)...)
		result, err := run.Run(t.Context(), command)
		if err != nil {
			t.Fatalf("run the native checkout beside the racing write: %+v (%v)", result, err)
		}
		return result, true
	}}
	if _, err := Provision(t.Context(), racing, req); err != nil {
		t.Fatalf("provision beside the racing write: %v", err)
	}
	if body, err := os.ReadFile(filepath.Join(working.Dir, "tracked.txt")); err != nil || string(body) != saved {
		t.Errorf("tracked.txt after recovery = %q (%v), want the recorded edit %q", body, err, saved)
	}
	notices, err := RecoveryNotices(working.Dir, req.Issue)
	if err != nil || len(notices) != 1 || !strings.Contains(notices[0], "retained an archive at") {
		t.Fatalf("the racing write has no archive notice: %q (%v)", notices, err)
	}
	archive := archivedRecoveryPath(t, notices[0])
	entries, err := os.ReadDir(archive)
	if err != nil || len(entries) != 1 {
		t.Fatalf("the archive %s holds %d entries (%v), want the racing write alone", archive, len(entries), err)
	}
	if body, err := os.ReadFile(filepath.Join(archive, entries[0].Name())); err != nil || string(body) != late {
		t.Errorf("the archived racing write = %q (%v), want %q", body, err, late)
	}
}

func TestProvisionSettlesACheckoutWitnessLeftByACrash(t *testing.T) {
	t.Parallel()
	run, req := newLocalRunner(t), provisionRequest(t)
	working, err := Provision(t.Context(), run, req)
	if err != nil {
		t.Fatal(err)
	}
	writeFiles(t, working.Dir, map[string]string{"tracked.txt": "before the checkout\n"})
	jj, err := openJJ(working.Dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer jj.Close()
	copy := staleWorkspace{t.Context(), run, working}
	witness, err := copy.witnessCheckout(jj, "")
	if err != nil {
		t.Fatal(err)
	}
	const late = "written while the interrupted checkout ran\n"
	if err := os.WriteFile(filepath.Join(working.Dir, "tracked.txt"), []byte(late), 0o644); err != nil {
		t.Fatal(err)
	}
	saveRecoveryEditorFile(t, working.Dir, "tracked.txt", "the file the checkout wrote\n")
	if err := unix.Close(witness.fd); err != nil {
		t.Fatal(err)
	}
	if err := updateRetainedWorkspace(t.Context(), run, working, StepsOf(nil)); err != nil {
		t.Fatalf("provision after the interrupted checkout: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(jj.Name(), witness.name)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the settled witness %s remains: %v", witness.name, err)
	}
	notices, err := RecoveryNotices(working.Dir, req.Issue)
	if err != nil || len(notices) != 1 {
		t.Fatalf("the interrupted checkout's racing write has no notice: %q (%v)", notices, err)
	}
	archive := archivedRecoveryPath(t, notices[0])
	if body, err := os.ReadFile(filepath.Join(archive, "0")); err != nil || string(body) != late {
		t.Errorf("the archived racing write = %q (%v), want %q", body, err, late)
	}
}

func archivedRecoveryPath(t *testing.T, notice string) string {
	t.Helper()
	_, quoted, found := strings.Cut(notice, `retained an archive at "`)
	path, _, closed := strings.Cut(quoted, `"`)
	if !found || !closed {
		t.Fatalf("the archive notice names no path: %q", notice)
	}
	return path
}

func signingWriter(t *testing.T, dir, path, body string) []string {
	t.Helper()
	home := t.TempDir()
	program := filepath.Join(home, "racing-signer")
	script := "#!/bin/sh\ncat >/dev/null\nif [ ! -e " + shellprefix.Literal(filepath.Join(home, "written")) + " ]; then\n" +
		": > " + shellprefix.Literal(filepath.Join(home, "written")) + "\n" +
		"printf %s " + shellprefix.Literal(body) + " > " + shellprefix.Literal(filepath.Join(dir, path)) + "\nfi\n" +
		"printf -- '-----BEGIN PGP SIGNATURE-----\\nZmFrZQ==\\n-----END PGP SIGNATURE-----\\n'\n"
	if err := execfile.Write(program, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return []string{
		`--config=signing.behavior="force"`,
		`--config=signing.backend="gpg"`,
		"--config=signing.backends.gpg.program=" + TOMLString(program),
	}
}
