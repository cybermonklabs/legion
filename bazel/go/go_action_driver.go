package main

import (
	"bufio"
	"bytes"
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
	if len(args) != 5 && len(args) != 11 {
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
	switch {
	case args[0] == "sdk" && len(args) == 5:
	case args[0] == "coverage" && len(args) == 11:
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
	default:
		return fmt.Errorf("invalid Go build action mode %q", args[0])
	}

	env := append(os.Environ(),
		"PWD="+dir,
		"HOME="+home, "GOROOT="+goroot, "GOCACHE="+filepath.Join(work, "cache"),
		"GOMODCACHE="+filepath.Join(work, "modules"), "GOPATH="+filepath.Join(work, "path"),
		"GOENV=off", "GOTOOLCHAIN=local", "GOWORK="+workspace, "GOFLAGS="+flags,
		"GOPROXY="+proxy, "GOSUMDB=off", "GONOSUMDB=", "GONOPROXY=", "GOPRIVATE=", "GOINSECURE=",
	)
	goCommand := func(argv ...string) *exec.Cmd {
		cmd := exec.Command(goBin, argv...)
		cmd.Dir = dir
		cmd.Env = env
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		return cmd
	}
	if args[0] == "sdk" {
		return goCommand("build", "-trimpath", "-o", output, args[4]).Run()
	}

	coverpkg := args[6]
	if args[9] != "" {
		list := goCommand("list", "-deps", "-f", "{{if not .Standard}}{{.ImportPath}} {{with .Module}}{{.Path}}{{end}}{{end}}", ".")
		coverpkg, err = moduleCoverPackages(list, filepath.Join(cwd, args[9]))
		if err != nil {
			return err
		}
	}
	return goCommand("test", "-c", "-o", output, "-p", "4", "-trimpath", "-vet=off", "-covermode="+args[10], "-coverpkg="+coverpkg, ".").Run()
}

func moduleCoverPackages(list *exec.Cmd, output string) (_ string, err error) {
	mapping, err := os.Create(output)
	if err != nil {
		return "", err
	}
	defer func() { err = errors.Join(err, mapping.Close()) }()
	list.Stdout = mapping
	if err := list.Run(); err != nil {
		return "", err
	}
	if _, err := mapping.Seek(0, io.SeekStart); err != nil {
		return "", err
	}
	var packages strings.Builder
	rows := bufio.NewScanner(mapping)
	for rows.Scan() {
		path := rows.Bytes()
		if space := bytes.IndexByte(path, ' '); space >= 0 {
			path = path[:space]
		}
		if len(path) == 0 {
			continue
		}
		if packages.Len() != 0 {
			packages.WriteByte(',')
		}
		packages.Write(path)
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	if packages.Len() == 0 {
		return "", errors.New("no non-standard Go packages to instrument")
	}
	return packages.String(), nil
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
