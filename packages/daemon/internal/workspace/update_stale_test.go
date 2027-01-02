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
	"syscall"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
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

func TestIssueProvisionRefetchesMissingObjectsAfterARepairRefusal(t *testing.T) {
	t.Parallel()
	run, req := newLocalRunner(t), provisionRequest(t)
	var logged []string
	req.Log = func(line string) { logged = append(logged, line) }
	req.Source = ForIssuePod(staticToken(testInstallationToken), req.StateDir, "", "", newTestClock(), 0, procgroup.NoReaper, req.Log)
	working, err := Provision(t.Context(), run, req)
	if err != nil {
		t.Fatal(err)
	}
	writeFiles(t, working.Dir, map[string]string{"tracked.txt": "before\n"})
	rewriteWorkspaceParent(t, parentWriter(t, working))
	writeFiles(t, working.Dir, map[string]string{"tracked.txt": "private edit\n"})
	files := readRecoveredFiles(t, working.Dir)
	lost := loseACommitOfMain(t, run, working.Clone)
	latest := strings.TrimSpace(runSetup(t, run.remote, "git", "rev-parse", "refs/heads/main"))

	const refusal = "injected working-copy edit refusal"
	var edits int
	var fetches []bool
	blocked := answeringRunner{Runner: run, answer: func(command Command) (Result, bool) {
		switch {
		case command.Argv[0] == "jj" && command.Dir == working.Dir &&
			slices.Contains(command.Argv, "--ignore-working-copy") && slices.Contains(command.Argv, "edit"):
			edits++
			return Result{ExitCode: 1, Stderr: refusal}, true
		case commandWith(command.Argv, "git") && slices.Contains(command.Argv, "fetch"):
			fetches = append(fetches, slices.Contains(command.Argv, "--refetch"))
		}
		return Result{}, false
	}}
	reopened, err := Provision(t.Context(), blocked, req)
	assertRecoveredFiles(t, working.Dir, files)
	if edits != 1 {
		t.Errorf("the working-copy edit was refused %d times, want once", edits)
	}
	if err != nil || reopened.Dir != working.Dir {
		t.Fatalf("the issue did not reopen after the repair refusal and missing object: %q (%v); fetches %v", reopened.Dir, err, fetches)
	}
	if !slices.Equal(fetches, []bool{false, true}) {
		t.Errorf("ordinary and whole-history fetches = %v, want one of each in that order", fetches)
	}
	if got := commitOf(t, reopened.Clone, "main@origin"); got != latest {
		t.Errorf("main@origin = %s, want %s", got, latest)
	}
	if got := commitOf(t, reopened.Clone, byCommitID(lost)+" & ::main@origin"); got != lost {
		t.Errorf("the whole-history fetch recovered %q, want %s", got, lost)
	}
	if !slices.ContainsFunc(logged, func(line string) bool {
		return strings.HasPrefix(line, "the shared clone lacks an object; ") && strings.Contains(line, lost)
	}) {
		t.Errorf("the whole-history fetch did not log the missing object %s: %q", lost, logged)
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
		reopens   bool
	}{
		{
			name:      "the second try fails",
			answers:   []string{lacked, "Error: the second cause"},
			want:      []string{lacked, "the second try, with the clone up to date, failed", "Error: the second cause"},
			refetched: true,
			reopens:   true,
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
			reopens: true,
		},
		{
			name:    "control: a different Jujutsu refusal",
			answers: []string{"Error: sibling operation"},
			want:    []string{"Error: sibling operation"},
			reopens: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			run := newLocalRunner(t)
			req := provisionRequest(t)
			var logged []string
			req.Log = func(line string) { logged = append(logged, line) }
			req.Source = ForIssuePod(staticToken(testInstallationToken), t.TempDir(), "", "", newTestClock(), 0, procgroup.NoReaper, req.Log)
			working, err := Provision(t.Context(), run, req)
			if err != nil {
				t.Fatalf("first provision: %v", err)
			}
			var tries, fetches, refetches int
			reopened, err := Provision(t.Context(), answeringRunner{Runner: run, answer: func(command Command) (Result, bool) {
				switch {
				case slices.Contains(command.Argv, "debug") && slices.Contains(command.Argv, "working-copy") && tries < len(tc.answers):
					tries++
					return Result{ExitCode: 1, Stderr: tc.answers[tries-1]}, true
				case commandWith(command.Argv, "git") && slices.Contains(command.Argv, "fetch"):
					fetches++
					if slices.Contains(command.Argv, "--refetch") {
						refetches++
					}
					return Result{ExitCode: 128, Stderr: tc.fetch}, tc.fetch != ""
				}
				return Result{}, false
			}}, req)
			var said string
			if tc.reopens {
				if err != nil || reopened.Dir != working.Dir {
					t.Fatalf("the issue did not reopen after the repair failure: %q (%v)", reopened.Dir, err)
				}
				for _, line := range logged {
					if strings.Contains(line, "after a Jujutsu repair failed") {
						said = line
						break
					}
				}
			} else {
				if err == nil {
					t.Fatal("the second provision succeeded despite the clone fetch failure")
				}
				said = err.Error()
			}
			from := 0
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
			wantRefetches := 0
			if tc.refetched {
				wantRefetches = 1
			}
			if fetches != 1 || refetches != wantRefetches {
				t.Errorf("the provision attempted %d fetches, %d of them whole history, want one fetch and %d whole history", fetches, refetches, wantRefetches)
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

func TestAnExistingTaskLaunchesWhenItsMetadataEditFails(t *testing.T) {
	t.Parallel()
	run, req := newLocalRunner(t), provisionRequest(t)
	issue, err := Provision(t.Context(), run, req)
	if err != nil {
		t.Fatal(err)
	}
	const branch = "legion/WIDGETS-42.retain"
	revision := pushRemoteBranch(t, run.remote, branch, "task.txt")
	task, err := ProvisionTask(t.Context(), t.Context(), run, issue.Dir, branch, req.Log)
	if err != nil {
		t.Fatal(err)
	}
	rewriteWorkspaceParent(t, parentWriter(t, task))
	const edit, refusal = "local edit\n", "Error: cannot write Jujutsu metadata"
	writeFiles(t, task.Dir, map[string]string{"task.txt": edit})
	attempted := false
	blocked := answeringRunner{Runner: run, answer: func(command Command) (Result, bool) {
		if slices.Contains(command.Argv, "edit") && slices.Contains(command.Argv, "--ignore-working-copy") {
			attempted = true
			return Result{ExitCode: 1, Stderr: refusal}, true
		}
		return Result{}, false
	}}
	var logged []string
	opened, err := ProvisionTaskAt(t.Context(), blocked, issue, branch, revision, func(line string) {
		logged = append(logged, line)
	}, nil, ReviewOrigin{})
	if err != nil || opened.Dir != task.Dir {
		t.Fatalf("opening the existing task = %s (%v), want %s", opened.Dir, err, task.Dir)
	}
	if !attempted || !strings.Contains(strings.Join(logged, "\n"), refusal) {
		t.Errorf("the metadata refusal was not attempted and logged: %q", logged)
	}
	if body, err := os.ReadFile(filepath.Join(opened.Dir, "task.txt")); err != nil || string(body) != edit {
		t.Errorf("the opened copy holds %q (%v), want %q", body, err, edit)
	}
}

func TestProvisionRecoversAnExpiredWorkingCopyOperation(t *testing.T) {
	for _, cut := range []string{"no cut", "after native update", "after saving the join", "without restoring HEAD"} {
		t.Run(cut, func(t *testing.T) {
			t.Parallel()
			checkAnExpiredWorkingCopyOperation(t, cut)
		})
	}
}

func checkAnExpiredWorkingCopyOperation(t *testing.T, cut string) {
	t.Helper()
	run, req := newLocalRunner(t), provisionRequest(t)
	var logged []string
	req.Log = func(line string) { logged = append(logged, line) }
	working, err := Provision(t.Context(), run, req)
	if err != nil {
		t.Fatal(err)
	}
	writeFiles(t, working.Dir, map[string]string{"tracked.txt": "before\n"})
	writer := parentWriter(t, working)
	parent := commitOf(t, working.Dir, "@-")
	rewriteWorkspaceParent(t, writer)
	runSetup(t, writer, "jj", "op", "abandon", "..@-")
	keeper := staleWorkspace{t.Context(), run, working}
	if cut == "after saving the join" {
		recorded, err := keeper.checkoutOperation()
		if err != nil {
			t.Fatal(err)
		}
		writeFiles(t, working.Dir, map[string]string{"early.txt": "edited before interruption\n"})
		interruptRecoveryAfter(t, run, req, "before integrate")
		if got, err := keeper.readRecovery(copyRecoveryFile); err != nil || got != (copyRecovery{Operation: recorded}) {
			t.Fatalf("checkpoint before the join = %+v (%v), want operation %s alone", got, err, recorded)
		}
		runSetup(t, writer, "jj", "describe", "-m", "rewrite after the interruption")
		runSetup(t, writer, "jj", "op", "abandon", "..@-")
	}
	runSetup(t, writer, "jj", "util", "gc", "--expire=now")
	cmd := exec.CommandContext(t.Context(), "jj", "--color=never", "status")
	cmd.Dir, cmd.Env = working.Dir, setupEnvironment()
	if out, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(out), "Could not read working copy's operation") {
		t.Fatalf("the fixture must have an expired working-copy operation, got %s (%v)", out, err)
	}
	edits := map[string]string{"tracked.txt": "edited after expiry\n", "new.txt": "added after expiry\n"}
	writeFiles(t, working.Dir, edits)
	if cut == "after saving the join" {
		edits["early.txt"] = "edited before interruption\n"
	}
	file := filepath.Join(working.Dir, "tracked.txt")
	inode, err := os.Stat(file)
	if err != nil {
		t.Fatal(err)
	}
	if cut == "without restoring HEAD" {
		runSetup(t, working.Dir, "jj", "workspace", "update-stale")
		if got := commitOf(t, working.Dir, "@-"); got == parent {
			t.Fatal("the old update-stale behavior unexpectedly kept the original parent")
		}
		return
	}
	start := len(run.Calls())
	if cut == "after native update" {
		interruptRecoveryAfter(t, run, req, "update-stale")
	}
	if _, err := Provision(t.Context(), run, req); err != nil {
		t.Fatalf("provision the expired copy: %v", err)
	}
	if _, err := os.Stat(filepath.Join(working.Dir, ".jj", copyRecoveryFile)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the recovered working copy still has a checkpoint: %v", err)
	}
	if cut == "no cut" && !slices.ContainsFunc(run.Calls()[start:], func(call Command) bool {
		return commandWith(call.Argv, "jj", "workspace", "update-stale")
	}) {
		t.Fatal("provision did not run native recovery for the expired operation")
	}
	if got := commitOf(t, working.Dir, "@-"); got != parent {
		t.Errorf("the recovered parent is %s, want %s", got, parent)
	}
	if got := commitOf(t, working.Dir, "@"); !strings.Contains(strings.Join(logged, "\n"), " at commit "+got) {
		t.Errorf("the provision did not name the saved revision %s: %q", got, logged)
	}
	if current, err := os.Stat(file); err != nil || !os.SameFile(inode, current) {
		t.Errorf("the provision replaced %s: %v", file, err)
	}
	for path, want := range edits {
		body, err := os.ReadFile(filepath.Join(working.Dir, path))
		if err != nil || string(body) != want {
			t.Errorf("the recovered workspace holds %s as %q (%v), want %q", path, body, err, want)
		}
	}
}

func interruptRecoveryAfter(t *testing.T, run *recordingRunner, req Request, cut string) {
	t.Helper()
	child := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestHelperInterruptWorkspaceRecovery$", "-test.count=1")
	child.Env = append(os.Environ(), "LEGION_TEST_RECOVERY_CUT="+cut, "LEGION_TEST_RECOVERY_STATE="+req.StateDir,
		"LEGION_TEST_RECOVERY_REMOTE="+run.remote,
		"TEST_TOTAL_SHARDS=", "TEST_SHARD_INDEX=", "TEST_SHARD_STATUS_FILE=")
	out, err := child.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
		t.Fatalf("the provision process did not die after %s: %v\n%s", cut, err, out)
	}
}

func TestHelperInterruptWorkspaceRecovery(t *testing.T) {
	cut := os.Getenv("LEGION_TEST_RECOVERY_CUT")
	if cut == "" {
		t.Skip("the recovery parent test starts this process")
	}
	state := os.Getenv("LEGION_TEST_RECOVERY_STATE")
	run := &recordingRunner{t: t, remote: os.Getenv("LEGION_TEST_RECOVERY_REMOTE"), timeout: testTimeout, tools: testTools(t)}
	req := Request{
		StateDir: state, Repo: ghrepo.MustParse("acme/widgets"), Issue: "WIDGETS-42", DefaultBranch: "main",
		CredentialHelper: GitHubCredentialHelper, Source: FromGitHub(staticToken("test-installation-token"), state),
		Log: func(line string) { t.Log(line) },
	}
	probe := answeringRunner{Runner: run, answer: func(command Command) (Result, bool) {
		var match bool
		switch cut {
		case "before integrate":
			match = command.Argv[0] == "jj" && slices.Contains(command.Argv, "integrate")
		case "update-stale":
			match = commandWith(command.Argv, "jj", "workspace", cut)
		case "status", "squash", "edit":
			match = commandWith(command.Argv, "jj", cut)
		case "link HEAD":
			match = command.Argv[0] == "git" && slices.Contains(command.Argv, "--no-deref")
		default:
			match = slices.Contains(command.Argv, "--ignore-working-copy") && slices.Contains(command.Argv, cut)
		}
		if !match {
			return Result{}, false
		}
		if cut != "before integrate" {
			result, err := run.Run(t.Context(), command)
			if err != nil || result.ExitCode != 0 {
				t.Fatalf("run %q before interruption: %+v (%v)", command.Argv, result, err)
			}
		}
		if err := syscall.Kill(os.Getpid(), syscall.SIGKILL); err != nil {
			t.Fatal(err)
		}
		t.Fatal("the provision process survived SIGKILL")
		return Result{}, false
	}}
	_, err := Provision(t.Context(), probe, req)
	t.Fatalf("the provision did not reach %s: %v", cut, err)
}

func TestProvisionResumesJoiningAReadableAbandonedOperation(t *testing.T) {
	for _, cut := range []string{"integrate", "restore", "import", "without restore", "concurrent commit", "unanchored restore"} {
		t.Run(cut, func(t *testing.T) {
			t.Parallel()
			run, req := newLocalRunner(t), provisionRequest(t)
			working, err := Provision(t.Context(), run, req)
			if err != nil {
				t.Fatal(err)
			}
			writer := parentWriter(t, working)
			parent := commitOf(t, working.Dir, "@-")
			runSetup(t, working.Dir, "jj", "bookmark", "create", "legion/work", "legion/deleted", "-r", parent)
			runSetup(t, working.Dir, "jj", "status")
			copy := staleWorkspace{t.Context(), run, working}
			recorded, err := copy.checkoutOperation()
			if err != nil {
				t.Fatal(err)
			}
			before := commitOf(t, working.Dir, "@")
			rewriteWorkspaceParent(t, writer)
			runSetup(t, writer, "jj", "bookmark", "set", "legion/work", "-r", "@", "--allow-backwards")
			runSetup(t, writer, "jj", "bookmark", "delete", "legion/deleted")
			runSetup(t, writer, "jj", "op", "abandon", "..@-")
			newParent := commitOf(t, writer, "legion/work")
			if found := runSetup(t, writer, "jj", "op", "log", "--no-graph", "-T", `id ++ "\n"`); strings.Contains(found, recorded) {
				t.Fatal("the fixture kept the recorded operation in the log")
			}
			if cut == "without restore" {
				runSetup(t, working.Dir, "jj", "--ignore-working-copy", "op", "integrate", recorded)
				conflicts := runSetup(t, working.Dir, "jj", "--ignore-working-copy", "bookmark", "list", "-T", `if(conflict || name == "legion/deleted", name ++ "\n")`)
				if strings.TrimSpace(conflicts) == "" {
					t.Fatal("integrating without restoring showed neither a bookmark conflict nor the deleted bookmark")
				}
				return
			}
			writeFiles(t, working.Dir, map[string]string{"parent.txt": "local edit\n"})
			var other string
			runner := Runner(run)
			switch cut {
			case "concurrent commit", "unanchored restore":
				head := strings.TrimSpace(runSetup(t, writer, "jj", "--ignore-working-copy", "op", "log", "--limit=1", "--no-graph", "-T", "id"))
				runner = answeringRunner{Runner: run, answer: func(command Command) (Result, bool) {
					if slices.Contains(command.Argv, "integrate") && other == "" {
						runSetup(t, writer, "jj", "new")
						writeFiles(t, writer, map[string]string{"other.txt": "the other role's work\n"})
						runSetup(t, writer, "jj", "commit", "-m", "concurrent work")
						other = commitOf(t, writer, "@-")
						runSetup(t, writer, "jj", "bookmark", "create", "legion/other", "-r", byCommitID(other))
						if got := commitOf(t, writer, "legion/other"); got != other {
							t.Fatalf("the other role did not publish its commit %s, got %s", other, got)
						}
					}
					if cut != "unanchored restore" || !slices.Contains(command.Argv, "restore") {
						return Result{}, false
					}
					runSetup(t, working.Dir, "jj", "--ignore-working-copy", "op", "restore", head)
					return Result{}, true
				}}
			default:
				interruptRecoveryAfter(t, run, req, cut)
				if state, err := copy.readRecovery(copyRecoveryFile); err != nil || state != (copyRecovery{Operation: recorded}) {
					t.Fatalf("the killed join left checkpoint %+v (%v), want operation %s", state, err, recorded)
				}
				if at, err := copy.checkoutOperation(); err != nil || at != recorded {
					t.Fatalf("the killed join moved the copy to operation %s (%v), want %s", at, err, recorded)
				}
			}
			if _, err := Provision(t.Context(), runner, req); err != nil {
				t.Fatalf("reopen after %s: %v", cut, err)
			}
			if cut == "concurrent commit" || cut == "unanchored restore" {
				got := commitOf(t, working.Dir, "present(legion/other)")
				if other == "" || (cut == "concurrent commit" && got != other) || (cut == "unanchored restore" && got != "") {
					t.Fatalf("after %s, the concurrent bookmark points at %q, commit made was %q", cut, got, other)
				}
				if cut == "unanchored restore" {
					return
				}
			}
			if got := commitOf(t, working.Dir, "@"); got != before {
				t.Errorf("the reopened revision %s differs from %s", got, before)
			}
			if got := commitOf(t, working.Dir, "legion/work"); got != newParent {
				t.Errorf("the shared bookmark points at %q, want the single target %s", got, newParent)
			}
			if got := commitOf(t, working.Dir, "present(legion/deleted)"); got != "" {
				t.Errorf("the deleted bookmark came back at %s", got)
			}
			runSetup(t, working.Dir, "jj", "status")
			if body, err := os.ReadFile(filepath.Join(working.Dir, "parent.txt")); err != nil || string(body) != "local edit\n" {
				t.Errorf("the live edit is %q (%v)", body, err)
			}
		})
	}
}

func TestProvisionRecoversCollectedMerges(t *testing.T) {
	for _, row := range []struct {
		name, cut, scan string
	}{
		{name: "the kept merge"},
		{name: "after native recovery", cut: "update-stale"},
		{name: "after restoring HEAD", cut: "link HEAD"},
		{name: "after importing HEAD", cut: "status"},
		{name: "after squashing the dirty contents", cut: "squash"},
		{name: "after making the successor the working copy", cut: "edit"},
		{name: "a later merge remains in Git", scan: "find"},
		{name: "a later merge in a large object inventory", scan: "large"},
		{name: "the commit details exceed the stdout limit", scan: "overflow"},
		{name: "a conflicted later merge remains in Git", scan: "conflict"},
		{name: "a later merge was physically pruned", scan: "pruned"},
		{name: "a later merge with the scan omitted", scan: "omit"},
		{name: "more than one merge matches", scan: "ambiguous"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			run, req := newLocalRunner(t), provisionRequest(t)
			copy, err := Provision(t.Context(), run, req)
			if err != nil {
				t.Fatal(err)
			}
			writeFiles(t, copy.Dir, map[string]string{"tracked.txt": "base\n"})
			runSetup(t, copy.Dir, "jj", "commit", "-m", "base")
			base := commitOf(t, copy.Dir, "@-")
			writeFiles(t, copy.Dir, map[string]string{"left.txt": "left\n"})
			if row.scan == "conflict" {
				writeFiles(t, copy.Dir, map[string]string{"tracked.txt": "left version\n"})
			}
			runSetup(t, copy.Dir, "jj", "commit", "-m", "left")
			left := commitOf(t, copy.Dir, "@-")
			writer := filepath.Join(t.TempDir(), "writer")
			runSetup(t, copy.Dir, "jj", "workspace", "add", "--name", "writer", "-r", base, writer)
			writeFiles(t, writer, map[string]string{"right.txt": "right\n"})
			runSetup(t, writer, "jj", "commit", "-m", "right")
			right := commitOf(t, writer, "@-")
			runSetup(t, copy.Dir, "jj", "new", left, right)
			merge := commitOf(t, copy.Dir, "@")
			change := strings.TrimSpace(runSetup(t, copy.Dir, "jj", "--ignore-working-copy", "log", "--no-graph", "-r", "@", "-T", "change_id"))
			if _, err := Provision(t.Context(), run, req); err != nil {
				t.Fatal(err)
			}
			keeper := staleWorkspace{t.Context(), run, copy}
			ref, err := keeper.keepRef()
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.TrimSpace(runSetup(t, copy.Clone, "git", "rev-parse", ref)); got != merge {
				t.Fatalf("the private ref kept %q, want the original merge %s", got, merge)
			}
			const held = "refs/test/collect-merge"
			var duplicate string
			if row.scan != "" {
				writeFiles(t, writer, map[string]string{"later.txt": "later\n"})
				if row.scan == "conflict" {
					writeFiles(t, writer, map[string]string{"tracked.txt": "right version\n"})
				}
				runSetup(t, writer, "jj", "commit", "-m", "a new second parent")
				right = commitOf(t, writer, "@-")
				runSetup(t, copy.Dir, "jj", "new", left, right)
				merge = commitOf(t, copy.Dir, "@")
				change = strings.TrimSpace(runSetup(t, copy.Dir, "jj", "--ignore-working-copy", "log", "--no-graph", "-r", "@", "-T", "change_id"))
				if got := strings.TrimSpace(runSetup(t, copy.Dir, "git", "rev-parse", "HEAD")); got != left {
					t.Fatalf("the later merge must have Git HEAD %s, got %q", left, got)
				}
				runSetup(t, copy.Clone, "git", "update-ref", held, merge)
				if row.scan == "ambiguous" {
					tree := strings.TrimSpace(runSetup(t, copy.Clone, "git", "rev-parse", merge+"^{tree}"))
					early := []string{"GIT_AUTHOR_DATE=2000-01-01T00:00:00Z", "GIT_COMMITTER_DATE=2000-01-01T00:00:00Z"}
					duplicate = strings.TrimSpace(runSetupWith(t, copy.Clone, early, "git", "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid",
						"commit-tree", tree, "-p", left, "-p", base, "-m", "other merge with the same tree and first parent"))
					runSetup(t, copy.Clone, "git", "update-ref", held+"-duplicate", duplicate)
				}
			}
			recorded, err := keeper.checkoutOperation()
			if err != nil {
				t.Fatal(err)
			}
			runSetup(t, writer, "jj", "edit", left)
			rewriteWorkspaceParent(t, writer)
			runSetup(t, writer, "jj", "op", "abandon", "..@-")
			runSetup(t, writer, "jj", "util", "gc", "--expire=now")
			if _, err := keeper.commitAt(recorded); err == nil || !strings.Contains(err.Error(), "No operation ID matching") {
				t.Fatalf("fixture kept the supposedly collected operation %s: %v", recorded, err)
			}
			if row.scan != "" {
				if got := strings.TrimSpace(runSetup(t, copy.Clone, "git", "rev-parse", ref)); got == merge {
					t.Fatal("the private keep ref must not keep the later merge")
				}
				runSetup(t, copy.Clone, "git", "update-ref", "-d", held)
				if duplicate != "" {
					runSetup(t, copy.Clone, "git", "update-ref", "-d", held+"-duplicate")
				}
				for _, current := range strings.Fields(runSetup(t, copy.Clone, "git", "for-each-ref", "--points-at="+merge, "--format=%(refname)", "refs/jj")) {
					runSetup(t, copy.Clone, "git", "update-ref", "-d", current)
				}
				if row.scan == "pruned" {
					runSetup(t, copy.Clone, "git", "reflog", "expire", "--expire=now", "--expire-unreachable=now", "--all")
					runSetup(t, copy.Clone, "git", "gc", "--prune=now")
					if _, err := keeper.cloneGit("cat-file", "-e", merge); err == nil {
						t.Fatal("the fixture must prune the later merge's Git object")
					}
				} else {
					if _, err := keeper.cloneGit("cat-file", "-e", merge); err != nil {
						t.Fatalf("the fixture must retain the later merge's Git object: %v", err)
					}
					if reachable := strings.Fields(runSetup(t, copy.Clone, "git", "rev-list", "--all")); slices.Contains(reachable, merge) {
						t.Fatalf("the fixture must leave merge %s unreachable from Git refs", merge)
					}
				}
			}
			writeFiles(t, copy.Dir, map[string]string{"tracked.txt": "edited after expiry\n"})
			if err := os.Chmod(filepath.Join(copy.Dir, "tracked.txt"), 0o755); err != nil {
				t.Fatal(err)
			}
			files := readRecoveredFiles(t, copy.Dir)
			if row.cut != "" {
				interruptRecoveryAfter(t, run, req, row.cut)
			}
			var logged []string
			req.Log = func(line string) { logged = append(logged, line) }
			run.tools["sh"] = "/bin/sh"
			runner := answeringRunner{Runner: run, answer: func(command Command) (Result, bool) {
				inventory := slices.Contains(command.Argv, "--batch-all-objects")
				switch {
				case row.scan == "omit" && inventory:
					return Result{}, true
				case row.scan == "large" && inventory:
					command.Argv = append([]string{"sh", "-ec", `awk 'BEGIN { for (i = 0; i < 920000; i++) printf "blob %040d\n", i }'; exec "$@"`, "inventory", run.tools["git"]}, command.Argv[1:]...)
				case row.scan == "overflow" && slices.Contains(command.Argv, "--no-walk=unsorted"):
					command.stdoutLimit = 1
				default:
					return Result{}, false
				}
				result, err := run.Run(t.Context(), command)
				if err != nil {
					return Result{ExitCode: 1, Stderr: err.Error()}, true
				}
				return result, true
			}}
			if _, err := Provision(t.Context(), runner, req); err != nil {
				t.Fatalf("reopen the merge after collecting its operation: %v", err)
			}
			if row.scan == "overflow" && !strings.Contains(strings.Join(logged, "\n"), errCommandStdoutTooLarge.Error()) {
				t.Errorf("the provision did not report the exceeded stdout limit: %q", logged)
			}
			if got := commitOf(t, copy.Dir, "@"); !strings.Contains(strings.Join(logged, "\n"), " at commit "+got) {
				t.Errorf("the provision did not name the commit with the edit %s: %q", got, logged)
			}
			parents := strings.Fields(runSetup(t, copy.Dir, "jj", "--ignore-working-copy", "log", "--no-graph", "-r", "@", "-T", `parents.map(|p| p.commit_id()).join(" ")`))
			want := []string{left, right}
			foundMerge := row.scan == "" || row.scan == "find" || row.scan == "conflict" || row.scan == "large" || row.scan == "ambiguous"
			if !foundMerge {
				want = []string{left}
			}
			if !slices.Equal(parents, want) {
				t.Errorf("recovered parents %v, want %v", parents, want)
			}
			if foundMerge {
				if got := strings.TrimSpace(runSetup(t, copy.Dir, "jj", "--ignore-working-copy", "log", "--no-graph", "-r", "@", "-T", "change_id")); got != change {
					t.Errorf("the recovered merge has change ID %s, want %s", got, change)
				}
				if revisions := strings.Fields(runSetup(t, copy.Dir, "jj", "--ignore-working-copy", "evolog", "--no-graph", "-r", "@", "-T", `commit.commit_id() ++ "\n"`)); !slices.Contains(revisions, merge) {
					t.Errorf("the recovered merge's evolution %v lacks its original revision %s", revisions, merge)
				}
			}
			assertRecoveredFiles(t, copy.Dir, files)
			if row.scan == "ambiguous" {
				assertRetainedMergeCandidate(t, keeper, duplicate, merge, logged)
			}
		})
	}
}

type recoveredFile struct {
	info os.FileInfo
	body string
}

func readRecoveredFiles(t *testing.T, dir string) map[string]recoveredFile {
	t.Helper()
	files := map[string]recoveredFile{}
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path == dir {
			return nil
		}
		if path == filepath.Join(dir, ".jj") {
			return filepath.SkipDir
		}
		if entry.IsDir() || path == filepath.Join(dir, ".git") {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		body, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		files[path] = recoveredFile{info, string(body)}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func TestExistingProvisionProtectsUnrecordedWorkspaceEdits(t *testing.T) {
	for _, route := range []string{"issue", "legacy task", "native task"} {
		t.Run(route+"/same tree", func(t *testing.T) {
			t.Parallel()
			run, req := newLocalRunner(t), provisionRequest(t)
			ctx := t.Context()
			issue, err := Provision(ctx, run, req)
			if err != nil {
				t.Fatal(err)
			}
			copy := issue
			open := func() (Workspace, error) { return Provision(ctx, run, req) }
			switch route {
			case "legacy task":
				const branch = "legion/WIDGETS-42.retain"
				pushRemoteBranch(t, run.remote, branch, "task.txt")
				open = func() (Workspace, error) { return ProvisionTask(ctx, ctx, run, issue.Dir, branch, req.Log) }
			case "native task":
				head := commitOf(t, issue.Clone, "main@origin")
				name := NativeTaskWorktree(req.Issue, "same tree")
				open = func() (Workspace, error) {
					return ProvisionTaskAt(ctx, run, issue, name, head, req.Log, nil, ReviewOrigin{})
				}
			}
			if route != "issue" {
				if copy, err = open(); err != nil {
					t.Fatal(err)
				}
			}
			writer := parentWriter(t, copy)
			before := commitOf(t, copy.Dir, "@")
			runSetup(t, writer, "jj", "describe", "-r", byCommitID(before), "-m", "description from another workspace")
			described := commitOf(t, copy.Dir, "@")
			if described == before {
				t.Fatal("the fixture did not rewrite the copy's description")
			}
			writeFiles(t, copy.Dir, map[string]string{"local.txt": "dirty\n"})
			start := len(run.Calls())
			if _, err := open(); err != nil {
				t.Fatal(err)
			}
			for _, call := range run.Calls()[start:] {
				if commandWith(call.Argv, "jj", "workspace", "update-stale") ||
					(slices.Contains(call.Argv, "edit") || slices.Contains(call.Argv, "new")) && slices.Contains(call.Argv, "--ignore-working-copy") {
					t.Errorf("provision ran %q for a description-only rewrite", call.Argv)
				}
			}
			if got := commitOf(t, copy.Dir, "@"); got != described {
				t.Errorf("the reopen changed @ from %s to %s", described, got)
			}
			if body, err := os.ReadFile(filepath.Join(copy.Dir, "local.txt")); err != nil || string(body) != "dirty\n" {
				t.Errorf("the unsnapshotted file holds %q (%v)", body, err)
			}
		})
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

func TestProvisionReopensCollectedMergeCandidates(t *testing.T) {
	for _, name := range []string{"one match", "multiple matches"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			run, req := newLocalRunner(t), provisionRequest(t)
			pin := fixturegit.PinnedJJ(t)
			run.tools["jj"] = fileTransportWrapper(t, t.TempDir(), "jj", pin)
			working, writer, first, second, before := mergedTaskFixture(t, run, req, pin)
			copy := staleWorkspace{t.Context(), run, working}
			recorded, err := copy.checkoutOperation()
			if err != nil {
				t.Fatal(err)
			}
			if name == "one match" {
				runSetup(t, writer, pin, "edit", second)
				writeFiles(t, writer, map[string]string{"later.txt": "new in the other workspace\n"})
				runSetup(t, writer, pin, "describe", "-m", "rewritten second parent")
			} else {
				runSetup(t, writer, pin, "describe", "-r", second, "-m", "rewritten second parent")
			}
			rewritten := commitOf(t, working.Dir, "@")
			if name == "one match" {
				runSetup(t, working.Clone, "git", "update-ref", "refs/test/keep-original", before)
			}
			runSetup(t, writer, pin, "op", "abandon", "..@-")
			runSetup(t, writer, pin, "util", "gc", "--expire=now")
			if _, err := copy.commitAt(recorded); err == nil || !operationWasCollected(err, recorded) {
				t.Fatalf("the fixture must collect operation %s, got %v", recorded, err)
			}
			if rewritten == before {
				t.Fatal("rewriting the second parent did not create another merge")
			}
			originalTree := runSetup(t, working.Clone, "git", "rev-parse", before+"^{tree}")
			rewrittenTree := runSetup(t, working.Clone, "git", "rev-parse", rewritten+"^{tree}")
			if (originalTree == rewrittenTree) != (name == "multiple matches") {
				t.Fatalf("merge trees %q and %q do not give the expected case %q", originalTree, rewrittenTree, name)
			}
			for _, revision := range []string{before, rewritten} {
				if kind := strings.TrimSpace(runSetup(t, working.Clone, "git", "cat-file", "-t", revision)); kind != "commit" {
					t.Fatalf("merge %s after collection has type %q, want commit", revision, kind)
				}
			}
			wantParents, wantRevision := []string{first, second}, before
			var logged []string
			req.Log = func(line string) { logged = append(logged, line) }
			if name == "multiple matches" {
				if at, err := copy.read("log", "--no-graph", "-r", "present(@)", "-T", "commit_id"); err != nil || at != rewritten {
					t.Fatalf("current Jujutsu revision = %q (%v), want rewritten merge %s", at, err, rewritten)
				}
				wantParents = strings.Fields(runSetup(t, working.Clone, "git", "show", "--no-patch", "--format=%P", rewritten))
				if slices.Equal(wantParents, []string{first, second}) {
					t.Fatal("the later parents must differ")
				}
				wantRevision = rewritten
				writeFiles(t, working.Dir, map[string]string{
					"original.txt": "edited after the operation was collected\n",
					"added.txt":    "added after the operation was collected\n",
				})
			}
			files := readRecoveredFiles(t, working.Dir)
			if opened, err := Provision(t.Context(), run, req); err != nil || opened.Dir != working.Dir {
				t.Fatalf("open the collected merge = %q (%v), want %s", opened.Dir, err, working.Dir)
			}
			if parents := workspaceParents(t, working.Dir, pin); !slices.Equal(parents, wantParents) {
				t.Errorf("the reopened parents are %q, want %q", parents, wantParents)
			}
			assertRecoveredFiles(t, working.Dir, files)
			if name == "multiple matches" {
				if revisions := strings.Fields(runSetup(t, working.Dir, pin, "--ignore-working-copy", "evolog", "--no-graph", "-r", "@", "-T", `commit.commit_id() ++ "\n"`)); !slices.Contains(revisions, wantRevision) {
					t.Errorf("the recovered merge's evolution %v lacks the current revision %s", revisions, wantRevision)
				}
				assertRetainedMergeCandidate(t, copy, before, rewritten, logged)
			} else if got := commitOf(t, working.Dir, "@"); got != wantRevision {
				t.Errorf("the reopened revision is %s, want the original merge %s", got, wantRevision)
			}
			runSetup(t, working.Dir, pin, "status")
		})
	}
}

func assertRetainedMergeCandidate(t *testing.T, copy staleWorkspace, other, selected string, logged []string) {
	t.Helper()
	ref, err := copy.keepRef()
	if err != nil {
		t.Fatal(err)
	}
	candidateRef := ref + ".candidate-" + other
	for _, ref := range strings.Fields(runSetup(t, copy.ws.Clone, "git", "for-each-ref", "--points-at="+other, "--format=%(refname)", "refs/jj", "refs/test")) {
		runSetup(t, copy.ws.Clone, "git", "update-ref", "-d", ref)
	}
	runSetup(t, copy.ws.Clone, "git", "reflog", "expire", "--expire=now", "--expire-unreachable=now", "--all")
	runSetup(t, copy.ws.Clone, "git", "gc", "--prune=now")
	if got := strings.TrimSpace(runSetup(t, copy.ws.Clone, "git", "rev-parse", "--verify", candidateRef+"^{commit}")); got != other {
		t.Errorf("candidate ref after Git GC names %q, want %s", got, other)
	}
	if !slices.ContainsFunc(logged, func(line string) bool {
		return strings.Contains(line, selected) && strings.Contains(line, candidateRef)
	}) {
		t.Errorf("no log line names selected commit %s and retained ref %s: %q", selected, candidateRef, logged)
	}
}

func TestProvisionReopensACollectedMergeAfterTheRoleNamesIt(t *testing.T) {
	for _, pinned := range []bool{true, false} {
		name := "without a launch before describe"
		if pinned {
			name = "with a launch before describe"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			run, req := newLocalRunner(t), provisionRequest(t)
			pin := fixturegit.PinnedJJ(t)
			run.tools["jj"] = fileTransportWrapper(t, t.TempDir(), "jj", pin)
			working, writer, first, second, unnamed := mergedTaskFixture(t, run, req, pin)
			copy := staleWorkspace{t.Context(), run, working}
			if pinned {
				if _, err := Provision(t.Context(), run, req); err != nil {
					t.Fatal(err)
				}
				ref, err := copy.keepRef()
				if err != nil {
					t.Fatal(err)
				}
				if got := strings.TrimSpace(runSetup(t, working.Clone, "git", "rev-parse", "--verify", ref)); got != unnamed {
					t.Fatalf("the first launch pinned %s, want %s", got, unnamed)
				}
			}
			runSetup(t, working.Dir, pin, "describe", "-m", "merge the base")
			named := commitOf(t, working.Dir, "@")
			recorded, err := copy.checkoutOperation()
			if err != nil {
				t.Fatal(err)
			}
			runSetup(t, writer, pin, "describe", "-m", "unrelated work of the other copy")
			runSetup(t, writer, pin, "op", "abandon", "..@-")
			runSetup(t, writer, pin, "util", "gc", "--expire=now")
			if _, err := copy.commitAt(recorded); err == nil || !operationWasCollected(err, recorded) {
				t.Fatalf("the fixture must collect operation %s, got %v", recorded, err)
			}
			for launch := 1; launch <= 2; launch++ {
				if opened, err := Provision(t.Context(), run, req); err != nil || opened.Dir != working.Dir {
					t.Fatalf("launch %d opened %q (%v), want %s", launch, opened.Dir, err, working.Dir)
				}
				if got := commitOf(t, working.Dir, "@"); got != named {
					t.Errorf("launch %d opened revision %s, want the named merge %s", launch, got, named)
				}
				if parents := workspaceParents(t, working.Dir, pin); !slices.Equal(parents, []string{first, second}) {
					t.Errorf("launch %d opened parents %q, want %s and %s", launch, parents, first, second)
				}
			}
		})
	}
}

func TestProvisionRefusesACollectedCheckoutWithoutAReadableGitRevision(t *testing.T) {
	t.Parallel()
	run, req := newLocalRunner(t), provisionRequest(t)
	pin := fixturegit.PinnedJJ(t)
	run.tools["jj"] = fileTransportWrapper(t, t.TempDir(), "jj", pin)
	working, writer, _, _, _ := mergedTaskFixture(t, run, req, pin)
	copy := staleWorkspace{t.Context(), run, working}
	recorded, err := copy.checkoutOperation()
	if err != nil {
		t.Fatal(err)
	}
	runSetup(t, writer, pin, "describe", "-m", "unrelated work")
	runSetup(t, writer, pin, "op", "abandon", "..@-")
	runSetup(t, writer, pin, "util", "gc", "--expire=now")
	if _, err := copy.commitAt(recorded); err == nil || !operationWasCollected(err, recorded) {
		t.Fatalf("the fixture must collect operation %s, got %v", recorded, err)
	}
	admin, _, present, err := taskGitWorktreeTarget(working)
	if err != nil || !present {
		t.Fatalf("open the fixture's Git worktree: present=%v, err=%v", present, err)
	}
	missing := strings.Repeat("f", 40)
	if err := os.WriteFile(filepath.Join(admin, "HEAD"), []byte(missing+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	writeFiles(t, working.Dir, map[string]string{"added.txt": "work after collection\n"})
	files := readRecoveredFiles(t, working.Dir)
	checkoutPath := filepath.Join(working.Dir, ".jj", "working_copy", "checkout")
	checkout, err := os.ReadFile(checkoutPath)
	if err != nil {
		t.Fatal(err)
	}
	opened, err := Provision(t.Context(), run, req)
	if opened.Dir != "" || err == nil || !taskCheckoutLayoutMismatch(err) {
		t.Fatalf("open the collected checkout without a readable Git revision = %q (%v), want a typed checkout mismatch", opened.Dir, err)
	}
	capped := shimwire.CutAnswerError(err.Error())
	for _, want := range []string{working.Dir, recorded[:12], missing, "checkout mismatch"} {
		if !strings.Contains(capped, want) {
			t.Errorf("checkout mismatch %q does not name %q", capped, want)
		}
	}
	if got, err := os.ReadFile(checkoutPath); err != nil || string(got) != string(checkout) {
		t.Errorf("refusal changed the checkout metadata: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(working.Dir, ".jj", copyRecoveryFile)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("recovery checkpoint after the refusal: %v, want it absent", err)
	}
	assertRecoveredFiles(t, working.Dir, files)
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
	if parents := workspaceParents(t, working.Dir, pin); !slices.Equal(parents, []string{first, second}) {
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
	runSetup(t, writer, pin, "op", "abandon", "..@-")
	runSetup(t, writer, pin, "util", "gc", "--expire=now")
	const saved = "the edit the snapshot recorded\n"
	const late = "the write that raced the checkout\n"
	writeFiles(t, working.Dir, map[string]string{"tracked.txt": saved})
	flags, written := signingWriter(t, working.Dir, "tracked.txt", late)
	racing := answeringRunner{Runner: run, answer: func(command Command) (Result, bool) {
		if !commandWith(command.Argv, "jj", "workspace", "update-stale") {
			return Result{}, false
		}
		command.Argv = append(slices.Clone(command.Argv), flags...)
		result, err := run.Run(t.Context(), command)
		if err != nil || result.ExitCode != 0 {
			t.Fatalf("run the native checkout beside the racing write: %+v (%v)", result, err)
		}
		return result, true
	}}
	if _, err := Provision(t.Context(), racing, req); err != nil {
		t.Fatalf("provision beside the racing write: %v", err)
	}
	if _, err := os.Stat(written); err != nil {
		t.Fatalf("the writer did not run during the native checkout: %v", err)
	}
	if body, err := os.ReadFile(filepath.Join(working.Dir, "tracked.txt")); err != nil || string(body) != late {
		t.Errorf("tracked.txt after recovery = %q (%v), want the racing write %q", body, err, late)
	}
}

func signingWriter(t *testing.T, dir, path, body string) (flags []string, written string) {
	t.Helper()
	home := t.TempDir()
	program := filepath.Join(home, "racing-signer")
	written = filepath.Join(home, "written")
	script := "#!/bin/sh\ncat >/dev/null\nif [ ! -e " + shellprefix.Literal(written) + " ]; then\n" +
		"printf %s " + shellprefix.Literal(body) + " > " + shellprefix.Literal(filepath.Join(dir, path)) + "\n" +
		": > " + shellprefix.Literal(written) + "\nfi\n" +
		"printf -- '-----BEGIN PGP SIGNATURE-----\\nZmFrZQ==\\n-----END PGP SIGNATURE-----\\n'\n"
	if err := execfile.Write(program, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return []string{
		`--config=signing.behavior="force"`,
		`--config=signing.backend="gpg"`,
		"--config=signing.backends.gpg.program=" + TOMLString(program),
	}, written
}
