package workspace

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
)

type reviewFixture struct {
	t       *testing.T
	root    string
	ws      Workspace
	git     string
	fixture fixturegit.Runner
}

func newReviewFixture(t *testing.T) *reviewFixture {
	t.Helper()
	root := t.TempDir()
	ws, err := Location(root, ghrepo.MustParse("example/review"), "LEGION-1")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(ws.Clone, 0o700); err != nil {
		t.Fatal(err)
	}
	f := &reviewFixture{t: t, root: root, ws: ws, git: fixturegit.CompiledGit(t), fixture: fixturegit.Isolated(t, root)}
	init := fixturegit.InitWorkTree("", "main")
	init[0] = f.git
	f.fixture.Run(ws.Clone, init...)
	return f
}

//nolint:paralleltest // sets the role-private directory used for review objects.
func TestReviewReadsGitHubObjectsBesideALatticeWorkspace(t *testing.T) {
	f := newReviewFixture(t)
	head := f.commit("head", map[string]string{"review.txt": "from the recorded commit\n"})
	oid := f.fixture.Run(f.ws.Clone, f.git, "rev-parse", head+":review.txt")
	root := t.TempDir()
	setReviewStagingRoot(t, root)
	dir := filepath.Join(t.TempDir(), "workspaces/example/review/legion-1")
	store := filepath.Join(dir, ".jj/repo/store")
	if err := os.MkdirAll(store, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(store, "lattice.toml"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	run := NewRunnerIn(procgroup.NoReaper, f.fixture.Env, CommandTimeout, map[string]string{"git": f.git})
	origin := ReviewOrigin{URL: f.ws.Clone, credential: func() (remote, error) { return remote{}, nil }}
	if err := PrepareReviewSnapshots(t.Context(), run, dir, "", head, origin); err != nil {
		t.Fatal(err)
	}
	read, err := openReviewRead(t.Context(), procgroup.NoReaper, f.git, dir, reviewSHA1)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(read.close)
	got, err := read.read(t.Context(), oid, "blob")
	if err != nil || string(got) != "from the recorded commit\n" {
		t.Fatalf("verified review blob = %q, %v", got, err)
	}
}

func (f *reviewFixture) commit(message string, files map[string]string) string {
	f.t.Helper()
	for name, content := range files {
		path := filepath.Join(f.ws.Clone, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			f.t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			f.t.Fatal(err)
		}
	}
	f.fixture.Run(f.ws.Clone, f.git, "add", "-A")
	f.fixture.Run(f.ws.Clone, f.git, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.com", "commit", "--allow-empty", "-m", message)
	return f.fixture.Run(f.ws.Clone, f.git, "rev-parse", "HEAD")
}

func (f *reviewFixture) checkout(head string) {
	f.t.Helper()
	f.fixture.Run(f.ws.Clone, f.git, "worktree", "add", "--detach", f.ws.Dir, head)
}

func (f *reviewFixture) ordinaryDiff(from, to string) string {
	f.t.Helper()
	return f.fixture.Out(f.ws.Clone, f.git, "diff", "--full-index", "--no-renames", from, to)
}

func (f *reviewFixture) loose(oid string) string {
	return filepath.Join(f.ws.Clone, ".git", "objects", oid[:2], oid[2:])
}

func (f *reviewFixture) overwrite(oid string, data []byte) {
	f.t.Helper()
	path := f.loose(oid)
	if err := os.Chmod(path, 0o600); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		f.t.Fatal(err)
	}
}

func (f *reviewFixture) corrupt(oid string) {
	f.t.Helper()
	f.overwrite(oid, []byte("not a Git object"))
}

func setReviewStagingRoot(t *testing.T, root string) {
	previous := reviewStagingRoot
	reviewStagingRoot = root
	t.Cleanup(func() { reviewStagingRoot = previous })
}

func setReviewLimits(t *testing.T, change func(*reviewBounds)) {
	previous := reviewLimits
	change(&reviewLimits)
	t.Cleanup(func() { reviewLimits = previous })
}

//nolint:paralleltest // sets the package's object limit.
func TestReviewObjectReadAllowsCatFileResponseAtItsObjectBound(t *testing.T) {
	f := newReviewFixture(t)
	const body = "read\n"
	head := f.commit("head", map[string]string{"notes.txt": body})
	f.checkout(head)
	oid := f.fixture.Run(f.ws.Clone, f.git, "rev-parse", head+":notes.txt")
	setReviewLimits(t, func(limits *reviewBounds) { limits.objectBytes = int64(len(body)) })
	run, err := reviewReaderRunner(procgroup.NoReaper, f.git)
	if err != nil {
		t.Fatal(err)
	}
	store, err := openReviewObjectStore(t.Context(), run, f.ws.Dir, reviewSHA1)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.close)
	got, err := store.read(t.Context(), oid, "blob")
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != body {
		t.Fatal("object read did not return the verified body")
	}
}

func TestReviewObjectVerifierRequiresTheRequestedIdentity(t *testing.T) {
	t.Parallel()
	run, err := reviewReaderRunner(procgroup.NoReaper, fixturegit.CompiledGit(t))
	if err != nil {
		t.Fatal(err)
	}
	store, err := newReviewStore(t.Context(), run, t.TempDir(), reviewSHA1)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.close)
	const id = "ce013625030ba8dba906f756967f9e9ca394464a"
	if err := store.verifyChunk(t.Context(), "blob", []string{id}, [][]byte{[]byte("hello\n")}, false); err != nil {
		t.Fatalf("the requested blob: %v", err)
	}
	if err := store.verifyChunk(t.Context(), "blob", []string{id}, [][]byte{[]byte("other\n")}, false); err == nil {
		t.Fatal("different bytes passed as the requested blob")
	}
}

func TestReviewFileUsesTheRecordedCommitNotTheWorkingCopy(t *testing.T) {
	t.Parallel()
	f := newReviewFixture(t)
	const name = "notes.txt"
	head := f.commit("Record the review file", map[string]string{name: "recorded\n"})
	run, err := reviewReaderRunner(procgroup.NoReaper, f.git)
	if err != nil {
		t.Fatal(err)
	}
	store, err := newReviewStore(t.Context(), run, t.TempDir(), reviewSHA1)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.close)
	commit := []byte(f.fixture.Raw(f.ws.Clone, f.git, "cat-file", "commit", head))
	if err := store.verifyChunk(t.Context(), "commit", []string{head}, [][]byte{commit}, false); err != nil {
		t.Fatalf("verify the recorded commit: %v", err)
	}
	const wrongDigest = "1000000000000000000000000000000000000001"
	if err := store.verifyChunk(t.Context(), "commit", []string{wrongDigest}, [][]byte{commit}, false); err == nil {
		t.Fatal("the recorded commit passed under the wrong digest")
	}
	if err := store.verifyChunk(t.Context(), "blob", []string{wrongDigest}, [][]byte{[]byte("recorded\n")}, false); err == nil {
		t.Fatal("the recorded file passed under the wrong digest")
	}
	f.checkout(head)
	if err := os.WriteFile(filepath.Join(f.ws.Dir, name), []byte("uncommitted\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	data, err := ReadReviewFile(t.Context(), procgroup.NoReaper, f.git, f.ws.Dir, head, name)
	if err != nil || string(data) != "recorded\n" {
		t.Fatalf("read the recorded file: bytes %q, error %v", data, err)
	}
	for _, path := range []string{"../notes.txt", "/notes.txt", "a//b", "."} {
		if _, err := ReadReviewFile(t.Context(), procgroup.NoReaper, f.git, f.ws.Dir, head, path); err == nil || !strings.Contains(err.Error(), "invalid review file path") {
			t.Errorf("read of %q = %v, want the invalid path refusal", path, err)
		}
	}
}

func TestReviewPathsListTheVerifiedTreeNotTheWorkingCopy(t *testing.T) {
	t.Parallel()
	f := newReviewFixture(t)
	head := f.commit("record", map[string]string{
		"README.md": "readme\n", ".github/PULL_REQUEST_TEMPLATE.md": "template\n", "a.txt": "a\n", "a/b.txt": "b\n",
		"docs/one/same.md": "same\n", "docs/two/same.md": "same\n",
	})
	f.checkout(head)
	if err := os.WriteFile(filepath.Join(f.ws.Dir, "untracked.md"), []byte("untracked\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(f.ws.Dir, "README.md")); err != nil {
		t.Fatal(err)
	}
	want := f.fixture.Out(f.ws.Clone, f.git, "ls-tree", "-r", "--name-only", head)
	if !strings.Contains(want, "\nREADME.md\n") || !strings.Contains(want, "docs/one/same.md\ndocs/two/same.md\n") || strings.Contains(want, "untracked") {
		t.Fatalf("control: Git's listing of the head is %q, want README.md, both copies of one tree and no untracked file", want)
	}
	got, err := ReadReviewPaths(t.Context(), procgroup.NoReaper, f.git, f.ws.Dir, head)
	if err != nil || string(got) != want {
		t.Fatalf("review listing = %q, %v; want Git's listing of the recorded tree %q", got, err, want)
	}

	forged := f.fixture.Run(f.ws.Clone, f.git, "rev-parse", head+":.github")
	other, err := os.ReadFile(f.loose(f.fixture.Run(f.ws.Clone, f.git, "rev-parse", head+":a")))
	if err != nil {
		t.Fatal(err)
	}
	f.overwrite(forged, other)
	if ordinary := f.fixture.Out(f.ws.Clone, f.git, "ls-tree", "-r", "--name-only", head); !strings.Contains(ordinary, ".github/b.txt\n") {
		t.Fatalf("control: Git's listing over the forged tree is %q, want the forged .github/b.txt", ordinary)
	}
	if got, err := ReadReviewPaths(t.Context(), procgroup.NoReaper, f.git, f.ws.Dir, head); err == nil || !strings.Contains(err.Error(), forged) || !strings.Contains(err.Error(), "do not match its object ID") {
		t.Fatalf("review listing over the forged tree %s = %q, %v; want a refusal naming it", forged, got, err)
	}
}

func TestReviewReadsNameANonASCIIPathAsItsBytes(t *testing.T) {
	t.Parallel()
	f := newReviewFixture(t)
	const name = "café/AGENTS.md"
	base := f.commit("base", map[string]string{"README.md": "readme\n"})
	head := f.commit("rules", map[string]string{name: "rules\n"})
	f.checkout(head)
	if ordinary := f.fixture.Out(f.ws.Clone, f.git, "ls-tree", "-r", "--name-only", head); !strings.Contains(ordinary, `"caf\303\251/AGENTS.md"`) {
		t.Fatalf("control: Git's listing of the head is %q, want %s quoted, or the case proves nothing", ordinary, name)
	}
	paths, err := ReadReviewPaths(t.Context(), procgroup.NoReaper, f.git, f.ws.Dir, head)
	lines := strings.Split(string(paths), "\n")
	i := slices.IndexFunc(lines, func(line string) bool { return strings.Contains(line, "AGENTS.md") })
	if err != nil || i < 0 {
		t.Fatalf("review listing = %q, %v; want a line for %s", paths, err, name)
	}
	listed := lines[i]
	if listed != name {
		t.Errorf("review listing names %s as %q, want its own bytes %q", name, listed, name)
	}
	if data, err := ReadReviewFile(t.Context(), procgroup.NoReaper, f.git, f.ws.Dir, head, listed); err != nil || string(data) != "rules\n" {
		t.Errorf("review read of the listed path %q = %q, %v; want the file's bytes", listed, data, err)
	}
	diff, err := ReadReviewPullDiff(t.Context(), procgroup.NoReaper, f.git, f.ws.Dir, base, head, "")
	if err != nil || !strings.Contains(string(diff.Patch), "diff --git a/"+name+" b/"+name+"\n") {
		t.Errorf("verified diff = %q, %v; want its diff --git line to name %q", diff.Patch, err, name)
	}
}

func TestReviewDiffIgnoresWorkspaceDisplaySettings(t *testing.T) {
	t.Parallel()
	f := newReviewFixture(t)
	fork := f.commit("before", map[string]string{"notes.txt": "context\nbefore\n"})
	base := f.commit("base advanced", map[string]string{"notes.txt": "context\nbase advanced\n"})
	f.fixture.Run(f.ws.Clone, f.git, "switch", "--detach", fork)
	head := f.commit("after", map[string]string{"notes.txt": "context\nafter\n"})
	f.checkout(head)
	want := f.ordinaryDiff(fork, head)
	f.fixture.Run(f.ws.Clone, f.git, "config", "diff.context", "0")
	if ordinary := f.fixture.Out(f.ws.Dir, f.git, "diff", fork, head); strings.Contains(ordinary, "\n context\n") || !strings.Contains(ordinary, "\n-before\n+after\n") {
		t.Fatalf("ordinary Git ignored the fixture's diff.context setting: %s", ordinary)
	}
	diff, err := ReadReviewPullDiff(t.Context(), procgroup.NoReaper, f.git, f.ws.Dir, base, head, "")
	if err != nil || string(diff.Patch) != want || !strings.Contains(want, "\n context\n-before\n+after\n") {
		t.Fatalf("verified diff = %q, error %v; want Git's diff before the setting:\n%s", diff.Patch, err, want)
	}
	if diff.From != fork {
		t.Errorf("verified diff starts from %s, want the merge base %s", diff.From, fork)
	}
}

func TestReviewDiffIsIncrementalOnlyFromAVerifiedAncestor(t *testing.T) {
	t.Parallel()
	f := newReviewFixture(t)
	base := f.commit("base", map[string]string{"notes.txt": "one\n"})
	middle := f.commit("middle", map[string]string{"notes.txt": "one\ntwo\n"})
	head := f.commit("head", map[string]string{"notes.txt": "one\ntwo\nthree\n"})
	f.fixture.Run(f.ws.Clone, f.git, "switch", "--detach", base)
	side := f.commit("side", map[string]string{"side.txt": "side\n"})
	blob := f.fixture.Run(f.ws.Clone, f.git, "rev-parse", base+":notes.txt")
	f.checkout(head)
	full := f.ordinaryDiff(base, head)

	incremental, err := ReadReviewPullDiff(t.Context(), procgroup.NoReaper, f.git, f.ws.Dir, base, head, middle)
	if err != nil {
		t.Fatal(err)
	}
	if incremental.Full != "" || incremental.From != middle || string(incremental.Patch) != f.ordinaryDiff(middle, head) {
		t.Fatalf("diff from the ancestor %s = %+v, want the incremental diff:\n%s", middle, incremental, f.ordinaryDiff(middle, head))
	}
	if got := incremental.Decision(); got != "incremental diff from the previous head "+middle {
		t.Errorf("incremental decision = %q", got)
	}
	for _, tc := range []struct{ name, previous, reason string }{
		{"no previous head", "", "no previous head was given"},
		{"a previous head that is no ancestor", side, "is not an ancestor of " + head},
		{"a previous head the store lacks", "1000000000000000000000000000000000000001", "is not in the workspace's object store"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			diff, err := ReadReviewPullDiff(t.Context(), procgroup.NoReaper, f.git, f.ws.Dir, base, head, tc.previous)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(diff.Full, tc.reason) || diff.From != base || string(diff.Patch) != full {
				t.Fatalf("diff = %+v, want the full diff from %s because %q:\n%s", diff, base, tc.reason, full)
			}
			if got := diff.Decision(); !strings.HasPrefix(got, "full pull request diff from the merge base "+base+": ") {
				t.Errorf("full decision = %q", got)
			}
		})
	}
	if _, err := ReadReviewPullDiff(t.Context(), procgroup.NoReaper, f.git, f.ws.Dir, base, head, blob); err == nil || !strings.Contains(err.Error(), "it is a blob") {
		t.Fatalf("diff from a previous head that is a blob = %v, want a refusal", err)
	}
}

func TestReviewDiffRefusesAPreviousHeadItCannotRead(t *testing.T) {
	t.Parallel()
	f := newReviewFixture(t)
	base := f.commit("base", map[string]string{"notes.txt": "one\n"})
	head := f.commit("head", map[string]string{"notes.txt": "one\ntwo\n"})
	f.fixture.Run(f.ws.Clone, f.git, "switch", "--detach", base)
	side := f.commit("side", map[string]string{"side.txt": "side\n"})
	previous := f.commit("previous", map[string]string{"side.txt": "side\nprevious\n"})
	f.checkout(head)
	if diff, err := ReadReviewPullDiff(t.Context(), procgroup.NoReaper, f.git, f.ws.Dir, base, head, previous); err != nil || !strings.Contains(diff.Full, "is not an ancestor") {
		t.Fatalf("diff from the readable previous head = %+v, %v; want the full diff", diff, err)
	}

	f.corrupt(side)
	if diff, err := ReadReviewPullDiff(t.Context(), procgroup.NoReaper, f.git, f.ws.Dir, base, head, ""); err != nil || diff.From != base {
		t.Fatalf("full diff with only the side branch unreadable = %+v, %v", diff, err)
	}
	diff, err := ReadReviewPullDiff(t.Context(), procgroup.NoReaper, f.git, f.ws.Dir, base, head, previous)
	if err == nil || !strings.Contains(err.Error(), "ask for the full diff without a previous head") {
		t.Fatalf("diff whose previous head's ancestry is unreadable = %+v, %v; want a refusal", diff, err)
	}

	f.corrupt(previous)
	if _, err := ReadReviewPullDiff(t.Context(), procgroup.NoReaper, f.git, f.ws.Dir, base, head, previous); err == nil || !strings.Contains(err.Error(), "unreadable") {
		t.Fatalf("diff from an unreadable previous head = %v, want a refusal that names it unreadable", err)
	}
}

func TestReviewReadIgnoresTMPDIRAndTrustsOnlyItsStagingRoot(t *testing.T) {
	f := newReviewFixture(t)
	head := f.commit("record", map[string]string{"notes.txt": "recorded\n"})
	f.checkout(head)
	staging := filepath.Join(f.root, "staging")
	if err := os.Mkdir(staging, 0o700); err != nil {
		t.Fatal(err)
	}
	setReviewStagingRoot(t, staging)
	blocked := filepath.Join(f.root, "shared-tmp")
	if err := os.WriteFile(blocked, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", blocked)
	if dir, err := os.MkdirTemp("", "control-"); err == nil {
		t.Fatalf("control: a directory was made in TMPDIR at %s, so this test cannot tell whether the read uses it", dir)
	}
	read := func() ([]byte, error) {
		return ReadReviewFile(t.Context(), procgroup.NoReaper, f.git, f.ws.Dir, head, "notes.txt")
	}
	if data, err := read(); err != nil || string(data) != "recorded\n" {
		t.Fatalf("read with an unusable TMPDIR = %q, %v", data, err)
	}
	if entries, err := os.ReadDir(staging); err != nil || len(entries) != 0 {
		t.Fatalf("the read left %v in its staging root (%v)", entries, err)
	}
	if err := os.Chmod(staging, 0o777); err != nil {
		t.Fatal(err)
	}
	if _, err := read(); err == nil || !strings.Contains(err.Error(), "lets other users replace its entries") {
		t.Fatalf("read under a staging root every user may write = %v, want a refusal", err)
	}
	if err := os.Chmod(staging, 0o777|os.ModeSticky); err != nil {
		t.Fatal(err)
	}
	if data, err := read(); err != nil || string(data) != "recorded\n" {
		t.Fatalf("read under a sticky staging root = %q, %v", data, err)
	}
}

//nolint:paralleltest // lowers the package's tree-entry limit.
func TestReviewDiffWalksARepeatedTreeOnce(t *testing.T) {
	f := newReviewFixture(t)
	base := f.commit("base", map[string]string{"README": "readme\n"})
	files := make(map[string]string)
	for outer := range 30 {
		for inner := range 30 {
			files[fmt.Sprintf("a%02d/b%02d/same.txt", outer, inner)] = "same\n"
		}
	}
	head := f.commit("repeat one directory", files)
	f.checkout(head)
	setReviewLimits(t, func(limits *reviewBounds) { limits.treeEntries = 100 })
	diff, err := ReadReviewPullDiff(t.Context(), procgroup.NoReaper, f.git, f.ws.Dir, base, head, "")
	if err != nil {
		t.Fatal(err)
	}
	if got := bytes.Count(diff.Patch, []byte("\nnew file mode 100644\n")); got != 900 || string(diff.Patch) != f.ordinaryDiff(base, head) {
		t.Fatalf("verified diff adds %d files, want 900 and Git's own diff", got)
	}
	setReviewLimits(t, func(limits *reviewBounds) { limits.treeEntries = 40 })
	if _, err := ReadReviewPullDiff(t.Context(), procgroup.NoReaper, f.git, f.ws.Dir, base, head, ""); !errors.Is(err, errReviewTooLarge) {
		t.Fatalf("diff past the tree entry bound = %v, want the bound's refusal", err)
	}
}

//nolint:paralleltest // the cases lower the package's review limits.
func TestReviewReadsRefuseAtTheirBounds(t *testing.T) {
	f := newReviewFixture(t)
	const fileBody = "one\ntwo three four\n"
	base := f.commit("base", map[string]string{"notes.txt": "one\n"})
	head := f.commit("head", map[string]string{"notes.txt": fileBody})
	f.checkout(head)
	if _, err := ReadReviewFile(t.Context(), procgroup.NoReaper, f.git, f.ws.Dir, head, "notes.txt"); err != nil {
		t.Fatal(err)
	}
	control, err := ReadReviewPullDiff(t.Context(), procgroup.NoReaper, f.git, f.ws.Dir, base, head, "")
	if err != nil {
		t.Fatal(err)
	}
	listing, err := ReadReviewPaths(t.Context(), procgroup.NoReaper, f.git, f.ws.Dir, head)
	if err != nil || string(listing) != "notes.txt\n" {
		t.Fatalf("review listing = %q, %v; want notes.txt", listing, err)
	}
	t.Run("a patch at its bound", func(t *testing.T) {
		setReviewLimits(t, func(limits *reviewBounds) { limits.patchBytes = int64(len(control.Patch)) })
		got, err := ReadReviewPullDiff(t.Context(), procgroup.NoReaper, f.git, f.ws.Dir, base, head, "")
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got.Patch, control.Patch) {
			t.Fatal("patch at its bound changed")
		}
	})
	t.Run("a listing at its bound", func(t *testing.T) {
		setReviewLimits(t, func(limits *reviewBounds) { limits.patchBytes = int64(len(listing)) })
		got, err := ReadReviewPaths(t.Context(), procgroup.NoReaper, f.git, f.ws.Dir, head)
		if err != nil || !bytes.Equal(got, listing) {
			t.Fatalf("listing at its bound = %q, %v", got, err)
		}
	})
	for _, tc := range []struct {
		name   string
		change func(*reviewBounds)
		read   func() error
		want   string
	}{
		{"an object larger than its bound", func(l *reviewBounds) { l.objectBytes = 8 }, func() error {
			_, err := ReadReviewFile(t.Context(), procgroup.NoReaper, f.git, f.ws.Dir, head, "notes.txt")
			return err
		}, "the review reader's bound of 8 bytes"},
		{"more objects than the read may verify", func(l *reviewBounds) { l.readObjects = 2 }, func() error {
			_, err := ReadReviewFile(t.Context(), procgroup.NoReaper, f.git, f.ws.Dir, head, "notes.txt")
			return err
		}, "the objects this read verifies"},
		{"a patch larger than its bound", func(l *reviewBounds) { l.patchBytes = int64(len(control.Patch) - 1) }, func() error {
			_, err := ReadReviewPullDiff(t.Context(), procgroup.NoReaper, f.git, f.ws.Dir, base, head, "")
			return err
		}, "the rendered diff's bytes"},
		{"a listing past the tree entry bound", func(l *reviewBounds) { l.treeEntries = 0 }, func() error {
			_, err := ReadReviewPaths(t.Context(), procgroup.NoReaper, f.git, f.ws.Dir, head)
			return err
		}, "the tree entries"},
		{"a listing larger than its bound", func(l *reviewBounds) { l.patchBytes = int64(len(listing) - 1) }, func() error {
			_, err := ReadReviewPaths(t.Context(), procgroup.NoReaper, f.git, f.ws.Dir, head)
			return err
		}, "the rendered listing's bytes"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setReviewLimits(t, tc.change)
			if err := tc.read(); !errors.Is(err, errReviewTooLarge) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("read = %v, want the bound's refusal containing %q", err, tc.want)
			}
		})
	}
}

type reviewCommandLog struct {
	Runner
	argv [][]string
}

func (r *reviewCommandLog) Run(ctx context.Context, command Command) (Result, error) {
	r.argv = append(r.argv, command.Argv)
	return r.Runner.Run(ctx, command)
}

func (r *reviewCommandLog) startStream(ctx context.Context, command Command) (*streamCommand, error) {
	starter, ok := r.Runner.(streamStarter)
	if !ok {
		return nil, nil
	}
	r.argv = append(r.argv, command.Argv)
	return starter.startStream(ctx, command)
}

//nolint:paralleltest // changes the package's review staging root.
func TestPodReviewPreparationRunsEveryGitThroughItsRunner(t *testing.T) {
	f := newReviewFixture(t)
	base := f.commit("base", map[string]string{"notes.txt": "one\n"})
	head := f.commit("head", map[string]string{"notes.txt": "one\ntwo\n"})
	f.checkout(head)
	setReviewStagingRoot(t, t.TempDir())
	run := &reviewCommandLog{Runner: NewRunnerIn(procgroup.NoReaper, f.fixture.Env, CommandTimeout, map[string]string{"git": f.git})}
	if err := PreparePodReviewObjects(t.Context(), run, f.ws.Dir, base, head, ""); err != nil {
		t.Fatalf("prepare with every Git through the runner: %v", err)
	}
	var ran []string
	for _, argv := range run.argv {
		if argv[0] != "git" {
			t.Errorf("the runner was asked for %q, want git", argv)
		}
		subcommand := argv[slices.IndexFunc(argv[1:], func(arg string) bool { return !strings.HasPrefix(arg, "-") && !strings.Contains(arg, "=") })+1]
		ran = append(ran, subcommand)
	}
	for _, want := range []string{"init", "cat-file", "rev-list", "hash-object"} {
		if !slices.Contains(ran, want) {
			t.Errorf("the runner ran %q, nothing of %s", ran, want)
		}
	}
}

type reviewFetchStub struct {
	Runner
	fetches []Command
}

func (r *reviewFetchStub) Run(ctx context.Context, command Command) (Result, error) {
	if slices.Contains(command.Argv, "fetch") {
		r.fetches = append(r.fetches, command)
		return Result{ExitCode: 128, Stderr: "fatal: the test reaches no remote"}, nil
	}
	return r.Runner.Run(ctx, command)
}

func configPair(env []string, key string) (string, bool) {
	for _, entry := range env {
		name, value, _ := strings.Cut(entry, "=")
		index, ok := strings.CutPrefix(name, "GIT_CONFIG_KEY_")
		if !ok || value != key {
			continue
		}
		for _, entry := range env {
			if found, ok := strings.CutPrefix(entry, "GIT_CONFIG_VALUE_"+index+"="); ok {
				return found, true
			}
		}
	}
	return "", false
}

//nolint:paralleltest // changes the package's review staging root.
func TestAPodReviewersFetchReachesTheRecordedRepositoryUnderItsBase(t *testing.T) {
	f := newReviewFixture(t)
	base := f.commit("base", map[string]string{"notes.txt": "one\n"})
	f.checkout(base)
	setReviewStagingRoot(t, t.TempDir())
	kept := filepath.Join(f.ws.Clone, ".git", originCAName)
	if err := os.WriteFile(kept, []byte("bundle\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	missing := strings.Repeat("cd", 20)
	const gitBase = "https://git.example.test/mirror"
	for _, tc := range []struct {
		gitBase, url string
	}{
		{"", GitHubURL(f.ws.Repo)},
		{gitBase, gitBase + "/" + f.ws.Repo.String()},
	} {
		run := &reviewFetchStub{Runner: NewRunnerIn(procgroup.NoReaper, f.fixture.Env, CommandTimeout, map[string]string{"git": f.git})}
		if err := PreparePodReviewObjects(t.Context(), run, f.ws.Dir, base, missing, tc.gitBase); err == nil || len(run.fetches) == 0 {
			t.Fatalf("prepare of %s under base %q = %v after %d fetches, want a refused fetch", missing, tc.gitBase, err, len(run.fetches))
		}
		fetch := run.fetches[0]
		if !slices.Contains(fetch.Argv, tc.url) || !slices.Contains(fetch.Argv, missing) {
			t.Errorf("under base %q the fetch ran %q, want %s of %s", tc.gitBase, fetch.Argv, missing, tc.url)
		}
		ca, trusted := configPair(fetch.Env, caKey(gitBase))
		if want := tc.gitBase != ""; trusted != want || (want && ca != kept) {
			t.Errorf("under base %q the fetch trusts %q (%v) for %s, want the kept copy %s: %v", tc.gitBase, ca, trusted, gitBase, kept, want)
		}
	}
	run := &reviewFetchStub{Runner: NewRunnerIn(procgroup.NoReaper, f.fixture.Env, CommandTimeout, map[string]string{"git": f.git})}
	err := PreparePodReviewObjects(t.Context(), run, f.ws.Dir, base, missing, "http://git.example.test")
	if err == nil || !strings.HasPrefix(err.Error(), GitBaseURLVariable+" ") || !strings.Contains(err.Error(), "must be an https:// URL") || len(run.fetches) != 0 {
		t.Fatalf("prepare under an http base = %v after %d fetches, want a refusal naming %s and no fetch", err, len(run.fetches), GitBaseURLVariable)
	}
}

func TestAPodReviewersFetchKeepsPodGitRoute(t *testing.T) {
	t.Parallel()
	f := newReviewFixture(t)
	remote := localBareRemote(t)
	base := f.fixture.Run(remote, f.git, "rev-parse", "main")
	f.fixture.Run(f.ws.Clone, f.git, "fetch", remote, "main")
	f.checkout(base)
	head := pushRemoteBranch(t, remote, "review-head", "notes.txt")
	cache := fixturegit.NewHTTPOrigin(t, remote, f.ws.Repo.String(), testInstallationToken)
	bin := t.TempDir()
	if err := execfile.Write(filepath.Join(bin, "legion"), []byte(`#!/bin/sh
[ "$1 $2" = 'git-credential get' ] || exit 0
cat >/dev/null
printf 'username=x-access-token\npassword=%s\n' "$FIXTURE_GIT_TOKEN"
`), 0o700); err != nil {
		t.Fatal(err)
	}
	env := merge(f.fixture.Env, []string{"PATH=" + bin + string(os.PathListSeparator) + os.Getenv("PATH"),
		"FIXTURE_GIT_TOKEN=" + testInstallationToken, "no_proxy=127.0.0.1",
		"https_proxy=http://127.0.0.1:1",
		"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=include.path", "GIT_CONFIG_VALUE_0=" + writeGitRoute(t, cache)})
	run := NewPodRunner(procgroup.NoReaper, env, CommandTimeout, map[string]string{"git": f.git})
	if err := PreparePodReviewObjects(t.Context(), run, f.ws.Dir, base, head, ""); err != nil {
		t.Fatal(err)
	}
	if got := cache.Presented(); len(got) == 0 || slices.ContainsFunc(got, func(password string) bool { return password != testInstallationToken }) {
		t.Errorf("cache received %d credentials, want the review role's credential", len(got))
	}
}

func TestReviewReaderRepairsThroughTheWorkerFetchRoute(t *testing.T) {
	t.Parallel()
	h := newReviewHistoryFixture(t, 10, 1)
	const branch = "refs/heads/routed-review"
	parent := addReviewOriginCommit(t, h, branch, h.base, "parent", 20)
	head := addReviewOriginCommit(t, h, branch, parent, "head", 21)
	if err := PrepareReviewSnapshots(t.Context(), h.run, h.ws.Dir, h.base, head, h.originRead()); err != nil {
		t.Fatal(err)
	}
	if _, err := h.fixture.Try(h.ws.Clone, h.git, "cat-file", "-e", parent); err == nil {
		t.Fatalf("the launch fetched history at %s", parent)
	}
	const served = "renamed/review"
	cache := fixturegit.NewHTTPOrigin(t, h.origin, served, testInstallationToken)
	worker := filepath.Join(t.TempDir(), "legion")
	script := "#!/bin/sh\n[ \"$1 $2\" = 'git-credential get' ] || exit 0\n" +
		"printf 'username=x-access-token\\npassword=%s\\n' '" + testInstallationToken + "'\n"
	if err := execfile.Write(worker, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	env := []string{"PATH=" + filepath.Dir(h.git) + ":/usr/bin:/bin",
		ReviewFetchRepoEnv + "=" + served, "https_proxy=http://127.0.0.1:1", "no_proxy=127.0.0.1",
		"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=include.path", "GIT_CONFIG_VALUE_0=" + writeGitRoute(t, cache)}
	diff, err := readReviewPullDiff(t.Context(), procgroup.NoReaper, h.git, h.ws.Dir, h.base, head, "", worker, env)
	if err != nil || diff.From != h.base || !strings.Contains(string(diff.Patch), "+head\n") {
		t.Fatalf("review diff through the worker's routed origin = %+v, %v", diff, err)
	}
	if got := cache.Presented(); len(got) == 0 || slices.ContainsFunc(got, func(password string) bool { return password != testInstallationToken }) {
		t.Fatalf("routed origin received %d credentials, want the review worker's credential", len(got))
	}
}

func TestRecordedReviewRepairsAMissingBlobDuringMaintenance(t *testing.T) {
	t.Parallel()
	f := newReviewFixture(t)
	base := f.commit("base", map[string]string{"notes.txt": "base\n"})
	head := f.commit("review", map[string]string{"notes.txt": "reviewed\n"})
	private := f.commit("private work", map[string]string{"notes.txt": "private\n"})
	f.checkout(head)
	want := f.ordinaryDiff(base, head)
	remote := filepath.Join(t.TempDir(), "review.git")
	f.fixture.Run(f.root, f.git, "init", "--bare", "--quiet", remote)
	f.fixture.Run(f.ws.Clone, f.git, "push", "--quiet", remote, head+":refs/heads/review")
	if _, err := f.fixture.Try(remote, f.git, "cat-file", "-e", private); err == nil {
		t.Fatal("control: the remote already holds the private commit")
	}
	blob := f.fixture.Run(f.ws.Clone, f.git, "rev-parse", base+":notes.txt")
	cache := fixturegit.NewHTTPOrigin(t, remote, "example/review", testInstallationToken)
	helper := filepath.Join(t.TempDir(), "legion")
	if err := execfile.Write(helper, []byte("#!/bin/sh\n[ \"$1 $2\" = 'git-credential get' ] || exit 0\n"+
		"printf 'username=x-access-token\\npassword=%s\\n' '"+testInstallationToken+"'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	proof := fmt.Sprintf(`%s={"repository":"example/review","repository_id":47,"pull_request":9,"base":%q,"head":%q,"merge_base":%q,"state":"proved"}`,
		ReviewComparisonEnv, base, head, base)
	repairEnv := []string{proof, "PATH=" + filepath.Dir(f.git) + ":/usr/bin:/bin",
		"https_proxy=http://127.0.0.1:1", "no_proxy=127.0.0.1",
		"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=include.path", "GIT_CONFIG_VALUE_0=" + writeGitRoute(t, cache)}

	packLock := filepath.Join(f.ws.Clone, ".git", "packed-refs.lock")
	if err := os.WriteFile(packLock, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if output, err := f.fixture.Try(f.ws.Clone, f.git, "-c", "core.packedRefsTimeout=0", "pack-refs", "--all"); err == nil ||
		!strings.Contains(output, "packed-refs.lock") {
		t.Fatalf("packed-refs lock control returned %v: %s", err, output)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	trace := filepath.Join(t.TempDir(), "maintenance.jsonl")
	cmd := exec.CommandContext(ctx, f.git, "-c", "core.packedRefsTimeout=20000", "-c", "gc.packRefs=true",
		"maintenance", "run", "--task=gc")
	cmd.Dir, cmd.Env = f.ws.Clone, f.fixture.With("GIT_TRACE2_EVENT="+trace).Env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	var maintenanceLog bytes.Buffer
	cmd.Stdout, cmd.Stderr = &maintenanceLog, &maintenanceLog
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	waited := false
	defer func() {
		if !waited {
			cancel()
			_ = cmd.Wait()
		}
	}()
	lock := filepath.Join(f.ws.Clone, ".git", "objects", "maintenance.lock")
	for {
		data, _ := os.ReadFile(trace)
		_, lockErr := os.Stat(lock)
		if lockErr == nil && slices.ContainsFunc(strings.Split(string(data), "\n"), func(line string) bool {
			return strings.Contains(line, `"event":"child_start"`) && strings.Contains(line, `"pack-refs"`)
		}) {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatalf("maintenance never reached the held packed-refs lock: %s", data)
		case <-time.After(10 * time.Millisecond):
		}
	}
	if err := os.Remove(f.loose(blob)); err != nil {
		t.Fatal(err)
	}
	diff, err := readReviewPullDiff(ctx, procgroup.NoReaper, f.git, f.ws.Dir, base, head, "", "", []string{proof})
	if err == nil || !strings.Contains(err.Error(), blob) || len(diff.Patch) != 0 {
		t.Fatalf("without routed repair, the reader returned %+v and %v, want a refusal naming %s", diff, err, blob)
	}
	diff, err = readReviewPullDiff(ctx, procgroup.NoReaper, f.git, f.ws.Dir, base, head, "", helper, repairEnv)
	if err != nil || diff.From != base || string(diff.Patch) != want {
		t.Fatalf("recorded diff during maintenance = %+v, %v, want %q", diff, err, want)
	}
	if sent := cache.Presented(); len(sent) == 0 || slices.ContainsFunc(sent, func(value string) bool { return value != testInstallationToken }) {
		t.Fatalf("the isolated repair origin observed %d credential presentations", len(sent))
	}
	if _, err := os.Stat(lock); err != nil {
		t.Fatalf("maintenance released its lock before repair finished: %v", err)
	}
	if err := os.Remove(packLock); err != nil {
		t.Fatal(err)
	}
	err = cmd.Wait()
	waited = true
	if err != nil {
		t.Fatalf("maintenance did not finish after repair: %v\n%s", err, &maintenanceLog)
	}
	if got := f.fixture.Run(f.ws.Clone, f.git, "rev-parse", "refs/heads/main"); got != private {
		t.Fatalf("maintenance or repair moved the unpushed branch from %s to %s", private, got)
	}
}

func TestRecordedReviewPreservesUnpushedWorkDuringAContendedFetch(t *testing.T) {
	t.Parallel()
	f := newReviewFixture(t)
	base := f.commit("base", map[string]string{"notes.txt": "base\n"})
	head := f.commit("review", map[string]string{"notes.txt": "reviewed\n"})
	unpushed := f.commit("private work", map[string]string{"notes.txt": "unpushed work\n"})
	f.checkout(head)
	const branch = "refs/heads/main"
	if actual := f.fixture.Run(f.ws.Clone, f.git, "rev-parse", branch); actual != unpushed {
		t.Fatalf("control: %s points at %s, want unpushed commit %s", branch, actual, unpushed)
	}
	remote := filepath.Join(t.TempDir(), "origin.git")
	f.fixture.Run(f.ws.Clone, f.git, "init", "--bare", "--quiet", remote)
	f.fixture.Run(f.ws.Clone, f.git, "push", "--quiet", remote, head+":refs/heads/review")
	if _, err := f.fixture.Try(remote, f.git, "cat-file", "-e", unpushed); err == nil {
		t.Fatal("control: the remote already has the unpushed commit")
	}
	want := f.ordinaryDiff(base, head)
	if !strings.Contains(want, "\n-base\n+reviewed\n") {
		t.Fatalf("control: Git omitted the reviewed changes: %s", want)
	}
	const fetchRef = "refs/remotes/fixture/review"
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	lock := exec.CommandContext(ctx, f.git, "update-ref", "--stdin")
	lock.Dir, lock.Env = f.ws.Clone, f.fixture.Env
	input, err := lock.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	output, err := lock.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := lock.Start(); err != nil {
		t.Fatal(err)
	}
	locked := true
	defer func() {
		if locked {
			_ = input.Close()
			_ = lock.Wait()
		}
	}()
	if _, err := fmt.Fprintf(input, "start\nupdate %s %s\nprepare\n", fetchRef, base); err != nil {
		t.Fatal(err)
	}
	answer := bufio.NewScanner(output)
	for _, expected := range []string{"start: ok", "prepare: ok"} {
		if !answer.Scan() || answer.Text() != expected {
			t.Fatalf("cannot hold the real fetch reference lock: got %q (%v), want %q", answer.Text(), answer.Err(), expected)
		}
	}
	if out, err := f.fixture.Try(f.ws.Clone, f.git, "-c", "core.filesRefLockTimeout=0", "update-ref", fetchRef, head); err == nil ||
		!strings.Contains(out, "cannot lock ref") {
		t.Fatalf("contention control returned %v: %s", err, out)
	}
	fetch := exec.CommandContext(ctx, f.git, "-c", "core.filesRefLockTimeout=20000",
		"fetch", "--no-auto-maintenance", "--no-write-fetch-head", remote, "refs/heads/review:"+fetchRef)
	fetch.Dir, fetch.Env = f.ws.Clone, f.fixture.Env
	var fetchLog bytes.Buffer
	fetch.Stdout, fetch.Stderr = &fetchLog, &fetchLog
	if err := fetch.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- fetch.Wait() }()
	var commands [][]string
	start := func(cmd *exec.Cmd) (func(), error) {
		commands = append(commands, slices.Clone(cmd.Args))
		return procgroup.NoReaper(cmd)
	}
	run, err := reviewReaderRunner(start, f.git)
	if err != nil {
		t.Fatal(err)
	}
	if err := PrepareReviewSnapshots(ctx, run, f.ws.Dir, base, head, ReviewOrigin{}); err != nil {
		t.Fatalf("prepare review while fetch's reference is locked: %v", err)
	}
	evidence := fmt.Sprintf(`{"repository":"example/review","repository_id":47,"pull_request":9,"base":%q,"head":%q,"merge_base":%q,"state":"proved"}`, base, head, base)
	diff, err := ReadWorkerReviewPullDiff(ctx, start, f.git, f.ws.Dir, base, head, "", []string{ReviewComparisonEnv + "=" + evidence})
	if err != nil || diff.From != base || string(diff.Patch) != want {
		t.Fatalf("read review while fetch's reference is locked: %+v, %v; want Git's exact patch", diff, err)
	}
	if len(commands) == 0 {
		t.Fatal("the command recorder observed no Git process")
	}
	for _, args := range commands {
		if slices.Contains(args, "merge-base") || slices.Contains(args, "rev-list") && !slices.Contains(args, "--no-walk") {
			t.Fatalf("first recorded comparison entered ancestry traversal: %q", args)
		}
		if slices.Contains(args, "maintenance") || slices.Contains(args, "gc") || slices.Contains(args, "repack") {
			t.Fatalf("review startup or first diff invoked Git maintenance: %q", args)
		}
	}
	t.Logf("observed %d Git commands while preparing and reading the recorded comparison", len(commands))
	select {
	case err := <-done:
		t.Fatalf("the real fetch did not wait for the held reference lock: %v\n%s", err, &fetchLog)
	default:
	}
	if _, err := fmt.Fprintln(input, "abort"); err != nil {
		t.Fatal(err)
	}
	if err := input.Close(); err != nil {
		t.Fatal(err)
	}
	locked = false
	if err := lock.Wait(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatalf("fetch failed after its lock released: %v\n%s", err, &fetchLog)
	}
	if actual := f.fixture.Run(f.ws.Clone, f.git, "rev-parse", branch); actual != unpushed {
		t.Fatalf("review and fetch moved the private branch from %s to %s", unpushed, actual)
	}
	if actual := f.fixture.Run(f.ws.Clone, f.git, "rev-parse", fetchRef); actual != head {
		t.Fatalf("fetch did not advance its own reference to %s: %s", head, actual)
	}
}

func TestReviewFetchFillsTheSharedStoreWithoutChangingRefsOrCheckout(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	origin := filepath.Join(root, "origin")
	if err := os.Mkdir(origin, 0o700); err != nil {
		t.Fatal(err)
	}
	ws, err := Location(root, ghrepo.MustParse("example/review"), "LEGION-1")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(ws.Clone), 0o700); err != nil {
		t.Fatal(err)
	}
	git := fixturegit.CompiledGit(t)
	fixture := fixturegit.Isolated(t, root)
	init := fixturegit.InitWorkTree("", "main")
	init[0] = git
	fixture.Run(origin, init...)
	const name = "notes.txt"
	commit := func(content string) string {
		t.Helper()
		if err := os.WriteFile(filepath.Join(origin, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		fixture.Run(origin, git, "add", "--", name)
		fixture.Run(origin, git, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.com", "commit", "-m", "Record file")
		return fixture.Run(origin, git, "rev-parse", "HEAD")
	}
	fork := commit("fork\n")
	stale := commit("stale tracking ref\n")
	fixture.Run(root, git, "clone", "--no-local", origin, ws.Clone)
	fixture.Run(ws.Clone, git, "worktree", "add", "--detach", ws.Dir, stale)
	fixture.Run(ws.Clone, git, "pack-refs", "--all")
	head := commit("pinned\n")
	fixture.Run(origin, git, "checkout", "--detach", fork)
	base := commit("forge base\n")
	if local := fixture.Run(ws.Clone, git, "rev-parse", "refs/remotes/origin/main"); local != stale {
		t.Fatalf("local tracking ref = %s, want stale tip %s", local, stale)
	}
	for _, id := range []string{base, head} {
		if _, err := fixture.Try(ws.Clone, git, "cat-file", "-e", id); err == nil {
			t.Fatalf("fixture already has %s before the review fetch", id)
		}
	}
	refs := fixture.Out(ws.Clone, git, "for-each-ref")
	trace := filepath.Join(root, "cold-negotiation.log")
	run := NewRunnerIn(procgroup.NoReaper, append(fixture.Env, "GIT_TRACE_PACKET="+trace), CommandTimeout, map[string]string{"git": git})
	err = PrepareReviewObjects(t.Context(), run, ws.Dir, base, head, ReviewOrigin{URL: origin, credential: func() (remote, error) { return remote{}, nil }})
	if err != nil {
		t.Fatal(err)
	}
	wire, err := os.ReadFile(trace)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(wire, []byte("> have "+stale+"\n")) {
		t.Fatal("fetch did not negotiate from the existing clone's packed default tip")
	}
	if data, err := ReadReviewFile(t.Context(), procgroup.NoReaper, git, ws.Dir, head, name); err != nil || string(data) != "pinned\n" {
		t.Fatalf("fetched file = %q, %v", data, err)
	}
	diff, err := ReadReviewPullDiff(t.Context(), procgroup.NoReaper, git, ws.Dir, base, head, "")
	if err != nil || !strings.Contains(string(diff.Patch), "\n-fork\n+pinned\n") {
		t.Fatalf("forge-based diff = %q, %v", diff.Patch, err)
	}
	ordinary := fixture.Out(ws.Dir, git, "diff", "refs/remotes/origin/main..."+head, "--", name)
	if !strings.Contains(ordinary, "\n-stale tracking ref\n+pinned\n") || ordinary == string(diff.Patch) {
		t.Fatalf("stale tracking ref did not give a different diff: %s", ordinary)
	}
	const missingPrevious = "1000000000000000000000000000000000000001"
	full, err := ReadReviewPullDiff(t.Context(), procgroup.NoReaper, git, ws.Dir, base, head, missingPrevious)
	if err != nil || !bytes.Equal(full.Patch, diff.Patch) || !strings.Contains(full.Full, "not in the workspace's object store") {
		t.Fatalf("diff with an absent previous review = %+v, %v; want the verified pull request diff %q", full, err, diff.Patch)
	}
	if fixture.Out(ws.Clone, git, "for-each-ref") != refs || fixture.Run(ws.Dir, git, "rev-parse", "HEAD") != stale {
		t.Fatal("the review fetch moved a shared ref or the implementer's checkout")
	}
}

func TestReviewPreparationFetchesTheHeadOfAMergedPullRequestWhoseBranchIsGone(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	git := fixturegit.CompiledGit(t)
	fixture := fixturegit.Isolated(t, root)
	init := fixturegit.InitWorkTree("", "main")
	init[0] = git
	origin := filepath.Join(root, "origin")
	fixture.Run(root, append(init, origin)...)
	const name = "notes.txt"
	commit := func(content string) string {
		t.Helper()
		if err := os.WriteFile(filepath.Join(origin, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		fixture.Run(origin, git, "add", "--", name)
		fixture.Run(origin, git, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.com", "commit", "--quiet", "-m", "Record file")
		return fixture.Run(origin, git, "rev-parse", "HEAD")
	}
	base := commit("base\n")
	ws, err := Location(root, ghrepo.MustParse("example/review"), "LEGION-1")
	if err != nil {
		t.Fatal(err)
	}
	fixture.Run(root, git, "clone", "--quiet", "--no-local", origin, ws.Clone)
	fixture.Run(ws.Clone, git, "worktree", "add", "--detach", ws.Dir, base)

	branch := Bookmark("LEGION-1")
	fixture.Run(origin, git, "checkout", "--quiet", "-b", branch)
	head := commit("base\nreviewed\n")
	fixture.Run(origin, git, "update-ref", "refs/pull/7/head", head)
	fixture.Run(origin, git, "checkout", "--quiet", "main")
	fixture.Run(origin, git, "merge", "--quiet", "--squash", branch)
	fixture.Run(origin, git, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.com", "commit", "--quiet", "-m", "the pull request (#7)")
	fixture.Run(origin, git, "branch", "--quiet", "--delete", "--force", branch)
	if branches := fixture.Run(origin, git, "for-each-ref", "--contains", head, "refs/heads"); branches != "" {
		t.Fatalf("origin's branches %q still hold %s, so this test reads no deleted branch", branches, head)
	}
	if _, err := fixture.Try(ws.Clone, git, "cat-file", "-e", head); err == nil {
		t.Fatalf("the shared clone holds %s, so this test would fetch nothing", head)
	}

	run := NewRunnerIn(procgroup.NoReaper, fixture.Env, CommandTimeout, map[string]string{"git": git})
	originRead := ReviewOrigin{URL: origin, credential: func() (remote, error) { return remote{}, nil }}
	if err := PrepareReviewObjects(t.Context(), run, ws.Dir, base, head, originRead); err != nil {
		t.Fatalf("prepare the head of a merged pull request whose branch is gone: %v", err)
	}
	if data, err := ReadReviewFile(t.Context(), procgroup.NoReaper, git, ws.Dir, head, name); err != nil || string(data) != "base\nreviewed\n" {
		t.Fatalf("the head's %s reads %q (%v), want the head's file", name, data, err)
	}

	gone := strings.Repeat("cd", 20)
	if err := PrepareReviewObjects(t.Context(), run, ws.Dir, base, gone, originRead); err == nil || !strings.Contains(err.Error(), gone) {
		t.Fatalf("prepare a head origin does not hold = %v, want a refusal naming %s", err, gone)
	}
}

func TestReviewPreparationFillsMissingAncestry(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	git := fixturegit.CompiledGit(t)
	fixture := fixturegit.Isolated(t, root)
	init := fixturegit.InitWorkTree("", "main")
	init[0] = git
	origin := filepath.Join(root, "origin")
	fixture.Run(root, append(init, origin)...)
	commit := func(message string) string {
		t.Helper()
		fixture.Run(origin, git, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.com", "commit", "--allow-empty", "-m", message)
		return fixture.Run(origin, git, "rev-parse", "HEAD")
	}
	base := commit("base")
	ws, err := Location(root, ghrepo.MustParse("example/review"), "LEGION-1")
	if err != nil {
		t.Fatal(err)
	}
	fixture.Run(root, git, "clone", "--no-local", origin, ws.Clone)
	fixture.Run(ws.Clone, git, "worktree", "add", "--detach", ws.Dir, base)
	parent := commit("parent")
	head := commit("head")
	fixture.Run(ws.Clone, git, "fetch", "--no-tags", "--no-write-fetch-head", "--depth=1", origin, head)
	fixture.Run(ws.Clone, git, "cat-file", "-e", base)
	fixture.Run(ws.Clone, git, "cat-file", "-e", head)
	if _, err := fixture.Try(ws.Clone, git, "cat-file", "-e", parent); err == nil {
		t.Fatal("fixture unexpectedly has the intermediary commit")
	}
	refs := fixture.Out(ws.Clone, git, "for-each-ref")
	run := NewRunnerIn(procgroup.NoReaper, fixture.Env, CommandTimeout, map[string]string{"git": git})
	originRead := ReviewOrigin{URL: origin, credential: func() (remote, error) { return remote{}, nil }}
	if err := PrepareReviewObjects(t.Context(), run, ws.Dir, base, head, originRead); err != nil {
		t.Fatalf("prepare endpoints whose intermediary commit must be fetched: %v", err)
	}
	fixture.Run(ws.Clone, git, "cat-file", "-e", parent)
	if fixture.Out(ws.Clone, git, "for-each-ref") != refs {
		t.Fatal("the review fetch changed shared refs")
	}

	next := commit("next head")
	trace := filepath.Join(root, "negotiation.log")
	run = NewRunnerIn(procgroup.NoReaper, append(fixture.Env, "GIT_TRACE_PACKET="+trace), CommandTimeout, map[string]string{"git": git})
	if err := PrepareReviewObjects(t.Context(), run, ws.Dir, head, next, originRead); err != nil {
		t.Fatalf("prepare next head: %v", err)
	}
	data, err := os.ReadFile(trace)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(data, []byte("> have "+head+"\n")) {
		t.Errorf("fetch did not offer the complete pinned tip %s in negotiation", head)
	}
}

type reviewHistoryFixture struct {
	git, origin     string
	ws              Workspace
	fixture         fixturegit.Runner
	run             Runner
	tip, base, head string
}

func newReviewHistoryFixture(t *testing.T, commits, dirs int) reviewHistoryFixture {
	t.Helper()
	root := t.TempDir()
	h := reviewHistoryFixture{git: fixturegit.CompiledGit(t), origin: filepath.Join(root, "origin.git"), fixture: fixturegit.Isolated(t, root)}
	var err error
	if h.ws, err = Location(root, ghrepo.MustParse("example/review"), "LEGION-1"); err != nil {
		t.Fatal(err)
	}
	h.run = NewRunnerIn(procgroup.NoReaper, h.fixture.Env, CommandTimeout, map[string]string{"git": h.git})
	init := fixturegit.InitBare(h.origin, "main")
	init[0] = h.git
	h.fixture.Run(root, init...)
	var history strings.Builder
	for i := range commits {
		files := make([]string, 0, 2*dirs)
		for d := range dirs {
			files = append(files, fmt.Sprintf("d%02d/notes.txt", d), fmt.Sprintf("history %d of d%02d\n", i, d))
		}
		reviewImportCommit(&history, "refs/heads/main", 0, "", i, fmt.Sprintf("history %d", i), files...)
	}
	h.importStream(t, history.String())
	h.fixture.Run(root, h.git, "clone", "--quiet", "--no-local", h.origin, h.ws.Clone)
	h.tip = h.fixture.Run(h.ws.Clone, h.git, "rev-parse", "HEAD")
	h.fixture.Run(h.ws.Clone, h.git, "worktree", "add", "--quiet", "--detach", h.ws.Dir, h.tip)

	var review strings.Builder
	reviewImportCommit(&review, "refs/heads/main", 1, "refs/heads/main^0", commits, "base", "d00/notes.txt", "base\n")
	reviewImportCommit(&review, "refs/heads/review", 0, ":1", commits+1, "head", "review.txt", "reviewed\n")
	h.importStream(t, review.String())
	h.base = h.fixture.Run(root, h.git, "--git-dir="+h.origin, "rev-parse", "refs/heads/main")
	h.head = h.fixture.Run(root, h.git, "--git-dir="+h.origin, "rev-parse", "refs/heads/review")
	refs := h.fixture.Out(h.ws.Clone, h.git, "for-each-ref")
	h.fixture.Run(h.ws.Clone, h.git, "fetch", "--quiet", "--no-tags", "--no-write-fetch-head", "origin", h.base)
	if h.fixture.Out(h.ws.Clone, h.git, "for-each-ref") != refs {
		t.Fatalf("the clone's fetch of %s moved a ref, so the clone holds it under one", h.base)
	}
	if _, err := h.fixture.Try(h.ws.Clone, h.git, "cat-file", "-e", h.head); err == nil {
		t.Fatalf("the shared clone holds %s, so the preparation would fetch nothing", h.head)
	}
	return h
}

func (h reviewHistoryFixture) importStream(t *testing.T, stream string) {
	t.Helper()
	argv := []string{"git", "--git-dir=" + h.origin, "fast-import", "--quiet"}
	result, err := h.run.Run(t.Context(), Command{Argv: argv, Dir: h.origin, Stdin: stream, Timeout: CommandTimeout})
	if _, err := checkedResult(argv, result, err); err != nil {
		t.Fatal(err)
	}
}

func (h reviewHistoryFixture) originRead() ReviewOrigin {
	return ReviewOrigin{URL: h.origin, credential: func() (remote, error) { return remote{}, nil }}
}

func reviewImportCommit(stream *strings.Builder, ref string, mark int, from string, when int, message string, files ...string) {
	fmt.Fprintf(stream, "commit %s\n", ref)
	if mark != 0 {
		fmt.Fprintf(stream, "mark :%d\n", mark)
	}
	fmt.Fprintf(stream, "committer Fixture <fixture@example.com> %d +0000\ndata %d\n%s\n", 1_700_000_000+when, len(message), message)
	if from != "" {
		fmt.Fprintf(stream, "from %s\n", from)
	}
	for i := 0; i+1 < len(files); i += 2 {
		fmt.Fprintf(stream, "M 100644 inline %s\ndata %d\n%s\n", files[i], len(files[i+1]), files[i+1])
	}
}

type reviewPackReads struct {
	Runner
	dir  string
	argv [][]string
}

func (r *reviewPackReads) Run(ctx context.Context, command Command) (Result, error) {
	command.Env = append(slices.Clone(command.Env), "GIT_TRACE_PACK_ACCESS="+r.trace(len(r.argv)))
	r.argv = append(r.argv, command.Argv)
	return r.Runner.Run(ctx, command)
}

func (r *reviewPackReads) trace(i int) string {
	return filepath.Join(r.dir, fmt.Sprint(i))
}

func packReads(t *testing.T, trace, pack string) int {
	t.Helper()
	data, err := os.ReadFile(trace)
	if errors.Is(err, os.ErrNotExist) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Count(string(data), pack+string(filepath.Separator))
}

func TestAReviewFillReadsNoHistoryTheClonesHeadReaches(t *testing.T) {
	t.Parallel()
	const commits, dirs = 60, 16
	h := newReviewHistoryFixture(t, commits, dirs)
	gitDir := filepath.Join(h.ws.Clone, ".git")
	pack := filepath.Join(gitDir, "objects", "pack")
	run := &reviewPackReads{Runner: h.run, dir: t.TempDir()}

	control := filepath.Join(t.TempDir(), "whole-history")
	h.fixture.With("GIT_TRACE_PACK_ACCESS="+control).Run(h.ws.Clone, h.git, "--git-dir="+gitDir, "-c", "core.commitGraph=false", "-c", "core.multiPackIndex=false",
		"rev-list", "--quiet", "--objects", h.tip, "--")
	whole := packReads(t, control, pack)
	if whole < commits*(dirs+2) {
		t.Fatalf("a walk of the history to %s read %d pack entries of %s, fewer than its %d trees and commits, so the trace cannot show a walk of it", h.tip, whole, pack, commits*(dirs+2))
	}

	if err := PrepareReviewObjects(t.Context(), run, h.ws.Dir, h.base, h.head, h.originRead()); err != nil {
		t.Fatalf("prepare the head the clone lacks: %v", err)
	}
	var fetch []string
	read, each := 0, ""
	for i, argv := range run.argv {
		n := packReads(t, run.trace(i), pack)
		read += n
		each += fmt.Sprintf("\n  %d: %q", n, argv)
		if slices.Contains(argv, "fetch") {
			fetch = argv
		}
	}
	t.Logf("the preparation read %d pack entries, a walk of the whole history %d; each command:%s", read, whole, each)
	if read == 0 || read >= whole/4 {
		t.Errorf("the preparation read %d pack entries of %s, want some and under a quarter of the %d a walk of the whole history reads", read, pack, whole)
	}
	if !slices.Contains(fetch, "--negotiation-tip="+h.base) || slices.Contains(fetch, "--refetch") {
		t.Errorf("the fetch ran %q, want one that offers the whole base %s the clone holds", fetch, h.base)
	}
	if data, err := ReadReviewFile(t.Context(), procgroup.NoReaper, h.git, h.ws.Dir, h.head, "review.txt"); err != nil || string(data) != "reviewed\n" {
		t.Fatalf("the head's review.txt reads %q (%v), want the head's file", data, err)
	}
}

func TestReviewPreparationWithBothCommitsReadsNoOldAncestry(t *testing.T) {
	t.Parallel()
	const commits = 1000
	h := newReviewHistoryFixture(t, commits, 1)
	h.fixture.Run(h.ws.Clone, h.git, "fetch", "--quiet", "--no-tags", "--no-write-fetch-head", "origin", h.head)

	gitDir := filepath.Join(h.ws.Clone, ".git")
	pack := filepath.Join(gitDir, "objects", "pack")
	control := filepath.Join(t.TempDir(), "whole-ancestry")
	h.fixture.With("GIT_TRACE_PACK_ACCESS="+control).Run(h.ws.Clone, h.git, "--git-dir="+gitDir,
		"-c", "core.commitGraph=false", "-c", "core.multiPackIndex=false",
		"rev-list", "--topo-order", "--max-count=2", h.base, h.head, "--")
	whole := packReads(t, control, pack)
	if whole < commits {
		t.Fatalf("control read %d packed objects for a topological listing, want at least %d", whole, commits)
	}

	run := &reviewPackReads{Runner: h.run, dir: t.TempDir()}
	if err := PrepareReviewObjects(t.Context(), run, h.ws.Dir, h.base, h.head, ReviewOrigin{}); err != nil {
		t.Fatal(err)
	}
	reads := 0
	for i := range run.argv {
		reads += packReads(t, run.trace(i), pack)
	}
	t.Logf("prepare read %d packed objects; the topological control read %d", reads, whole)
	if reads >= whole/4 {
		t.Errorf("prepare read %d packed objects for two adjacent commits, want fewer than %d", reads, whole/4)
	}
}

type reviewSlowTip struct {
	Runner
	tip     string
	hits    int
	fetches [][]string
}

func (r *reviewSlowTip) Run(ctx context.Context, command Command) (Result, error) {
	args := command.Argv
	if slices.Contains(args, "rev-list") && slices.Equal(args[len(args)-3:], []string{"--no-walk", r.tip, "--"}) {
		r.hits++
		return Result{TimedOut: true, ExitCode: -1}, nil
	}
	if slices.Contains(args, "fetch") {
		r.fetches = append(r.fetches, args)
	}
	return r.Runner.Run(ctx, command)
}

func TestReviewPreparationFetchesMissingBaseWhenHeldHeadProbeTimesOut(t *testing.T) {
	t.Parallel()
	h := newReviewHistoryFixture(t, 5, 1)
	base, head := h.head, h.base
	run := &reviewSlowTip{Runner: h.run, tip: head}
	err := PrepareReviewObjects(t.Context(), run, h.ws.Dir, base, head, h.originRead())
	if err != nil {
		t.Fatalf("prepare after timeout checking the held head = %v; want the missing base fetched", err)
	}
	if run.hits != 1 || len(run.fetches) != 1 {
		t.Fatalf("timed out %d probes and ran %d fetches, want one of each", run.hits, len(run.fetches))
	}
	fetch := run.fetches[0]
	if !slices.Contains(fetch, base) || slices.Contains(fetch, head) || slices.Contains(fetch, "--refetch") ||
		slices.ContainsFunc(fetch, func(arg string) bool { return strings.HasPrefix(arg, "--negotiation-tip=") }) {
		t.Errorf("fetch ran %q, want only the missing base and no negotiation tip", fetch)
	}
	if data, err := ReadReviewFile(t.Context(), procgroup.NoReaper, h.git, h.ws.Dir, base, "review.txt"); err != nil || string(data) != "reviewed\n" {
		t.Fatalf("file from fetched base = %q, %v; want its recorded contents", data, err)
	}
}

func TestReviewPreparationLimitsRefetchToTheIncompleteSnapshot(t *testing.T) {
	t.Parallel()
	h := newReviewHistoryFixture(t, 20, 1)
	h.fixture.Run(h.ws.Clone, h.git, "fetch", "--quiet", "--no-tags", "--no-write-fetch-head", "origin", h.head)
	blob := h.fixture.Run(h.ws.Clone, h.git, "rev-parse", h.head+":review.txt")
	if err := os.Remove(filepath.Join(h.ws.Clone, ".git", "objects", blob[:2], blob[2:])); err != nil {
		t.Fatalf("remove the head's loose blob: %v", err)
	}
	if _, err := h.fixture.Try(h.ws.Clone, h.git, "cat-file", "-e", blob); err == nil {
		t.Fatal("fixture still holds the missing blob")
	}
	run := &reviewCommandLog{Runner: h.run}
	if err := PrepareReviewObjects(t.Context(), run, h.ws.Dir, h.base, h.head, h.originRead()); err != nil {
		t.Fatal(err)
	}
	var fetches [][]string
	for _, argv := range run.argv {
		if slices.Contains(argv, "fetch") {
			fetches = append(fetches, argv)
		}
	}
	if len(fetches) != 1 || !slices.Contains(fetches[0], "--depth=1") ||
		!slices.Contains(fetches[0], h.head) || slices.Contains(fetches[0], h.base) {
		t.Errorf("fetches = %q, want only the head's snapshot with no history", fetches)
	}
	if data, err := ReadReviewFile(t.Context(), procgroup.NoReaper, h.git, h.ws.Dir, h.head, "review.txt"); err != nil || string(data) != "reviewed\n" {
		t.Fatalf("file from repaired head = %q, %v; want its recorded contents", data, err)
	}
}

func TestSingleCommitPreparationRepairsTheSelectedFile(t *testing.T) {
	t.Parallel()
	h := newReviewHistoryFixture(t, 20, 1)
	h.fixture.Run(h.ws.Clone, h.git, "fetch", "--quiet", "--no-tags", "--no-write-fetch-head", "origin", h.head)
	blob := h.fixture.Run(h.ws.Clone, h.git, "rev-parse", h.head+":review.txt")
	if err := os.Remove(filepath.Join(h.ws.Clone, ".git", "objects", blob[:2], blob[2:])); err != nil {
		t.Fatal(err)
	}
	read := func() ([]byte, error) {
		return ReadReviewFile(t.Context(), procgroup.NoReaper, h.git, h.ws.Dir, h.head, "review.txt")
	}
	if _, err := read(); err == nil || !strings.Contains(err.Error(), blob) {
		t.Fatalf("read before preparation = %v, want the missing file %s", err, blob)
	}
	if err := PrepareReviewObjects(t.Context(), h.run, h.ws.Dir, "", h.head, h.originRead()); err != nil {
		t.Fatalf("prepare selected commit: %v", err)
	}
	if data, err := read(); err != nil || string(data) != "reviewed\n" {
		t.Fatalf("read after preparing selected commit = %q, %v, want its restored file", data, err)
	}
}

func TestSingleCommitPreparationRejectsACorruptSelectedFile(t *testing.T) {
	t.Parallel()
	f := newReviewFixture(t)
	parent := f.commit("parent", map[string]string{"notes.txt": "parent\n"})
	head := f.commit("head", map[string]string{"notes.txt": "selected\n"})
	f.checkout(head)
	blob := f.fixture.Run(f.ws.Clone, f.git, "rev-parse", head+":notes.txt")
	if err := os.Remove(f.loose(parent)); err != nil {
		t.Fatal(err)
	}
	run := NewRunnerIn(procgroup.NoReaper, f.fixture.Env, CommandTimeout, map[string]string{"git": f.git})
	if err := PrepareReviewObjects(t.Context(), run, f.ws.Dir, "", head, ReviewOrigin{}); err != nil {
		t.Fatalf("prepare a readable snapshot without its parent: %v", err)
	}
	f.corrupt(blob)
	if _, err := ReadReviewFile(t.Context(), procgroup.NoReaper, f.git, f.ws.Dir, head, "notes.txt"); err == nil {
		t.Fatal("the read still accepted the corrupt loose blob")
	}
	if err := PrepareReviewObjects(t.Context(), run, f.ws.Dir, "", head, ReviewOrigin{}); err == nil {
		t.Fatalf("preparation accepted corrupt selected blob %s at %s", blob, head)
	}
}

func TestReviewSnapshotRejectsTheWrongObjectBytes(t *testing.T) {
	t.Parallel()
	for _, suffix := range []string{":notes.txt", "^{tree}", "^{commit}"} {
		t.Run(suffix, func(t *testing.T) {
			f := newReviewFixture(t)
			parent := f.commit("parent", map[string]string{"notes.txt": "parent\n"})
			head := f.commit("head", map[string]string{"notes.txt": "head\n"})
			f.checkout(head)
			id := f.fixture.Run(f.ws.Clone, f.git, "rev-parse", head+suffix)
			wrongID := f.fixture.Run(f.ws.Clone, f.git, "rev-parse", parent+suffix)
			wrong, err := os.ReadFile(f.loose(wrongID))
			if err != nil {
				t.Fatal(err)
			}
			run := NewRunnerIn(procgroup.NoReaper, f.fixture.Env, CommandTimeout, map[string]string{"git": f.git})
			if err := PrepareReviewSnapshots(t.Context(), run, f.ws.Dir, parent, head, ReviewOrigin{}); err != nil {
				t.Fatalf("prepare intact snapshots: %v", err)
			}
			f.overwrite(id, wrong)
			if _, err := ReadReviewFile(t.Context(), procgroup.NoReaper, f.git, f.ws.Dir, head, "notes.txt"); err == nil {
				t.Fatalf("the file reader accepted %s under the wrong ID %s", wrongID, id)
			}
			if err := PrepareReviewSnapshots(t.Context(), run, f.ws.Dir, parent, head, ReviewOrigin{}); err == nil || !strings.Contains(err.Error(), id) {
				t.Fatalf("preparation returned %v for %s written over %s, want an error naming the damaged object", err, wrongID, id)
			}
		})
	}
}

func TestAReviewFillDoesNotOfferABaseWhoseOwnFileIsMissing(t *testing.T) {
	t.Parallel()
	h := newReviewHistoryFixture(t, 3, 2)
	blob := h.fixture.Run(h.ws.Clone, h.git, "rev-parse", h.base+":d00/notes.txt")
	if err := os.Remove(filepath.Join(h.ws.Clone, ".git", "objects", blob[:2], blob[2:])); err != nil {
		t.Fatalf("remove the base's own file %s from the shared store: %v", blob, err)
	}
	if _, err := h.fixture.Try(h.ws.Clone, h.git, "cat-file", "-e", blob); err == nil {
		t.Fatalf("the shared store still holds %s", blob)
	}

	err := PrepareReviewObjects(t.Context(), h.run, h.ws.Dir, h.base, h.head, ReviewOrigin{})
	if err == nil || !strings.Contains(err.Error(), h.base) || !strings.Contains(err.Error(), h.head) {
		t.Fatalf("prepare with no fetch configured = %v, want a refusal naming %s and %s", err, h.base, h.head)
	}

	run := &reviewCommandLog{Runner: h.run}
	if err := PrepareReviewObjects(t.Context(), run, h.ws.Dir, h.base, h.head, h.originRead()); err != nil {
		t.Fatalf("prepare a base whose own file the store lacks: %v", err)
	}
	var fetches [][]string
	for _, argv := range run.argv {
		if slices.Contains(argv, "fetch") {
			fetches = append(fetches, argv)
		}
	}
	if len(fetches) != 1 {
		t.Fatalf("the preparation ran %d fetches %q, want one", len(fetches), fetches)
	}
	fetch := fetches[0]
	if !slices.Contains(fetch, "--negotiation-tip="+h.tip) || slices.Contains(fetch, "--refetch") ||
		slices.Contains(fetch, h.base) || !slices.Contains(fetch, h.head) {
		t.Errorf("the fetch ran %q, want only the missing head %s, offering the complete tip %s", fetch, h.head, h.tip)
	}
	if data, err := ReadReviewFile(t.Context(), procgroup.NoReaper, h.git, h.ws.Dir, h.base, "d00/notes.txt"); err != nil || string(data) != "base\n" {
		t.Fatalf("the base's d00/notes.txt reads %q (%v), want the base's file", data, err)
	}
}

func TestReviewFillRefusesIncompleteCloneHead(t *testing.T) {
	t.Parallel()
	f := newReviewFixture(t)
	base := f.commit("base", map[string]string{"notes.txt": "base\n"})
	f.checkout(base)
	origin := filepath.Join(f.root, "origin")
	f.fixture.Run(f.root, f.git, "clone", "--quiet", "--no-hardlinks", f.ws.Clone, origin)
	if err := os.WriteFile(filepath.Join(origin, "notes.txt"), []byte("head\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.fixture.Run(origin, f.git, "add", "notes.txt")
	f.fixture.Run(origin, f.git, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.com", "commit", "--quiet", "-m", "head")
	head := f.fixture.Run(origin, f.git, "rev-parse", "HEAD")
	blob := f.fixture.Run(f.ws.Clone, f.git, "rev-parse", base+":notes.txt")
	if err := os.Remove(f.loose(blob)); err != nil {
		t.Fatal(err)
	}
	if _, err := f.fixture.Try(f.ws.Clone, f.git, "cat-file", "-e", blob); err == nil {
		t.Fatalf("fixture still holds %s", blob)
	}
	run := NewRunnerIn(procgroup.NoReaper, f.fixture.Env, CommandTimeout, map[string]string{"git": f.git})
	err := PrepareReviewObjects(t.Context(), run, f.ws.Dir, base, head, ReviewOrigin{})
	if err == nil || !strings.Contains(err.Error(), base) || !strings.Contains(err.Error(), head) {
		t.Errorf("prepare with incomplete HEAD and no origin = %v; want refusal naming %s and %s", err, base, head)
	}
	originRead := ReviewOrigin{URL: origin, credential: func() (remote, error) { return remote{}, nil }}
	if err := PrepareReviewObjects(t.Context(), run, f.ws.Dir, base, head, originRead); err != nil {
		t.Fatalf("prepare with a complete origin: %v", err)
	}
	if data, err := ReadReviewFile(t.Context(), procgroup.NoReaper, f.git, f.ws.Dir, base, "notes.txt"); err != nil || string(data) != "base\n" {
		t.Errorf("base file after preparation = %q, %v; want restored base", data, err)
	}
}

func TestReviewPreparationRepairsMissingMergeBaseFile(t *testing.T) {
	t.Parallel()
	f := newReviewFixture(t)
	ancestor := f.commit("ancestor", map[string]string{"notes.txt": "ancestor\n"})
	base := f.commit("base", map[string]string{"notes.txt": "base\n"})
	f.fixture.Run(f.ws.Clone, f.git, "checkout", "--quiet", "-b", "review", ancestor)
	head := f.commit("head", map[string]string{"notes.txt": "head\n"})
	f.checkout(head)
	origin := filepath.Join(f.root, "origin")
	f.fixture.Run(f.root, f.git, "clone", "--quiet", "--no-hardlinks", f.ws.Clone, origin)
	blob := f.fixture.Run(f.ws.Clone, f.git, "rev-parse", ancestor+":notes.txt")
	if err := os.Remove(f.loose(blob)); err != nil {
		t.Fatal(err)
	}
	if _, err := f.fixture.Try(f.ws.Clone, f.git, "cat-file", "-e", blob); err == nil {
		t.Fatalf("fixture still holds merge-base blob %s", blob)
	}
	run := &reviewCommandLog{Runner: NewRunnerIn(procgroup.NoReaper, f.fixture.Env, CommandTimeout, map[string]string{"git": f.git})}
	originRead := ReviewOrigin{URL: origin, credential: func() (remote, error) { return remote{}, nil }}
	if err := PrepareReviewObjects(t.Context(), run, f.ws.Dir, base, head, originRead); err != nil {
		t.Fatalf("prepare with missing merge-base file: %v", err)
	}
	var fetches [][]string
	for _, argv := range run.argv {
		if slices.Contains(argv, "fetch") {
			fetches = append(fetches, argv)
		}
	}
	if len(fetches) != 1 || !slices.Contains(fetches[0], "--depth=1") ||
		!slices.Contains(fetches[0], ancestor) || slices.Contains(fetches[0], base) || slices.Contains(fetches[0], head) {
		t.Errorf("fetches = %q, want only the missing merge-base snapshot %s", fetches, ancestor)
	}
	if data, err := ReadReviewFile(t.Context(), procgroup.NoReaper, f.git, f.ws.Dir, ancestor, "notes.txt"); err != nil || string(data) != "ancestor\n" {
		t.Errorf("merge-base file after preparation = %q, %v; want restored ancestor", data, err)
	}
}

func TestReviewPreparationRepairsAncestryMissingBelowTheNegotiationTip(t *testing.T) {
	t.Parallel()
	f := newReviewFixture(t)
	initial := f.commit("initial", map[string]string{"initial.txt": "initial\n"})
	f.checkout(initial)
	origin := filepath.Join(f.root, "origin")
	f.fixture.Run(f.root, f.git, "clone", "--quiet", "--no-hardlinks", f.ws.Clone, origin)
	commit := func(name, content string) string {
		t.Helper()
		if err := os.WriteFile(filepath.Join(origin, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		f.fixture.Run(origin, f.git, "add", name)
		f.fixture.Run(origin, f.git, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.com", "commit", "--quiet", "-m", name)
		return f.fixture.Run(origin, f.git, "rev-parse", "HEAD")
	}
	f.fixture.Run(origin, f.git, "checkout", "--quiet", "-b", "stack")
	fork := commit("fork.txt", "fork\n")
	base := commit("base.txt", "base\n")
	f.fixture.Run(origin, f.git, "checkout", "--quiet", "-b", "review", fork)
	head := commit("review.txt", "reviewed\n")
	f.fixture.Run(f.ws.Clone, f.git, "fetch", "--quiet", "--no-tags", "--no-write-fetch-head", "--depth=1", origin, base)
	f.fixture.Run(f.ws.Clone, f.git, "cat-file", "-e", base)
	for _, id := range []string{fork, head} {
		if _, err := f.fixture.Try(f.ws.Clone, f.git, "cat-file", "-e", id); err == nil {
			t.Fatalf("fixture unexpectedly holds %s", id)
		}
	}
	refs := f.fixture.Out(f.ws.Clone, f.git, "for-each-ref")
	shallow := filepath.Join(f.ws.Clone, ".git", "shallow")
	before, err := os.ReadFile(shallow)
	if err != nil {
		t.Fatal(err)
	}
	run := &reviewCommandLog{Runner: NewRunnerIn(procgroup.NoReaper, f.fixture.Env, CommandTimeout, map[string]string{"git": f.git})}
	originRead := ReviewOrigin{URL: origin, credential: func() (remote, error) { return remote{}, nil }}
	if err := PrepareReviewObjects(t.Context(), run, f.ws.Dir, base, head, originRead); err != nil {
		t.Fatalf("prepare from a held base with missing ancestry: %v", err)
	}
	var fetches [][]string
	for _, argv := range run.argv {
		if slices.Contains(argv, "fetch") {
			fetches = append(fetches, argv)
		}
	}
	if len(fetches) == 0 || !slices.Contains(fetches[0], "--negotiation-tip="+base) || !slices.Contains(fetches[0], head) {
		t.Fatalf("fetches = %q; want a fetch of the missing head from the checked base %s", fetches, base)
	}
	for _, fetch := range fetches[1:] {
		if !slices.Contains(fetch, "--negotiation-tip="+initial) || !slices.Contains(fetch, fork) ||
			slices.Contains(fetch, base) || slices.Contains(fetch, head) {
			t.Errorf("repair fetch = %q; want only the missing ancestor %s, negotiating from %s", fetch, fork, initial)
		}
	}
	if diff, err := ReadReviewPullDiff(t.Context(), procgroup.NoReaper, f.git, f.ws.Dir, base, head, ""); err != nil || diff.From != fork {
		t.Errorf("review found merge base %s, %v; want restored ancestor %s", diff.From, err, fork)
	}
	if data, err := ReadReviewFile(t.Context(), procgroup.NoReaper, f.git, f.ws.Dir, head, "review.txt"); err != nil || string(data) != "reviewed\n" {
		t.Errorf("head file after preparation = %q, %v", data, err)
	}
	if got := f.fixture.Out(f.ws.Clone, f.git, "for-each-ref"); got != refs {
		t.Errorf("preparation moved shared refs: before %q, after %q", refs, got)
	}
	if after, err := os.ReadFile(shallow); err != nil || !bytes.Equal(after, before) {
		t.Errorf("shared shallow boundary = %q, %v; want unchanged %q", after, err, before)
	}
}

type reviewFailedFetchRunner struct {
	Runner
	result Result
	err    error
	calls  int
}

func (r *reviewFailedFetchRunner) Run(ctx context.Context, command Command) (Result, error) {
	if slices.Contains(command.Argv, "fetch") {
		r.calls++
		return r.result, r.err
	}
	return r.Runner.Run(ctx, command)
}

func TestReviewPreparationDoesNotRetryUnrepairableFetchFailures(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		result Result
		err    error
		calls  int
	}{
		{name: "timeout", result: Result{TimedOut: true, ExitCode: -1}, calls: 1},
		{name: "start failure", err: errors.New("could not start"), calls: 1},
		{name: "rejected without requested commit", result: Result{ExitCode: 128, Stderr: "fetch refused"}, calls: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newReviewFixture(t)
			base := f.commit("base", map[string]string{"notes.txt": "base\n"})
			f.checkout(base)
			run := &reviewFailedFetchRunner{
				Runner: NewRunnerIn(procgroup.NoReaper, f.fixture.Env, CommandTimeout, map[string]string{"git": f.git}),
				result: tc.result, err: tc.err,
			}
			origin := ReviewOrigin{URL: "https://git.example.test/example/review", credential: func() (remote, error) { return remote{}, nil }}
			err := PrepareReviewObjects(t.Context(), run, f.ws.Dir, base, strings.Repeat("cd", 20), origin)
			if err == nil || run.calls != tc.calls {
				t.Fatalf("prepare = %v after %d fetches, want %d attempt(s) ending in failure", err, run.calls, tc.calls)
			}
		})
	}
}

func TestReviewRepairConnectivityDoesNotWalkTheClonesHistory(t *testing.T) {
	t.Parallel()
	const commits = 2000
	h := newReviewHistoryFixture(t, commits, 2)
	if err := PrepareReviewObjects(t.Context(), h.run, h.ws.Dir, h.base, h.head, h.originRead()); err != nil {
		t.Fatalf("fill both recorded commits: %v", err)
	}
	blob := h.fixture.Run(h.ws.Clone, h.git, "rev-parse", h.head+":review.txt")
	if err := os.Remove(filepath.Join(h.ws.Clone, ".git", "objects", blob[:2], blob[2:])); err != nil {
		t.Fatalf("remove the head's loose blob: %v", err)
	}
	if _, err := h.fixture.Try(h.ws.Clone, h.git, "cat-file", "-e", blob); err == nil {
		t.Fatal("fixture still holds the missing blob")
	}
	gitDir := filepath.Join(h.ws.Clone, ".git")
	pack := filepath.Join(gitDir, "objects", "pack")
	control := filepath.Join(t.TempDir(), "whole-history")
	h.fixture.With("GIT_TRACE_PACK_ACCESS="+control).Run(h.ws.Clone, h.git, "--git-dir="+gitDir,
		"-c", "core.commitGraph=false", "-c", "core.multiPackIndex=false",
		"rev-list", "--quiet", "--objects", h.tip, "--")
	whole := packReads(t, control, pack)
	if whole < commits*3 {
		t.Fatalf("full-history control read %d entries, want at least %d", whole, commits*3)
	}
	run := &reviewPackReads{Runner: h.run, dir: t.TempDir()}
	if err := PrepareReviewObjects(t.Context(), run, h.ws.Dir, h.base, h.head, h.originRead()); err != nil {
		t.Fatalf("repair the head's missing blob: %v", err)
	}
	reads, fetches := 0, 0
	for i, argv := range run.argv {
		if slices.Contains(argv, "fetch") {
			reads += packReads(t, run.trace(i), pack)
			fetches++
		}
	}
	t.Logf("repair fetch read %d entries from the old pack; the full-history control read %d", reads, whole)
	if fetches != 1 || reads >= whole/4 {
		t.Errorf("repair ran %d fetches and read %d old pack entries, want one fetch and fewer than %d reads", fetches, reads, whole/4)
	}
	if data, err := ReadReviewFile(t.Context(), procgroup.NoReaper, h.git, h.ws.Dir, h.head, "review.txt"); err != nil || string(data) != "reviewed\n" {
		t.Errorf("head file after repair = %q, %v", data, err)
	}
}

func TestReviewPreparationRestoresHistoricalBlob(t *testing.T) {
	t.Parallel()
	for _, bitmaps := range []bool{false, true} {
		t.Run(fmt.Sprintf("bitmaps=%t", bitmaps), func(t *testing.T) {
			t.Parallel()
			f := newReviewFixture(t)
			f.commit("old", map[string]string{"notes.txt": "old\n"})
			base := f.commit("base", map[string]string{"notes.txt": "new\n"})
			f.checkout(base)
			origin := filepath.Join(f.root, "origin")
			f.fixture.Run(f.root, f.git, "clone", "--quiet", "--no-hardlinks", f.ws.Clone, origin)
			if err := os.WriteFile(filepath.Join(origin, "notes.txt"), []byte("old\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			f.fixture.Run(origin, f.git, "add", "notes.txt")
			f.fixture.Run(origin, f.git, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.com", "commit", "--quiet", "-m", "restore old")
			head := f.fixture.Run(origin, f.git, "rev-parse", "HEAD")
			if bitmaps {
				f.fixture.Run(origin, f.git, "repack", "-a", "-d", "-b", "-q")
				if found, _ := filepath.Glob(filepath.Join(origin, ".git", "objects", "pack", "*.bitmap")); len(found) == 0 {
					t.Fatal("origin wrote no bitmap")
				}
			}
			blob := f.fixture.Run(origin, f.git, "rev-parse", head+":notes.txt")
			if err := os.Remove(f.loose(blob)); err != nil {
				t.Fatal(err)
			}
			for _, oid := range []string{blob, head} {
				if _, err := f.fixture.Try(f.ws.Clone, f.git, "cat-file", "-e", oid); err == nil {
					t.Fatalf("shared clone unexpectedly holds %s", oid)
				}
			}
			run := NewRunnerIn(procgroup.NoReaper, f.fixture.Env, CommandTimeout, map[string]string{"git": f.git})
			originRead := ReviewOrigin{URL: origin, credential: func() (remote, error) { return remote{}, nil }}
			if err := PrepareReviewObjects(t.Context(), run, f.ws.Dir, base, head, originRead); err != nil {
				t.Fatalf("prepare with missing historical blob: %v", err)
			}
			if data, err := ReadReviewFile(t.Context(), procgroup.NoReaper, f.git, f.ws.Dir, head, "notes.txt"); err != nil || string(data) != "old\n" {
				t.Errorf("head file after preparation = %q, %v; want restored file", data, err)
			}
		})
	}
}
