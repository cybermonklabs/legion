package workspace

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/procgroup"
)

// The idle release takes an issue's pod only when the read of its work (ReadWork, which a role's
// shim and the pod's launcher make in the issue's own working copy) finds none. A task's working
// copy is another jj workspace of the same clone, beside the issue's (ProvisionTask), and what its
// agent writes there is on no remote until the agent pushes it. WorkRevset counts the working copy
// of every workspace of the clone (working_copies()), so the read made in the issue's own working
// copy lists an edit jj recorded in the task's working copy, and the release keeps the pod for it.
//
// The fault it catches is a read of the issue's own working copy alone (its control: @ in place of
// working_copies() in WorkRevset), which answers that the pod holds no work and lets the release
// delete it with the task's edit on its disk.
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
	// read is the release's read, made in the issue's own working copy.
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

	// The task's agent edits a file of its working copy, and the next jj command it runs there
	// records the edit in that working copy's commit.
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

func TestOwnSideHeadsClassifiesAllHeadsWithinArgumentLimit(t *testing.T) {
	t.Parallel()
	for _, groups := range []int{463, 464, 2000} {
		t.Run(fmt.Sprintf("%d_operation_groups", groups), func(t *testing.T) {
			f := newSideHeadArgFixture(groups)
			got, err := ownSideHeads(f.run, func(args ...string) []string {
				return append([]string{"jj"}, args...)
			}, "/workspace", t.TempDir(), nil)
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
	f.requireRevsetFilesPrivateAndRemoved(t)
}

// The heads of the listed work are the read's last jj command, and it can fail after the work list
// answered: the read then answers nothing, never the work jj listed before Git's walk took out what
// origin holds.
func TestReadWorkFailsClosedOnLaterWorkHeadsError(t *testing.T) {
	t.Parallel()
	issue, err := Provision(context.Background(), newLocalRunner(t), provisionRequest(t))
	if err != nil {
		t.Fatalf("Provision: %v", err)
	}
	f := newRetainedSideHeadFixture(issue.Clone, 100)
	f.headsError = errors.New("the read of the work's heads failed after the work list answered")

	head, changed, work, err := ReadWork(f.run, "jj", issue.Dir, t.TempDir(), nil)
	if !errors.Is(err, f.headsError) {
		t.Fatalf("ReadWork after the work list answered: %v, want %v", err, f.headsError)
	}
	if head != "" || changed || len(work) != 0 {
		t.Fatalf("ReadWork after the heads error returned head %q, changed %t and %d work commits, want no result", head, changed, len(work))
	}
	f.requireRevsetFilesPrivateAndRemoved(t)
}

// One operation can leave thousands of side heads, as a rebase of many of a role's branches does,
// and the read names each of them in the revisions it hands jj: the evolution log's, the query of
// origin at their making, the work's and the work's heads(). Linux refuses an execve argument of
// more than 32 pages, 128 KiB on 4 KiB pages, which a revset of some 2,430 commit_id() terms
// passes. The read must still list the changed working copy, every retained side head and the
// unpushed parent under one of them, in jj's order, less the heads origin held when a fetch made
// them and the heads Git alone sees origin's tag reach.
func TestReadWorkListsEverySideHeadPastTheArgumentLimit(t *testing.T) {
	t.Parallel()
	issue, err := Provision(context.Background(), newLocalRunner(t), provisionRequest(t))
	if err != nil {
		t.Fatalf("Provision: %v", err)
	}
	f := newRetainedSideHeadFixture(issue.Clone, 2500)

	head, changed, work, err := ReadWork(f.run, "jj", issue.Dir, t.TempDir(), nil)
	if err != nil {
		t.Fatalf("ReadWork over %d side heads, after reading origin at the making of %d: %v (first command the argument limit refused: %v)", len(f.candidates), len(f.checked), err, f.tooLong)
	}
	if head != sideHeadArgWorkingCopy || !changed {
		t.Errorf("ReadWork answered the working copy %s, changed %t, want %s, changed true", head, changed, sideHeadArgWorkingCopy)
	}
	if len(f.checked) != len(f.candidates) {
		t.Errorf("ReadWork read origin at the making of %d side heads, want all %d", len(f.checked), len(f.candidates))
	}
	if len(work) != len(f.wantWork) {
		t.Fatalf("ReadWork listed %d work commits, want %d", len(work), len(f.wantWork))
	}
	for i, want := range f.wantWork {
		if work[i] != want {
			t.Fatalf("ReadWork work commit %d = %s, want %s in jj's order", i, work[i], want)
		}
	}
	f.requireRevsetFilesPrivateAndRemoved(t)
}

// Replies vary with the commits and operations in each command so a command that drops some of
// them cannot be hidden by a canned answer for the whole repository.
type sideHeadArgFixture struct {
	candidates, want  []string
	created, heldAt   map[string]string
	checked           map[string]bool
	laterHistoryError error

	// tooLong is the first command the argument limit refused, revsetFiles each revision-set file a
	// command named, as it was while the command ran, and evolved and worked whether the evolution
	// log and the work list have answered. headsError fails the read of the work's heads once the
	// work list has answered, as laterHistoryError fails the historical origin query once the
	// evolution log has.
	tooLong     error
	revsetFiles []sideHeadArgFile
	evolved     bool
	worked      bool
	headsError  error

	// A whole ReadWork's replies (newRetainedSideHeadFixture), empty for the classification alone:
	// the clone whose Git directory each git names, origin's tag targets, the unpushed parent under
	// a side head, the commits Git alone sees origin's tag reach, and the work the read answers.
	clone      string
	originTags []string
	ancestors  map[string]string
	gitHeld    map[string]bool
	wantWork   []string
}

// sideHeadArgFile is a revision-set file a command named and its mode while the command ran.
type sideHeadArgFile struct {
	path string
	mode os.FileMode
}

// requireRevsetFilesPrivateAndRemoved fails t unless the read's commands named at least one
// revision-set file, each was a regular file only its owner could read or write while its command
// ran, and none is left after the read, whether its command answered or failed.
func (f *sideHeadArgFixture) requireRevsetFilesPrivateAndRemoved(t *testing.T) {
	t.Helper()
	if len(f.revsetFiles) == 0 {
		t.Fatal("no command named a revision-set file, so none can show such files private and removed")
	}
	for _, file := range f.revsetFiles {
		if !file.mode.IsRegular() || file.mode.Perm() != 0o600 {
			t.Errorf("the revision-set file %s was %v while its command ran, want a regular file only its owner reads and writes (-rw-------)", file.path, file.mode)
		}
		if _, err := os.Lstat(file.path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("the revision-set file %s is still there after the read (%v), want it removed", file.path, err)
		}
	}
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

// sideHeadArgWorkingCopy is the commit of the working copy every fixture's read snapshots, which
// holds a change.
const sideHeadArgWorkingCopy = "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"

// newRetainedSideHeadFixture answers a whole ReadWork in a workspace whose shared clone is clone:
// retained side heads that one local operation made, among three heads that three fetches brought
// in while origin held each. jj recorded origin's tag target without its parents, as it records a
// commit .git/shallow listed, so only Git sees that tag reach two of the retained heads.
func newRetainedSideHeadFixture(clone string, retained int) *sideHeadArgFixture {
	f := &sideHeadArgFixture{
		created:   map[string]string{},
		heldAt:    map[string]string{},
		checked:   map[string]bool{},
		clone:     clone,
		ancestors: map[string]string{},
		gitHeld:   map[string]bool{},
		wantWork:  []string{sideHeadArgWorkingCopy},
	}
	made := 0
	commit := func() string {
		made++
		// The scrambled prefix keeps jj's order from being the ids' sorted order; the count after
		// it keeps every id distinct.
		return fmt.Sprintf("%08x%032x", uint32(made)*2654435761, made)
	}
	fetched := func() {
		id, op := commit(), fmt.Sprintf("%0128x", len(f.heldAt)+1)
		f.candidates = append(f.candidates, id)
		f.created[id], f.heldAt[op] = op, id
	}
	local := strings.Repeat("0a", 64)
	f.originTags = []string{commit()}
	fetched()
	for n := range retained {
		if n == retained/2 {
			fetched()
		}
		id := commit()
		f.candidates = append(f.candidates, id)
		f.created[id] = local
		if n == retained/4 || n == 3*retained/4 {
			f.gitHeld[id] = true
			continue
		}
		f.wantWork = append(f.wantWork, id)
		if n == 10 {
			parent := commit()
			f.ancestors[id] = parent
			f.wantWork = append(f.wantWork, parent)
		}
	}
	fetched()
	return f
}

var (
	sideHeadArgCommit  = regexp.MustCompile(`commit_id\(([0-9a-f]{40})\)`)
	sideHeadArgHistory = regexp.MustCompile(`\(((?:commit_id\([0-9a-f]{40}\)(?:\s*\|\s*)?)+)\)\s*&\s*` +
		`::at_operation\(([0-9a-f]{128}),\s*` +
		`remote_bookmarks\(remote=exact:"origin"\)\s*\|\s*remote_tags\(remote=exact:"origin"\)\)`)
)

func (f *sideHeadArgFixture) run(args ...string) (string, error) {
	// The read may hand jj a revision through an alias that a configuration file of its own
	// declares rather than in argv, so each reply reads the revision with those aliases resolved.
	var argv, configs []string
	for i := 0; i < len(args); i++ {
		if args[i] == "--config-file" && i+1 < len(args) {
			configs = append(configs, args[i+1])
			i++
		} else {
			argv = append(argv, args[i])
		}
	}
	if len(argv) < 2 {
		return "", errors.New("fixture expected a jj or git command")
	}
	for _, path := range configs {
		info, err := os.Lstat(path)
		if err != nil {
			return "", fmt.Errorf("fixture could not read the configuration file the command names: %w", err)
		}
		f.revsetFiles = append(f.revsetFiles, sideHeadArgFile{path: path, mode: info.Mode()})
	}
	// Linux limits each execve argument, including its trailing NUL, to 32 pages.
	// Model 4 KiB pages even when the test runs on a different host.
	const maxArgBytes = 32 * 4096
	for i, arg := range args {
		if size := len(arg) + 1; size > maxArgBytes {
			err := fmt.Errorf("%s %s argument %d is %d bytes including NUL (limit %d): %w", argv[0], argv[1], i, size, maxArgBytes, syscall.E2BIG)
			if f.tooLong == nil {
				f.tooLong = err
			}
			return "", err
		}
	}
	if argv[0] == "git" && f.clone != "" {
		return f.revList(argv)
	}
	i := slices.Index(argv, "-r")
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
	case argv[1] == "log" && f.clone != "" && rev == `remote_tags(remote=exact:"origin")`:
		return strings.Join(f.originTags, "\n"), nil
	case argv[1] == "log" && f.clone != "" && strings.HasPrefix(rev, "heads(") && strings.HasSuffix(rev, ")"):
		listed, err := f.work(rev[len("heads(") : len(rev)-1])
		if err != nil {
			return "", err
		}
		if f.headsError != nil && f.worked {
			return "", f.headsError
		}
		return strings.Join(slices.DeleteFunc(listed, func(id string) bool {
			for _, parent := range f.ancestors {
				if parent == id {
					return true
				}
			}
			return false
		}), "\n"), nil
	case argv[1] == "log" && f.clone != "":
		listed, err := f.work(rev)
		if err != nil {
			return "", err
		}
		f.worked = true
		return strings.Join(listed, "\n"), nil
	default:
		return "", fmt.Errorf("fixture received an unexpected jj %s with a %d-byte revision argument", argv[1], len(rev))
	}
}

// work is jj's answer to rev, the read's work revision: the working copy, which holds a change,
// then each side head rev names, with the unpushed parent under it, in jj's order. A revision of
// another shape, or one that names a commit the fixture does not hold as a side head, is refused.
func (f *sideHeadArgFixture) work(rev string) ([]string, error) {
	const roots = `(::(working_copies() | bookmarks() | tags()`
	const filter = `) ~ ::(remote_bookmarks(remote=exact:"origin") | remote_tags(remote=exact:"origin"))) ~ (empty() & description(exact:""))`
	body, rooted := strings.CutPrefix(rev, roots)
	body, filtered := strings.CutSuffix(body, filter)
	if !rooted || !filtered {
		return nil, fmt.Errorf("fixture received a %d-byte revision that is not the read's work", len(rev))
	}
	named := map[string]bool{}
	if body != "" {
		heads, ok := strings.CutPrefix(body, " | ")
		var ids []string
		for _, term := range sideHeadArgCommit.FindAllStringSubmatch(heads, -1) {
			ids = append(ids, term[1])
		}
		if !ok || len(ids) == 0 || heads != "commit_id("+strings.Join(ids, ") | commit_id(")+")" {
			return nil, fmt.Errorf("fixture could not read the side heads of a %d-byte work revision", len(rev))
		}
		for _, id := range ids {
			if _, ok := f.created[id]; !ok {
				return nil, fmt.Errorf("fixture holds no side head %s that the work names", id)
			}
			named[id] = true
		}
	}
	listed := []string{sideHeadArgWorkingCopy}
	for _, id := range f.candidates {
		if named[id] {
			listed = append(listed, id)
			if parent := f.ancestors[id]; parent != "" {
				listed = append(listed, parent)
			}
		}
	}
	return listed, nil
}

// revList is Git's answer to the walk lessGitReaches makes over the clone: each commit under the
// heads given before --not, less each commit Git sees origin's tag reach. A walk over another Git
// directory, one that leaves out other refs than origin's branches and its tags, or one from a
// commit that is no head of the work, is refused.
func (f *sideHeadArgFixture) revList(argv []string) (string, error) {
	walk, not := slices.Index(argv, "rev-list"), slices.Index(argv, "--not")
	if walk < 0 || not < walk || !slices.Contains(argv[:walk], "--git-dir="+filepath.Join(f.clone, ".git")) {
		return "", fmt.Errorf("fixture expected a git rev-list over the clone's Git directory, less origin's refs, in %d arguments", len(argv))
	}
	if origin := argv[not+1:]; !slices.Equal(origin, append([]string{"--remotes=origin"}, f.originTags...)) {
		return "", fmt.Errorf("fixture expected the walk to leave out origin's branches and the tags %q, got %q", f.originTags, origin)
	}
	var unreached []string
	for _, head := range argv[walk+1 : not] {
		if _, ok := f.created[head]; !ok && head != sideHeadArgWorkingCopy {
			return "", fmt.Errorf("fixture holds no head %s of the work for Git to walk from", head)
		}
		for id := head; id != ""; id = f.ancestors[id] {
			if !f.gitHeld[id] {
				unreached = append(unreached, id)
			}
		}
	}
	return strings.Join(unreached, "\n"), nil
}

// sideHeadArgResolve is raw, the revision a jj command names, or, where raw is the name of a revset
// alias that a configuration file the command names declares, that alias's definition. The fixture
// reads files of revset aliases alone, each name and definition a quoted string, and refuses any
// other line, whose setting its replies would not model.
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

// SnapshotTaskWorkingCopies takes each task's working-copy lock without waiting before running the
// snapshotting jj log in that directory. When another holder keeps the lock (for example, an
// in-flight ProvisionTask checkout), the read fails without running jj in that working copy, so
// the caller answers no read and keeps the pod. Once the holder lets go, the snapshot succeeds and
// releases the lock again.
func TestSnapshotTaskWorkingCopiesFailsWithoutWaitingWhenTaskCopyLockIsHeld(t *testing.T) {
	// Not parallel: asserts the flock is free right after SnapshotTaskWorkingCopies releases it; a parallel test that forks a child while the lock file is open gives that child a copy of the open file until it execs, so the flock can outlive the snapshot's close.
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
