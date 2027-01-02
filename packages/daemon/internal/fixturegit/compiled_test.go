package fixturegit

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestMain(m *testing.M) {
	if filepath.Base(os.Args[0]) == "git" {
		if len(os.Args) != 2 || os.Args[1] != "--version" {
			os.Exit(2)
		}
		fmt.Println("git version stand-in")
		os.Exit(0)
	}
	fixtureenv.MustGuard()
	os.Exit(testwait.Run(m))
}

type compiledGitRig struct {
	t    *testing.T
	root string
	core string
	git  string
}

func newCompiledGitRig(t *testing.T) compiledGitRig {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	r := compiledGitRig{t: t, root: t.TempDir()}
	r.core = r.dir("git-core")
	r.git = filepath.Join(r.core, "git")
	if err := os.Symlink(self, r.git); err != nil {
		t.Fatal(err)
	}
	return r
}

func (r compiledGitRig) dir(name string) string {
	r.t.Helper()
	dir := filepath.Join(r.root, name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		r.t.Fatal(err)
	}
	return dir
}

func (r compiledGitRig) wrapper(name, execPath string) string {
	r.t.Helper()
	dir := r.dir(name)
	body := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"$*\" >> %s\n[ \"$1\" != --exec-path ] || { printf '%%s\\n' %s; exit 0; }\nexec %s \"$@\"\n", shellprefix.Literal(filepath.Join(dir, "calls")), shellprefix.Literal(execPath), shellprefix.Literal(r.git))
	if err := os.WriteFile(filepath.Join(dir, "git"), []byte(body), 0o700); err != nil {
		r.t.Fatal(err)
	}
	return dir
}

func (r compiledGitRig) calls(dir string) string {
	r.t.Helper()
	body, err := os.ReadFile(filepath.Join(dir, "calls"))
	if os.IsNotExist(err) {
		return ""
	}
	if err != nil {
		r.t.Fatal(err)
	}
	return string(body)
}

func (r compiledGitRig) alpineLike() (link, wrapper string) {
	r.t.Helper()
	wrapper = r.wrapper("alpine-bin", r.wrapper("alpine-exec", "/nowhere"))
	link = r.dir("fixtureenv-link")
	if err := os.Symlink(filepath.Join(wrapper, "git"), filepath.Join(link, "git")); err != nil {
		r.t.Fatal(err)
	}
	return link, wrapper
}

func (r compiledGitRig) unrunnable() string {
	r.t.Helper()
	dir := r.dir("musl-core")
	header := append([]byte("\x7fELF\x02\x01\x01\x00"), make([]byte, 56)...)
	if err := os.WriteFile(filepath.Join(dir, "git"), header, 0o700); err != nil {
		r.t.Fatal(err)
	}
	if !isCompiled(filepath.Join(dir, "git")) {
		r.t.Fatalf("the unrunnable stand-in %s/git is not a compiled program to lookpath.Kind", dir)
	}
	return dir
}

func (r compiledGitRig) path(dirs ...string) {
	r.t.Helper()
	r.t.Setenv("PATH", strings.Join(dirs, string(os.PathListSeparator)))
}

type fatalRecorder struct {
	*testing.T
	said string
}

func (f *fatalRecorder) Fatalf(format string, args ...any) {
	f.said = fmt.Sprintf(format, args...)
	panic(f)
}

func compiledGitOrRefusal(t *testing.T) (git, refusal string) {
	t.Helper()
	return refusalOf(&fatalRecorder{T: t})
}

func refusalOf(tb testing.TB) (git, refusal string) {
	defer func() {
		if caught := recover(); caught != nil {
			recorder, ok := caught.(*fatalRecorder)
			if !ok {
				panic(caught)
			}
			refusal = recorder.said
		}
	}()
	return CompiledGit(tb), ""
}

func TestCompiledGitFollowsAWrapperToTheCompiledGitItsExecPathNames(t *testing.T) {
	// Not parallel: t.Setenv changes PATH for the whole process.
	r := newCompiledGitRig(t)
	link, alpine := r.alpineLike()
	image := r.wrapper("image-bin", r.core)
	r.path(link, alpine, image)
	git, refusal := compiledGitOrRefusal(t)
	if git != r.git {
		t.Fatalf("CompiledGit with only wrappers on PATH, the last of which names %s in its --exec-path, chose %q (refusal %q), want %s", r.core, git, refusal, r.git)
	}
	if got := r.calls(image); got != "--exec-path\n" {
		t.Fatalf("CompiledGit ran the image's wrapper with %q, want one --exec-path", got)
	}
}

func TestCompiledGitTakesNoCompiledGitFromAShimsDirectory(t *testing.T) {
	// Not parallel: t.Setenv changes PATH for the whole process.
	r := newCompiledGitRig(t)
	shims := r.dir("shims")
	if err := os.Symlink(r.git, filepath.Join(shims, "git")); err != nil {
		t.Fatal(err)
	}
	shimmed := r.wrapper("shimmed-bin", shims)
	image := r.wrapper("image-bin", r.core)
	t.Chdir(r.root)
	r.path("shims", shimmed, image)
	git, refusal := compiledGitOrRefusal(t)
	if git != r.git {
		t.Fatalf("CompiledGit with a compiled git in the relative PATH entry shims, then a wrapper whose --exec-path names that directory, then one whose --exec-path names %s, chose %q (refusal %q), want %s", r.core, git, refusal, r.git)
	}
}

func TestCompiledGitReturnsAnAbsolutePathForRelativePATHEntries(t *testing.T) {
	// Not parallel: t.Chdir and t.Setenv change the whole process.
	r := newCompiledGitRig(t)
	image := r.wrapper("image-bin", r.core)
	t.Chdir(r.root)
	r.path("git-core")
	if git, refusal := compiledGitOrRefusal(t); git != r.git {
		t.Fatalf("CompiledGit with the relative PATH entry git-core chose %q (refusal %q), want the absolute %s", git, refusal, r.git)
	}
	r.path("image-bin")
	if git, refusal := compiledGitOrRefusal(t); git != r.git {
		t.Fatalf("CompiledGit with the relative PATH entry image-bin, a wrapper whose --exec-path names %s, chose %q (refusal %q), want %s", r.core, git, refusal, r.git)
	}
	if got := r.calls(image); got != "--exec-path\n" {
		t.Fatalf("CompiledGit ran the wrapper in the relative PATH entry image-bin with %q, want one --exec-path", got)
	}
}

func TestCompiledGitAsksAPATHsWrappersOnce(t *testing.T) {
	// Not parallel: t.Setenv changes PATH for the whole process.
	r := newCompiledGitRig(t)
	image := r.wrapper("image-bin", r.core)
	r.path(image)
	first, refusal := compiledGitOrRefusal(t)
	second, again := compiledGitOrRefusal(t)
	if first != r.git || second != r.git {
		t.Fatalf("two CompiledGit calls with one PATH chose %q (refusal %q) and %q (refusal %q), want %s both times", first, refusal, second, again, r.git)
	}
	if got := r.calls(image); got != "--exec-path\n" {
		t.Fatalf("two CompiledGit calls with one PATH ran the image's wrapper with %q, want one --exec-path", got)
	}
}

func TestCompiledGitAsksAgainOnceTheGitItFoundIsNoLongerCompiled(t *testing.T) {
	// Not parallel: t.Setenv changes PATH for the whole process.
	r := newCompiledGitRig(t)
	image := r.wrapper("image-bin", r.core)
	r.path(image)
	if git, refusal := compiledGitOrRefusal(t); git != r.git {
		t.Fatalf("CompiledGit chose %q (refusal %q), want %s", git, refusal, r.git)
	}
	if err := os.Remove(r.git); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(r.git, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	git, refusal := compiledGitOrRefusal(t)
	if git != "" || !strings.Contains(refusal, r.git+", not a compiled program") {
		t.Fatalf("CompiledGit after the git it found became a script chose %q, refusal %q, want a refusal that says %s is not a compiled program", git, refusal, r.git)
	}
	if got := r.calls(image); got != "--exec-path\n--exec-path\n" {
		t.Fatalf("CompiledGit ran the image's wrapper with %q, want --exec-path once for each call", got)
	}
}

func TestCompiledGitSkipsAnExecPathGitThatCannotRun(t *testing.T) {
	// Not parallel: t.Setenv changes PATH for the whole process.
	r := newCompiledGitRig(t)
	musl := r.wrapper("musl-bin", r.unrunnable())
	image := r.wrapper("image-bin", r.core)
	r.path(musl, image)
	git, refusal := compiledGitOrRefusal(t)
	if git != r.git {
		t.Fatalf("CompiledGit with a wrapper whose exec path holds an ELF git that cannot run, then one whose exec path holds %s, chose %q (refusal %q), want %s", r.git, git, refusal, r.git)
	}
	if got := r.calls(musl); got != "--exec-path\n" {
		t.Fatalf("CompiledGit ran the first wrapper with %q, want one --exec-path", got)
	}
}

func TestCompiledGitNeverReturnsARecordingWrapper(t *testing.T) {
	// Not parallel: t.Setenv changes PATH for the whole process.
	r := newCompiledGitRig(t)
	recording := r.wrapper("recording", filepath.Join(r.root, "recording"))
	image := r.wrapper("image-bin", r.core)
	r.path(recording, image)
	git, refusal := compiledGitOrRefusal(t)
	if git != r.git {
		t.Fatalf("CompiledGit with a recording wrapper that names its own directory in --exec-path ahead of the image's wrapper chose %q (refusal %q), want %s", git, refusal, r.git)
	}
	if got := r.calls(recording); got != "--exec-path\n" {
		t.Fatalf("CompiledGit ran the recording wrapper with %q, want one --exec-path", got)
	}
}

func TestCompiledGitRefusesWrappersWhoseExecPathsHoldNoCompiledGit(t *testing.T) {
	// Not parallel: t.Setenv changes PATH for the whole process.
	r := newCompiledGitRig(t)
	_, alpine := r.alpineLike()
	recording := r.wrapper("recording", filepath.Join(r.root, "recording"))
	broken := r.dir("broken")
	if err := os.WriteFile(filepath.Join(broken, "git"), []byte("#!/bin/sh\necho 'no musl loader here' >&2\nexit 2\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	r.path(recording, alpine, broken)
	git, refusal := compiledGitOrRefusal(t)
	named := filepath.Join(r.root, "alpine-exec", "git")
	if git != "" || !strings.Contains(refusal, filepath.Join(recording, "git")) || !strings.Contains(refusal, filepath.Join(alpine, "git")) || !strings.Contains(refusal, named+", not a compiled program") || !strings.Contains(refusal, "no musl loader here") {
		t.Fatalf("CompiledGit with only wrappers whose exec paths hold no compiled git, then one that fails, chose %q, refusal %q, want a refusal that names all three, says that %s, which the second names in its --exec-path, is not a compiled program, and quotes the third's standard error", git, refusal, named)
	}
}

func TestCompiledGitRunsNoWrapperWhenPATHHoldsACompiledGit(t *testing.T) {
	// Not parallel: t.Setenv changes PATH for the whole process.
	r := newCompiledGitRig(t)
	recording := r.wrapper("recording", r.core)
	r.path(recording, r.core)
	git, refusal := compiledGitOrRefusal(t)
	if git != r.git {
		t.Fatalf("CompiledGit chose %q (refusal %q), want the compiled %s on PATH", git, refusal, r.git)
	}
	if got := r.calls(recording); got != "" {
		t.Fatalf("CompiledGit ran the recording wrapper with %q, though PATH holds a compiled git", got)
	}
}

type endedRecorder struct {
	*fatalRecorder
}

func (endedRecorder) Deadline() (time.Time, bool) {
	return time.Now().Add(-time.Hour), true
}

func TestCompiledGitReportsAnEndedDeadlineRatherThanNoGit(t *testing.T) {
	// Not parallel: t.Setenv changes PATH for the whole process.
	r := newCompiledGitRig(t)
	image := r.wrapper("image-bin", r.core)
	r.path(image)
	_, refusal := refusalOf(endedRecorder{&fatalRecorder{T: t}})
	if !strings.Contains(refusal, context.DeadlineExceeded.Error()) || strings.Contains(refusal, "no git on PATH") {
		t.Fatalf("CompiledGit past its test's deadline said %q, want the deadline and no claim that PATH holds no real git", refusal)
	}
	if git, refusal := compiledGitOrRefusal(t); git != r.git {
		t.Fatalf("CompiledGit after a call that failed past its deadline chose %q (refusal %q), want %s", git, refusal, r.git)
	}
}
