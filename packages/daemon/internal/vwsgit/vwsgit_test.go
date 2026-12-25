package vwsgit

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type gitFixture struct {
	t       *testing.T
	w       Workspace
	git     string
	env     []string
	record  string
	changes []Change
}

func newFixture(t *testing.T, files map[string]string) *gitFixture {
	t.Helper()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	dir := filepath.Join(root, "work")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	f := &gitFixture{
		t: t, git: git, record: filepath.Join(root, "record"),
		env: []string{"PATH=" + os.Getenv("PATH"), "HOME=" + root, "XDG_CONFIG_HOME=" + root, "GIT_CONFIG_NOSYSTEM=1", "LC_ALL=C"},
		w:   Workspace{Dir: dir, GitDir: filepath.Join(dir, ".git"), BootID: "fixture-boot"},
	}
	f.w.Git = func(ctx context.Context, stdin string, args ...string) ([]byte, error) {
		cmd := exec.CommandContext(ctx, f.git, args...)
		cmd.Dir, cmd.Env = f.w.Dir, f.env
		cmd.Stdin = strings.NewReader(stdin)
		out, err := cmd.Output()
		if err != nil {
			var exit *exec.ExitError
			if errors.As(err, &exit) {
				return nil, fmt.Errorf("git %q: %w: %s", args, err, exit.Stderr)
			}
		}
		return out, err
	}
	f.w.Record = func(context.Context) ([]Change, error) { return f.changes, nil }
	f.run("init", "--quiet", "--object-format=sha1", "--template=")
	f.run("config", "user.name", "Fixture")
	f.run("config", "user.email", "fixture@example.invalid")
	f.run("config", "index.version", "2")
	f.run("config", "core.checkStat", "minimal")
	f.run("config", "core.trustctime", "false")
	f.run("config", "core.untrackedCache", "true")
	f.run("config", "core.fsmonitorHookVersion", "2")
	for path, contents := range files {
		f.write(path, contents)
	}
	f.run("add", "--", ".")
	f.run("commit", "--quiet", "--allow-empty", "-m", "base")
	f.w.Base = strings.TrimSpace(f.run("rev-parse", "HEAD"))
	f.replaceIndex(f.w.Base)
	return f
}

func (f *gitFixture) run(args ...string) string {
	f.t.Helper()
	out, err := f.w.Git(f.t.Context(), "", args...)
	if err != nil {
		f.t.Fatal(err)
	}
	return string(out)
}

func (f *gitFixture) write(path, contents string) {
	f.t.Helper()
	path = filepath.Join(f.w.Dir, path)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(contents), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

func (f *gitFixture) replaceIndex(tree string) {
	f.t.Helper()
	for _, target := range []string{"--empty", tree} {
		f.run("-c", "core.fsmonitor=false", "-c", "core.untrackedCache=false", "read-tree", target)
	}
}

func (f *gitFixture) seed() {
	f.t.Helper()
	if _, err := Seed(f.t.Context(), f.w); err != nil {
		f.t.Fatal(err)
	}
	base, err := LoadBase(f.w.GitDir)
	if err != nil || base != f.w.Base {
		f.t.Fatalf("LoadBase = %q, %v; want %s", base, err, f.w.Base)
	}
}

func (f *gitFixture) prepare() {
	f.t.Helper()
	if err := Prepare(f.t.Context(), f.w); err != nil {
		f.t.Fatal(err)
	}
}

func (f *gitFixture) monitor() {
	f.t.Helper()
	bin, err := os.Executable()
	if err != nil {
		f.t.Fatal(err)
	}
	f.env = append(f.env, "VWSGIT_TEST_BOOT="+f.w.BootID, "VWSGIT_TEST_BASE="+f.w.Base)
	shQuote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'" }
	f.run("config", "core.fsmonitor", shQuote(bin)+" -test.run=^TestGitHook$ -- "+shQuote(f.record))
}

func (f *gitFixture) setChanges(changes ...Change) {
	f.t.Helper()
	f.changes = changes
	var data bytes.Buffer
	for _, change := range changes {
		fmt.Fprintf(&data, "%s\x00%d\x00%s\x00", change.Path, change.Kind, change.Redirect)
	}
	if err := os.WriteFile(f.record, data.Bytes(), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

func TestGitHook(t *testing.T) {
	if os.Getenv("VWSGIT_TEST_BOOT") == "" {
		return
	}
	args := os.Args[len(os.Args)-3:]
	if args[1] != "2" {
		os.Exit(2)
	}
	dir, err := os.Getwd()
	if err != nil {
		os.Exit(2)
	}
	w := Workspace{Dir: dir, GitDir: filepath.Join(dir, ".git"), Base: os.Getenv("VWSGIT_TEST_BASE"), BootID: os.Getenv("VWSGIT_TEST_BOOT")}
	w.Record = func(context.Context) ([]Change, error) {
		data, err := os.ReadFile(args[0])
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		fields := strings.Split(string(data), "\x00")
		var changes []Change
		for i := 0; i < len(fields)-1; i += 3 {
			var kind int32
			if _, err := fmt.Sscan(fields[i+1], &kind); err != nil {
				return nil, err
			}
			changes = append(changes, Change{Path: fields[i], Kind: kind, Redirect: fields[i+2]})
		}
		return changes, nil
	}
	if err := Query(t.Context(), w, args[2], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(0)
}

func TestPrepareRepairsReplacementIndex(t *testing.T) {
	for _, foreign := range []bool{false, true} {
		name := "absent monitor"
		if foreign {
			name = "foreign monitor"
		}
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, map[string]string{"keep/file": "same", "removed/file": "old"})
			f.seed()
			f.monitor()
			f.run("-c", "core.fsmonitor=false", "rm", "--quiet", "--cached", "removed/file")
			tree := strings.TrimSpace(f.run("-c", "core.fsmonitor=false", "write-tree"))
			f.replaceIndex(tree)
			if foreign {
				f.run("-c", "core.fsmonitor=/bin/false", "update-index", "--fsmonitor")
			}
			f.prepare()
			if got := f.run("status", "--porcelain"); got != "D  removed/file\n?? removed/\n" {
				t.Fatalf("status after replacement index = %q", got)
			}
		})
	}
}

func TestSeedAndPrepareFindSameStatEditWithoutFetchingOtherBlob(t *testing.T) {
	f := newFixture(t, map[string]string{"edit": "left\n", "unchanged/file": "missing loose blob\n"})
	f.run("remote", "add", "origin", filepath.Join(filepath.Dir(f.w.Dir), "unreachable"))
	f.run("config", "remote.origin.promisor", "true")
	f.run("config", "remote.origin.partialclonefilter", "blob:none")
	oid := strings.TrimSpace(f.run("rev-parse", "HEAD:unchanged/file"))
	if err := os.Remove(filepath.Join(f.w.GitDir, "objects", oid[:2], oid[2:])); err != nil {
		t.Fatal(err)
	}
	if _, err := f.w.Git(t.Context(), "", "--no-lazy-fetch", "cat-file", "-e", oid); err == nil {
		t.Fatal("untouched blob still available")
	}
	trace := filepath.Join(t.TempDir(), "without-monitor")
	env := f.env
	f.env = append(f.env, "GIT_TRACE2_PERF="+trace)
	f.run("-c", "core.fsmonitor=false", "status", "--porcelain", "-uno")
	f.env = env
	if data, err := os.ReadFile(trace); err != nil || !bytes.Contains(data, []byte("refresh/sum_lstat:2")) {
		t.Fatalf("stock Git control did not stat both tracked files: %v\n%s", err, data)
	}
	f.seed()
	f.monitor()
	f.expectCleanStatusTrace()
	f.setChanges(Change{Path: "edit", Kind: 1})
	f.prepare()
	path := filepath.Join(f.w.Dir, "edit")
	mtime := time.Unix(946684800, 0)
	if err := os.Chtimes(path, mtime, mtime); err != nil {
		t.Fatal(err)
	}
	if got := f.run("status", "--porcelain"); got != "" {
		t.Fatalf("status after legitimate stat refresh = %q", got)
	}
	f.write("edit", "next\n")
	if err := os.Chtimes(path, mtime, mtime); err != nil {
		t.Fatal(err)
	}
	if got := f.run("status", "--porcelain"); got != "" {
		t.Fatalf("same-stat control did not reproduce Git's stat shortcut: %q", got)
	}
	f.prepare()
	if got := f.run("status", "--porcelain"); got != " M edit\n" {
		t.Fatalf("status after recorded same-stat edit = %q", got)
	}
}

func (f *gitFixture) expectCleanStatusTrace() {
	f.t.Helper()
	trace := filepath.Join(f.t.TempDir(), "git-trace")
	env := f.env
	f.env = append(f.env, "GIT_TRACE2_PERF="+trace)
	defer func() { f.env = env }()
	if got := f.run("status", "--porcelain"); got != "" {
		f.t.Fatalf("clean seeded status = %q", got)
	}
	log, err := os.ReadFile(trace)
	if err != nil {
		f.t.Fatal(err)
	}
	for _, counter := range []string{"refresh/sum_lstat", "opendir"} {
		if !bytes.Contains(log, []byte(counter+":0")) {
			f.t.Fatalf("seeded status did not report zero %s:\n%s", counter, log)
		}
	}
	for line := range strings.SplitSeq(string(log), "\n") {
		_, count, found := strings.Cut(line, "sum_lstat:")
		if (found && strings.TrimSpace(count) != "0") || strings.Contains(line, "child_class:promisor") {
			f.t.Fatalf("seeded status performed a tracked stat or fetch:\n%s", log)
		}
	}
}

func TestQueryReportsDirectoryReplacementsAndRawPaths(t *testing.T) {
	f := newFixture(t, map[string]string{"copy/file": "c", "hidden/child": "h", "opaque/file": "o", "origin/file": "r", "gone/file": "d", "leaf": "l"})
	f.seed()
	f.setChanges(
		Change{Path: "copy", Kind: 4}, Change{Path: "copy/file", Kind: 1},
		Change{Path: "hidden", Kind: 5}, Change{Path: "opaque", Kind: 6},
		Change{Path: "move", Kind: 7, Redirect: "origin"},
		Change{Path: "gone", Kind: 3}, Change{Path: "leaf", Kind: 4},
		Change{Path: "new\n\t\xff", Kind: 2}, Change{Path: ".jj/repo", Kind: 4},
	)
	f.prepare()
	var reply bytes.Buffer
	if err := Query(t.Context(), f.w, f.token(), &reply); err != nil {
		t.Fatal(err)
	}
	_, got, ok := strings.Cut(reply.String(), "\x00")
	want := "copy/file\x00gone\x00gone/\x00hidden\x00hidden/\x00leaf\x00move\x00move/\x00new\n\t\xff\x00opaque\x00opaque/\x00origin\x00origin/\x00"
	if !ok || got != want {
		t.Fatalf("directory invalidations = %q; want %q", got, want)
	}
	for _, path := range []string{"gone", "hidden", "leaf", "opaque"} {
		if err := os.RemoveAll(filepath.Join(f.w.Dir, path)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("target", filepath.Join(f.w.Dir, "gone")); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(f.w.Dir, "origin"), filepath.Join(f.w.Dir, "move")); err != nil {
		t.Fatal(err)
	}
	f.write("leaf/inside", "replacement")
	f.write("opaque/replacement", "new")
	f.write("copy/file", "changed")
	f.write("new\n\t\xff", "new")
	f.monitor()
	virtual := f.run("status", "--porcelain", "-z")
	ordinary := f.run("-c", "core.fsmonitor=false", "-c", "core.untrackedCache=false", "status", "--porcelain", "-z")
	if virtual != ordinary || !strings.Contains(virtual, " D gone/file\x00") ||
		!strings.Contains(virtual, " D leaf\x00") || !strings.Contains(virtual, "?? new\n\t\xff\x00") {
		t.Fatalf("directory replacement status = %q; ordinary Git = %q", virtual, ordinary)
	}
}

func (f *gitFixture) token() string {
	f.t.Helper()
	state, err := readState(f.w.GitDir)
	if err != nil {
		f.t.Fatal(err)
	}
	return state.Token
}

func TestPrepareClearsStatBeforePathAppearsInRecord(t *testing.T) {
	f := newFixture(t, map[string]string{"edit": "left\n"})
	f.seed()
	f.monitor()
	index := filepath.Join(f.w.GitDir, "index")
	before, err := os.Stat(index)
	if err != nil {
		t.Fatal(err)
	}
	f.prepare()
	unchanged, err := os.Stat(index)
	if err != nil || !os.SameFile(before, unchanged) {
		t.Fatalf("Prepare replaced an already clean index: %v", err)
	}
	path := filepath.Join(f.w.Dir, "edit")
	mtime := time.Unix(946684800, 0)
	if err := os.Chtimes(path, mtime, mtime); err != nil {
		t.Fatal(err)
	}
	f.run("add", "--renormalize", "--", "edit")
	if got := f.run("ls-files", "--debug", "--", "edit"); !strings.Contains(got, "size: 5") {
		t.Fatalf("stock Git did not populate the index stat: %q", got)
	}
	populated, err := os.Stat(index)
	if err != nil {
		t.Fatal(err)
	}
	token := f.token()
	f.prepare()
	cleared, err := os.Stat(index)
	if err != nil || os.SameFile(populated, cleared) {
		t.Fatalf("Prepare did not atomically replace the populated stat index: %v", err)
	}
	if got := f.token(); got != token {
		t.Fatalf("Prepare rebuilt healthy caches: new token %q, had %q", got, token)
	}
	f.write("edit", "next\n")
	if err := os.Chtimes(path, mtime, mtime); err != nil {
		t.Fatal(err)
	}
	f.setChanges(Change{Path: "edit", Kind: 1})
	if got := f.run("status", "--porcelain"); got != " M edit\n" {
		t.Fatalf("status missed an edit first recorded after Prepare: %q", got)
	}
}

func TestPrepareClearsStatBeforeGitFallsBackFromQuery(t *testing.T) {
	f := newFixture(t, map[string]string{"edit": "left\n", "folder/file": "tracked"})
	f.seed()
	f.monitor()
	path := filepath.Join(f.w.Dir, "edit")
	mtime := time.Unix(946684800, 0)
	if err := os.Chtimes(path, mtime, mtime); err != nil {
		t.Fatal(err)
	}
	f.run("add", "--renormalize", "--", "edit")
	if got := f.run("ls-files", "--debug", "--", "edit"); !strings.Contains(got, "size: 5") {
		t.Fatalf("stock Git did not populate the index stat: %q", got)
	}
	token := f.token()
	f.prepare()
	f.write("edit", "next\n")
	if err := os.Chtimes(path, mtime, mtime); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(f.w.Dir, "folder")); err != nil {
		t.Fatal(err)
	}
	f.setChanges(Change{Path: "edit", Kind: 1}, Change{Path: "folder", Kind: 5})
	if err := Query(t.Context(), f.w, token, &bytes.Buffer{}); err == nil {
		t.Fatal("hook accepted a new subtree change before its cache was repaired")
	}
	if got := f.run("status", "--porcelain"); got != " M edit\n D folder/file\n" {
		t.Fatalf("stock Git fallback missed an edit first recorded after Prepare: %q", got)
	}
}

func TestQueryRefusesStaleTokenAndRemovedUntrackedPathDisappears(t *testing.T) {
	f := newFixture(t, map[string]string{"dir/file": "tracked"})
	f.seed()
	f.monitor()
	old := f.token()
	f.write("dir/temporary", "untracked")
	f.setChanges(Change{Path: "dir", Kind: 4}, Change{Path: "dir/temporary", Kind: 1})
	f.prepare()
	if got := f.run("status", "--porcelain"); got != "?? dir/temporary\n" {
		t.Fatalf("status missed the untracked control file: %q", got)
	}
	if err := os.Remove(filepath.Join(f.w.Dir, "dir", "temporary")); err != nil {
		t.Fatal(err)
	}
	f.setChanges(Change{Path: "dir", Kind: 4})
	var reply bytes.Buffer
	if err := Query(t.Context(), f.w, old, &reply); err == nil || reply.Len() != 0 {
		t.Fatalf("Query accepted a record that moved backward: %q, %v", &reply, err)
	}
	f.prepare()
	if err := Query(t.Context(), f.w, old, &reply); err == nil || reply.Len() != 0 {
		t.Fatalf("Query accepted the previous seed's token: %q, %v", &reply, err)
	}
	if got := f.run("status", "--porcelain"); got != "" {
		t.Fatalf("status retained a removed untracked file: %q", got)
	}
}

func TestSeedReadsAttributesFromTheIndex(t *testing.T) {
	f := newFixture(t, map[string]string{
		".gitattributes":        ".gitignore text=auto\n",
		"nested/.gitattributes": ".gitignore -text\n",
		".gitignore":            "scratch\n",
		"nested/.gitignore":     "*.ignored\n",
		"nested/file":           "untouched\n",
	})
	remote := filepath.Join(t.TempDir(), "origin")
	f.run("clone", "--bare", "--no-hardlinks", f.w.Dir, remote)
	f.run("--git-dir="+remote, "config", "uploadpack.allowFilter", "true")
	f.run("--git-dir="+remote, "config", "uploadpack.allowAnySHA1InWant", "true")
	f.run("remote", "add", "origin", "file://"+remote)
	f.run("config", "remote.origin.promisor", "true")
	f.run("config", "remote.origin.partialclonefilter", "blob:none")
	want := make(paths)
	for _, path := range []string{".gitattributes", ".gitignore", "nested/.gitattributes", "nested/.gitignore", "nested/file"} {
		oid := strings.TrimSpace(f.run("rev-parse", "HEAD:"+path))
		if path != "nested/file" {
			want.add(oid)
		}
		if err := os.Remove(filepath.Join(f.w.GitDir, "objects", oid[:2], oid[2:])); err != nil {
			t.Fatal(err)
		}
	}
	actualGit := f.w.Git
	seedRoot := t.TempDir()
	batches := 0
	f.w.Git = func(ctx context.Context, stdin string, args ...string) ([]byte, error) {
		checksFiles, readsIndex, fetch := false, false, false
		for _, arg := range args {
			checksFiles = checksFiles || arg == "check-attr"
			readsIndex = readsIndex || arg == "--cached" || strings.HasPrefix(arg, "--source=")
			fetch = fetch || arg == "fetch"
		}
		if checksFiles && !readsIndex {
			return nil, fmt.Errorf("attribute lookup would read the mounted worktree")
		}
		if fetch {
			batches++
			ids := strings.Fields(stdin)
			if len(ids) != len(want) {
				t.Fatalf("metadata fetch wants %d objects, want %d", len(ids), len(want))
			}
			for _, id := range ids {
				if !want.has(id) {
					t.Fatalf("metadata fetch requested unrelated object %q", id)
				}
			}
		}
		return actualGit(ctx, stdin, append([]string{"--git-dir=" + f.w.GitDir, "--work-tree=" + seedRoot}, args...)...)
	}
	f.seed()
	if batches != 1 {
		t.Fatalf("seeding used %d metadata fetches, want one", batches)
	}
	f.w.Git = actualGit
	f.monitor()
	f.expectCleanStatusTrace()
	if _, err := f.w.Git(t.Context(), "", "--no-lazy-fetch", "cat-file", "-e", "HEAD:nested/file"); err == nil {
		t.Fatal("seeding fetched an unrelated file's blob")
	}
}

func TestSeedMatchesStockGitIgnoreHashes(t *testing.T) {
	for _, tc := range []struct{ name, autoCRLF, attributes string }{
		{"plain", "false", ""},
		{"text attribute", "false", "*.gitignore text=auto\n"},
		{"core input", "input", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, map[string]string{".gitattributes": tc.attributes, "dir/.gitignore": "*.ignored\n", "dir/file": "tracked"})
			f.run("config", "core.autocrlf", tc.autoCRLF)
			exclude := filepath.Join(filepath.Dir(f.w.Dir), "global-exclude")
			if err := os.WriteFile(exclude, []byte("*.private\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			f.run("config", "core.excludesFile", exclude)
			f.seed()
			f.monitor()
			f.expectCleanStatusTrace()
			f.write("dir/file.ignored", "ignored")
			f.write("dir/file.private", "excluded")
			f.write("dir/visible", "untracked")
			f.setChanges(Change{Path: "dir", Kind: 4}, Change{Path: "dir/file.ignored", Kind: 1}, Change{Path: "dir/file.private", Kind: 1}, Change{Path: "dir/visible", Kind: 1})
			f.prepare()
			if got := f.run("status", "--porcelain"); got != "?? dir/visible\n" {
				t.Fatalf("status with ignore patterns = %q", got)
			}
		})
	}
}

func TestRepairKeepsDescendantsCachedWithUnchangedRootIgnore(t *testing.T) {
	f := newFixture(t, map[string]string{
		".gitignore":     "*.ignored\n",
		".gitattributes": ".gitignore text=auto\n",
		"AGENTS.md":      "base\n",
		"one/sub/file":   "unmodified\n",
		"two/sub/file":   "unmodified\n",
	})
	f.seed()
	f.monitor()
	f.write("AGENTS.md", "edited\n")
	f.setChanges(Change{Path: "AGENTS.md", Kind: 1})
	f.run("-c", "core.fsmonitor=false", "add", "--", "AGENTS.md")
	tree := strings.TrimSpace(f.run("-c", "core.fsmonitor=false", "write-tree"))
	f.replaceIndex(tree)
	f.prepare()
	trace := filepath.Join(t.TempDir(), "git-trace")
	f.env = append(f.env, "GIT_TRACE2_PERF="+trace)
	if got := f.run("status", "--porcelain"); got != "M  AGENTS.md\n" {
		t.Fatalf("status after index replacement = %q", got)
	}
	data, err := os.ReadFile(trace)
	if err != nil || !bytes.Contains(data, []byte("opendir:1")) || !bytes.Contains(data, []byte("gitignore-invalidation:0")) {
		t.Fatalf("root edit invalidated the cached descendants of an unchanged ignore file: %v\n%s", err, data)
	}
}

func TestSeedInvalidatesUnrecognizedIgnoreFilter(t *testing.T) {
	f := newFixture(t, map[string]string{".gitattributes": "*.gitignore filter=custom\n", "dir/.gitignore": "scratch\n", "dir/file": "tracked"})
	f.seed()
	f.monitor()
	trace := filepath.Join(f.t.TempDir(), "git-trace")
	f.env = append(f.env, "GIT_TRACE2_PERF="+trace)
	if got := f.run("status", "--porcelain"); got != "" {
		t.Fatalf("status under an unrecognized ignore filter = %q", got)
	}
	data, err := os.ReadFile(trace)
	if err != nil || !bytes.Contains(data, []byte("opendir:2")) {
		t.Fatalf("Git did not rediscover both directories under the unrecognized ignore filter: %v\n%s", err, data)
	}
}

func TestSeedRejectsUnsupportedIndexAndQueryRejectsInvalidRecord(t *testing.T) {
	t.Run("compressed index", func(t *testing.T) {
		f := newFixture(t, map[string]string{"file": "contents"})
		f.run("update-index", "--index-version", "4")
		path := filepath.Join(f.w.GitDir, "index")
		initial, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := Seed(t.Context(), f.w); err == nil {
			t.Fatal("Seed accepted an unsupported compressed index")
		}
		got, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(got, initial) {
			t.Fatalf("Seed changed an unsupported index: %v", err)
		}
	})
	t.Run("invalid record", func(t *testing.T) {
		f := newFixture(t, map[string]string{"file": "contents"})
		f.seed()
		token := f.token()
		for _, change := range []Change{{Path: "../outside", Kind: 1}, {Path: "bad", Kind: 99}, {Path: "new", Kind: 7, Redirect: "/absolute"}} {
			f.setChanges(change)
			var output bytes.Buffer
			if err := Query(t.Context(), f.w, token, &output); err == nil || output.Len() != 0 {
				t.Fatalf("Query accepted invalid record %+v: %q, %v", change, &output, err)
			}
		}
	})
}

func TestSeedRespectsIndexLock(t *testing.T) {
	f := newFixture(t, map[string]string{"file": "contents"})
	lock := filepath.Join(f.w.GitDir, "index.lock")
	if err := os.WriteFile(lock, []byte("owned by Git"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Seed(t.Context(), f.w); err == nil {
		t.Fatal("Seed took another command's index lock")
	}
	if got, err := os.ReadFile(lock); err != nil || string(got) != "owned by Git" {
		t.Fatalf("index lock was changed: %q, %v", got, err)
	}
	if _, err := LoadBase(f.w.GitDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("failed seed published a base: %v", err)
	}
}
