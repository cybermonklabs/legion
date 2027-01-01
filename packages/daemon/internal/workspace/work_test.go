package workspace

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/procgroup"
)

func TestAnUnpushedEditInATasksWorkingCopyHoldsTheIdleRelease(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	run := newLocalRunner(t)
	req := provisionRequest(t)
	issue, err := Provision(ctx, run, req)
	if err != nil {
		t.Fatalf("Provision: %v", err)
	}
	const branch = "legion/WIDGETS-42.d"
	pushRemoteBranch(t, run.remote, branch, "d.txt")
	task, err := ProvisionTask(ctx, ctx, run, issue.Dir, branch, req.Log)
	if err != nil {
		t.Fatalf("ProvisionTask(%s): %v", branch, err)
	}
	read := func() (changed bool, work []string) {
		t.Helper()
		_, changed, work, err := ReadWork(func(args ...string) (string, error) {
			return RunCommand(ctx, procgroup.NoReaper, testTimeout, time.Now(), setupEnvironment(), issue.Dir, nil, args)
		}, "jj", issue.Dir, t.TempDir(), nil)
		if err != nil {
			t.Fatalf("ReadWork in the issue's working copy: %v", err)
		}
		return changed, work
	}
	if changed, work := read(); changed || len(work) != 0 {
		t.Fatalf("the read before the task's edit says changed %v and lists %v, want no work: the task's working copy starts at its branch as origin has it", changed, work)
	}

	if err := os.WriteFile(filepath.Join(task.Dir, "edit.txt"), []byte("the task's unpushed edit\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runSetup(t, task.Dir, "jj", "status", "--color=never", "-R", task.Dir)
	edited := commitOf(t, task.Dir, "@")

	changed, work := read()
	if changed {
		t.Errorf("the read says the issue's own working copy changed, want it as provisioning left it: the edit is the task's")
	}
	if !slices.Contains(work, edited) {
		t.Errorf("the read lists %v, want the task's edited working copy %s among its work: the release would delete the pod with it", work, edited)
	}
}

func TestALocalTagOrBranchThatOriginHoldsAtTheSameObjectIsNoWork(t *testing.T) {
	t.Parallel()
	run := newLocalRunner(t)
	f := newMergedFixture(t, run, "")
	atOrigin := func(args ...string) {
		t.Helper()
		runSetup(t, filepath.Dir(run.remote), append([]string{"git", "--git-dir=" + run.remote}, args...)...)
	}
	inClone := func(args ...string) string {
		t.Helper()
		return strings.TrimSpace(fromOrigin(t, run, f.issue.Clone, append([]string{"git"}, args...)...))
	}
	light := pushPullRequest(t, run, "preserve-light", "light.txt")
	annotated := pushPullRequest(t, run, "preserve-annotated", "annotated.txt")
	atOrigin("tag", "preserve/DEMO-7/light", light)
	atOrigin("tag", "--annotate", "--message", "kept", "preserve/DEMO-7/annotated", annotated)
	atOrigin("update-ref", "-d", "refs/heads/preserve-light")
	atOrigin("update-ref", "-d", "refs/heads/preserve-annotated")
	inClone("fetch", "--quiet", "--tags", "origin")
	branch := pushPullRequest(t, run, "legion/DEMO-9", "branch.txt")
	inClone("fetch", "--quiet", "--refmap=", "origin", "refs/heads/legion/DEMO-9:refs/heads/legion/DEMO-9")
	tree := inClone("rev-parse", "main^{tree}")
	tagOnly := inClone("commit-tree", "-p", "main", "-m", "work only a local tag holds", tree)
	branchOnly := inClone("commit-tree", "-p", "main", "-m", "work only a local branch holds", tree)
	inClone("tag", "local/only", tagOnly)
	inClone("branch", "local-only", branchOnly)
	runSetup(t, f.issue.Clone, "jj", "git", "import", "-R", f.issue.Clone)

	fetched := []string{light, annotated, branch}
	local := []string{tagOnly, branchOnly}
	jjLists := func(revset string) []string {
		t.Helper()
		return OutputLines(runSetup(t, f.issue.Dir, "jj", "log", "-R", f.issue.Dir, "--ignore-working-copy", "-r", revset, "--no-graph", "-T", `commit_id ++ "\n"`))
	}
	refs := jjLists("tags() | bookmarks()")
	if missing := slices.DeleteFunc(slices.Concat(fetched, local), func(id string) bool { return slices.Contains(refs, id) }); len(missing) != 0 {
		t.Fatalf("jj names no local tag or bookmark at %v: the plain Git fetch and the local refs must reach jj", missing)
	}
	recorded := jjLists("::(" + originRevset + ")")
	if held := slices.DeleteFunc(slices.Clone(fetched), func(id string) bool { return !slices.Contains(recorded, id) }); len(held) != 0 {
		t.Fatalf("jj records %v of %v as origin's: the clone's own view must miss origin's refs for the test to mean anything", held, fetched)
	}

	originAnswers := append(setupEnvironment(), "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=url."+run.remote+".insteadOf", "GIT_CONFIG_VALUE_0=https://github.com/acme/widgets")
	for _, tc := range []struct {
		name string
		env  []string
		want []string
	}{
		{name: "origin answers", env: originAnswers, want: local},
		{name: "control: origin does not answer, so the clone's refs alone decide", env: setupEnvironment(), want: slices.Concat(fetched, local)},
	} {
		read := func(args ...string) (string, error) {
			return RunCommand(context.Background(), procgroup.NoReaper, testTimeout, time.Now(), tc.env, f.issue.Dir, nil, args)
		}
		_, changed, work, err := ReadWork(read, "jj", f.issue.Dir, t.TempDir(), nil)
		if err != nil || changed || !sameCommits(work, tc.want) {
			t.Errorf("%s: ReadWork = changed %t, work %v, %v; want the work %v alone (fetched by plain Git: %v)", tc.name, changed, work, err, tc.want, fetched)
		}
		changed, count, err := ReadReleaseWork(read, "jj", f.issue.Dir, "", nil)
		if err != nil || changed || count != len(tc.want) {
			t.Errorf("%s: ReadReleaseWork = changed %t, %d commits, %v; want the %d commits of %v", tc.name, changed, count, err, len(tc.want), tc.want)
		}
	}
}

func TestMatchingMergedHeadsKeepsTheHeadsOfOneObjectFormat(t *testing.T) {
	t.Parallel()
	short, long, other := strings.Repeat("a1", 20), strings.Repeat("b2", 32), strings.Repeat("c3", 20)
	heads := []string{short, long, other}
	for _, tc := range []struct {
		name, head string
		want       []string
	}{
		{"a SHA-1 head", strings.Repeat("d", 40), []string{short, other}},
		{"a SHA-256 head", strings.Repeat("d", 64), []string{long}},
		{"no head", "", heads},
		{"a head that is no commit id", strings.Repeat("D", 40), heads},
	} {
		if got := MatchingMergedHeads(heads, tc.head); !slices.Equal(got, tc.want) {
			t.Errorf("%s: MatchingMergedHeads = %q, want %q", tc.name, got, tc.want)
		}
	}
	if want := []string{short, long, other}; !slices.Equal(heads, want) {
		t.Errorf("MatchingMergedHeads left its input at %q, want %q", heads, want)
	}
}

func TestOwnSideHeadsClassifiesAllHeadsWithinArgumentLimit(t *testing.T) {
	t.Parallel()
	for _, groups := range []int{463, 464, 2000} {
		t.Run(fmt.Sprintf("%d_operation_groups", groups), func(t *testing.T) {
			f := newSideHeadArgFixture(groups)
			got, err := ownSideHeads(jjRead{run: f.run, jj: "jj", dir: "/workspace", tempDir: t.TempDir()}, nil)
			if err != nil {
				t.Fatalf("ownSideHeads with %d creating operations: %v", groups, err)
			}
			if len(f.checked) != groups {
				t.Errorf("read origin at %d creating operations, want %d", len(f.checked), groups)
			}
			if len(got) != len(f.want) {
				t.Fatalf("ownSideHeads returned %d heads, want %d", len(got), len(f.want))
			}
			for i, want := range f.want {
				if got[i] != want {
					t.Fatalf("ownSideHeads head %d = %s, want %s in candidate order", i, got[i], want)
				}
			}
		})
	}
}

func TestReadWorkFailsClosedOnLaterSideHeadHistoryError(t *testing.T) {
	t.Parallel()
	f := newSideHeadArgFixture(2000)
	f.laterHistoryError = errors.New("origin history read failed after the evolution log answered")

	head, changed, work, err := ReadWork(f.run, "jj", "/workspace", t.TempDir(), nil)
	if !errors.Is(err, f.laterHistoryError) {
		t.Fatalf("ReadWork after the evolution log answered every side head: %v, want %v", err, f.laterHistoryError)
	}
	if head != "" || changed || len(work) != 0 {
		t.Fatalf("ReadWork after the later history error returned head %q, changed %t and %d work commits, want no result", head, changed, len(work))
	}
	requireRevsetFilesPrivateAndRemoved(t, f.revsetFiles)
}

func TestReadWorkListsEverySideHeadPastTheArgumentLimit(t *testing.T) {
	t.Parallel()
	issue, err := Provision(context.Background(), newLocalRunner(t), provisionRequest(t))
	if err != nil {
		t.Fatalf("Provision: %v", err)
	}
	const retained = 2500
	want := retainSideHeads(t, issue, retained)
	if err := os.WriteFile(filepath.Join(issue.Dir, "edit.txt"), []byte("a role's unpushed edit\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	w := &revsetArgWatch{dir: issue.Dir}
	head, changed, work, err := ReadWork(w.run, "jj", issue.Dir, t.TempDir(), nil)
	if err != nil {
		t.Fatalf("ReadWork over %d side heads: %v (first argument past the limit: %v)", retained, err, w.tooLong)
	}
	if w.tooLong != nil {
		t.Errorf("ReadWork handed a process %v", w.tooLong)
	}
	if w.longest+1 <= maxArgBytes {
		t.Errorf("the longest revision ReadWork took from a file is %d bytes, want more than an argument of %d bytes with its NUL holds: the fixture no longer reaches the limit", w.longest, maxArgBytes)
	}
	edited := commitOf(t, issue.Dir, "@")
	if head != edited || !changed {
		t.Errorf("ReadWork answered the working copy %s, changed %t, want the edit it recorded, %s, changed true", head, changed, edited)
	}
	want = append(want, edited)
	if !sameCommits(work, want) {
		missing := slices.DeleteFunc(slices.Clone(want), func(id string) bool { return slices.Contains(work, id) })
		t.Errorf("ReadWork listed %d work commits, want exactly the %d the fixture made (the edited working copy, %d side heads and the parent under one of them); it left out %d, the first %q", len(work), len(want), retained, len(missing), missing[:min(len(missing), 3)])
	}
	requireRevsetFilesPrivateAndRemoved(t, w.revsetFiles)
}

func TestReadWorkFailsClosedOnLaterWorkHeadsError(t *testing.T) {
	t.Parallel()
	issue, err := Provision(context.Background(), newLocalRunner(t), provisionRequest(t))
	if err != nil {
		t.Fatalf("Provision: %v", err)
	}
	retainSideHeads(t, issue, 3)
	if err := os.WriteFile(filepath.Join(issue.Dir, "edit.txt"), []byte("a role's unpushed edit\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	unavailable := errors.New("the read of the work's heads failed after the work list answered")
	w := &revsetArgWatch{dir: issue.Dir, fail: func(revision string) error {
		if strings.HasPrefix(revision, "heads(") {
			return unavailable
		}
		return nil
	}}

	head, changed, work, err := ReadWork(w.run, "jj", issue.Dir, t.TempDir(), nil)
	if !errors.Is(err, unavailable) {
		t.Fatalf("ReadWork after the work list answered: %v, want %v", err, unavailable)
	}
	if head != "" || changed || len(work) != 0 {
		t.Fatalf("ReadWork after the heads error returned head %q, changed %t and %d work commits, want no result", head, changed, len(work))
	}
	requireRevsetFilesPrivateAndRemoved(t, w.revsetFiles)
}

func retainSideHeads(t *testing.T, issue Workspace, count int) []string {
	t.Helper()
	base := commitOf(t, issue.Clone, "main@origin")
	var stream strings.Builder
	reviewImportCommit(&stream, "refs/heads/side-0", 1, base, 0, "an unpushed parent")
	for n := range count {
		from := base
		if n == 0 {
			from = ":1"
		}
		reviewImportCommit(&stream, fmt.Sprintf("refs/heads/side-%d", n), 0, from, n+1, fmt.Sprintf("retained side head %d", n))
	}
	importer := exec.Command("git", "fast-import", "--quiet")
	importer.Dir = issue.Clone
	importer.Env = setupEnvironment()
	importer.Stdin = strings.NewReader(stream.String())
	if output, err := importer.CombinedOutput(); err != nil {
		t.Fatalf("git fast-import of %d side heads: %v\n%s", count, err, output)
	}
	made := strings.Fields(runSetup(t, issue.Clone, "git", "for-each-ref", "--format=%(objectname)", "refs/heads/side-*"))
	made = append(made, strings.TrimSpace(runSetup(t, issue.Clone, "git", "rev-parse", "refs/heads/side-0~1")))
	if len(made) != count+1 {
		t.Fatalf("git made %d commits, want %d side heads and the parent under one", len(made), count+1)
	}
	runSetup(t, issue.Clone, "jj", "git", "import", "-R", issue.Clone, "--ignore-working-copy")
	runSetup(t, issue.Clone, "jj", "bookmark", "delete", "-R", issue.Clone, "--ignore-working-copy", "glob:side-*")
	return made
}

type revsetArgWatch struct {
	dir         string
	fail        func(revision string) error
	tooLong     error
	revsetFiles []sideHeadArgFile
	longest     int
}

func (w *revsetArgWatch) run(args ...string) (string, error) {
	argv, configs, files, err := splitRevsetFiles(args)
	if err != nil {
		return "", err
	}
	w.revsetFiles = append(w.revsetFiles, files...)
	if err := tooLongArg(argv, args); err != nil && w.tooLong == nil {
		w.tooLong = err
	}
	if len(configs) > 0 {
		i := slices.Index(argv, "-r")
		if i < 0 || i+1 == len(argv) {
			return "", fmt.Errorf("the watch expected a jj command that takes its revision from %q", configs)
		}
		revision, err := sideHeadArgResolve(argv[i+1], configs)
		if err != nil {
			return "", err
		}
		w.longest = max(w.longest, len(revision))
		if w.fail != nil {
			if err := w.fail(revision); err != nil {
				return "", err
			}
		}
	}
	return RunCommand(context.Background(), procgroup.NoReaper, testTimeout, time.Now(), setupEnvironment(), w.dir, nil, args)
}

const maxArgBytes = 32 * 4096

func tooLongArg(argv, args []string) error {
	for i, arg := range args {
		if size := len(arg) + 1; size > maxArgBytes {
			return fmt.Errorf("%s argument %d is %d bytes including NUL (limit %d): %w", strings.Join(argv[:min(len(argv), 2)], " "), i, size, maxArgBytes, syscall.E2BIG)
		}
	}
	return nil
}

func splitRevsetFiles(args []string) (argv, configs []string, files []sideHeadArgFile, err error) {
	for i := 0; i < len(args); i++ {
		if args[i] == "--config-file" && i+1 < len(args) {
			configs = append(configs, args[i+1])
			i++
		} else {
			argv = append(argv, args[i])
		}
	}
	for _, path := range configs {
		info, err := os.Lstat(path)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("the configuration file the command names cannot be read: %w", err)
		}
		files = append(files, sideHeadArgFile{path: path, mode: info.Mode()})
	}
	return argv, configs, files, nil
}

type sideHeadArgFile struct {
	path string
	mode os.FileMode
}

func requireRevsetFilesPrivateAndRemoved(t *testing.T, files []sideHeadArgFile) {
	t.Helper()
	if len(files) == 0 {
		t.Fatal("no command named a revision-set file, so none can show such files private and removed")
	}
	for _, file := range files {
		if !file.mode.IsRegular() || file.mode.Perm() != 0o600 {
			t.Errorf("the revision-set file %s was %v while its command ran, want a regular file only its owner reads and writes (-rw-------)", file.path, file.mode)
		}
		if _, err := os.Lstat(file.path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("the revision-set file %s is still there after the read (%v), want it removed", file.path, err)
		}
	}
}

type sideHeadArgFixture struct {
	candidates, want  []string
	created, heldAt   map[string]string
	checked           map[string]bool
	laterHistoryError error

	revsetFiles []sideHeadArgFile
	evolved     bool
}

func newSideHeadArgFixture(groups int) *sideHeadArgFixture {
	f := &sideHeadArgFixture{
		created: make(map[string]string, groups+1),
		heldAt:  make(map[string]string),
		checked: make(map[string]bool, groups),
	}
	for n := groups; n > 0; n-- {
		id, op := fmt.Sprintf("%040x", n), fmt.Sprintf("%0128x", groups+n)
		f.candidates = append(f.candidates, id)
		f.created[id] = op
		if (groups-n)%3 == 0 {
			f.heldAt[op] = id
		} else {
			f.want = append(f.want, id)
		}
		if n == groups/2 {
			const unknown = "ffffffffffffffffffffffffffffffffffffffff"
			f.candidates = append(f.candidates, unknown)
			f.created[unknown] = "<Error: operation not found>"
			f.want = append(f.want, unknown)
		}
	}
	return f
}

const sideHeadArgWorkingCopy = "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"

var (
	sideHeadArgCommit  = regexp.MustCompile(`commit_id\(([0-9a-f]{40})\)`)
	sideHeadArgHistory = regexp.MustCompile(`\(((?:commit_id\([0-9a-f]{40}\)(?:\s*\|\s*)?)+)\)\s*&\s*` +
		`::at_operation\(([0-9a-f]{128}),\s*` +
		`remote_bookmarks\(remote=exact:"origin"\)\s*\|\s*remote_tags\(remote=exact:"origin"\)\)`)
)

func (f *sideHeadArgFixture) run(args ...string) (string, error) {
	argv, configs, files, err := splitRevsetFiles(args)
	if err != nil {
		return "", err
	}
	if len(argv) < 2 {
		return "", errors.New("fixture expected a jj command")
	}
	f.revsetFiles = append(f.revsetFiles, files...)
	if err := tooLongArg(argv, args); err != nil {
		return "", err
	}
	i := slices.Index(argv, "-r")
	if argv[0] == "jj" && len(argv) > 2 && argv[1] == "op" && argv[2] == "log" {
		return "", nil
	}
	if argv[0] != "jj" || i < 0 || i+1 == len(argv) {
		return "", errors.New("fixture expected a jj command with a revision argument")
	}
	rev, err := sideHeadArgResolve(argv[i+1], configs)
	if err != nil {
		return "", err
	}
	switch {
	case argv[1] == "log" && rev == "@":
		return sideHeadArgWorkingCopy + " false", nil
	case argv[1] == "log" && rev == "@ & (::("+originRevset+"))":
		return "", nil
	case argv[1] == "log" && rev == sideHeadCandidates:
		return strings.Join(f.candidates, "\n"), nil
	case argv[1] == "evolog":
		terms := sideHeadArgCommit.FindAllStringSubmatch(rev, -1)
		if len(terms) == 0 || len(terms) != strings.Count(rev, "commit_id(") {
			return "", errors.New("fixture could not read the evolog commit selectors")
		}
		var entries []string
		for _, term := range slices.Backward(terms) {
			id := term[1]
			op, ok := f.created[id]
			if !ok {
				return "", fmt.Errorf("fixture has no evolution for %s", id)
			}
			entries = append(entries, id+" "+op)
		}
		f.evolved = true
		return strings.Join(entries, "\n"), nil
	case argv[1] == "log" && strings.Contains(rev, "at_operation("):
		type group struct {
			op  string
			ids []string
		}
		var groups []group
		named := 0
		for _, match := range sideHeadArgHistory.FindAllStringSubmatch(rev, -1) {
			g := group{op: match[2]}
			for _, term := range sideHeadArgCommit.FindAllStringSubmatch(match[1], -1) {
				g.ids = append(g.ids, term[1])
			}
			groups = append(groups, g)
			named += len(g.ids)
		}
		if len(groups) == 0 || len(groups) != strings.Count(rev, "at_operation(") || named != strings.Count(rev, "commit_id(") {
			return "", errors.New("fixture could not read all historical origin selectors")
		}
		var held []string
		for _, g := range slices.Backward(groups) {
			for _, id := range slices.Backward(g.ids) {
				if f.created[id] != g.op {
					return "", fmt.Errorf("fixture: historical origin query paired commit %s with the wrong creating operation %s", id, g.op)
				}
				if f.heldAt[g.op] == id {
					held = append(held, id)
				}
			}
		}
		if f.laterHistoryError != nil && f.evolved {
			return "", f.laterHistoryError
		}
		for _, g := range groups {
			for _, id := range g.ids {
				f.checked[id] = true
			}
		}
		return strings.Join(held, "\n"), nil
	default:
		return "", fmt.Errorf("fixture received an unexpected jj %s with a %d-byte revision argument", argv[1], len(rev))
	}
}

func sideHeadArgResolve(raw string, configs []string) (string, error) {
	aliases := map[string]string{}
	for _, path := range configs {
		content, err := os.ReadFile(path)
		if err != nil {
			return "", fmt.Errorf("fixture could not read the configuration file the command names: %w", err)
		}
		table := ""
		for line := range strings.Lines(string(content)) {
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			if strings.HasPrefix(line, "[") {
				table = line
				continue
			}
			key, value, ok := strings.Cut(line, " = ")
			var name, definition string
			if table != "[revset-aliases]" || !ok || json.Unmarshal([]byte(key), &name) != nil || json.Unmarshal([]byte(value), &definition) != nil {
				return "", fmt.Errorf("fixture reads only quoted revset aliases, not a %d-byte line under %q", len(line), table)
			}
			aliases[name] = definition
		}
	}
	if definition, ok := aliases[raw]; ok {
		return definition, nil
	}
	return raw, nil
}

//nolint:paralleltest // asserts the flock is free right after SnapshotTaskWorkingCopies releases it; a parallel test that forks a child while the lock file is open gives that child a copy of the open file until it execs, so the flock can outlive the snapshot's close.
func TestSnapshotTaskWorkingCopiesFailsWithoutWaitingWhenTaskCopyLockIsHeld(t *testing.T) {
	ctx := context.Background()
	run := newLocalRunner(t)
	req := provisionRequest(t)
	issue, err := Provision(ctx, run, req)
	if err != nil {
		t.Fatalf("Provision: %v", err)
	}
	const branch = "legion/WIDGETS-42.d"
	pushRemoteBranch(t, run.remote, branch, "d.txt")
	task, err := ProvisionTask(ctx, ctx, run, issue.Dir, branch, req.Log)
	if err != nil {
		t.Fatalf("ProvisionTask(%s): %v", branch, err)
	}

	unlock, err := lockTaskCopy(ctx, task.Dir, func(string) {})
	if err != nil {
		t.Fatalf("lockTaskCopy: %v", err)
	}
	var taskLogCalls int
	runIn := func(dir string, args ...string) (string, error) {
		if dir == task.Dir {
			taskLogCalls++
		}
		return RunCommand(ctx, procgroup.NoReaper, testTimeout, time.Now(), setupEnvironment(), dir, nil, args)
	}
	err = SnapshotTaskWorkingCopies(runIn, "jj", issue.Dir, req.Issue, nil)
	unlock()
	lockPath := task.Dir + taskCopyLockSuffix
	if err == nil || !strings.Contains(err.Error(), lockPath) {
		t.Fatalf("SnapshotTaskWorkingCopies with held lock = %v, want an error naming %s", err, lockPath)
	}
	if taskLogCalls != 0 {
		t.Fatalf("SnapshotTaskWorkingCopies ran %d jj commands in %s while its lock was held, want 0", taskLogCalls, task.Dir)
	}

	if err := SnapshotTaskWorkingCopies(runIn, "jj", issue.Dir, req.Issue, nil); err != nil {
		t.Fatalf("SnapshotTaskWorkingCopies after unlock: %v", err)
	}
	if taskLogCalls != 1 {
		t.Fatalf("SnapshotTaskWorkingCopies ran %d jj commands in %s after unlock, want 1", taskLogCalls, task.Dir)
	}
	release, err := tryLockTaskCopy(task.Dir)
	if err != nil {
		t.Fatalf("task-copy lock remained held after SnapshotTaskWorkingCopies returned: %v", err)
	}
	release()
}
