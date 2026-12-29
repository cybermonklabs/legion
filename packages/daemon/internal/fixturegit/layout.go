package fixturegit

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/programfile"

	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

type GitPath struct {
	Name   string
	Dir    bool
	Source string
}

const (
	looseObjects = "objects/[0-9a-f][0-9a-f]"
	looseObject  = looseObjects + "/[0-9a-f]{38}"
	packIndex    = "objects/pack/pack-[0-9a-f]{40}.idx"
)

var GitLayout = []GitPath{
	{".", true, "the git directory itself, which every operation opens first"},
	{"objects", true, "gitrepository-layout: objects"},
	{looseObjects, true, "gitrepository-layout: objects/[0-9a-f][0-9a-f]"},
	{looseObject, false, "gitrepository-layout: objects/[0-9a-f][0-9a-f], the file of a loose object there"},
	{"objects/pack", true, "gitrepository-layout: objects/pack"},
	{packIndex, false, "gitrepository-layout: objects/pack, the index file of a pack there"},
	{"objects/pack/multi-pack-index", false, "gitrepository-layout: objects/pack, the index file over the packs there"},
	{"objects/info", true, "gitrepository-layout: objects/info"},
	{"objects/info/packs", false, "gitrepository-layout: objects/info/packs"},
	{"objects/info/alternates", false, "gitrepository-layout: objects/info/alternates"},
	{"objects/info/http-alternates", false, "gitrepository-layout: objects/info/http-alternates"},
	{"refs", true, "gitrepository-layout: refs"},
	{"refs/heads", true, "gitrepository-layout: refs/heads/`name`"},
	{"refs/heads/main", false, "gitrepository-layout: refs/heads/`name`"},
	{"refs/tags", true, "gitrepository-layout: refs/tags/`name`"},
	{"refs/remotes", true, "gitrepository-layout: refs/remotes/`name`"},
	{"refs/replace", true, "gitrepository-layout: refs/replace/`<obj-sha1>`"},
	{"packed-refs", false, "gitrepository-layout: packed-refs"},
	{"HEAD", false, "gitrepository-layout: HEAD"},
	{"config", false, "gitrepository-layout: config"},
	{"config.worktree", false, "gitrepository-layout: config.worktree"},
	{"branches", true, "gitrepository-layout: branches"},
	{"hooks", true, "gitrepository-layout: hooks"},
	{"common", true, "gitrepository-layout: common"},
	{"index", false, "gitrepository-layout: index"},
	{"sharedindex.0000000000000000000000000000000000000000", false, "gitrepository-layout: sharedindex.<SHA-1>"},
	{"info", true, "gitrepository-layout: info"},
	{"info/refs", false, "gitrepository-layout: info/refs"},
	{"info/grafts", false, "gitrepository-layout: info/grafts"},
	{"info/exclude", false, "gitrepository-layout: info/exclude"},
	{"info/attributes", false, "gitrepository-layout: info/attributes"},
	{"info/sparse-checkout", false, "gitrepository-layout: info/sparse-checkout"},
	{"remotes", true, "gitrepository-layout: remotes"},
	{"logs", true, "gitrepository-layout: logs"},
	{"logs/refs", true, "gitrepository-layout: logs/refs/heads/`name`"},
	{"logs/refs/heads", true, "gitrepository-layout: logs/refs/heads/`name`"},
	{"logs/refs/heads/main", false, "gitrepository-layout: logs/refs/heads/`name`"},
	{"logs/refs/tags", true, "gitrepository-layout: logs/refs/tags/`name`"},
	{"shallow", false, "gitrepository-layout: shallow"},
	{"commondir", false, "gitrepository-layout: commondir"},
	{"modules", true, "gitrepository-layout: modules"},
	{"worktrees", true, "gitrepository-layout: worktrees"},
	{"worktrees/w", true, "gitrepository-layout: worktrees/<id>/gitdir"},
	{"worktrees/w/gitdir", false, "gitrepository-layout: worktrees/<id>/gitdir"},
	{"worktrees/w/locked", false, "gitrepository-layout: worktrees/<id>/locked"},
	{"worktrees/w/config.worktree", false, "gitrepository-layout: worktrees/<id>/config.worktree"},
	{"reftable", true, "extensions.refStorage = reftable, under which git keeps the refs here"},
	{"refs/jj", true, "the pack's --include refs/jj/*, the dot-file's write and PackLeftoversOf's walk"},
	{"refs/jj/keep", true, "the directory under refs/jj jj writes its keep refs to, and the dot-file's"},
	{"refs/jj/keep/.keep", false, "the dot-file's write (KeepPackDirectories)"},
	{"refs/jj/keep/k0", false, "a loose keep ref, which the pack reads, packs and prunes"},
	{"refs/jj/keep/x.lock", false, "a lock under refs/jj, which GitLocksOf, PackLeftoversOf and removeLocksUnder answer"},
	{"packed-refs.new", false, "the top-level file GitLocksOf, PackLeftoversOf and removeLocksUnder answer"},
	{"packed-refs.lock", false, "the top-level lock PackLeftoversOf and every walk of *.lock answer"},
	{"objects/pack/tmp_pack_x", false, "a partial pack, which RemoveStaleCacheLocks removes"},
}

func (p GitPath) Label() string {
	if p.Name == "." {
		return "the git directory"
	}
	return p.Name
}

type Objects struct {
	Loose, Pack string
}

func (p GitPath) In(gitDir string, objects Objects) string {
	name := p.Name
	switch name {
	case looseObjects:
		name = "objects/" + objects.Loose[:2]
	case looseObject:
		name = "objects/" + objects.Loose[:2] + "/" + objects.Loose[2:]
	case packIndex:
		name = "objects/pack/pack-" + objects.Pack + ".idx"
	}
	return filepath.Join(gitDir, filepath.FromSlash(name))
}

func SplitObjects(run Runner, gitDir, base string) Objects {
	run.TB.Helper()
	git := func(args ...string) string {
		return run.Run(gitDir, append([]string{"git", "--git-dir=" + gitDir}, args...)...)
	}
	git("repack", "-a", "-d", "-n", "-q")
	git("multi-pack-index", "write", "--no-progress")
	objects := Objects{Loose: git("-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit-tree", "-p", base, "-m", "loose", base+"^{tree}")}
	pack := filepath.Join(gitDir, "objects", "pack")
	entries, _ := os.ReadDir(pack)
	var indexes []string
	for _, entry := range entries {
		if name := entry.Name(); strings.HasPrefix(name, "pack-") && strings.HasSuffix(name, ".idx") {
			indexes = append(indexes, filepath.Join(pack, name))
		}
	}
	if len(indexes) != 1 {
		run.TB.Fatalf("%s holds the pack indexes %q after git repack -a -d, want one", gitDir, indexes)
	}
	objects.Pack = strings.TrimSuffix(strings.TrimPrefix(filepath.Base(indexes[0]), "pack-"), ".idx")
	for _, name := range []string{looseObject, "objects/pack/multi-pack-index"} {
		if info, err := os.Lstat(GitPath{Name: name}.In(gitDir, objects)); err != nil || !info.Mode().IsRegular() {
			run.TB.Fatalf("%s holds no regular %s after the split (%v)", gitDir, name, err)
		}
	}
	return objects
}

type Redirect int

const (
	LinkToDirectory Redirect = iota + 1
	LinkToFile
	FIFOInPlace
	CommonDirFile
	RefTableConfig
	IncludeFIFO
	AlternateAlternatesFIFO
	AlternateMultiPackIndexFIFO
	PackedRefsLockHeld
	RefLockHeld
)

func (r Redirect) String() string {
	switch r {
	case LinkToDirectory:
		return "a symlink to a directory outside"
	case LinkToFile:
		return "a symlink to a file outside"
	case FIFOInPlace:
		return "a fifo in its place"
	case CommonDirFile:
		return "a commondir file naming a directory outside"
	case RefTableConfig:
		return "a configuration naming the reftable store, reftable a symlink to a directory outside"
	case IncludeFIFO:
		return "a configuration whose include.path names a fifo outside"
	case AlternateAlternatesFIFO:
		return "a regular file naming an object directory outside whose info/alternates is a fifo"
	case AlternateMultiPackIndexFIFO:
		return "a regular file naming an object directory outside whose pack/multi-pack-index is a fifo"
	case PackedRefsLockHeld:
		return "its lock held open by a process, under core.packedRefsTimeout = -1"
	case RefLockHeld:
		return "its lock held open by a process, under core.filesRefLockTimeout = -1"
	}
	return fmt.Sprintf("redirect %d", int(r))
}

func (p GitPath) Redirects() []Redirect {
	switch {
	case p.Name == "commondir":
		return []Redirect{LinkToFile, FIFOInPlace, CommonDirFile}
	case p.Name == "reftable":
		return []Redirect{LinkToDirectory, RefTableConfig}
	case p.Name == "config":
		return []Redirect{LinkToFile, FIFOInPlace, IncludeFIFO}
	case p.Name == "objects/info/alternates":
		return []Redirect{LinkToFile, FIFOInPlace, AlternateAlternatesFIFO, AlternateMultiPackIndexFIFO}
	case p.Name == "packed-refs":
		return []Redirect{LinkToFile, FIFOInPlace, PackedRefsLockHeld}
	case p.Name == "refs/jj/keep/k0":
		return []Redirect{LinkToFile, FIFOInPlace, RefLockHeld}
	case p.Dir:
		return []Redirect{LinkToDirectory}
	}
	return []Redirect{LinkToFile, FIFOInPlace}
}

type Outside struct {
	Objects
	Tables string
	Dir    string
}

type Planted struct {
	Path, Named, FIFO, Outside string
}

const refTableConfig = "[core]\n\trepositoryformatversion = 1\n[extensions]\n\trefstorage = reftable\n"

const worktreeConfig = "[core]\n\trepositoryformatversion = 1\n[extensions]\n\tworktreeConfig = true\n"

func (p GitPath) Configure(tb testing.TB, gitDir string) {
	tb.Helper()
	if p.Name == "config.worktree" {
		appendConfig(tb, gitDir, worktreeConfig)
	}
}

var lockTimeouts = map[Redirect]string{PackedRefsLockHeld: "packedRefsTimeout", RefLockHeld: "filesRefLockTimeout"}

func (o Outside) Plant(tb testing.TB, gitDir string, p GitPath, r Redirect) Planted {
	tb.Helper()
	path := p.In(gitDir, o.Objects)
	dir := o.Dir
	if dir == "" {
		dir = tb.TempDir()
	}
	planted := Planted{Path: path, Named: path, FIFO: path, Outside: filepath.Join(dir, "outside")}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		tb.Fatal(err)
	}
	_, err := os.Lstat(path)
	there := err == nil
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		tb.Fatal(err)
	}
	target := filepath.Join(planted.Outside, "target")
	switch r {
	case LinkToDirectory:
		if there {
			rename(tb, path, planted.Outside)
		} else {
			mkdir(tb, planted.Outside)
		}
		o.decoys(tb, planted.Outside)
		symlink(tb, planted.Outside, path)
	case LinkToFile:
		mkdir(tb, planted.Outside)
		if there {
			rename(tb, path, target)
		} else {
			writeFile(tb, target, o.Loose+"\n")
		}
		o.decoys(tb, planted.Outside)
		symlink(tb, target, path)
	case FIFOInPlace:
		mkdir(tb, planted.Outside)
		if there {
			rename(tb, path, target)
		}
		o.decoys(tb, planted.Outside)
		mkfifo(tb, path)
	case CommonDirFile:
		if there {
			tb.Fatalf("the repository already holds %s, which git writes only in a worktree's git directory", path)
		}
		common := filepath.Join(planted.Outside, "common")
		CopyTree(tb, gitDir, common)
		o.decoys(tb, planted.Outside)
		writeFile(tb, path, common+"\n")
	case RefTableConfig:
		if there {
			tb.Fatalf("the repository already holds %s, which a files repository has none of", path)
		}
		mkdir(tb, planted.Outside)
		entries, err := os.ReadDir(o.Tables)
		if err != nil {
			tb.Fatal(err)
		}
		for _, entry := range entries {
			copyFile(tb, filepath.Join(o.Tables, entry.Name()), filepath.Join(planted.Outside, entry.Name()))
		}
		o.decoys(tb, planted.Outside)
		symlink(tb, planted.Outside, path)
		planted.Named = filepath.Join(gitDir, "config")
		appendConfig(tb, gitDir, refTableConfig)
	case IncludeFIFO:
		mkdir(tb, planted.Outside)
		o.decoys(tb, planted.Outside)
		planted.FIFO = filepath.Join(planted.Outside, "included")
		mkfifo(tb, planted.FIFO)
		appendConfig(tb, gitDir, "[include]\n\tpath = "+configValue(tb, planted.FIFO)+"\n")
	case AlternateAlternatesFIFO, AlternateMultiPackIndexFIFO:
		if there {
			tb.Fatalf("the repository already holds %s, which a repository git made has none of", path)
		}
		objects := filepath.Join(planted.Outside, "objects")
		CopyTree(tb, filepath.Join(gitDir, "objects"), objects)
		planted.FIFO = filepath.Join(objects, "info", "alternates")
		if r == AlternateMultiPackIndexFIFO {
			planted.FIFO = filepath.Join(objects, "pack", "multi-pack-index")
		}
		if err := os.Remove(planted.FIFO); err != nil && !errors.Is(err, fs.ErrNotExist) {
			tb.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(planted.FIFO), 0o755); err != nil {
			tb.Fatal(err)
		}
		mkfifo(tb, planted.FIFO)
		o.decoys(tb, planted.Outside)
		writeFile(tb, path, objects+"\n")
	case PackedRefsLockHeld, RefLockHeld:
		mkdir(tb, planted.Outside)
		o.decoys(tb, planted.Outside)
		planted.Path = path + ".lock"
		planted.Named, planted.FIFO = planted.Path, planted.Path
		hold(tb, planted.Path)
		appendConfig(tb, gitDir, "[core]\n\t"+lockTimeouts[r]+" = -1\n")
	default:
		tb.Fatalf("no redirect %d", int(r))
	}
	p.Configure(tb, gitDir)
	return planted
}

func appendConfig(tb testing.TB, gitDir, lines string) {
	tb.Helper()
	config, err := os.OpenFile(filepath.Join(gitDir, "config"), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o644)
	if err != nil {
		tb.Fatal(err)
	}
	_, err = io.WriteString(config, lines)
	if closed := config.Close(); err == nil {
		err = closed
	}
	if err != nil {
		tb.Fatal(err)
	}
}

func configValue(tb testing.TB, value string) string {
	tb.Helper()
	if strings.ContainsAny(value, "\"\\\n") {
		tb.Fatalf("the configuration value %q holds a quote, a backslash or a newline", value)
	}
	return `"` + value + `"`
}

func hold(tb testing.TB, path string) {
	tb.Helper()
	file, err := os.OpenFile(path, os.O_RDONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() { _ = file.Close() })
}

func (o Outside) decoys(tb testing.TB, dir string) {
	tb.Helper()
	files := map[string]string{}
	for _, sub := range []string{"", "jj", "keep", "jj/keep", "refs/jj/keep"} {
		for name, content := range map[string]string{
			"packed-refs.new":  "new\n",
			"packed-refs.lock": "lock\n",
			"x.lock":           "x\n",
			"ref1":             o.Loose + "\n",
			"ref2":             o.Loose + "\n",
		} {
			files[filepath.Join(sub, name)] = content
		}
	}
	for _, sub := range []string{"", "pack", "objects/pack"} {
		files[filepath.Join(sub, "tmp_pack_x")] = "partial\n"
	}
	for name, content := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			tb.Fatal(err)
		}
		file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if err != nil {
			tb.Fatal(err)
		}
		_, err = io.WriteString(file, content)
		if closed := file.Close(); err == nil {
			err = closed
		}
		if err != nil {
			tb.Fatal(err)
		}
	}
}

func ReftableTables(tb testing.TB) string {
	tb.Helper()
	dir := filepath.Join(tb.TempDir(), "reftable-repository")
	run := Isolated(tb, tb.TempDir()).With("GIT_TEST_REFTABLE_AUTOCOMPACTION=false")
	run.Run(filepath.Dir(dir), append(InitWorkTree("", "main"), "--ref-format=reftable", dir)...)
	run.Run(dir, "git", "-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "--quiet", "--allow-empty", "-m", "base")
	for _, name := range []string{"a", "b", "c"} {
		run.Run(dir, "git", "update-ref", "refs/jj/keep/"+name, "HEAD")
	}
	return filepath.Join(dir, ".git", "reftable")
}

func CopyTree(tb testing.TB, from, to string) {
	tb.Helper()
	err := filepath.WalkDir(from, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		relative, err := filepath.Rel(from, path)
		if err != nil {
			return err
		}
		dest := filepath.Join(to, relative)
		switch kind := entry.Type(); {
		case kind.IsDir():
			return os.MkdirAll(dest, 0o755)
		case kind&fs.ModeSymlink != 0:
			named, err := os.Readlink(path)
			if err != nil {
				return err
			}
			return os.Symlink(named, dest)
		case kind.IsRegular():
			copyFile(tb, path, dest)
			return nil
		default:
			return fmt.Errorf("%s is a %v, which CopyTree does not copy", path, kind)
		}
	})
	if err != nil {
		tb.Fatal(err)
	}
}

func copyFile(tb testing.TB, from, to string) {
	tb.Helper()
	info, err := os.Lstat(from)
	if err != nil {
		tb.Fatal(err)
	}
	content, err := os.ReadFile(from)
	if err != nil {
		tb.Fatal(err)
	}
	if err := programfile.Write(to, os.O_EXCL, info.Mode().Perm(), bytes.NewReader(content)); err != nil {
		tb.Fatal(err)
	}
}

type Entry struct {
	Kind    fs.FileMode
	Content string
}

func (e Entry) String() string {
	switch {
	case e.Kind.IsDir():
		return "a directory"
	case e.Kind&fs.ModeSymlink != 0:
		return fmt.Sprintf("a symlink to %q", e.Content)
	case e.Kind.IsRegular():
		return fmt.Sprintf("a file holding %q", e.Content)
	}
	return fmt.Sprintf("an entry of kind %v", e.Kind)
}

func Snapshot(tb testing.TB, dir string) map[string]Entry {
	tb.Helper()
	entries := map[string]Entry{}
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		switch {
		case err != nil && path == dir && errors.Is(err, fs.ErrNotExist):
			return nil
		case err != nil:
			return err
		}
		relative, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		read := Entry{Kind: entry.Type()}
		switch {
		case read.Kind&fs.ModeSymlink != 0:
			read.Content, err = os.Readlink(path)
		case read.Kind.IsRegular():
			var content []byte
			content, err = os.ReadFile(path)
			read.Content = string(content)
		}
		entries[filepath.ToSlash(relative)] = read
		return err
	})
	if err != nil {
		tb.Fatal(err)
	}
	return entries
}

func Changes(dir string, before, after map[string]Entry) []string {
	var changes []string
	for _, name := range slices.Sorted(maps.Keys(before)) {
		was := before[name]
		now, ok := after[name]
		switch {
		case !ok:
			changes = append(changes, fmt.Sprintf("removed %s, %s", filepath.Join(dir, name), was))
		case now != was:
			changes = append(changes, fmt.Sprintf("changed %s from %s to %s", filepath.Join(dir, name), was, now))
		}
	}
	for _, name := range slices.Sorted(maps.Keys(after)) {
		if _, ok := before[name]; !ok {
			changes = append(changes, fmt.Sprintf("created %s, %s", filepath.Join(dir, name), after[name]))
		}
	}
	return changes
}

func RequireUnchanged(tb testing.TB, what, dir string, before map[string]Entry) {
	tb.Helper()
	for _, change := range Changes(dir, before, Snapshot(tb, dir)) {
		tb.Errorf("%s %s, outside the repository", what, change)
	}
}

const OperationBound = 10 * time.Second

func ReturnsWithin(t *testing.T, fifo, what string, call func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { defer close(done); call() }()
	timer := time.NewTimer(OperationBound)
	defer timer.Stop()
	select {
	case <-done:
		return
	case <-timer.C:
	}
	go giveBothEndsUntil(fifo, done)
	testwait.Receive(t, what+" once the fifo "+fifo+" had had both ends", done)
	t.Fatalf("%s did not return within %s: it waited on %s", what, OperationBound, fifo)
}

func Returns(t *testing.T, fifo, what string, stop, call func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { defer close(done); call() }()
	t.Cleanup(func() {
		select {
		case <-done:
			return
		default:
		}
		stop()
		go giveBothEndsUntil(fifo, done)
		bound := testwait.Bounded(t, testwait.DefaultSpan, 10*time.Second)
		select {
		case <-done:
		case <-time.After(bound):
			t.Errorf("after the wait for %s gave up, the call still ran %s after its stop, with its bound ended and the fifo %q given both ends", what, bound, fifo)
		}
	})
	testwait.Receive(t, what, done)
}

func giveBothEndsUntil(fifo string, done <-chan struct{}) {
	for {
		giveBothEnds(fifo)
		select {
		case <-done:
			return
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func giveBothEnds(path string) {
	if info, err := os.Lstat(path); err != nil || info.Mode()&fs.ModeNamedPipe == 0 {
		return
	}
	if ends, err := os.OpenFile(path, os.O_RDWR|syscall.O_NONBLOCK, 0); err == nil {
		_ = ends.Close()
	}
}

func rename(tb testing.TB, from, to string) {
	tb.Helper()
	if err := os.Rename(from, to); err != nil {
		tb.Fatal(err)
	}
}

func mkdir(tb testing.TB, dir string) {
	tb.Helper()
	if err := os.Mkdir(dir, 0o755); err != nil {
		tb.Fatal(err)
	}
}

func mkfifo(tb testing.TB, path string) {
	tb.Helper()
	if err := syscall.Mkfifo(path, 0o644); err != nil {
		tb.Fatal(err)
	}
}

func symlink(tb testing.TB, named, link string) {
	tb.Helper()
	if err := os.Symlink(named, link); err != nil {
		tb.Fatal(err)
	}
}

func writeFile(tb testing.TB, path, content string) {
	tb.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		tb.Fatal(err)
	}
}
