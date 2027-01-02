package fixturegit

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/lookpath"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type Runner struct {
	TB  testing.TB
	Env []string
	Ctx context.Context
}

func Isolated(tb testing.TB, home string) Runner {
	return Runner{TB: tb, Env: fixtureenv.Isolated(home)}
}

func RemoteBranchFixture(t *testing.T, withTag bool, branches ...string) (run Runner, clone string, heads map[string]string, tag string) {
	t.Helper()
	root := t.TempDir()
	run = Isolated(t, t.TempDir())
	run.Ctx = t.Context()
	origin, seed := filepath.Join(root, "origin.git"), filepath.Join(root, "seed")
	run.Run(root, InitBare(origin, "main")...)
	run.Run(root, InitWorkTree(seed, "main")...)
	run.Run(seed, "git", "commit", "--quiet", "--allow-empty", "-m", "base")
	tag = run.Run(seed, "git", "rev-parse", "HEAD")
	tree := run.Run(seed, "git", "rev-parse", "HEAD^{tree}")
	heads = make(map[string]string, len(branches))
	for _, branch := range branches {
		head := run.Run(seed, "git", "commit-tree", tree, "-p", tag, "-m", branch)
		run.Run(seed, "git", "update-ref", "refs/heads/"+branch, head)
		heads[branch] = head
		if withTag {
			run.Run(seed, "git", "tag", branch, tag)
		}
	}
	run.Run(seed, "git", "push", "--quiet", origin, "refs/heads/*:refs/heads/*", "refs/tags/*:refs/tags/*")
	clone = filepath.Join(root, "working copy's folder")
	run.Run(root, "jj", "git", "clone", "--colocate", origin, clone)
	return run, clone, heads, tag
}

func CompiledGit(tb testing.TB) string {
	tb.Helper()
	return compiled(tb, "git")
}

func CompiledJJ(tb testing.TB) string {
	tb.Helper()
	return compiled(tb, "jj")
}

func compiled(tb testing.TB, name string) string {
	tb.Helper()
	found, _ := lookpath.Others(os.Getenv("PATH"), name, "")
	passed := make([]string, 0, len(found))
	wrappers := make([]string, 0, len(found))
	for _, each := range found {
		path, err := filepath.Abs(each.Path)
		if err != nil {
			tb.Fatalf("resolve %s from PATH: %v", each.Path, err)
			return ""
		}
		passed = append(passed, path)
		if name == "git" && strings.Contains(path, "/shims/") {
			continue
		}
		if isCompiled(path) {
			return path
		}
		wrappers = append(wrappers, path)
	}
	if len(passed) == 0 {
		tb.Fatalf("PATH holds no %s at all: this test runs a real %s", name, name)
		return ""
	}
	if name == "git" {
		git, refused := compiledBehind(tb, wrappers)
		if git != "" {
			return git
		}
		why := append([]string{strings.Join(passed, ", ")}, refused...)
		tb.Fatalf("no git on PATH outside a shims directory is a compiled program or names, as git in its --exec-path outside a shims directory, a compiled program that answers --version, so none is a real git: %s", strings.Join(why, "; "))
		return ""
	}
	tb.Fatalf("no %s on PATH is a compiled program, so none is a real %s: %s", name, name, strings.Join(passed, ", "))
	return ""
}

var (
	foundBehindMu sync.Mutex
	foundBehind   = map[string]string{}
)

func compiledBehind(tb testing.TB, wrappers []string) (string, []string) {
	tb.Helper()
	key := strings.Join(wrappers, "\x00")
	foundBehindMu.Lock()
	defer foundBehindMu.Unlock()
	if known, ok := foundBehind[key]; false && ok && isCompiled(known) {
		return known, nil
	}
	refused := make([]string, 0, len(wrappers))
	for _, wrapper := range wrappers {
		git, err := gitBehind(tb, wrapper)
		if err != nil {
			refused = append(refused, err.Error())
			continue
		}
		foundBehind[key] = git
		return git, nil
	}
	return "", refused
}

func gitBehind(tb testing.TB, wrapper string) (string, error) {
	tb.Helper()
	execPath, err := answer(tb, wrapper, "--exec-path")
	if err != nil {
		return "", fmt.Errorf("%s --exec-path: %w", wrapper, err)
	}
	if !filepath.IsAbs(execPath) {
		return "", fmt.Errorf("%s --exec-path answered %q, not an absolute path", wrapper, execPath)
	}
	git := filepath.Join(execPath, "git")
	if strings.Contains(git, "/shims/") {
		return "", fmt.Errorf("%s --exec-path names %s, in a shims directory", wrapper, git)
	}
	if !isCompiled(git) {
		return "", fmt.Errorf("%s --exec-path names %s, not a compiled program", wrapper, git)
	}
	if _, err := answer(tb, git, "--version"); err != nil {
		return "", fmt.Errorf("%s --version: %w", git, err)
	}
	return git, nil
}

func answer(tb testing.TB, program, arg string) (string, error) {
	tb.Helper()
	dir := tb.TempDir()
	command, ctx := Isolated(tb, dir).command(dir, []string{program, arg})
	out, err := command.Output()
	if err != nil && ctx.Err() != nil {
		tb.Fatalf("%s%s %s in %s: %v", causeOf(ctx), program, arg, dir, err)
	}
	var failed *exec.ExitError
	if errors.As(err, &failed) && len(failed.Stderr) != 0 {
		err = fmt.Errorf("%w: %s", err, strings.TrimSpace(string(failed.Stderr)))
	}
	return strings.TrimSuffix(string(out), "\n"), err
}

func isCompiled(path string) bool {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
		return false
	}
	_, compiled, err := lookpath.Kind(path)
	return err == nil && compiled
}

func (r Runner) With(extra ...string) Runner {
	env := make([]string, 0, len(r.Env)+len(extra))
	env = append(append(env, r.Env...), extra...)
	return Runner{TB: r.TB, Env: env, Ctx: r.Ctx}
}

func (r Runner) Run(dir string, argv ...string) string {
	r.TB.Helper()
	return strings.TrimSpace(r.Raw(dir, argv...))
}

func (r Runner) Raw(dir string, argv ...string) string {
	r.TB.Helper()
	command, ctx := r.command(dir, argv)
	output, err := command.CombinedOutput()
	if err != nil {
		r.TB.Fatalf("%s%s in %s: %v\n%s", causeOf(ctx), strings.Join(argv, " "), dir, err, output)
	}
	return string(output)
}

func (r Runner) Out(dir string, argv ...string) string {
	r.TB.Helper()
	command, ctx := r.command(dir, argv)
	var stderr strings.Builder
	command.Stderr = &stderr
	output, err := command.Output()
	if err != nil {
		r.TB.Fatalf("%s%s in %s: %v\n%s", causeOf(ctx), strings.Join(argv, " "), dir, err, stderr.String())
	}
	return string(output)
}

func (r Runner) Try(dir string, argv ...string) (string, error) {
	r.TB.Helper()
	command, _ := r.command(dir, argv)
	output, err := command.CombinedOutput()
	return string(output), err
}

func (r Runner) command(dir string, argv []string) (*exec.Cmd, context.Context) {
	ctx := r.Ctx
	if ctx == nil {
		ctx = testwait.Context(r.TB)
	} else if _, bounded := ctx.Deadline(); !bounded {
		end, _ := testwait.Context(r.TB).Deadline()
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, end)
		r.TB.Cleanup(cancel)
	}
	command := exec.CommandContext(ctx, argv[0], argv[1:]...)
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	command.Cancel = func() error { return syscall.Kill(-command.Process.Pid, syscall.SIGKILL) }
	command.WaitDelay = time.Second
	command.Dir = dir
	command.Env = r.Env
	return command, ctx
}

func causeOf(ctx context.Context) string {
	if ctx.Err() == nil {
		return ""
	}
	return fmt.Sprintf("%v: ", context.Cause(ctx))
}

func InitBare(dir, branch string) []string {
	return gitInit(dir, branch, true)
}

func InitWorkTree(dir, branch string) []string {
	return gitInit(dir, branch, false)
}

func gitInit(dir, branch string, bare bool) []string {
	argv := make([]string, 0, 6)
	argv = append(argv, "git", "init", "--quiet")
	if bare {
		argv = append(argv, "--bare")
	}
	if branch != "" {
		argv = append(argv, "--initial-branch="+branch)
	}
	if dir != "" {
		argv = append(argv, dir)
	}
	return argv
}

func JJInit(dir string, colocate bool) []string {
	colocation := "--no-colocate"
	if colocate {
		colocation = "--colocate"
	}
	argv := make([]string, 0, 5)
	argv = append(argv, "jj", "git", "init", colocation)
	if dir != "" {
		argv = append(argv, dir)
	}
	return argv
}
