package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) != 5 && len(args) != 9 {
		return errors.New("expected a Go SDK command or a coverage test binary specification")
	}
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	goBin, goroot, output := filepath.Join(cwd, args[1]), filepath.Join(cwd, args[2]), filepath.Join(cwd, args[3])
	work, err := os.MkdirTemp("", "bazel-go-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(work)
	dir, home, workspace, flags, proxy := work, work, "off", "", "off"
	var command []string
	switch {
	case args[0] == "sdk" && len(args) == 5:
		command = []string{"build", "-trimpath", "-o", output, args[4]}
	case args[0] == "coverage" && len(args) == 9:
		tree := filepath.Join(work, "src")
		if err := copyInputs(tree, args[7], false); err != nil {
			return err
		}
		if err := copyInputs(tree, args[8], true); err != nil {
			return err
		}
		dir, home = filepath.Join(tree, args[5]), filepath.Join(work, "home")
		if err := os.Mkdir(home, 0700); err != nil {
			return err
		}
		workspace, flags = "", "-modcacherw"
		proxy = (&url.URL{Scheme: "file", Path: filepath.Join(cwd, args[4])}).String()
		command = []string{"test", "-c", "-o", output, "-p", "4", "-trimpath", "-vet=off", "-covermode=atomic", "-coverpkg=" + args[6], "."}
	default:
		return fmt.Errorf("invalid Go build action mode %q", args[0])
	}

	cmd := exec.Command(goBin, command...)
	cmd.Dir = dir
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	cmd.Env = append(cmd.Environ(),
		"HOME="+home, "GOROOT="+goroot, "GOCACHE="+filepath.Join(work, "cache"),
		"GOMODCACHE="+filepath.Join(work, "modules"), "GOPATH="+filepath.Join(work, "path"),
		"GOENV=off", "GOTOOLCHAIN=local", "GOWORK="+workspace, "GOFLAGS="+flags,
		"GOPROXY="+proxy, "GOSUMDB=off", "GONOSUMDB=", "GONOPROXY=", "GOPRIVATE=", "GOINSECURE=",
	)
	return cmd.Run()
}

func copyInputs(tree, list string, generated bool) error {
	file, err := os.Open(list)
	if err != nil {
		return err
	}
	defer file.Close()
	lines := bufio.NewScanner(file)
	for lines.Scan() {
		source := lines.Text()
		destination := source
		if generated {
			var ok bool
			source, destination, ok = strings.Cut(source, "=")
			if !ok {
				return fmt.Errorf("invalid generated Go input %q", lines.Text())
			}
		}
		if !filepath.IsLocal(destination) {
			return fmt.Errorf("Go input %q is not below the workspace", destination)
		}
		if err := copyInput(source, filepath.Join(tree, destination)); err != nil {
			return fmt.Errorf("copy Go input %q: %w", source, err)
		}
	}
	return lines.Err()
}

func copyInput(source, destination string) error {
	info, err := os.Stat(source)
	if err != nil {
		return err
	}
	if info.IsDir() {
		if err := os.MkdirAll(destination, 0755); err != nil {
			return err
		}
		entries, err := os.ReadDir(source)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if err := copyInput(filepath.Join(source, entry.Name()), filepath.Join(destination, entry.Name())); err != nil {
				return err
			}
		}
		return nil
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("not a regular file: %s", info.Mode())
	}
	if err := os.MkdirAll(filepath.Dir(destination), 0755); err != nil {
		return err
	}
	in, err := os.Open(source)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(destination, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, info.Mode().Perm())
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	return errors.Join(err, out.Close())
}
