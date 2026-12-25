package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

const usage = `usage: go run ./cmd/dispatch-modules <command>, from packages/envoy

commands:
  write           write a marker for each lint pattern in internal/dispatch/tables/lint-packages,
                  and sort cmd/dispatch-modules/baseline.txt
  lint            run check (--exact: check --exact), then golangci-lint over the patterns, with
                  the module-order rules and baseline exclusions; --golangci-lint <path> names
                  the executable (else it builds the pinned release)
  check [--exact] compare markers and lists, enforce every file's crossing imports and keep the
                  module-order template's generated sections empty; --exact also compares bytes;
                  --base <commit> reads a local Git comparison base, or --base-state <state file>
                  reads staged change_base inputs; --crossing checks only crossing inputs
  patterns        print the patterns of the markers in internal/dispatch/tables/lint-packages that
                  cover a package
  prove           plant the proof's rows in two scratch trees, check that each loads, run golangci-lint's
                  depguard over them and hold its report to each row's expected refusals; --golangci-lint
                  <path> names the executable (else golangci-lint on PATH), and --rows only prints the rows
  build-golangci-lint <path>
                  build the pinned golangci-lint at path
`

var commands = map[string]func(dir string, args []string, stdout io.Writer) error{
	"write":               runWrite,
	"lint":                runLint,
	"check":               runCheck,
	"patterns":            runPatterns,
	"prove":               runProve,
	"build-golangci-lint": runBuildGolangci,
}

var errUsage = errors.New("usage")

func main() {
	dir, err := os.Getwd()
	if err != nil {
		fmt.Fprintln(os.Stderr, "dispatch-modules:", err)
		os.Exit(1)
	}
	os.Exit(run(dir, os.Args[1:], os.Stdout, os.Stderr))
}

func run(dir string, args []string, stdout, stderr io.Writer) int {
	var err error
	if len(args) == 0 {
		err = fmt.Errorf("%w: no command", errUsage)
	} else if command, ok := commands[args[0]]; !ok {
		err = fmt.Errorf("%w: unknown command %q", errUsage, args[0])
	} else {
		err = command(dir, args[1:], stdout)
	}
	switch {
	case err == nil:
		return 0
	case errors.Is(err, errUsage):
		fmt.Fprintf(stderr, "dispatch-modules: %v\n%s", err, usage)
		return 2
	default:
		fmt.Fprintln(stderr, "dispatch-modules:", err)
		return 1
	}
}

type repository struct {
	envoy      string
	root       string
	modulePath string
}

func findRepository(dir string) (repository, error) {
	repo := repository{envoy: dir, root: filepath.Join(dir, "..", "..")}
	for _, need := range []struct {
		name string
		dir  bool
	}{{"go.mod", false}, {"../../.dispatch/architecture", true}} {
		info, err := os.Stat(filepath.Join(dir, filepath.FromSlash(need.name)))
		if err == nil && info.IsDir() != need.dir {
			err = errors.New("wrong file type")
		}
		if err != nil {
			return repository{}, fmt.Errorf("dispatch-modules runs from packages/envoy, and %s is absent from %s: %w", need.name, dir, err)
		}
	}
	data, err := os.ReadFile(filepath.Join(dir, "go.mod"))
	if err != nil {
		return repository{}, err
	}
	if repo.modulePath, err = modulePath(data); err != nil {
		return repository{}, fmt.Errorf("%s: %w", filepath.Join(dir, "go.mod"), err)
	}
	return repo, nil
}

func modulePath(goMod []byte) (string, error) {
	for line := range strings.Lines(string(goMod)) {
		code, _, _ := strings.Cut(line, "//")
		fields := strings.Fields(code)
		if len(fields) != 2 || fields[0] != "module" {
			continue
		}
		path := fields[1]
		if strings.HasPrefix(path, `"`) || strings.HasPrefix(path, "`") {
			unquoted, err := strconv.Unquote(path)
			if err != nil {
				return "", fmt.Errorf("module directive %s: %w", path, err)
			}
			path = unquoted
		}
		return path, nil
	}
	return "", errors.New("no module directive")
}
