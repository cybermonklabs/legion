package workspace

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"golang.org/x/sys/unix"
)

func TestATasksWorkingCopyIsAWorkspaceOfTheIssuesClone(t *testing.T) {
	t.Parallel()
	for _, mode := range provisionModes {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()
			for _, format := range objectFormats {
				t.Run(format, func(t *testing.T) {
					t.Parallel()
					origin := newFormatOrigin(t, format)
					req := provisionRequest(t)
					req.Source = provisionSource(t, req, mode.issuePod)
					taskCopiesShareClone(t, origin, req)
				})
			}
		})
	}
}

func taskCopiesShareClone(t *testing.T, origin *formatOrigin, req Request) {
	t.Helper()
	run := origin.runner()
	issue, err := Provision(context.Background(), run, req)
	if err != nil {
		t.Fatalf("Provision: %v", err)
	}
	origin.requireCloneOf(issue.Clone)
	taskRun := fetchesAtLocalRemote{recordingRunner: run, urls: []string{GitHubURL(req.Repo)}}
	for _, task := range []struct{ branch, dir, file string }{
		{branch: "legion/WIDGETS-42.d", dir: "widgets-42.d", file: "d.txt"},
		{branch: "legion/WIDGETS-42.b.2", dir: "widgets-42.b.2", file: "b.txt"},
	} {
		head := pushRemoteBranch(t, run.remote, task.branch, task.file)
		working, err := ProvisionTask(context.Background(), context.Background(), taskRun, issue.Dir, task.branch, req.Log)
		if err != nil {
			t.Fatalf("ProvisionTask(%s): %v", task.branch, err)
		}
		if want := filepath.Join(filepath.Dir(issue.Dir), task.dir); working.Dir != want {
			t.Errorf("the working copy of %s is at %s, want %s beside the issue's", task.branch, working.Dir, want)
		}
		if working.Clone != issue.Clone || working.Bookmark != task.branch {
			t.Errorf("the working copy of %s is a workspace of %s on %s, want of the issue's clone %s on its branch", task.branch, working.Clone, working.Bookmark, issue.Clone)
		}
		if parent := commitOf(t, working.Dir, "@-"); parent != head {
			t.Errorf("the working copy of %s starts at %s, want origin's head of the branch %s", task.branch, parent, head)
		}
		if _, err := os.Stat(filepath.Join(working.Dir, task.file)); err != nil {
			t.Errorf("the working copy of %s holds no checkout of its branch: %v", task.branch, err)
		}
		if err := os.RemoveAll(gitWorktreeAdmin(t, working.Dir)); err != nil {
			t.Fatal(err)
		}
		if _, err := ProvisionTask(t.Context(), t.Context(), taskRun, issue.Dir, task.branch, req.Log); err != nil {
			t.Fatalf("restore task copy %s: %v", task.branch, err)
		}
		if got := strings.TrimSpace(runSetup(t, working.Dir, "git", "rev-parse", "HEAD")); got != head {
			t.Errorf("restored task HEAD = %s; want %s", got, head)
		}
		if got := strings.TrimSpace(runSetup(t, working.Dir, "git", "status", "--porcelain")); got != "" {
			t.Errorf("restored task status = %q; want clean", got)
		}
	}
	listed := runSetup(t, issue.Clone, "jj", "workspace", "list", "--ignore-working-copy", "--color=never", "-R", issue.Clone)
	var names []string
	for _, line := range OutputLines(listed) {
		name, _, _ := strings.Cut(line, ":")
		names = append(names, name)
	}
	for _, want := range []string{"widgets-42", "widgets-42.d", "widgets-42.b.2"} {
		if !slices.Contains(names, want) {
			t.Errorf("the clone's workspaces are %q, want %s among them", names, want)
		}
	}
	if parent, main := commitOf(t, issue.Dir, "@-"), commitOf(t, issue.Clone, "main@origin"); parent != main {
		t.Errorf("the issue's own working copy moved to %s, want it on main's %s", parent, main)
	}
}

func TestAnImportedTaskCopyKeepsItsWorkWithoutARecordedStart(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	run, req := newLocalRunner(t), provisionRequest(t)
	issue, err := Provision(ctx, run, req)
	if err != nil {
		t.Fatal(err)
	}
	const branch = "legion/WIDGETS-42.d.2"
	const file = "kept.txt"
	start := pushRemoteBranch(t, run.remote, branch, file)
	legacy, err := ProvisionTask(ctx, ctx, run, issue.Dir, branch, req.Log)
	if err != nil {
		t.Fatal(err)
	}
	runSetup(t, legacy.Dir, "git", "switch", "-c", "legacy-work")
	runSetup(t, legacy.Dir, "git", "commit", "--allow-empty", "-m", "Unpushed work")
	const dirty = "local change after the unpushed commit\n"
	path := filepath.Join(legacy.Dir, file)
	if err := os.WriteFile(path, []byte(dirty), 0o600); err != nil {
		t.Fatal(err)
	}
	head := strings.TrimSpace(runSetup(t, legacy.Dir, "git", "rev-parse", "HEAD"))
	if head == start {
		t.Fatal("the legacy working copy lacks the unpushed commit")
	}
	want := runSetup(t, legacy.Dir, "git", "status", "--porcelain=v2", "--branch")
	for _, revision := range []string{"", start} {
		opened, err := ProvisionPodTaskAt(ctx, run, issue.Dir, issue.DefaultBranch, branch, revision, req.Origin, req.Log)
		if err != nil {
			t.Errorf("reopen the imported copy with recorded start %q: %v", revision, err)
			continue
		}
		if opened.Dir != legacy.Dir || opened.Bookmark != branch {
			t.Fatalf("reopen with recorded start %q selected %+v, want %s on %s", revision, opened, legacy.Dir, branch)
		}
		got, err := os.ReadFile(path)
		if err != nil || string(got) != dirty || runSetup(t, opened.Dir, "git", "status", "--porcelain=v2", "--branch") != want {
			t.Fatalf("reopen with recorded start %q changed the branch, unpushed head or dirty file: %q (%v)", revision, got, err)
		}
	}

	const absent = "legion/WIDGETS-42.absent"
	pushRemoteBranch(t, run.remote, absent, file)
	missing, err := TaskLocation(issue, absent)
	if err != nil {
		t.Fatal(err)
	}
	var unavailable *TaskCheckoutUnavailable
	if _, err := ProvisionPodTaskAt(ctx, run, issue.Dir, issue.DefaultBranch, absent, "", req.Origin, req.Log); !errors.As(err, &unavailable) || unavailable.Revision != "" {
		t.Fatalf("opening a missing copy without a recorded revision = %v, want checkout unavailable", err)
	}
	if _, err := os.Lstat(missing.Dir); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the refused checkout created %s: %v", missing.Dir, err)
	}
}

func TestTaskCopyRejectsSiblingGitPointer(t *testing.T) {
	t.Parallel()
	testTaskCopyRejectsSiblingGitPointer(t, false)
}

func TestTaskCopyRejectsSiblingGitPointerWithBacklinkAlias(t *testing.T) {
	t.Parallel()
	testTaskCopyRejectsSiblingGitPointer(t, true)
}

func testTaskCopyRejectsSiblingGitPointer(t *testing.T, aliasBacklink bool) {
	t.Helper()
	ctx := t.Context()
	run, req := newLocalRunner(t), provisionRequest(t)
	issue, err := Provision(ctx, run, req)
	if err != nil {
		t.Fatal(err)
	}
	head := commitOf(t, issue.Clone, "main@origin")
	read := func(path string) string {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	files := map[string]string{}
	heads := map[string]string{}
	var copies []Workspace
	for _, part := range []string{"target", "sibling"} {
		name := "legion/WIDGETS-42." + part
		copy, err := ProvisionTaskAt(ctx, run, issue, name, head, req.Log, nil, ReviewOrigin{})
		if err != nil {
			t.Fatal(err)
		}
		copies = append(copies, copy)
		runSetup(t, copy.Dir, "git", "switch", "-c", part)
		runSetup(t, copy.Dir, "git", "commit", "--allow-empty", "-m", part)
		heads[part] = strings.TrimSpace(runSetup(t, copy.Dir, "git", "rev-parse", "HEAD"))
		dirty := filepath.Join(copy.Dir, "kept")
		if err := os.WriteFile(dirty, []byte("staged "+part), 0o600); err != nil {
			t.Fatal(err)
		}
		runSetup(t, copy.Dir, "git", "add", "kept")
		if err := os.WriteFile(dirty, []byte("dirty "+part), 0o600); err != nil {
			t.Fatal(err)
		}
		index := strings.TrimSpace(runSetup(t, copy.Dir, "git", "rev-parse", "--path-format=absolute", "--git-path", "index"))
		files[dirty], files[index] = read(dirty), read(index)
	}
	target, sibling := copies[0], copies[1]
	if heads["target"] == heads["sibling"] || heads["target"] == head || heads["sibling"] == head {
		t.Fatal("control needs distinct unpushed heads in both copies")
	}
	pointer := filepath.Join(target.Dir, ".git")
	original := read(pointer)
	siblingPointer := filepath.Join(sibling.Dir, ".git")
	foreign := read(siblingPointer)
	if err := os.WriteFile(pointer, []byte(foreign), 0o600); err != nil {
		t.Fatal(err)
	}
	savedSiblingPointer := siblingPointer + ".saved"
	if aliasBacklink {
		if err := os.Rename(siblingPointer, savedSiblingPointer); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(pointer, siblingPointer); err != nil {
			t.Fatal(err)
		}
	}
	if got := strings.TrimSpace(runSetup(t, target.Dir, "git", "rev-parse", "HEAD")); got != heads["sibling"] {
		t.Fatalf("injected git pointer sees %s, want sibling's %s", got, heads["sibling"])
	}
	if got := runSetup(t, target.Dir, "git", "show", ":kept"); got != "staged sibling" {
		t.Fatalf("injected git pointer reads staged content %q, want the sibling's index", got)
	}
	beforeCalls := len(run.Calls())
	got, err := ProvisionTaskAt(ctx, run, issue, target.Bookmark, head, req.Log, nil, ReviewOrigin{})
	var mismatch *TaskCheckoutUnavailable
	if got.Dir != "" || !errors.As(err, &mismatch) || mismatch.Revision != head {
		t.Errorf("foreign pointer %q opened checkout %q with %v, want refusal before running Git or Jujutsu there", strings.TrimSpace(foreign), got.Dir, err)
	}
	if calls := run.Calls()[beforeCalls:]; len(calls) != 0 {
		t.Errorf("provisioning ran commands in the corrupted checkout: %+v", calls)
	}
	if aliasBacklink {
		if got, err := os.Readlink(siblingPointer); err != nil || got != pointer {
			t.Errorf("refusal changed the sibling's .git symlink: %q, %v", got, err)
		}
		if err := os.Rename(savedSiblingPointer, siblingPointer); err != nil {
			t.Fatal(err)
		}
	}
	if read(pointer) != foreign {
		t.Error("refusal changed the Git pointer")
	}
	for path, before := range files {
		if read(path) != before {
			t.Errorf("refusal changed %s", path)
		}
	}
	if err := os.WriteFile(pointer, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	if opened, err := ProvisionTaskAt(ctx, run, issue, target.Bookmark, head, req.Log, nil, ReviewOrigin{}); err != nil || opened.Dir != target.Dir {
		t.Fatalf("own pointer did not reopen the copy: %q, %v", opened.Dir, err)
	}
	for i, part := range []string{"target", "sibling"} {
		if got := strings.TrimSpace(runSetup(t, copies[i].Dir, "git", "rev-parse", "HEAD")); got != heads[part] {
			t.Errorf("%s unpushed head changed from %s to %s", part, heads[part], got)
		}
	}
	for path, before := range files {
		if read(path) != before {
			t.Errorf("reopen changed %s", path)
		}
	}
}

func TestRevisionlessTaskCopyCannotOpenMissingOrObstructedPath(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	run, req := newLocalRunner(t), provisionRequest(t)
	issue, err := Provision(ctx, run, req)
	if err != nil {
		t.Fatal(err)
	}
	const name = "legion/WIDGETS-42.legacy"
	task, err := TaskLocation(issue, name)
	if err != nil {
		t.Fatal(err)
	}
	refuses := func() {
		t.Helper()
		got, err := ProvisionTaskAt(ctx, run, issue, name, "", req.Log, nil, ReviewOrigin{})
		var mismatch *TaskCheckoutUnavailable
		if got.Dir != "" || !errors.As(err, &mismatch) || mismatch.Revision != "" {
			t.Errorf("opening revisionless copy returned %q, %v, want typed checkout refusal", got.Dir, err)
		}
	}
	refuses()
	if _, err := os.Lstat(task.Dir); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("refused start created %s: %v", task.Dir, err)
	}
	const contents = "unrelated data at the legacy path\n"
	if err := os.WriteFile(task.Dir, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	refuses()
	if got, err := os.ReadFile(task.Dir); err != nil || string(got) != contents {
		t.Fatalf("the refusal changed the obstruction at %s: %q, %v", task.Dir, got, err)
	}
}

// Not parallel: replaces the metadata reader during provisioning.
func TestRevisionlessTaskCopyMetadataReadFailureStaysInfrastructure(t *testing.T) {
	ctx := t.Context()
	run, req := newLocalRunner(t), provisionRequest(t)
	issue, err := Provision(ctx, run, req)
	if err != nil {
		t.Fatal(err)
	}
	const name = "legion/WIDGETS-42.legacy-io"
	head := commitOf(t, issue.Clone, "main@origin")
	task, err := ProvisionTaskAt(ctx, run, issue, name, head, req.Log, nil, ReviewOrigin{})
	if err != nil {
		t.Fatal(err)
	}
	common := filepath.Join(gitWorktreeAdmin(t, task.Dir), "commondir")
	open := func() (Workspace, error) {
		return ProvisionTaskAt(ctx, run, issue, name, "", req.Log, nil, ReviewOrigin{})
	}
	t.Run("read_EIO", func(t *testing.T) {
		read := readTaskGitWorktreeMetadata
		t.Cleanup(func() { readTaskGitWorktreeMetadata = read })
		injections := 0
		readTaskGitWorktreeMetadata = func(path string) (string, error) {
			if path != common {
				return read(path)
			}
			injections++
			return "", &fs.PathError{Op: "read", Path: path, Err: unix.EIO}
		}
		beforeCalls := len(run.Calls())
		got, err := open()
		var mismatch *TaskCheckoutUnavailable
		if got.Dir != "" || !errors.Is(err, unix.EIO) || errors.As(err, &mismatch) {
			t.Errorf("revisionless checkout returned %q, %v (typed mismatch %t), want infrastructure EIO", got.Dir, err, mismatch != nil)
		}
		if injections != 1 || len(run.Calls()) != beforeCalls {
			t.Errorf("metadata EIO injections = %d, commands = %d, want one read fault before any command", injections, len(run.Calls())-beforeCalls)
		}
	})
	t.Run("missing_commondir", func(t *testing.T) {
		saved := common + ".saved"
		if err := os.Rename(common, saved); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := os.Rename(saved, common); err != nil {
				t.Error(err)
			}
		})
		got, err := open()
		var mismatch *TaskCheckoutUnavailable
		if got.Dir != "" || !errors.Is(err, fs.ErrNotExist) || !errors.As(err, &mismatch) || mismatch.Revision != "" {
			t.Errorf("revisionless checkout with missing commondir returned %q, %v, want typed checkout refusal", got.Dir, err)
		}
	})
	if got, err := open(); err != nil || got.Dir != task.Dir {
		t.Fatalf("revisionless reopen after the I/O fault returned %q, %v, want %s", got.Dir, err, task.Dir)
	}
}

func TestNativeTaskWorkspaceReopensWithoutChangingUnpushedWork(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	run, req := newLocalRunner(t), provisionRequest(t)
	issue, err := Provision(ctx, run, req)
	if err != nil {
		t.Fatal(err)
	}
	cloneHead := strings.TrimSpace(runSetup(t, issue.Clone, "git", "rev-parse", "HEAD"))
	runSetup(t, issue.Clone, "git", "update-ref", "--no-deref", "HEAD", cloneHead)
	fetchMain := func(file string) string {
		t.Helper()
		main := pushRemoteBranch(t, run.remote, "main", file)
		fromOrigin(t, run, issue.Clone, "jj", "git", "fetch", "--branch", "main", "--ignore-working-copy", "-R", issue.Clone)
		if gitHead := strings.TrimSpace(runSetup(t, issue.Clone, "git", "rev-parse", "HEAD")); gitHead != cloneHead || gitHead == main {
			t.Fatalf("Git HEAD = %s, want the original clone head %s behind main %s", gitHead, cloneHead, main)
		}
		if fetched := commitOf(t, issue.Clone, "main@origin"); fetched != main {
			t.Fatalf("Jujutsu main@origin = %s, want the fetched main %s", fetched, main)
		}
		return main
	}
	main := fetchMain("first-main-change.txt")
	const name, path = "legion/WIDGETS-42.d", "exact.txt"
	previous := pushRemoteBranch(t, run.remote, "task-source", "previous.txt")
	at := pushRemoteBranch(t, run.remote, "task-source", path)
	git := fixturegit.Isolated(t, t.TempDir())
	if _, err := git.Try(issue.Clone, "git", "cat-file", "-e", at+"^{commit}"); err == nil {
		t.Fatalf("the task revision %s is already local before the task starts", at)
	}
	refs := func() string {
		return runSetup(t, issue.Clone, "git", "for-each-ref", "--format=%(refname)", "refs/heads", "refs/remotes", "refs/tags")
	}
	packIndexes := func() []string {
		t.Helper()
		dir := filepath.Join(issue.Clone, ".git", "objects", "pack")
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		var packs []string
		for _, entry := range entries {
			if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".idx") {
				packs = append(packs, filepath.Join(dir, entry.Name()))
			}
		}
		return packs
	}
	checkIncoming := func(before []string, requested, knownMain string) {
		t.Helper()
		received := false
		for _, index := range packIndexes() {
			if slices.Contains(before, index) {
				continue
			}
			objects := "\n" + runSetup(t, issue.Clone, "git", "verify-pack", "-v", index)
			received = received || strings.Contains(objects, "\n"+requested+" ")
			if strings.Contains(objects, "\n"+knownMain+" ") {
				t.Errorf("fetching task revision %s transferred the already fetched main commit %s again", requested, knownMain)
			}
		}
		if !received {
			t.Fatalf("no incoming Git pack contained the requested revision %s", requested)
		}
		t.Logf("received task revision %s in a new Git pack; checked for repeated main %s", requested, knownMain)
	}
	origin := originWithHelper(run.remote, "")
	origin.runner = packedTaskFetch{run}
	beforePacks := packIndexes()
	before := refs()
	working, err := ProvisionTaskAt(ctx, run, issue, name, at, req.Log, nil, origin)
	if err != nil {
		t.Fatal(err)
	}
	head := func() string {
		return strings.TrimSpace(runSetup(t, working.Dir, "git", "rev-parse", "HEAD"))
	}
	if got := head(); got != at {
		t.Fatalf("new working copy starts at %s, want %s", got, at)
	}
	if got := strings.TrimSpace(runSetup(t, working.Dir, "git", "rev-parse", "HEAD^")); got != previous {
		t.Fatalf("new working copy has parent %s, want the fetched parent %s", got, previous)
	}
	if got := strings.TrimSpace(runSetup(t, working.Dir, "git", "rev-parse", "HEAD~2")); got != main {
		t.Fatalf("remote task's base is %s, want fetched main %s", got, main)
	}
	if got := refs(); got != before {
		t.Errorf("creating the task workspace added or removed Git branches or tags: before %q, after %q", before, got)
	}
	checkIncoming(beforePacks, at, main)
	runSetup(t, working.Dir, "git", "switch", "-c", "local-work")
	runSetup(t, working.Dir, "git", "commit", "--allow-empty", "-m", "Unpushed work")
	localHead := head()
	const dirty = "local change after the commit\n"
	file := filepath.Join(working.Dir, path)
	if err := os.WriteFile(file, []byte(dirty), 0o600); err != nil {
		t.Fatal(err)
	}
	const newFile = "second-input.txt"
	main = fetchMain("second-main-change.txt")
	next := pushRemoteBranch(t, run.remote, "reopen-source", newFile)
	beforePacks = packIndexes()
	if _, err := git.Try(working.Dir, "git", "cat-file", "-e", next+"^{commit}"); err == nil {
		t.Fatalf("next revision %s is already local before the task reopens", next)
	}
	again, err := ProvisionTaskAt(ctx, run, issue, name, next, req.Log, nil, origin)
	if err != nil || again.Dir != working.Dir {
		t.Fatalf("reopen at %s: %+v (%v), want %s", next, again, err, working.Dir)
	}
	if data, err := git.Try(again.Dir, "git", "show", next+":"+newFile); err != nil || strings.TrimSpace(data) != "pushed from another clone" {
		t.Errorf("the reopened task cannot read its newly requested revision %s: %q (%v)", next, data, err)
	}
	checkIncoming(beforePacks, next, main)
	content, err := os.ReadFile(file)
	if branch := strings.TrimSpace(runSetup(t, working.Dir, "git", "symbolic-ref", "--short", "HEAD")); branch != "local-work" ||
		head() != localHead || string(content) != dirty || err != nil {
		t.Fatalf("reopening changed the branch, unpushed head or dirty file: branch=%s head=%s file=%q (%v)", branch, head(), content, err)
	}
	if _, err := ProvisionTaskAt(ctx, run, issue, name, strings.Repeat("d", 40), req.Log, nil, origin); err != nil {
		t.Errorf("an unavailable new revision interrupted reopen of the existing workspace: %v", err)
	}

	issue.DefaultBranch = "not-fetched"
	runSetup(t, issue.Clone, "git", "update-ref", "--no-deref", "HEAD", main)
	fallback := pushRemoteBranch(t, run.remote, "fallback-source", "fallback.txt")
	beforePacks = packIndexes()
	opened, err := ProvisionTaskAt(ctx, run, issue, "legion/WIDGETS-42.fallback", fallback, req.Log, nil, origin)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(runSetup(t, opened.Dir, "git", "rev-parse", "HEAD")); got != fallback {
		t.Fatalf("task without a fetched default bookmark starts at %s, want %s", got, fallback)
	}
	checkIncoming(beforePacks, fallback, main)
}

type packedTaskFetch struct{ Runner }

func (r packedTaskFetch) Run(ctx context.Context, command Command) (Result, error) {
	command.Argv = append([]string{command.Argv[0], "-c", "fetch.unpackLimit=1"}, command.Argv[1:]...)
	return r.Runner.Run(ctx, command)
}

func TestNativeTaskWorkspaceReportsAnObstructedCopy(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	run, req := newLocalRunner(t), provisionRequest(t)
	issue, err := Provision(ctx, run, req)
	if err != nil {
		t.Fatal(err)
	}
	const name = "legion/WIDGETS-42.blocked"
	blocked, err := TaskLocation(issue, name)
	if err != nil {
		t.Fatal(err)
	}
	const contents = "existing data at the task's path"
	if err := os.WriteFile(blocked.Dir, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	head := commitOf(t, issue.Clone, "main@origin")
	got, err := ProvisionTaskAt(ctx, run, issue, name, head, req.Log, nil, ReviewOrigin{})
	var mismatch interface{ CheckoutMismatchRevision() string }
	if got.Dir != "" || !errors.As(err, &mismatch) || mismatch.CheckoutMismatchRevision() != head {
		t.Errorf("opening the obstructed path returned %+v (%v), want a checkout mismatch at %s", got, err, head)
	}
	if data, err := os.ReadFile(blocked.Dir); err != nil || string(data) != contents {
		t.Errorf("failed checkout changed the obstruction: %q (%v)", data, err)
	}
}

func TestRestoreTaskCopiesCompletesAnInterruptedWorkspaceRegistration(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	run, req := newLocalRunner(t), provisionRequest(t)
	issue, err := Provision(ctx, run, req)
	if err != nil {
		t.Fatal(err)
	}
	const branch = "legion/WIDGETS-42.d"
	head := pushRemoteBranch(t, run.remote, branch, "d.txt")
	runSetup(t, issue.Clone, "jj", "git", "fetch", "--branch", "exact:legion/WIDGETS-42.d", "-R", issue.Clone)
	dir := issue.Dir + ".d"
	runSetup(t, issue.Clone, "jj", "workspace", "add", "--name", "widgets-42.d", "--revision", head, "--sparse-patterns", "empty", dir, "-R", issue.Clone)

	file := filepath.Join(dir, "d.txt")
	if _, err := os.Stat(file); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the interrupted copy must have no checkout, got stat error %v", err)
	}
	if err := RestoreTaskCopies(ctx, run, req, issue, []string{branch}); err != nil {
		t.Fatal(err)
	}
	if content, err := os.ReadFile(file); err != nil || string(content) != "pushed from another clone\n" {
		t.Errorf("the restored checkout contains %q, error %v", content, err)
	}
	if _, err := os.Stat(filepath.Join(dir, ".jj", "legion-created")); err != nil {
		t.Errorf("the restored copy has no creation marker: %v", err)
	}
}

func TestRestoreTaskCopiesKeepsEditsInAMarkedPartialCheckout(t *testing.T) {
	t.Parallel()
	const branch = "legion/WIDGETS-42.d"
	const missingContents = "published untouched contents\n"
	const edited = "partially checked out plus an unpushed edit\n"
	const notes = "unpushed notes\n"
	const asideContents = "unpushed work from an earlier checkout\n"
	remote := localBareRemote(t)
	runSetup(t, remote, "git", "update-ref", "refs/heads/"+branch, "refs/heads/main")
	pushTreeFiles(t, remote, branch, map[string]string{
		"d.txt":       missingContents,
		"tracked.txt": "published contents\n",
	})
	head := strings.TrimSpace(runSetup(t, remote, "git", "rev-parse", "refs/heads/"+branch))

	for _, tc := range []struct {
		name    string
		recover func(context.Context, Runner, Request, Workspace) error
	}{
		{"RestoreTaskCopies", func(ctx context.Context, run Runner, req Request, issue Workspace) error {
			return RestoreTaskCopies(ctx, run, req, issue, []string{branch})
		}},
		{"ProvisionTask", func(ctx context.Context, run Runner, req Request, issue Workspace) error {
			_, err := ProvisionTask(ctx, ctx, run, issue.Dir, branch, req.Log)
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			run := &recordingRunner{t: t, remote: remote, timeout: testTimeout, tools: testTools(t)}
			req := provisionRequest(t)
			issue, err := Provision(ctx, run, req)
			if err != nil {
				t.Fatal(err)
			}
			runSetup(t, issue.Clone, "jj", "git", "fetch", "--branch", "exact:"+branch, "-R", issue.Clone)
			dir := filepath.Join(filepath.Dir(issue.Dir), "widgets-42.d")
			runSetup(t, issue.Clone, "jj", "workspace", "add", "--name", "widgets-42.d", "--revision", head, "--sparse-patterns", "empty", dir, "-R", issue.Clone)
			if _, err := os.Lstat(filepath.Join(dir, "d.txt")); !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("the interrupted copy already has its published file: stat error %v", err)
			}
			before, err := os.Lstat(dir)
			if err != nil {
				t.Fatal(err)
			}
			aside := filepath.Join(filepath.Dir(issue.Dir), "widgets-42.d.removing")
			if err := os.Mkdir(aside, 0o755); err != nil {
				t.Fatal(err)
			}
			asideBefore, err := os.Lstat(aside)
			if err != nil {
				t.Fatal(err)
			}
			marker := filepath.Join(dir, ".jj", "legion-checkout")
			asideFile := filepath.Join(aside, "saved.txt")
			for _, file := range []struct{ path, body string }{
				{marker, ""},
				{filepath.Join(dir, "tracked.txt"), edited},
				{filepath.Join(dir, "notes.txt"), notes},
				{asideFile, asideContents},
			} {
				if err := os.WriteFile(file.path, []byte(file.body), 0o644); err != nil {
					t.Fatal(err)
				}
			}

			if err := tc.recover(ctx, run, req, issue); err != nil {
				t.Fatalf("recover the marked task copy: %v", err)
			}
			if after, err := os.Lstat(dir); err != nil || !os.SameFile(before, after) {
				t.Errorf("recovery changed the task directory identity at %s: stat error %v", dir, err)
			}
			if after, err := os.Lstat(aside); err != nil || !os.SameFile(asideBefore, after) {
				t.Errorf("recovery changed the .removing directory identity at %s: stat error %v", aside, err)
			}
			if got, err := os.ReadFile(asideFile); err != nil || string(got) != asideContents {
				t.Errorf(".removing/saved.txt holds %q (%v), want %q", got, err, asideContents)
			}
			if _, err := os.Lstat(marker); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("the completed checkout still has its interruption marker: stat error %v", err)
			}
			reader := fixturegit.Runner{TB: t, Env: setupEnvironment()}
			for _, file := range []struct{ name, body string }{
				{"tracked.txt", edited},
				{"notes.txt", notes},
				{"d.txt", missingContents},
			} {
				if got, err := os.ReadFile(filepath.Join(dir, file.name)); err != nil || string(got) != file.body {
					t.Errorf("recovered task file %s holds %q (%v), want %q", file.name, got, err, file.body)
					continue
				}
				if got := reader.Out(dir, "jj", "file", "show", "-r", "@", "--color=never", file.name); got != file.body {
					t.Errorf("jj rereads %s as %q, want %q", file.name, got, file.body)
				}
			}
		})
	}
}

func TestProvisionTaskRemovesItsCheckoutMarkerAndRecoversAnUnfinishedCheckout(t *testing.T) {
	t.Parallel()
	const branch = "legion/WIDGETS-42.d"

	t.Run("removes the marker once its checkout finishes", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		run := newLocalRunner(t)
		req := provisionRequest(t)
		issue, err := Provision(ctx, run, req)
		if err != nil {
			t.Fatalf("Provision: %v", err)
		}
		pushRemoteBranch(t, run.remote, branch, "d.txt")

		working, err := ProvisionTask(ctx, ctx, run, issue.Dir, branch, req.Log)
		if err != nil {
			t.Fatalf("ProvisionTask: %v", err)
		}
		if whole, err := CheckedOut(ctx, run, working); err != nil || !whole {
			t.Fatalf("CheckedOut after ProvisionTask = %t, %v; want true", whole, err)
		}
		if marked, err := HasCheckoutMarker(working.Dir); err != nil || marked {
			t.Errorf("HasCheckoutMarker after ProvisionTask = %t, %v; want false", marked, err)
		}
		if _, ok, err := Created(working.Dir); err != nil || !ok {
			t.Errorf("Created after ProvisionTask = %t, %v; want recorded", ok, err)
		}

		before := len(run.Calls())
		if _, err := ProvisionTask(ctx, ctx, run, issue.Dir, branch, req.Log); err != nil {
			t.Fatalf("second ProvisionTask: %v", err)
		}
		for _, call := range run.Calls()[before:] {
			if commandWith(call.Argv, "jj", "sparse", "reset") {
				t.Errorf("second ProvisionTask ran `jj sparse reset` again on an already checked-out working copy")
			}
		}
	})

	t.Run("finishes a marked checkout in place and preserves its partial file", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		run := newLocalRunner(t)
		req := provisionRequest(t)
		issue, err := Provision(ctx, run, req)
		if err != nil {
			t.Fatalf("Provision: %v", err)
		}
		pushRemoteBranch(t, run.remote, branch, "d.txt")
		const untouched = "alpha content\n"
		const partialContents = "first half\n"
		pushTreeFiles(t, run.remote, branch, map[string]string{
			"alpha.txt": untouched,
			"half.txt":  "first half\nsecond half\n",
		})

		partial := t.TempDir()
		if err := os.WriteFile(filepath.Join(partial, "half.txt"), []byte(partialContents), 0o644); err != nil {
			t.Fatal(err)
		}
		record := filepath.Join(t.TempDir(), "marker.txt")
		realTools := run.tools
		run.tools = cutShortCheckoutTools(t, record, partial)

		_, err = ProvisionTask(ctx, ctx, run, issue.Dir, branch, req.Log)
		run.tools = realTools
		if err == nil {
			t.Fatal("first ProvisionTask succeeded despite cut-short checkout stand-in")
		}
		if got := readCheckoutRecord(t, record); got != "present" {
			t.Fatalf("the cut-short checkout recorded .jj/legion-checkout as %q, want present", got)
		}
		taskDir := filepath.Join(filepath.Dir(issue.Dir), "widgets-42.d")
		before, err := os.Lstat(taskDir)
		if err != nil {
			t.Fatal(err)
		}
		marker := filepath.Join(taskDir, ".jj", "legion-checkout")
		if _, err := os.Lstat(marker); err != nil {
			t.Fatalf("the interrupted checkout has no .jj/legion-checkout marker: %v", err)
		}
		if _, err := os.Lstat(filepath.Join(taskDir, "alpha.txt")); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("the interrupted checkout already has alpha.txt: stat error %v", err)
		}
		if got, err := os.ReadFile(filepath.Join(taskDir, "half.txt")); err != nil || string(got) != partialContents {
			t.Fatalf("half.txt before retry ProvisionTask = %q (%v), want %q", got, err, partialContents)
		}
		if err := os.Remove(filepath.Join(taskDir, ".jj", "legion-created")); err != nil {
			t.Fatalf("remove .jj/legion-created to stand in for a crash before RecordCreated: %v", err)
		}

		working, err := ProvisionTask(ctx, ctx, run, issue.Dir, branch, req.Log)
		if err != nil {
			t.Fatalf("second ProvisionTask: %v", err)
		}
		if working.Dir != taskDir {
			t.Errorf("ProvisionTask returned %s, want %s", working.Dir, taskDir)
		}
		if after, err := os.Lstat(taskDir); err != nil || !os.SameFile(before, after) {
			t.Errorf("retry ProvisionTask changed the task directory identity at %s: stat error %v", taskDir, err)
		}
		if whole, err := CheckedOut(ctx, run, working); err != nil || !whole {
			t.Fatalf("CheckedOut after retry ProvisionTask = %t, %v; want true", whole, err)
		}
		if _, err := os.Lstat(marker); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("the completed checkout still has its interruption marker: stat error %v", err)
		}
		if _, ok, err := Created(working.Dir); err != nil || !ok {
			t.Errorf("Created after retry ProvisionTask = %t, %v; want recorded", ok, err)
		}
		for _, file := range []struct{ name, body string }{
			{"alpha.txt", untouched},
			{"half.txt", partialContents},
		} {
			got, err := os.ReadFile(filepath.Join(taskDir, file.name))
			if err != nil || string(got) != file.body {
				t.Errorf("%s after retry ProvisionTask = %q (%v), want %q", file.name, got, err, file.body)
			}
		}
		if diff := strings.TrimSpace(runSetup(t, taskDir, "jj", "diff", "--summary", "-R", taskDir)); diff != "M half.txt" {
			t.Errorf("jj diff --summary after retry ProvisionTask = %q, want %q", diff, "M half.txt")
		}
		entries, err := os.ReadDir(filepath.Dir(taskDir))
		if err != nil {
			t.Fatal(err)
		}
		var dirs []string
		for _, entry := range entries {
			if entry.IsDir() || entry.Name() == "widgets-42.d.removing" {
				dirs = append(dirs, entry.Name())
			}
		}
		if want := []string{"widgets-42", "widgets-42.d"}; !slices.Equal(dirs, want) {
			t.Errorf("workspace directories after retry ProvisionTask = %q, want %q", dirs, want)
		}
	})

	t.Run("removes a leftover marker on an already checked-out working copy", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		run := newLocalRunner(t)
		req := provisionRequest(t)
		issue, err := Provision(ctx, run, req)
		if err != nil {
			t.Fatalf("Provision: %v", err)
		}
		pushRemoteBranch(t, run.remote, branch, "d.txt")
		working, err := ProvisionTask(ctx, ctx, run, issue.Dir, branch, req.Log)
		if err != nil {
			t.Fatalf("ProvisionTask: %v", err)
		}
		if err := writeCheckoutMarker(working.Dir); err != nil {
			t.Fatalf("plant leftover marker: %v", err)
		}
		before := len(run.Calls())
		if _, err := ProvisionTask(ctx, ctx, run, issue.Dir, branch, req.Log); err != nil {
			t.Fatalf("second ProvisionTask over leftover marker: %v", err)
		}
		if marked, err := HasCheckoutMarker(working.Dir); err != nil || marked {
			t.Errorf("HasCheckoutMarker after second ProvisionTask = %t, %v; want false", marked, err)
		}
		for _, call := range run.Calls()[before:] {
			if commandWith(call.Argv, "jj", "sparse", "reset") {
				t.Errorf("second ProvisionTask ran `jj sparse reset` on an already checked-out working copy")
			}
		}
	})
}

func TestATasksBranchThatOriginLacksMakesNoWorkingCopy(t *testing.T) {
	t.Parallel()
	run := newLocalRunner(t)
	req := provisionRequest(t)
	issue, err := Provision(context.Background(), run, req)
	if err != nil {
		t.Fatalf("Provision: %v", err)
	}
	_, err = ProvisionTask(context.Background(), context.Background(), run, issue.Dir, "legion/WIDGETS-42.e", req.Log)
	if err == nil || !strings.Contains(err.Error(), "legion/WIDGETS-42.e") {
		t.Fatalf("ProvisionTask of a branch origin lacks = %v, want a refusal naming the branch", err)
	}
	if _, statErr := os.Stat(filepath.Join(filepath.Dir(issue.Dir), "widgets-42.e")); !errors.Is(statErr, fs.ErrNotExist) {
		t.Errorf("the refused working copy's directory = %v, want none", statErr)
	}
}

func TestTheWaitForTheClonesLockEndsWithItsContext(t *testing.T) {
	t.Parallel()
	run := newLocalRunner(t)
	req := provisionRequest(t)
	issue, err := Provision(context.Background(), run, req)
	if err != nil {
		t.Fatalf("Provision: %v", err)
	}
	const branch = "legion/WIDGETS-42.d"
	pushRemoteBranch(t, run.remote, branch, "d.txt")
	holder := CloneLock(issue.Clone)
	holder.Lock()
	t.Cleanup(holder.Unlock)

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	answer := make(chan error, 1)
	go func() {
		_, err := ProvisionTask(ctx, context.Background(), run, issue.Dir, branch, req.Log)
		answer <- err
	}()
	err = testwait.Receive(t, "ProvisionTask's answer once its context ended", answer)
	lock := filepath.Join(issue.Clone, ".git")
	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "wait for the lock of the shared clone, a flock of "+lock) {
		t.Fatalf("ProvisionTask while another holder keeps the clone's lock = %v, want the wait for the lock of %s refused with its context's deadline", err, lock)
	}
	if _, statErr := os.Stat(filepath.Join(filepath.Dir(issue.Dir), "widgets-42.d")); !errors.Is(statErr, fs.ErrNotExist) {
		t.Errorf("the refused working copy's directory = %v, want none", statErr)
	}
	if other := CloneLock(issue.Clone); other.TryLock() {
		other.Unlock()
		t.Errorf("the clone's lock was free after the refused wait, while its holder keeps it")
	}
}

type lostTask struct {
	run         *recordingRunner
	req         Request
	issue, head string
	task        Workspace
}

func taskThenLost(t *testing.T, branch string) lostTask {
	t.Helper()
	run := newLocalRunner(t)
	req := provisionRequest(t)
	issue, err := Provision(context.Background(), run, req)
	if err != nil {
		t.Fatalf("Provision: %v", err)
	}
	head := pushRemoteBranch(t, run.remote, branch, "task.txt")
	task, err := ProvisionTask(context.Background(), context.Background(), run, issue.Dir, branch, req.Log)
	if err != nil {
		t.Fatalf("ProvisionTask(%s): %v", branch, err)
	}
	runSetup(t, task.Clone, "jj", "workspace", "forget", filepath.Base(task.Dir), "-R", task.Clone)
	if err := os.RemoveAll(task.Dir); err != nil {
		t.Fatal(err)
	}
	return lostTask{run: run, req: req, issue: issue.Dir, head: head, task: task}
}

func (l lostTask) moveTaskBookmark(t *testing.T, description string) string {
	t.Helper()
	runSetup(t, l.task.Clone, "jj", "new", "--no-edit", jjString(l.task.Bookmark), "-m", description, "--ignore-working-copy")
	runSetup(t, l.task.Clone, "jj", "bookmark", "set", l.task.Bookmark, "-r", jjString(l.task.Bookmark)+"+", "--ignore-working-copy")
	return commitOf(t, l.task.Clone, jjString(l.task.Bookmark))
}

func TestATasksBookmarkIsRefusedWithTheWaysOutThatKeepItsBranch(t *testing.T) {
	t.Parallel()
	const branch = "legion/WIDGETS-42.d"
	for _, tc := range []struct {
		name  string
		leave func(t *testing.T, l lostTask)
		keeps []string
	}{
		{"deleted in the shared clone and never pushed", func(t *testing.T, l lostTask) {
			runSetup(t, l.task.Clone, "jj", "bookmark", "delete", branch, "--ignore-working-copy")
		}, []string{"jj bookmark set", "jj bookmark forget"}},
		{"moved in the shared clone while origin moved", func(t *testing.T, l lostTask) {
			l.moveTaskBookmark(t, "never pushed")
			pushRemoteBranch(t, l.run.remote, branch, "moved.txt")
		}, []string{"jj bookmark set"}},
		{"moved onto an undescribed commit, then deleted on GitHub", func(t *testing.T, l lostTask) {
			l.moveTaskBookmark(t, "")
			runSetup(t, l.req.StateDir, "git", "--git-dir="+l.run.remote, "update-ref", "-d", "refs/heads/"+branch)
		}, []string{"jj bookmark set"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			l := taskThenLost(t, branch)
			tc.leave(t, l)
			before := len(l.run.Calls())
			_, err := ProvisionTask(context.Background(), context.Background(), l.run, l.issue, branch, l.req.Log)
			if err == nil || !strings.HasPrefix(err.Error(), "Bookmark "+branch+" ") {
				t.Fatalf("ProvisionTask of the task's bookmark %s = %v, want a refusal of bookmark %s", tc.name, err, branch)
			}
			refusal := err.Error()
			for _, prefix := range tc.keeps {
				codeSpan(t, refusal, prefix)
			}
			for _, drops := range []string{"`jj bookmark delete", "`" + githubDelete, "Start from"} {
				if strings.Contains(refusal, drops) {
					t.Errorf("the refusal names %q, a way out that drops the task's branch:\n%s", drops, refusal)
				}
			}
			nothingProvisioned(t, l.run, before, l.task, "the refusal", "jj", "bookmark", "track")
		})
	}
}

func TestATasksKeepWayOutKeepsTheAddedCommitNotARefNamedWithIt(t *testing.T) {
	t.Parallel()
	const branch = "legion/WIDGETS-42.d"
	for _, ref := range []string{"bookmark", "tag"} {
		t.Run(ref, func(t *testing.T) {
			t.Parallel()
			l := taskThenLost(t, branch)
			added := l.moveTaskBookmark(t, "")
			runSetup(t, l.req.StateDir, "git", "--git-dir="+l.run.remote, "update-ref", "-d", "refs/heads/"+branch)
			runSetup(t, l.task.Clone, "jj", "new", "--no-edit", added, "-m", "on top of the added commit", "--ignore-working-copy")
			above := commitOf(t, l.task.Clone, "children("+added+")")
			runSetup(t, l.task.Clone, "jj", ref, "set", added, "-r", above, "--ignore-working-copy", "-R", l.task.Clone)
			if got := commitOf(t, l.task.Clone, added); got != above {
				t.Fatalf("a bare %s reads as %q, want the %s's commit %s", added, got, ref, above)
			}

			_, err := ProvisionTask(context.Background(), context.Background(), l.run, l.issue, branch, l.req.Log)
			if err == nil {
				t.Fatalf("ProvisionTask of the task's conflicted bookmark provisioned, want a refusal")
			}
			command := codeSpan(t, err.Error(), "jj bookmark set")
			runSetup(t, l.task.Clone, "sh", "-c", command)
			if at := commitOf(t, l.task.Clone, `bookmarks(exact:"`+branch+`")`); at != added {
				t.Errorf("after `%s` the task's branch is at %q, want its added commit %s, not the %s's commit %s", command, at, added, ref, above)
			}
		})
	}
}

func TestTaskDirIsBesideTheIssuesWorkspace(t *testing.T) {
	t.Parallel()
	issue, err := Location(filepath.Join(t.TempDir(), "state"), ghrepo.MustParse("acme/widgets"), "WIDGETS-42")
	if err != nil {
		t.Fatal(err)
	}
	beside := filepath.Dir(issue.Dir)
	for branch, want := range map[string]string{
		"":                       issue.Dir,
		"legion/WIDGETS-42":      issue.Dir,
		"legion/WIDGETS-42.d":    filepath.Join(beside, "widgets-42.d"),
		"legion/WIDGETS-42.b.2":  filepath.Join(beside, "widgets-42.b.2"),
		"legion/WIDGETS-42.t-0a": filepath.Join(beside, "widgets-42.t-0a"),
	} {
		got, err := TaskDir(issue.Dir, branch)
		if err != nil || got != want {
			t.Errorf("TaskDir(%q) = %q, %v; want %q", branch, got, err, want)
		}
	}
	for _, branch := range []string{
		"main",
		"legion/WIDGETS-43.d",
		"legion/WIDGETS-42.d/../x",
		"legion/WIDGETS-42.D",
		"legion/WIDGETS-42.removing",
	} {
		if got, err := TaskDir(issue.Dir, branch); err == nil {
			t.Errorf("TaskDir(%q) = %q, want a refusal", branch, got)
		}
	}
	if got, err := TaskDir(filepath.Join(t.TempDir(), "elsewhere"), "legion/WIDGETS-42.d"); err == nil {
		t.Errorf("TaskDir of a directory that is no issue's working copy = %q, want a refusal", got)
	}
	for branch, want := range map[string]string{"legion/WIDGETS-42": "WIDGETS-42", "legion/WIDGETS-42.d": "WIDGETS-42.d", "legion/WIDGETS-42.b.2": "WIDGETS-42.b.2"} {
		if got, err := workspaceName(branch); err != nil || got != want {
			t.Errorf("workspaceName(%q) = %q, %v; want %q", branch, got, err, want)
		}
	}
	for _, branch := range []string{"", "main", "legion/WIDGETS-42.d/../x"} {
		if got, err := workspaceName(branch); err == nil {
			t.Errorf("workspaceName(%q) = %q, want a refusal", branch, got)
		}
	}
}

func TestTheWorkingCopiesOfAnIssuesTasksAreListedAndEachIsRemovedAlone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	run := newLocalRunner(t)
	req := provisionRequest(t)
	issue, err := Provision(ctx, run, req)
	if err != nil {
		t.Fatalf("Provision: %v", err)
	}
	for _, task := range []struct{ branch, file string }{{"legion/WIDGETS-42.b", "b.txt"}, {"legion/WIDGETS-42.c.2", "c.txt"}} {
		pushRemoteBranch(t, run.remote, task.branch, task.file)
		if _, err := ProvisionTask(ctx, ctx, run, issue.Dir, task.branch, req.Log); err != nil {
			t.Fatalf("ProvisionTask(%s): %v", task.branch, err)
		}
	}
	if err := os.MkdirAll(filepath.Join(filepath.Dir(issue.Dir), "widgets-420.b"), 0o755); err != nil {
		t.Fatal(err)
	}
	names := func(copies []Workspace) []string {
		var names []string
		for _, working := range copies {
			names = append(names, filepath.Base(working.Dir))
		}
		return names
	}
	copies, err := TaskCopies(issue)
	if err != nil || !slices.Equal(names(copies), []string{"widgets-42.b", "widgets-42.c.2"}) {
		t.Fatalf("TaskCopies = %v, %v; want widgets-42.b and widgets-42.c.2", names(copies), err)
	}
	if copies[0].Clone != issue.Clone || copies[0].Bookmark != "legion/WIDGETS-42.b" || !copies[0].TaskCopy {
		t.Fatalf("the working copy of b is listed as %+v, want a task's working copy of the issue's clone %s on legion/WIDGETS-42.b", copies[0], issue.Clone)
	}
	if located, err := TaskLocation(issue, "legion/WIDGETS-42.b"); err != nil || located != copies[0] {
		t.Fatalf("TaskLocation(legion/WIDGETS-42.b) = %+v, %v; want the working copy TaskCopies lists, %+v", located, err, copies[0])
	}
	for _, branch := range []string{"legion/WIDGETS-42", "legion/WIDGETS-43.b", "main"} {
		if located, err := TaskLocation(issue, branch); err == nil {
			t.Errorf("TaskLocation(%s) = %+v, want a refusal", branch, located)
		}
	}

	if err := Remove(ctx, run, copies[0], nil); err != nil {
		t.Fatalf("Remove the working copy of b: %v", err)
	}
	if _, err := os.Lstat(copies[0].Dir); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the working copy of b after its removal = %v, want no directory", err)
	}
	listed := runSetup(t, issue.Clone, "jj", "workspace", "list", "--ignore-working-copy", "--color=never", "-R", issue.Clone)
	var workspaces []string
	for _, line := range OutputLines(listed) {
		name, _, _ := strings.Cut(line, ":")
		workspaces = append(workspaces, name)
	}
	if slices.Contains(workspaces, "widgets-42.b") || !slices.Contains(workspaces, "widgets-42") || !slices.Contains(workspaces, "widgets-42.c.2") {
		t.Errorf("the clone's workspaces after the removal of b's = %q, want widgets-42 and widgets-42.c.2 and not widgets-42.b", workspaces)
	}
	entries := gitWorktreeLocks(t, issue.Clone)
	if _, registered := entries[copies[0].Dir]; registered {
		t.Errorf("the clone's git worktree entries after the removal of b's = %v, want none of %s", entries, copies[0].Dir)
	}
	for _, dir := range []string{issue.Dir, copies[1].Dir} {
		if _, registered := entries[dir]; !registered {
			t.Errorf("the clone's git worktree entries after the removal of b's = %v, want %s's kept", entries, dir)
		}
	}
	if _, err := os.Stat(filepath.Join(copies[1].Dir, "c.txt")); err != nil {
		t.Errorf("the working copy of c after the removal of b's: %v, want its checkout whole", err)
	}
	if again, err := TaskCopies(issue); err != nil || !slices.Equal(names(again), []string{"widgets-42.c.2"}) {
		t.Errorf("TaskCopies after the removal of b's = %v, %v; want widgets-42.c.2 alone", names(again), err)
	}

	odd := issue
	odd.Bookmark = "legion/WIDGETS-42.b"
	if got, err := TaskCopies(odd); err == nil {
		t.Errorf("TaskCopies of a workspace on a task's branch = %v, want a refusal", names(got))
	}
}

const (
	helperRoleEnv         = "LEGION_TEST_TASK_COPY_ROLE"
	helperWhoEnv          = "LEGION_TEST_TASK_COPY_WHO"
	helperHomeEnv         = "LEGION_TEST_TASK_COPY_HOME"
	helperLogEnv          = "LEGION_TEST_TASK_COPY_LOG"
	helperReleaseEnv      = "LEGION_TEST_TASK_COPY_RELEASE"
	helperIssueEnv        = "LEGION_TEST_TASK_COPY_ISSUE"
	helperBranchEnv       = "LEGION_TEST_TASK_COPY_BRANCH"
	helperHoldCheckoutEnv = "LEGION_TEST_TASK_COPY_HOLD_CHECKOUT"
)

type helperRun struct {
	log, release, issue string
	letGoOnce           func() error
}

func newHelperRun(t *testing.T, issue string) helperRun {
	t.Helper()
	scratch := t.TempDir()
	h := helperRun{log: filepath.Join(scratch, "log"), release: filepath.Join(scratch, "release"), issue: issue}
	if err := unix.Mkfifo(h.release, 0o600); err != nil {
		t.Fatal(err)
	}
	held, err := os.OpenFile(h.release, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	h.letGoOnce = sync.OnceValue(held.Close)
	t.Cleanup(func() { _ = h.letGoOnce() })
	return h
}

func (h helperRun) start(t *testing.T, role, who, branch string, env ...string) *exec.Cmd {
	t.Helper()
	command := exec.Command(os.Args[0], "-test.run=^TestHelperProvision$", "-test.count=1")
	command.Env = append(os.Environ(), helperRoleEnv+"="+role, helperWhoEnv+"="+who, helperHomeEnv+"="+os.Getenv("HOME"), helperLogEnv+"="+h.log,
		helperReleaseEnv+"="+h.release, helperIssueEnv+"="+h.issue, helperBranchEnv+"="+branch,
		"TEST_TOTAL_SHARDS=", "TEST_SHARD_INDEX=", "TEST_SHARD_STATUS_FILE=")
	command.Env = append(command.Env, env...)
	command.Stdout, command.Stderr = os.Stdout, os.Stderr
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	return command
}

func exited(t *testing.T, what string, command *exec.Cmd) error {
	t.Helper()
	var err error
	testwait.Returns(t, what+" to exit", func() { err = command.Wait() })
	return err
}

func (h helperRun) lines(t *testing.T) []string {
	t.Helper()
	written, err := os.ReadFile(h.log)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	return OutputLines(string(written))
}

func (h helperRun) letGo(t *testing.T) {
	t.Helper()
	if err := h.letGoOnce(); err != nil {
		t.Fatal(err)
	}
}

func TestTwoProvisionsOfOneCloneTakeTurns(t *testing.T) {
	t.Parallel()
	run := newLocalRunner(t)
	req := provisionRequest(t)
	issue, err := Provision(context.Background(), run, req)
	if err != nil {
		t.Fatalf("Provision: %v", err)
	}
	pushRemoteBranch(t, run.remote, "legion/WIDGETS-42.d", "d.txt")
	h := newHelperRun(t, issue.Dir)
	first := h.start(t, "hold", "first", "legion/WIDGETS-42.d")
	waitForLog(t, h.log, "the first holding the lock", func(lines []string) bool { return slices.Contains(lines, "first holds") })
	second := h.start(t, "provision", "second", "legion/WIDGETS-42.d")
	waitForLog(t, h.log, "the second waiting for the lock or ended", func(lines []string) bool {
		return slices.Contains(lines, "second waits") || ended(lines, "second")
	})
	for until := time.Now().Add(2 * time.Second); time.Now().Before(until); time.Sleep(20 * time.Millisecond) {
		if lines := h.lines(t); slices.ContainsFunc(lines, isToolRun) {
			t.Errorf("the second ran git or jj while the first held the clone's lock: %q", lines)
			break
		}
	}
	h.letGo(t)
	if err := exited(t, "the process that held the lock", first); err != nil {
		t.Errorf("the process that held the lock: %v", err)
	}
	if err := exited(t, "the process that provisioned", second); err != nil {
		t.Errorf("the process that provisioned: %v", err)
	}
	lines := h.lines(t)
	if got, want := slices.DeleteFunc(slices.Clone(lines), isToolRun), []string{"first holds", "second asks", "second waits", "first lets go", "second added"}; !slices.Equal(got, want) {
		t.Errorf("the two processes logged %q, want %q: the second added its working copy while the first held the clone's lock", got, want)
	}
	if ran, let := slices.IndexFunc(lines, isToolRun), slices.Index(lines, "first lets go"); ran < 0 || ran < let {
		t.Errorf("the second's first run of git or jj is line %d of %q, want one after the first let go (line %d)", ran, lines, let)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(issue.Dir), "widgets-42.d")); err != nil {
		t.Errorf("the second's working copy: %v", err)
	}
}

func TestASecondProvisionOfATasksWorkingCopyWaitsOutTheFirstsCheckoutAndHoldsUpNoOther(t *testing.T) {
	t.Parallel()
	run := newLocalRunner(t)
	req := provisionRequest(t)
	issue, err := Provision(context.Background(), run, req)
	if err != nil {
		t.Fatalf("Provision: %v", err)
	}
	const branch, otherBranch = "legion/WIDGETS-42.d", "legion/WIDGETS-42.e"
	pushRemoteBranch(t, run.remote, branch, "d.txt")
	pushRemoteBranch(t, run.remote, otherBranch, "e.txt")
	dir, err := TaskDir(issue.Dir, branch)
	if err != nil {
		t.Fatal(err)
	}
	h := newHelperRun(t, issue.Dir)
	first := h.start(t, "provision", "first", branch, helperHoldCheckoutEnv+"=1")
	waitForLog(t, h.log, "the first's checkout holding the working copy's lock, or the first ended", func(lines []string) bool {
		return slices.Contains(lines, "first holds") || ended(lines, "first")
	})
	requireJJWaits(t, h, dir)
	second := h.start(t, "provision", "second", branch)
	waitForLog(t, h.log, "the second waiting for the working copy's lock, running git or jj, or ended", func(lines []string) bool {
		return slices.Contains(lines, "second waits for the working copy") || slices.ContainsFunc(lines, runBy("second")) || ended(lines, "second")
	})
	for until := time.Now().Add(2 * time.Second); time.Now().Before(until); time.Sleep(20 * time.Millisecond) {
		if lines := h.lines(t); slices.ContainsFunc(lines, runBy("second")) {
			t.Errorf("the second ran git or jj while the first's checkout held the working copy's lock: %q", lines)
			break
		}
	}
	other := h.start(t, "provision", "other", otherBranch)
	if !testwait.Holds(time.Minute, testwait.Poll, func() bool { return ended(h.lines(t), "other") }) {
		t.Errorf("the provision of %s had not ended a minute after it began, while the first's checkout held the working copy of %s: %q", otherBranch, branch, h.lines(t))
	}
	requireIssuesJJEnds(t, h)
	h.letGo(t)
	for _, process := range []struct {
		name    string
		command *exec.Cmd
	}{{"first", first}, {"second", second}, {"other", other}} {
		if err := exited(t, "the "+process.name+" provision", process.command); err != nil {
			t.Errorf("the %s provision: %v", process.name, err)
		}
	}
	lines := h.lines(t)
	got := slices.DeleteFunc(slices.Clone(lines), func(line string) bool { return isToolRun(line) || line == "first added" })
	want := []string{"first asks", "first holds", jjStatusWaits, "second asks", "second waits for the working copy", "other asks", "other added", issueJJStatusEnded, "first lets go", "second added"}
	if !slices.Equal(got, want) {
		t.Errorf("the three provisions and the test logged %q, want %q: the other ends while the first's checkout holds, and the second after it", got, want)
	}
	if added, let := slices.Index(lines, "first added"), slices.Index(lines, "first lets go"); added < let {
		t.Errorf("the first's end is line %d of %q, want one after it let go (line %d)", added, lines, let)
	}
	if ran, let := slices.IndexFunc(lines, runBy("second")), slices.Index(lines, "first lets go"); ran < 0 || ran < let {
		t.Errorf("the second's first run of git or jj is line %d of %q, want one after the first let go (line %d)", ran, lines, let)
	}
	for _, file := range []string{filepath.Join(dir, "d.txt"), filepath.Join(filepath.Dir(dir), "widgets-42.e", "e.txt")} {
		if _, err := os.Stat(file); err != nil {
			t.Errorf("a provisioned working copy holds no checkout of its branch: %v", err)
		}
	}
}

func TestAProvisionHoldsNoClonesLockWhileItsUpdateStaleWaitsForTheWorkingCopy(t *testing.T) {
	t.Parallel()
	run := newLocalRunner(t)
	req := provisionRequest(t)
	issue, err := Provision(context.Background(), run, req)
	if err != nil {
		t.Fatalf("Provision: %v", err)
	}
	const branch = "legion/WIDGETS-42.d"
	pushRemoteBranch(t, run.remote, branch, "d.txt")
	task, err := ProvisionTask(context.Background(), context.Background(), run, issue.Dir, branch, req.Log)
	if err != nil {
		t.Fatalf("ProvisionTask(%s): %v", branch, err)
	}
	h := newHelperRun(t, issue.Dir)
	first := h.start(t, "hold-working-copy", "first", branch)
	waitForLog(t, h.log, "the first holding the working copy's lock", func(lines []string) bool { return slices.Contains(lines, "first holds") })
	requireJJWaits(t, h, task.Dir)
	second := h.start(t, "provision", "second", branch)
	waitForLog(t, h.log, "the second running jj workspace update-stale or ended", func(lines []string) bool {
		return slices.ContainsFunc(lines, isUpdateStale) || ended(lines, "second")
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	clone := CloneLock(task.Clone)
	if err := clone.LockContext(ctx); err != nil {
		t.Errorf("the clone's lock while the second's update-stale waits for the working copy's lock: %v, want it free", err)
	} else {
		appendLine(t, h.log, "the test holds the clone's lock")
		clone.Unlock()
	}
	h.letGo(t)
	if err := exited(t, "the process that held the working copy's lock", first); err != nil {
		t.Errorf("the process that held the working copy's lock: %v", err)
	}
	if err := exited(t, "the process that provisioned", second); err != nil {
		t.Errorf("the process that provisioned: %v", err)
	}
	lines := h.lines(t)
	if got, want := slices.DeleteFunc(slices.Clone(lines), isToolRun), []string{"first holds", jjStatusWaits, "second asks", "the test holds the clone's lock", "first lets go", "second added"}; !slices.Equal(got, want) {
		t.Errorf("the two processes and the test logged %q, want %q: the test takes the clone's lock while the first holds the working copy's, and the second ends after the first lets go", got, want)
	}
	if stale, held := slices.IndexFunc(lines, isUpdateStale), slices.Index(lines, "the test holds the clone's lock"); stale < 0 || held < stale {
		t.Errorf("the second's update-stale is line %d of %q, want one before the test held the clone's lock (line %d)", stale, lines, held)
	}
	if _, err := os.Stat(filepath.Join(task.Dir, "d.txt")); err != nil {
		t.Errorf("the working copy after the second's provision holds no checkout of its branch: %v", err)
	}
	if whole, err := CheckedOut(context.Background(), run, task); err != nil || !whole {
		t.Errorf("CheckedOut of the working copy after the second's provision = %t, %v, want true", whole, err)
	}
}

func TestTheWaitForATasksWorkingCopysLockEndsWithItsContext(t *testing.T) {
	t.Parallel()
	run := newLocalRunner(t)
	req := provisionRequest(t)
	issue, err := Provision(context.Background(), run, req)
	if err != nil {
		t.Fatalf("Provision: %v", err)
	}
	const branch, otherBranch = "legion/WIDGETS-42.d", "legion/WIDGETS-42.e"
	pushRemoteBranch(t, run.remote, branch, "d.txt")
	pushRemoteBranch(t, run.remote, otherBranch, "e.txt")
	dir, err := TaskDir(issue.Dir, branch)
	if err != nil {
		t.Fatal(err)
	}
	letGo, err := lockTaskCopy(context.Background(), dir, req.Log)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(letGo)
	before := len(run.Calls())

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	answer := make(chan error, 1)
	go func() {
		_, err := ProvisionTask(ctx, context.Background(), run, issue.Dir, branch, req.Log)
		answer <- err
	}()
	err = testwait.Receive(t, "ProvisionTask's answer once its context ended", answer)
	lock := dir + taskCopyLockSuffix
	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "wait for the lock of the working copy "+dir+", a flock of "+lock) {
		t.Fatalf("ProvisionTask while another holder keeps the lock of its working copy = %v, want the wait for the lock of %s refused with its context's deadline", err, lock)
	}
	if ran := run.Calls()[before:]; len(ran) > 0 {
		t.Errorf("the refused provision ran %d commands, the first %q, want none", len(ran), ran[0].Argv)
	}
	if _, statErr := os.Stat(dir); !errors.Is(statErr, fs.ErrNotExist) {
		t.Errorf("the refused working copy's directory = %v, want none", statErr)
	}
	if clone := CloneLock(issue.Clone); clone.TryLock() {
		clone.Unlock()
	} else {
		t.Fatalf("the clone's lock was held after the refused wait, want it free")
	}
	spent, spend := context.WithCancel(context.Background())
	spend()
	if again, err := lockTaskCopy(spent, dir, req.Log); err == nil {
		again()
		t.Errorf("the lock of the working copy %s was free after the refused wait, while its holder keeps it", dir)
	}
	if _, err := ProvisionTask(testwait.Context(t), context.Background(), run, issue.Dir, otherBranch, req.Log); err != nil {
		t.Errorf("ProvisionTask(%s) after the refused wait: %v", otherBranch, err)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(dir), "widgets-42.e", "e.txt")); err != nil {
		t.Errorf("the working copy of %s holds no checkout of its branch: %v", otherBranch, err)
	}
}

func TestAStaleTasksWorkingCopyWhoseGitWorktreeEntryWasPrunedStaysOnItsRewrittenCommit(t *testing.T) {
	t.Parallel()
	run := newLocalRunner(t)
	req := provisionRequest(t)
	issue, err := Provision(context.Background(), run, req)
	if err != nil {
		t.Fatalf("Provision: %v", err)
	}
	const branch = "legion/WIDGETS-42.d"
	pushRemoteBranch(t, run.remote, branch, "d.txt")
	task, err := ProvisionTask(context.Background(), context.Background(), run, issue.Dir, branch, req.Log)
	if err != nil {
		t.Fatalf("ProvisionTask(%s): %v", branch, err)
	}
	pruned := rewriteAndPrune(t, task.Dir, issue.Dir)
	if _, err := ProvisionTask(context.Background(), context.Background(), run, issue.Dir, branch, req.Log); err != nil {
		t.Fatalf("ProvisionTask of the stale working copy whose git worktree entry went: %v", err)
	}
	pruned.requireOnItsRewrittenCommit(t)
}

func TestAStaleIssuesWorkingCopyWhoseGitWorktreeEntryWasPrunedStaysOnItsRewrittenCommit(t *testing.T) {
	t.Parallel()
	run := newLocalRunner(t)
	req := provisionRequest(t)
	issue, err := Provision(context.Background(), run, req)
	if err != nil {
		t.Fatalf("Provision: %v", err)
	}
	const branch = "legion/WIDGETS-42.d"
	head := pushRemoteBranch(t, run.remote, branch, "d.txt")
	other, err := ProvisionTask(context.Background(), context.Background(), run, issue.Dir, branch, req.Log)
	if err != nil {
		t.Fatalf("ProvisionTask(%s): %v", branch, err)
	}
	runSetup(t, issue.Dir, "jj", "new", head)
	pruned := rewriteAndPrune(t, issue.Dir, other.Dir)
	if _, err := Provision(context.Background(), run, req); err != nil {
		t.Fatalf("Provision of the stale working copy whose git worktree entry went: %v", err)
	}
	pruned.requireOnItsRewrittenCommit(t)
}

type prunedWorkingCopy struct {
	dir, rewritten, base, head string
}

func rewriteAndPrune(t *testing.T, dir, from string) prunedWorkingCopy {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "change.txt"), []byte("the working copy's change\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runSetup(t, dir, "jj", "describe", "-m", "the working copy's change")
	change := strings.TrimSpace(runSetup(t, dir, "jj", "log", "-r", "@", "--no-graph", "-T", "change_id", "--ignore-working-copy"))
	runSetup(t, from, "jj", "rebase", "-r", change, "-d", "main@origin")
	pruned := prunedWorkingCopy{dir: dir, rewritten: commitOf(t, from, change), base: commitOf(t, from, "main@origin"),
		head: strings.TrimSpace(runSetup(t, dir, "git", "rev-parse", "HEAD"))}
	if pruned.head == pruned.base {
		t.Fatalf("git HEAD in %s is main@origin %s before the prune, want the parent the rebase moved the change off: the row's own premise", dir, pruned.base)
	}
	if err := os.RemoveAll(gitWorktreeAdmin(t, dir)); err != nil {
		t.Fatal(err)
	}
	return pruned
}

func (p prunedWorkingCopy) requireOnItsRewrittenCommit(t *testing.T) {
	t.Helper()
	if git := strings.TrimSpace(runSetup(t, p.dir, "git", "rev-parse", "HEAD")); git != p.head {
		t.Errorf("git HEAD immediately after restoring the worktree = %s, want %s, where jj left it and its view records it", git, p.head)
	}
	runSetup(t, p.dir, fixturegit.PinnedJJ(t), "status")
	if at := commitOf(t, p.dir, "@"); at != p.rewritten {
		t.Errorf("the working copy's @ is %s after one more jj command, want the rebased commit of its change %s", at, p.rewritten)
	}
	if parent := commitOf(t, p.dir, "@-"); parent != p.base {
		t.Errorf("the working copy's @- is %s, want main@origin %s, where its change was rebased", parent, p.base)
	}
	if diff := strings.TrimSpace(runSetup(t, p.dir, "jj", "diff", "-r", "@", "--summary", "--ignore-working-copy")); diff != "A change.txt" {
		t.Errorf("the working copy's @ changes %q, want its change alone, A change.txt", diff)
	}
	// The restore writes the Git HEAD jj's view records for the workspace (p.head, recordedGitHead),
	// and the jj command above updates the stale working copy onto its rebased change. jj 0.46 left
	// Git HEAD where the restore wrote it. jj 0.48 exports Git HEAD when it imports and snapshots a
	// colocated working copy (jj ef15b1280, "cli: don't export Git HEAD and refs from non-head
	// operations"), so Git HEAD ends at @-, main@origin, not at the parent the rebase moved off.
	if git := strings.TrimSpace(runSetup(t, p.dir, "git", "rev-parse", "HEAD")); git != p.base {
		t.Errorf("git HEAD in the restored working copy = %s, want its @-, main@origin %s, which jj exports once the working copy is updated (it stood at %s before the prune)", git, p.base, p.head)
	}
}

func TestHelperProvision(t *testing.T) {
	t.Parallel()
	role := os.Getenv(helperRoleEnv)
	if role == "" {
		t.Fatal("the child process of the rows of task_copy_test.go that start processes")
	}
	env := merge(os.Environ(), fixtureenv.Home(os.Getenv(helperHomeEnv)))
	env = merge(env, []string{"JJ_USER=Legion test", "JJ_EMAIL=legion-test@example.invalid"})
	log := os.Getenv(helperLogEnv)
	issue, branch := os.Getenv(helperIssueEnv), os.Getenv(helperBranchEnv)
	clone, err := locationOf(issue)
	if err != nil {
		t.Fatal(err)
	}
	switch role {
	case "hold":
		lock := CloneLock(clone.Clone)
		lock.Lock()
		holdUntilReleased(t, log, lock.Unlock)
	case "hold-working-copy":
		dir, err := TaskDir(issue, branch)
		if err != nil {
			t.Fatal(err)
		}
		file, err := os.OpenFile(filepath.Join(dir, ".jj", "working_copy", "working_copy.lock"), os.O_RDWR|os.O_CREATE, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		if err := unix.Flock(int(file.Fd()), unix.LOCK_EX); err != nil {
			t.Fatal(err)
		}
		holdUntilReleased(t, log, func() { _ = file.Close() })
	case "provision":
		who := os.Getenv(helperWhoEnv)
		appendLine(t, log, who+" asks")
		logged := func(line string) {
			t.Log(line)
			switch {
			case strings.Contains(line, "waits for the lock of its working copy"):
				appendLine(t, log, who+" waits for the working copy")
			case strings.HasSuffix(line, "waits for its lock"):
				appendLine(t, log, who+" waits")
			}
		}
		tools := testTools(t)
		for name, path := range tools {
			wrapper := filepath.Join(t.TempDir(), name)
			script := "#!/bin/sh\nprintf '" + who + " runs %s %s\\n' '" + name + "' \"$*\" >> '" + log + "'\n"
			if name == "jj" && os.Getenv(helperHoldCheckoutEnv) != "" {
				script += "case \" $* \" in *' sparse reset '*) " + helperRoleEnv + "=hold-working-copy '" + os.Args[0] + "' -test.run='^TestHelperProvision$' -test.count=1 >&2 || exit 1 ;; esac\n"
			}
			script += "exec '" + path + "' \"$@\"\n"
			if err := execfile.Write(wrapper, []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			tools[name] = wrapper
		}
		if _, err := ProvisionTask(context.Background(), context.Background(), NewRunnerIn(procgroup.NoReaper, env, testTimeout, tools), issue, branch, logged); err != nil {
			appendLine(t, log, who+" failed: "+err.Error())
			t.Fatalf("ProvisionTask: %v", err)
		}
		appendLine(t, log, who+" added")
	default:
		t.Fatalf("no helper role %q", role)
	}
}

func holdUntilReleased(t *testing.T, log string, letGo func()) {
	t.Helper()
	gate, err := os.OpenFile(os.Getenv(helperReleaseEnv), os.O_RDONLY|unix.O_NONBLOCK, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer gate.Close()
	if err := gate.SetReadDeadline(time.Now().Add(5 * time.Minute)); err != nil {
		t.Fatal(err)
	}
	appendLine(t, log, "first holds")
	var unused [1]byte
	if _, err := gate.Read(unused[:]); !errors.Is(err, io.EOF) {
		t.Fatalf("no release came: %v", err)
	}
	appendLine(t, log, "first lets go")
	letGo()
}

func isToolRun(line string) bool {
	who, _, ran := strings.Cut(line, " runs ")
	return ran && !strings.Contains(who, " ")
}

func runBy(who string) func(line string) bool {
	return func(line string) bool { return strings.HasPrefix(line, who+" runs ") }
}

func isUpdateStale(line string) bool {
	return strings.HasPrefix(line, "second runs jj ") && strings.Contains(line, " workspace update-stale ")
}

func ended(lines []string, who string) bool {
	return slices.ContainsFunc(lines, func(line string) bool {
		return line == who+" added" || strings.HasPrefix(line, who+" failed")
	})
}

const jjStatusBound = 3 * time.Second

const jjStatusWaits = "jj status waits for the working copy's lock"

func requireJJWaits(t *testing.T, h helperRun, dir string) {
	t.Helper()
	jj, err := exec.LookPath("jj")
	if err != nil {
		t.Fatalf("the row drives a real jj: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), jjStatusBound)
	defer cancel()
	status := exec.CommandContext(ctx, jj, "status", "--color=never")
	status.Dir, status.Env, status.WaitDelay = dir, setupEnvironment(), time.Second
	output, err := status.CombinedOutput()
	if ctx.Err() == nil {
		appendLine(t, h.log, "jj status ended")
		t.Errorf("jj status in %s ended (%v) while a process held the working copy's lock, want it waiting for that lock: the lock held is not the one jj takes. It printed:\n%s", dir, err, output)
		return
	}
	appendLine(t, h.log, jjStatusWaits)
}

const issueJJStatusBound = 10 * time.Second

const issueJJStatusEnded = "the issue's jj status ended"

func requireIssuesJJEnds(t *testing.T, h helperRun) {
	t.Helper()
	jj, err := exec.LookPath("jj")
	if err != nil {
		t.Fatalf("the row drives a real jj: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), issueJJStatusBound)
	defer cancel()
	status := exec.CommandContext(ctx, jj, "status", "--color=never")
	status.Dir, status.Env, status.WaitDelay = h.issue, setupEnvironment(), time.Second
	output, err := status.CombinedOutput()
	switch {
	case err == nil:
		appendLine(t, h.log, issueJJStatusEnded)
	case ctx.Err() != nil:
		appendLine(t, h.log, "the issue's jj status waits")
		t.Errorf("jj status in the issue's working copy %s was still running %s after it began, while a process held the lock of a task's working copy and a provision waited for it, want it ended: a jj command of the issue's working copy waits for no provision of another working copy of the clone. It printed:\n%s", h.issue, issueJJStatusBound, output)
	default:
		appendLine(t, h.log, "the issue's jj status failed")
		t.Errorf("jj status in the issue's working copy %s: %v, want exit 0. It printed:\n%s", h.issue, err, output)
	}
}

func appendLine(t *testing.T, log, line string) {
	t.Helper()
	file, err := os.OpenFile(log, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if _, err := file.WriteString(line + "\n"); err != nil {
		t.Fatal(err)
	}
}

func waitForLog(t *testing.T, log, what string, done func(lines []string) bool) {
	t.Helper()
	testwait.Until(t, what, func() ([]string, bool) {
		written, err := os.ReadFile(log)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			t.Fatal(err)
		}
		lines := OutputLines(string(written))
		return lines, done(lines)
	})
}

func TestTheClonesLockIsFreeAfterUnlockWhileAForkedChildHoldsItsDescriptor(t *testing.T) {
	t.Parallel()
	clone := t.TempDir()
	if err := os.Mkdir(filepath.Join(clone, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	holder := CloneLock(clone)
	holder.Lock()
	if holder.fd < 0 {
		holder.Unlock()
		t.Fatal("the clone's lock was taken through no descriptor")
	}
	child, err := unix.FcntlInt(uintptr(holder.fd), unix.F_DUPFD_CLOEXEC, 0)
	if err != nil {
		holder.Unlock()
		t.Fatal(err)
	}
	defer func() { _ = unix.Close(child) }()
	holder.Unlock()
	other := CloneLock(clone)
	if !other.TryLock() {
		t.Fatal("the clone's lock was held after its holder unlocked it, while a forked child holds a copy of its descriptor; want it free")
	}
	other.Unlock()
}

func TestATaskCopysLockIsFreeAfterItsReleaseWhileAForkedChildHoldsItsDescriptor(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "task")
	release, err := lockTaskCopy(context.Background(), dir, func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	child := dupOpenDescriptor(t, dir+taskCopyLockSuffix)
	defer func() { _ = unix.Close(child) }()
	release()
	file, err := openTaskCopyLock(dir)
	if err != nil {
		t.Fatal(err)
	}
	took, err := tryFlock(file)
	if err != nil || !took {
		_ = file.Close()
		t.Fatalf("the working copy's lock after its release, while a forked child holds a copy of its descriptor: taken %t, %v; want it free", took, err)
	}
	unlockTaskCopy(file)
}

func dupOpenDescriptor(t *testing.T, path string) int {
	t.Helper()
	want, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Fatal(err)
	}
	var open []string
	for _, entry := range entries {
		if target, err := os.Readlink(filepath.Join("/proc/self/fd", entry.Name())); err == nil && target == want {
			open = append(open, entry.Name())
		}
	}
	if len(open) != 1 {
		t.Fatalf("this process holds %d descriptors open on %s (%s), want 1", len(open), want, strings.Join(open, ", "))
	}
	fd, err := strconv.Atoi(open[0])
	if err != nil {
		t.Fatal(err)
	}
	dup, err := unix.FcntlInt(uintptr(fd), unix.F_DUPFD_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	return dup
}
