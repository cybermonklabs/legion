package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

const serverPackage = "./internal/dispatch/app"

const recorderFile = "side_by_side_record_test.go"

const hooksTag = "-tags=testhooks"

func envoyDir(root string) string {
	return filepath.Join(root, "packages", "envoy")
}

func recorderDir(root string) (string, error) {
	var held []string
	for _, place := range []struct{ tree, fromEnvoy string }{{"packages/envoy/internal/dispatch", "internal/dispatch"}, {"dispatch/internal", "../../dispatch/internal"}} {
		for _, folder := range []string{"/api/", "/api/tests/*/"} {
			found, err := fs.Glob(os.DirFS(root), place.tree+folder+recorderFile)
			if err != nil {
				return "", fmt.Errorf("find the recorder at %s: %w", root, err)
			}
			for _, file := range found {
				held = append(held, place.fromEnvoy+strings.TrimPrefix(file, place.tree))
			}
		}
	}
	if len(held) != 1 {
		return "", fmt.Errorf("the checkout at %s holds %d files %s in the API's test packages, want one: %q", root, len(held), recorderFile, held)
	}
	return path.Dir(held[0]), nil
}

func buildServer(ctx context.Context, root, recorder, binary, overlay string, log io.Writer) error {
	build := exec.CommandContext(ctx, "go", buildArgs(recorder, binary, overlay)...)
	build.Dir = envoyDir(root)
	build.Stdout, build.Stderr = log, log
	if err := build.Run(); err != nil {
		return fmt.Errorf("build the server at %s: %w", root, err)
	}
	return nil
}

func buildArgs(recorder, binary, overlay string) []string {
	args := []string{"test", hooksTag, "-c", "-o", binary}
	if overlay != "" {
		args = append(args, "-overlay", overlay)
	}
	return append(args, "./"+recorder)
}

func checkout(ctx context.Context, root string) (commit, tree string, err error) {
	read := func(name string) (string, error) {
		out, err := exec.CommandContext(ctx, "git", "-C", root, "rev-parse", name).Output()
		if err != nil {
			return "", fmt.Errorf("read %s of %s: %w", name, root, err)
		}
		return strings.TrimSpace(string(out)), nil
	}
	changed, err := exec.CommandContext(ctx, "git", "-C", root, "status", "--porcelain").Output()
	if err != nil {
		return "", "", fmt.Errorf("read the changes of %s: %w", root, err)
	}
	if len(changed) > 0 {
		return "", "", fmt.Errorf("the checkout at %s holds changes that are in no commit, and the report would name its commit: %s", root, strings.TrimSpace(string(changed)))
	}
	if commit, err = read("HEAD"); err != nil {
		return "", "", err
	}
	tree, err = read("HEAD^{tree}")
	return commit, tree, err
}

type process struct {
	name  string
	cmd   *exec.Cmd
	stdin io.WriteCloser
	ended chan struct{}
	err   error
	log   string
}

const testDeadline = "12h"

const stacksBound = 30 * time.Second

func startTest(name, binary, dir, test, flagName, flagValue, log string, env []string) (*process, error) {
	return startProcess(name, binary, dir, log, env, "-test.run", "^"+test+"$", "-test.v", "-test.count=1", "-test.timeout="+testDeadline,
		"-"+flagName+"="+flagValue)
}

func startProcess(name, binary, dir, log string, env []string, args ...string) (*process, error) {
	file, err := os.Create(log)
	if err != nil {
		return nil, fmt.Errorf("create the log of %s: %w", name, err)
	}
	cmd := exec.Command(binary, args...)
	cmd.Dir, cmd.Env, cmd.Stdout, cmd.Stderr = dir, env, file, file
	stdin, err := cmd.StdinPipe()
	if err != nil {
		file.Close()
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		file.Close()
		return nil, fmt.Errorf("start %s: %w", name, err)
	}
	started := &process{name: name, cmd: cmd, stdin: stdin, ended: make(chan struct{}), log: log}
	go func() {
		started.err = cmd.Wait()
		file.Close()
		close(started.ended)
	}()
	return started, nil
}

func (p *process) waitFile(ctx context.Context, path string, bound time.Duration) error {
	deadline := time.Now().Add(bound)
	for {
		if _, err := os.Stat(path); err == nil {
			return nil
		}
		select {
		case <-p.ended:
			return fmt.Errorf("%s ended (%v) before it wrote %s; its log is %s", p.name, p.err, path, p.log)
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%s wrote no %s within %s; its log is %s", p.name, path, bound, p.log)
		}
	}
}

func (p *process) stop(bound time.Duration) error {
	_ = p.stdin.Close()
	select {
	case <-p.ended:
	case <-time.After(bound):
		_ = p.cmd.Process.Signal(syscall.SIGQUIT)
		select {
		case <-p.ended:
		case <-time.After(stacksBound):
			_ = p.cmd.Process.Kill()
			<-p.ended
		}
		return fmt.Errorf("%s did not end within %s of its standard input's close; its log is %s", p.name, bound, p.log)
	}
	var exit *exec.ExitError
	if errors.As(p.err, &exit) {
		return fmt.Errorf("%s ended %v; its log is %s", p.name, p.err, p.log)
	}
	return p.err
}

func (p *process) running() bool {
	select {
	case <-p.ended:
		return false
	default:
		return true
	}
}
