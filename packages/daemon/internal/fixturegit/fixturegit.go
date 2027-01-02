package fixturegit

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/fixtureenv"
	"github.com/cybermonklabs/legion/packages/daemon/internal/lookpath"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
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
	for _, each := range found {
		if _, isCompiled, err := lookpath.Kind(each.Path); err == nil && isCompiled {
			return each.Path
		}
		passed = append(passed, each.Path)
	}
	if len(passed) == 0 {
		tb.Fatalf("PATH holds no %s at all: this test runs a real %s", name, name)
	}
	tb.Fatalf("no %s on PATH is a compiled program, so none is a real %s: %s", name, name, strings.Join(passed, ", "))
	return ""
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
