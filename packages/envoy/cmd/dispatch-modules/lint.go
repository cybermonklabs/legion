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

// golangciModule is the module that golangci-lint is built from, from the repository's root: its
// go.mod and go.sum hold the release that GolangciVersion pins and its modules.
const golangciModule = "tools/pinned/golangci-lint"

// golangciModulePath is golangci-lint's module, whose requirement in golangciModule's go.mod is the
// release that it builds.
const golangciModulePath = "github.com/golangci/golangci-lint/v2"

// lintInput is what lint lints with: the markers' patterns, and the lint file with its two sections
// filled from write's model.
type lintInput struct {
	patterns []string
	config   []byte
}

// runLint is lint, the one command that //.github/scripts:dispatch_boundary and a local run both
// lint with, so that a local run sees what CI sees. It runs check, or check --exact with --exact,
// and then, whatever else check found, golangci-lint: it writes the lint file that check filled
// with its two sections from write's model into a temporary directory, and runs golangci-lint run
// -c <that file> from packages/envoy over the markers' patterns that cover a package, once for each
// build of golangciBuilds, its output and errors on stdout. It runs no golangci-lint where check
// gives it no input: where check could not read the notes, the tree or the markers, or fill the
// lint file, or where the notes have an order problem, which write refuses. It fails where check
// fails, or where golangci-lint reports a finding or fails in either build. golangci-lint is the
// executable that --golangci-lint names, else one that buildGolangci builds into the temporary
// directory, and findGolangci refuses one that is not the pinned release. It writes nothing in the
// checkout.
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

// golangciRun is lint's run of golangci-lint with check's input.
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

// golangciBuilds are the two builds golangciRun lints over the same patterns, in this order: the
// untagged one reads the production build and its !testhooks twins, and the testhooks one reads
// the test hooks' own files, which the untagged run never loads.
var golangciBuilds = []struct {
	name  string
	flags []string
}{
	{"the production build", nil},
	{"the testhooks build", []string{"--build-tags", "testhooks"}},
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

// buildGolangci builds golangci-lint from golangciModule at exe: outside the repository's Go
// workspace, which does not list that module, and with none of the caller's GOFLAGS. It is the one
// build of golangci-lint that the lint and CI's boundary check take. It first holds the module's
// release to GolangciVersion (pinnedGolangci), so that a mismatch fails before the build, which
// takes minutes.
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

// pinnedGolangci refuses a golangciModule whose go.mod requires another release of golangci-lint
// than GolangciVersion of golangciPinFile. It reads the requirement with go mod edit -json, which
// parses go.mod and fetches nothing.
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
