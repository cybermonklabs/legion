package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

const apiDir = "packages/envoy/internal/dispatch/api"

type gitRepo struct {
	root   string
	gitDir string
	jj     bool
}

func (g gitRepo) command(args ...string) *exec.Cmd {
	if g.gitDir != "" {
		args = append([]string{"--git-dir", g.gitDir}, args...)
	}
	command := exec.Command("git", args...)
	command.Dir = g.root
	return command
}

func (g gitRepo) run(args ...string) ([]byte, error) {
	command := g.command(args...)
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	if err := command.Run(); err != nil {
		return nil, fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return stdout.Bytes(), nil
}

func (g gitRepo) line(args ...string) (string, error) {
	output, err := g.run(args...)
	return strings.TrimSpace(string(output)), err
}

func (g gitRepo) holdsCommit(rev string) (bool, error) {
	_, err := g.run("rev-parse", "--verify", "-q", rev+"^{commit}")
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return false, nil
	}
	return err == nil, err
}

func findRepo(dir string) (gitRepo, error) {
	if root, err := jjLine(dir, "root"); err == nil && root != "" {
		gitDir, err := jjLine(root, "git", "root")
		if err != nil {
			return gitRepo{}, fmt.Errorf("%s is a jj workspace whose git store jj does not name: %w", root, err)
		}
		return gitRepo{root: root, gitDir: gitDir, jj: true}, nil
	}
	command := exec.Command("git", "rev-parse", "--show-toplevel")
	command.Dir = dir
	output, err := command.Output()
	if err != nil {
		return gitRepo{}, fmt.Errorf("%s is in no git checkout or jj workspace: %w", dir, err)
	}
	return gitRepo{root: strings.TrimSpace(string(output))}, nil
}

type gitTree struct {
	repo gitRepo
	rev  string
}

func (t gitTree) read(name string) ([]byte, error) {
	content, err := t.repo.run("show", t.rev+":"+path.Join(apiDir, name))
	if err != nil && strings.Contains(err.Error(), "does not exist in") || err != nil && strings.Contains(err.Error(), "exists on disk, but not in") {
		return nil, fmt.Errorf("%s at %s: %w", name, t.rev, os.ErrNotExist)
	}
	return content, err
}

func (t gitTree) filesNaming(word string) ([]string, error) {
	command := t.repo.command("grep", "-l", "-w", "-F", "-e", word, t.rev, "--", apiDir+"/")
	output, err := command.Output()
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 && len(output) == 0 {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("git grep %s at %s: %w", word, t.rev, err)
	}
	var names []string
	for line := range strings.Lines(string(output)) {
		_, file, _ := strings.Cut(strings.TrimSpace(line), ":")
		if path.Dir(file) == apiDir && strings.HasSuffix(file, ".go") {
			names = append(names, path.Base(file))
		}
	}
	return names, nil
}

type dirTree string

func (d dirTree) read(name string) ([]byte, error) {
	return os.ReadFile(filepath.Join(string(d), name))
}

func (d dirTree) filesNaming(word string) ([]string, error) {
	entries, err := os.ReadDir(string(d))
	if err != nil {
		return nil, err
	}
	var names []string
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") {
			continue
		}
		content, err := os.ReadFile(filepath.Join(string(d), entry.Name()))
		if err != nil {
			return nil, err
		}
		if bytes.Contains(content, []byte(word)) {
			names = append(names, entry.Name())
		}
	}
	return names, nil
}

func (g gitRepo) mergeFile(ours, base, theirs []byte, labels [3]string) ([]byte, bool, error) {
	dir, err := os.MkdirTemp("", "dispatch-route-adopt-")
	if err != nil {
		return nil, false, err
	}
	defer os.RemoveAll(dir)
	paths := make([]string, 3)
	for index, content := range [][]byte{ours, base, theirs} {
		paths[index] = filepath.Join(dir, fmt.Sprint(index))
		if err := os.WriteFile(paths[index], content, 0o644); err != nil {
			return nil, false, err
		}
	}
	command := exec.Command("git", "merge-file", "-p",
		"-L", labels[0], "-L", labels[1], "-L", labels[2], paths[0], paths[1], paths[2])
	command.Dir = g.root
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	err = command.Run()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return stdout.Bytes(), false, nil
	case errors.As(err, &exit) && exit.ExitCode() > 0 && exit.ExitCode() < 127:
		return stdout.Bytes(), true, nil
	}
	return nil, false, fmt.Errorf("git merge-file: %w: %s", err, strings.TrimSpace(stderr.String()))
}

func (g gitRepo) unmerged() ([]string, error) {
	var output []byte
	var err error
	if g.jj {
		var text string
		text, err = jjOutput(g.root, "file", "list", "-r", "@", "-T", `if(conflict, path ++ "\n")`)
		output = []byte(text)
	} else {
		output, err = g.run("diff", "--name-only", "--diff-filter=U")
	}
	if err != nil {
		return nil, err
	}
	var paths []string
	for line := range strings.Lines(string(output)) {
		if line = strings.TrimSpace(line); line != "" {
			paths = append(paths, line)
		}
	}
	slices.Sort(paths)
	return slices.Compact(paths), nil
}
