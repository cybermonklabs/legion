package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/tables"
)

const golangciModule = "tools/pinned/golangci-lint"

const golangciModulePath = "github.com/golangci/golangci-lint/v2"

type lintInput struct {
	patterns []string
	config   []byte
}

func runLint(dir string, args []string, stdout io.Writer) error {
	exact, exeFlag, err := lintArgs(args)
	if err != nil {
		return err
	}
	repo, err := findRepository(dir)
	if err != nil {
		return err
	}
	input, checked := checkRepository(repo, exact, stdout)
	if input == nil {
		return errors.Join(checked, errors.New("golangci-lint did not run, for the failures above"))
	}
	return errors.Join(checked, golangciRun(repo, input, exeFlag, stdout))
}

func golangciRun(repo repository, input *lintInput, exeFlag string, stdout io.Writer) error {
	patterns, err := tables.LoadingPatterns(repo.root, input.patterns)
	if err != nil {
		return err
	}
	if len(patterns) == 0 {
		return fmt.Errorf("the markers of %s hold no pattern that covers a package, so the lint would load nothing", lintPackagesDir)
	}
	scratch, err := os.MkdirTemp("", "dispatch-modules-lint-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(scratch)
	exe := exeFlag
	if exe == "" {
		exe = filepath.Join(scratch, golangciName)
		if err := buildGolangci(repo, exe, stdout); err != nil {
			return err
		}
	}
	lint, err := findGolangci(repo, exe, os.Getenv("PATH"))
	if err != nil {
		return err
	}
	file := filepath.Join(scratch, lintFile)
	if err := os.WriteFile(file, input.config, 0o644); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "golangci-lint: %s, version %s\n", lint.path, lint.version)
	var failed []error
	for _, build := range golangciBuilds {
		args := append(append([]string{"run", "-c", file}, build.flags...), patterns...)
		cmd := exec.Command(lint.path, args...)
		cmd.Dir = repo.envoy
		cmd.Stdout, cmd.Stderr = stdout, stdout
		err := cmd.Run()
		var exitErr *exec.ExitError
		switch {
		case err == nil:
		case errors.As(err, &exitErr) && exitErr.Exited() && exitErr.ExitCode() == 1:
			failed = append(failed, fmt.Errorf("golangci-lint reports the findings above in %s", build.name))
		case errors.As(err, &exitErr) && exitErr.Exited():
			failed = append(failed, fmt.Errorf("golangci-lint exited %d in %s", exitErr.ExitCode(), build.name))
		default:
			failed = append(failed, fmt.Errorf("run %s %s in %s: %w", lint.path, strings.Join(args[:len(args)-len(patterns)], " "), repo.envoy, err))
		}
	}
	return errors.Join(failed...)
}

var golangciBuilds = []struct {
	name  string
	flags []string
}{
	{"the production build", nil},
	{"the testhooks build", []string{"--build-tags", "testhooks"}},
}

func runBuildGolangci(dir string, args []string, stdout io.Writer) error {
	if len(args) != 1 || args[0] == "" {
		return fmt.Errorf("%w: build-golangci-lint takes the path of the executable to build, and got %q", errUsage, args)
	}
	repo, err := findRepository(dir)
	if err != nil {
		return err
	}
	exe, err := filepath.Abs(args[0])
	if err != nil {
		return err
	}
	if err := buildGolangci(repo, exe, stdout); err != nil {
		return err
	}
	lint, err := findGolangci(repo, exe, os.Getenv("PATH"))
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "golangci-lint: %s, version %s\n", lint.path, lint.version)
	return nil
}

func buildGolangci(repo repository, exe string, stdout io.Writer) error {
	if err := pinnedGolangci(repo); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "building golangci-lint from %s\n", golangciModule)
	cmd := exec.Command("go", "-C", filepath.Join(repo.root, filepath.FromSlash(golangciModule)), "build", "-o", exe,
		golangciModulePath+"/cmd/golangci-lint")
	cmd.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=")
	cmd.Stdout, cmd.Stderr = stdout, stdout
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("build golangci-lint from %s: %w", golangciModule, err)
	}
	return nil
}

func pinnedGolangci(repo repository) error {
	pin, err := golangciPin(repo.root)
	if err != nil {
		return err
	}
	goMod := golangciModule + "/go.mod"
	out, errOut, exit, err := command(filepath.Join(repo.root, filepath.FromSlash(golangciModule)),
		[]string{"GOWORK=off", "GOFLAGS="}, "go", "mod", "edit", "-json")
	if err != nil {
		return err
	}
	if exit != 0 {
		return fmt.Errorf("read %s: go mod edit -json exited %d: %s", goMod, exit, lastLines(string(errOut), 20))
	}
	var mod struct {
		Require []struct{ Path, Version string }
	}
	if err := json.Unmarshal(out, &mod); err != nil {
		return fmt.Errorf("read %s: go mod edit -json: %w", goMod, err)
	}
	built := "no release"
	for _, req := range mod.Require {
		if req.Path == golangciModulePath {
			built = req.Version
		}
	}
	if built != pin {
		return fmt.Errorf("%s builds golangci-lint %s, and %s pins %s: move the two together", goMod, built, golangciPinFile, pin)
	}
	return nil
}

func lintArgs(args []string) (exact bool, exe string, err error) {
	seenExe := false
	for i := 0; i < len(args); i++ {
		switch arg := args[i]; {
		case arg == "--exact" && !exact:
			exact = true
		case arg == "--golangci-lint" && !seenExe && i+1 < len(args) && args[i+1] != "":
			exe, seenExe = args[i+1], true
			i++
		case strings.HasPrefix(arg, "--golangci-lint=") && !seenExe && arg != "--golangci-lint=":
			exe, seenExe = strings.TrimPrefix(arg, "--golangci-lint="), true
		default:
			return false, "", fmt.Errorf("%w: lint takes no argument but --exact and --golangci-lint <path>, and got %q", errUsage, args)
		}
	}
	return exact, exe, nil
}

func lintConfigOf(repo repository, m *model) ([]byte, error) {
	data, err := os.ReadFile(filepath.Join(repo.envoy, lintTemplateFile))
	if err != nil {
		return nil, err
	}
	filled, err := fillSections(lintFile, data, m.Rules, m.Exclusions)
	if err != nil {
		return nil, err
	}
	if err := readBack(lintFile, filled, m); err != nil {
		return nil, err
	}
	return filled, nil
}
