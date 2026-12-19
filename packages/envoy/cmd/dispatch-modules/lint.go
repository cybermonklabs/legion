package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/tables"
)

// golangciModule is the module that golangci-lint is built from, from the repository's root: its
// go.mod and go.sum hold the release that GolangciVersion pins and its modules.
const golangciModule = "tools/pinned/golangci-lint"

// runLint is lint, the one command that //.github/scripts:dispatch_boundary and a local run both
// lint with, so that a local run sees what CI sees. It runs check, or check --exact with --exact,
// and then, whatever else check found, golangci-lint: it writes the lint file that check filled
// with its two sections from write's model into a temporary directory, and runs golangci-lint run
// -c <that file> from packages/envoy over the markers' patterns that cover a package, its output
// and errors on stdout. It runs no golangci-lint where the notes have an order problem, which write
// refuses, or the fill fails. It fails where check fails, or where golangci-lint reports a finding
// or fails. golangci-lint is the executable that --golangci-lint names, else one that
// buildGolangci builds into the temporary directory, and findGolangci refuses one that is not the
// pinned release. It writes nothing in the checkout.
func runLint(dir string, args []string, stdout io.Writer) error {
	exact, exeFlag, err := lintArgs(args)
	if err != nil {
		return err
	}
	repo, err := findRepository(dir)
	if err != nil {
		return err
	}
	c, checked := checkRepository(repo, exact, stdout)
	if c.lintConfig == nil {
		return errors.Join(checked, errors.New("golangci-lint did not run: the lint file could not be filled from these notes"))
	}
	return errors.Join(checked, golangciRun(repo, c, exeFlag, stdout))
}

// golangciRun is lint's run of golangci-lint with the lint file that check filled.
func golangciRun(repo repository, c *checker, exeFlag string, stdout io.Writer) error {
	patterns, err := tables.LoadingPatterns(repo.root, c.committed)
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
	lint, err := golangciAt(repo, exeFlag, filepath.Join(scratch, golangciName), stdout)
	if err != nil {
		return err
	}
	file := filepath.Join(scratch, lintFile)
	if err := os.WriteFile(file, c.lintConfig, 0o644); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "golangci-lint: %s, version %s\n", lint.path, lint.version)
	cmd := exec.Command(lint.path, append([]string{"run", "-c", file}, patterns...)...)
	cmd.Dir = repo.envoy
	cmd.Stdout, cmd.Stderr = stdout, stdout
	err = cmd.Run()
	var exitErr *exec.ExitError
	switch {
	case err == nil:
		return nil
	case errors.As(err, &exitErr) && exitErr.Exited() && exitErr.ExitCode() == 1:
		return errors.New("golangci-lint reports the findings above")
	case errors.As(err, &exitErr) && exitErr.Exited():
		return fmt.Errorf("golangci-lint exited %d", exitErr.ExitCode())
	default:
		return fmt.Errorf("run %s run -c %s in %s: %w", lint.path, file, repo.envoy, err)
	}
}

// golangciAt gives the golangci-lint that exeFlag names, else the one that buildGolangci builds at
// exe, each held to the pinned release by findGolangci.
func golangciAt(repo repository, exeFlag, exe string, stdout io.Writer) (golangci, error) {
	if exeFlag == "" {
		if err := buildGolangci(repo, exe, stdout); err != nil {
			return golangci{}, err
		}
		exeFlag = exe
	}
	return findGolangci(repo, exeFlag, os.Getenv("PATH"))
}

// runBuildGolangci is build-golangci-lint: it builds the pinned golangci-lint at the path its one
// argument names, which //.github/scripts:dispatch_boundary then passes to lint and prove, and
// refuses one that is not the pinned release.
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
	lint, err := golangciAt(repo, "", exe, stdout)
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "golangci-lint: %s, version %s\n", lint.path, lint.version)
	return nil
}

// buildGolangci builds golangci-lint from golangciModule at exe: outside the repository's Go
// workspace, which does not list that module, and with none of the caller's GOFLAGS. It is the one
// build of golangci-lint that the lint and CI's boundary check take.
func buildGolangci(repo repository, exe string, stdout io.Writer) error {
	fmt.Fprintf(stdout, "building golangci-lint from %s\n", golangciModule)
	cmd := exec.Command("go", "-C", filepath.Join(repo.root, filepath.FromSlash(golangciModule)), "build", "-o", exe,
		"github.com/golangci/golangci-lint/v2/cmd/golangci-lint")
	cmd.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=")
	cmd.Stdout, cmd.Stderr = stdout, stdout
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("build golangci-lint from %s: %w", golangciModule, err)
	}
	return nil
}

// lintArgs reads lint's command line: --exact, and --golangci-lint <path> (also
// --golangci-lint=<path>), each at most once and in any order.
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

// lintConfigOf gives the committed lint file with the model's rules and exclusions printed between
// their markers, and every other byte as committed, writing nothing. It fails where a marker line
// is absent, repeated or out of order (fillSections), and where the filled file does not give
// depguard and golangci-lint the model's rules and exclusions (readBack).
func lintConfigOf(repo repository, m *model) ([]byte, error) {
	data, err := os.ReadFile(filepath.Join(repo.envoy, lintFile))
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
