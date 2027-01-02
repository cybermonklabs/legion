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
	"slices"
	"strings"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string) (err error) {
	if !(len(args) == 5 && args[0] == "sdk" || (len(args) == 12 || len(args) == 14) && args[0] == "coverage") {
		return errors.New("usage: actionrunner sdk GO GOROOT OUT PACKAGE, or actionrunner coverage GO GOROOT OUT DIRECTORY PROXY MODE COVERPKG MODULES TAGS LDFLAGS SOURCES [STD_COVERPKG OVERLAY_TOOL]")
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
		"XDG_CONFIG_HOME=" + filepath.Join(tmp, ".config"),
		"TMPDIR=" + tmp,
		"TMP=" + tmp,
	}
	telemetry := filepath.Join(tmp, ".config", "go", "telemetry")
	if err := os.MkdirAll(telemetry, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(telemetry, "mode"), []byte("off\n"), 0o644); err != nil {
		return err
	}
	if args[0] == "sdk" {
		cmd := goCommand(goBin, tmp, append(env, "GOWORK=off", "GOPROXY=off"), "build", "-trimpath", "-o", out, args[4])
		return cmd.Run()
	}

	root := filepath.Join(tmp, "src")
	if err := stageSources(root, args[11]); err != nil {
		return err
	}
	cwd := filepath.Join(root, args[4])
	proxy, err := filepath.Abs(args[5])
	if err != nil {
		return err
	}
	proxy = filepath.ToSlash(proxy)
	if !strings.HasPrefix(proxy, "/") {
		proxy = "/" + proxy
	}
	fileProxy := url.URL{Scheme: "file", Path: proxy}
	env = append(env, "GOFLAGS=-modcacherw", "GOPROXY="+fileProxy.String())
	var tags []string
	if args[9] != "" {
		tags = []string{"-tags=" + args[9]}
	}
	coverpkg := args[7]
	if modules := args[8]; modules != "" {
		coverpkg, err = listPackages(goBin, cwd, env, tags, modules)
		if err != nil {
			return err
		}
	}
	test := append([]string{"test", "-c", "-o", out, "-p", "4", "-trimpath", "-vet=off", "-ldflags=" + args[10], "-covermode=" + args[6]}, tags...)
	if len(args) == 14 {
		if std := args[12]; std != "" {
			coverpkg += "," + std
		}
		if tool := args[13]; tool != "" {
			tool, err := filepath.Abs(tool)
			if err != nil {
				return err
			}
			dir := filepath.Join(tmp, "overlay")
			if err := os.Mkdir(dir, 0o755); err != nil {
				return err
			}
			overlay := filepath.Join(dir, "overlay.json")
			if err := goCommand(tool, cwd, env, goroot, overlay).Run(); err != nil {
				return fmt.Errorf("overlay tool %s: %w", tool, err)
			}
			env[slices.Index(env, "GOROOT="+goroot)] = "GOROOT=" + filepath.Join(dir, "goroot")
			test = append(test, "-overlay="+overlay)
		}
	}
	cmd := goCommand(goBin, cwd, env, append(test, "-coverpkg="+coverpkg, ".")...)
	return cmd.Run()
}

func goCommand(goBin, dir string, env []string, args ...string) *exec.Cmd {
	cmd := exec.Command(goBin, args...)
	cmd.Dir, cmd.Env = dir, env
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	return cmd
}

func listPackages(goBin, cwd string, env, tags []string, modules string) (string, error) {
	listArgs := append(append([]string{"list", "-deps"}, tags...), "-f", "{{if not .Standard}}{{.ImportPath}} {{with .Module}}{{.Path}}{{end}}{{end}}", ".")
	cmd := goCommand(goBin, cwd, env, listArgs...)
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
			return fmt.Errorf("invalid coverage source mapping: %q", rows.Text())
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
