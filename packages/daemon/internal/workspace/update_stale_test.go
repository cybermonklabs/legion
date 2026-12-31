package workspace

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/procgroup"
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
		for _, state := range []string{"fresh", "same tree", "stale", "overlapping stale", "snapshotted overlap"} {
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
				stale := state != "fresh"
				if state != "fresh" {
					writer := filepath.Join(t.TempDir(), "writer")
					parent := commitOf(t, copy.Dir, "@-")
					runSetup(t, copy.Dir, "jj", "workspace", "add", "--name", "parent-writer", "-r", parent, writer)
					runSetup(t, writer, "jj", "edit", parent)
					if state != "same tree" {
						writeFiles(t, writer, map[string]string{"parent.txt": "changed upstream\n"})
					}
					if overlap {
						writeFiles(t, writer, map[string]string{"tracked.txt": "changed upstream\n"})
					}
					runSetup(t, writer, "jj", "describe", "-m", "rewritten parent")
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
					if len(revisions) != 1 {
						t.Fatalf("retained commits = %q, want the one recovery commit", revisions)
					}
					recovered := revisions[0]
					if snapshotted && recovered != previous {
						t.Errorf("the retained commit is %s, want the existing snapshot %s", recovered, previous)
					}
					if notices, err := RecoveryNotices(copy.Dir, req.Issue); err != nil || len(notices) != 0 {
						t.Errorf("the edits stayed on disk, but the next role would see %q (%v)", notices, err)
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

func TestProvisionFinishesAnInterruptedStaleUpdate(t *testing.T) {
	t.Parallel()
	for _, cut := range []struct {
		name                                string
		integrated, afterEdit, afterPublish bool
	}{
		{name: "integrated=false"},
		{name: "integrated=true", integrated: true},
		{name: "after-snapshot-publish"},
		{name: "after-edit", integrated: true, afterEdit: true},
		{name: "after-edit-publish", integrated: true, afterEdit: true, afterPublish: true},
		{name: "after-edit-next-snapshot", integrated: true, afterEdit: true},
	} {
		t.Run(cut.name, func(t *testing.T) {
			t.Parallel()
			run, req := newLocalRunner(t), provisionRequest(t)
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
			writeFiles(t, writer, map[string]string{"tracked.txt": "new parent\n"})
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
			if cut.name == "after-snapshot-publish" {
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
			if cut.name == "after-snapshot-publish" {
				writeFiles(t, working.Dir, priorCheckout)
				t.Logf("published snapshot %s from %s with the original checkout metadata restored", kept, previous)
			}
			if err := os.WriteFile(filepath.Join(heads, head), nil, 0o644); err != nil {
				t.Fatal(err)
			}
			if cut.integrated {
				runSetup(t, working.Dir, "jj", "--ignore-working-copy", "op", "log", "--no-graph", "--limit=1", "-T", "id")
			}
			if cut.afterEdit {
				const stopped = "provisioning stopped after reopening the retained commit"
				interrupted := answeringRunner{Runner: run, answer: func(command Command) (Result, bool) {
					if !commandWith(command.Argv, "jj", "edit") {
						return Result{}, false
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
					t.Fatalf("the first provision should stop after the real checkout: %v", err)
				}
			}
			wantTracked := "unrecorded local edit\n"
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
			if actual := commitOf(t, working.Dir, "@"); actual != kept {
				t.Errorf("the recovered working copy is at %s, want the retained commit %s", actual, kept)
			}
			if got, err := os.ReadFile(filepath.Join(working.Dir, "tracked.txt")); err != nil || string(got) != wantTracked {
				t.Errorf("recovered tracked.txt on disk = %q (%v)", got, err)
			}
			if got, err := os.ReadFile(filepath.Join(working.Dir, "new.txt")); err != nil || string(got) != "unrecorded added file\n" {
				t.Errorf("recovered new.txt on disk = %q (%v)", got, err)
			}
			if notices, err := RecoveryNotices(working.Dir, req.Issue); err != nil || len(notices) != 0 {
				t.Errorf("the resumed copy has its edits on disk but reports %q (%v)", notices, err)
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
