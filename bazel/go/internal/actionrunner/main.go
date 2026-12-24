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

func run(args []string) (err error) {
	if !(len(args) == 5 && args[0] == "sdk" || len(args) == 10 && args[0] == "coverage" || len(args) == 7 && args[0] == "guardinputs") {
		return errors.New("usage: actionrunner sdk GO GOROOT OUT PACKAGE, actionrunner coverage GO GOROOT OUT DIRECTORY PROXY MODE COVERPKG MODULES SOURCES, or actionrunner guardinputs GO GOROOT OUT PROXY PRODUCER SOURCES")
	}
	goBin, err := filepath.Abs(args[1])
	if err != nil {
		return err
	}
	goroot, err := filepath.Abs(args[2])
	if err != nil {
		return err
	}
	out, err := filepath.Abs(args[3])
	if err != nil {
		return err
	}
	tmp, err := os.MkdirTemp("", "legion-go-action-")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(tmp)) }()

	env := []string{
		"CGO_ENABLED=0",
		"GOARCH=" + os.Getenv("GOARCH"),
		"GOOS=" + os.Getenv("GOOS"),
		"GOROOT=" + goroot,
		"GOCACHE=" + filepath.Join(tmp, "cache"),
		"GOMODCACHE=" + filepath.Join(tmp, "modcache"),
		"GOPATH=" + filepath.Join(tmp, "gopath"),
		"GOENV=off",
		"GOTOOLCHAIN=local",
		"GOSUMDB=off",
		"HOME=" + tmp,
		"TMPDIR=" + tmp,
		"TMP=" + tmp,
	}
	if args[0] == "sdk" {
		cmd := command(goBin, tmp, append(env, "GOWORK=off", "GOPROXY=off"), "build", "-trimpath", "-o", out, args[4])
		return cmd.Run()
	}
	if args[0] == "guardinputs" {
		root, env, err := stageModule(tmp, env, args[4], args[6])
		if err != nil {
			return err
		}
		producer, err := filepath.Abs(args[5])
		if err != nil {
			return err
		}
		cmd := command(producer, root, append(env, "GOWORK=off"), goBin, out, root)
		return cmd.Run()
	}

	root, env, err := stageModule(tmp, env, args[5], args[9])
	if err != nil {
		return err
	}
	cwd := filepath.Join(root, args[4])
	coverpkg := args[7]
	if modules := args[8]; modules != "" {
		coverpkg, err = listPackages(goBin, cwd, env, modules)
		if err != nil {
			return err
		}
	}
	cmd := command(goBin, cwd, env, "test", "-c", "-o", out, "-p", "4", "-trimpath", "-vet=off", "-covermode="+args[6], "-coverpkg="+coverpkg, ".")
	return cmd.Run()
}

func command(name, dir string, env []string, args ...string) *exec.Cmd {
	cmd := exec.Command(name, args...)
	cmd.Dir, cmd.Env = dir, env
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	return cmd
}

func stageModule(tmp string, env []string, proxy, sources string) (string, []string, error) {
	root := filepath.Join(tmp, "src")
	if err := stageSources(root, sources); err != nil {
		return "", nil, err
	}
	proxy, err := filepath.Abs(proxy)
	if err != nil {
		return "", nil, err
	}
	proxy = filepath.ToSlash(proxy)
	if !strings.HasPrefix(proxy, "/") {
		proxy = "/" + proxy
	}
	fileProxy := url.URL{Scheme: "file", Path: proxy}
	return root, append(env, "GOFLAGS=-modcacherw", "GOPROXY="+fileProxy.String()), nil
}

func listPackages(goBin, cwd string, env []string, modules string) (string, error) {
	cmd := command(goBin, cwd, env, "list", "-deps", "-f", "{{if not .Standard}}{{.ImportPath}} {{with .Module}}{{.Path}}{{end}}{{end}}", ".")
	cmd.Stdout = nil
	raw, err := cmd.Output()
	if err != nil {
		return "", err
	}
	var pkgs []string
	for line := range strings.Lines(string(raw)) {
		if line = strings.TrimSpace(line); line != "" {
			pkg, _, _ := strings.Cut(line, " ")
			pkgs = append(pkgs, pkg)
		}
	}
	if len(pkgs) == 0 {
		return "", errors.New("no non-standard Go packages to instrument")
	}
	return strings.Join(pkgs, ","), os.WriteFile(modules, raw, 0o644)
}

func stageSources(root, list string) error {
	f, err := os.Open(list)
	if err != nil {
		return err
	}
	defer f.Close()
	rows := bufio.NewScanner(f)
	dirs := make(map[string]bool)
	for rows.Scan() {
		src, dst, ok := strings.Cut(rows.Text(), "\t")
		if !ok || !filepath.IsLocal(dst) {
			return fmt.Errorf("invalid source mapping: %q", rows.Text())
		}
		dst = filepath.Join(root, dst)
		dir := filepath.Dir(dst)
		if !dirs[dir] {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return err
			}
			dirs[dir] = true
		}
		if err := copySource(src, dst); err != nil {
			return err
		}
	}
	return rows.Err()
}

func copySource(src, dst string) (err error) {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, out.Close()) }()
	_, err = io.Copy(out, in)
	return err
}
