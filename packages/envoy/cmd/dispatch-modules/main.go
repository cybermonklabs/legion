// Command dispatch-modules makes Dispatch's lint of the module order from the module notes under
// .dispatch/architecture, and holds the committed lint to them. Run it from packages/envoy:
//
//	go run ./cmd/dispatch-modules write
//	go run ./cmd/dispatch-modules lint [--exact] [--golangci-lint <path>]
//	go run ./cmd/dispatch-modules check [--exact]
//	go run ./cmd/dispatch-modules patterns
//	go run ./cmd/dispatch-modules prove [--golangci-lint <path> | --rows]
//	go run ./cmd/dispatch-modules build-golangci-lint <path>
//
// write writes a marker for each lint pattern in internal/dispatch/tables/lint-packages, which
// holds the pattern, and removes each other file there; and rewrites
// cmd/dispatch-modules/baseline.txt with its lines sorted. It writes no byte of
// .golangci-boundaries.yml.
//
// lint is the Dispatch lint itself, as //.github/scripts:dispatch_boundary runs it and as a local
// run should, so that the local run sees what CI sees. It runs check (check --exact with --exact),
// then writes .golangci-boundaries.yml to a temporary file with the depguard rules that the module
// notes and the source tree make, and an exclusion for each line of the baseline, printed between
// its marker comments, and every other byte as committed, and runs golangci-lint run -c <that
// file> from packages/envoy over the patterns that patterns prints. It takes golangci-lint from
// --golangci-lint, else builds the pinned release as build-golangci-lint does, and refuses one
// whose release is not the pinned one, as prove does. It lints nothing where check gives it no
// filled file: where check cannot read the notes, the tree or the markers, where the fill fails, or
// where the notes have an order problem. It fails where check fails or golangci-lint reports a
// finding or fails, and writes nothing in the checkout. The committed file holds nothing between
// its markers.
//
// check writes nothing. It fails on the notes' order problems; on a Go file that does not parse;
// on a Go file under internal/dispatch, a cmd/dispatch* or dispatchwire that no module holds; where
// the committed markers' patterns and write's cover different packages that the lint must load;
// where internal/dispatch/tables/lint-packages.txt, which the markers replace, is there; where a
// section of the committed .golangci-boundaries.yml holds a line, or lint's fill of it would fail;
// and on a refused import that no line of the baseline holds. It prints a warning, which leaves its
// status as it is, for what a move leaves and the next write drops. check --exact also fails where
// a byte of a marker or of the sorted baseline differs from write's, and on a marker that write does
// not write.
//
// patterns prints each pattern of the committed markers that covers a package that go's ...
// wildcard loads, sorted: the lint's input.
//
// prove plants the proof's rows in two scratch trees, each a copy of the notes and of the tracked
// files of packages/envoy, makes each tree's rules and lint file with write's and lint's code,
// and gives each row its expected set from Refusals. It checks with go list that each planted file
// loads, runs golangci-lint's depguard over each tree's fixture packages, and fails where the
// report and a row's expected set differ, or where a named row's literal, Rules and write's rules,
// or a planted file disagree. It takes golangci-lint from PATH, or the executable that
// --golangci-lint names (the golangci-lint //.github/scripts:dispatch_boundary installs), and
// refuses one whose release is not GolangciVersion of tools/quality/internal/tools/golangci.go,
// whether that executable is the stock build or a custom build of that release. prove --rows
// prints the rows and runs neither go list nor golangci-lint. prove writes nothing in the checkout.
//
// build-golangci-lint builds golangci-lint from tools/pinned/golangci-lint at the path it names,
// outside the repository's Go workspace: the build that //.github/scripts:dispatch_boundary passes
// to lint and prove. Before it builds, it refuses a tools/pinned/golangci-lint/go.mod that requires
// another release than GolangciVersion, and after, an executable whose release is not that one.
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
                  .golangci-boundaries.yml filled with the module rules and the baseline's exclusions
                  in a temporary copy; --golangci-lint <path> names the executable (else it builds
                  the pinned release from tools/pinned/golangci-lint)
  check [--exact] compare what the committed markers and baseline decide with what write makes, and
                  hold the committed .golangci-boundaries.yml's generated sections empty, writing
                  nothing; --exact also compares the bytes of the markers and the baseline
  patterns        print the patterns of the markers in internal/dispatch/tables/lint-packages that
                  cover a package
  prove           plant the proof's rows in two scratch trees, check that each loads, run golangci-lint's
                  depguard over them and hold its report to each row's expected refusals; --golangci-lint
                  <path> names the executable (else golangci-lint on PATH), and --rows only prints the rows
  build-golangci-lint <path>
                  build the pinned golangci-lint at path
`

// commands are the subcommands, each run with the working directory and its own arguments.
var commands = map[string]func(dir string, args []string, stdout io.Writer) error{
	"write":               runWrite,
	"lint":                runLint,
	"check":               runCheck,
	"patterns":            runPatterns,
	"prove":               runProve,
	"build-golangci-lint": runBuildGolangci,
}

// errUsage is a command line that names no command or a wrong one.
var errUsage = errors.New("usage")

func main() {
	dir, err := os.Getwd()
	if err != nil {
		fmt.Fprintln(os.Stderr, "dispatch-modules:", err)
		os.Exit(1)
	}
	os.Exit(run(dir, os.Args[1:], os.Stdout, os.Stderr))
}

// run runs the command that args name from dir, which must be packages/envoy, and returns the
// exit status: 2 for a usage error, 1 for a failure.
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

// repository is the checkout that the command reads and writes.
type repository struct {
	// envoy is packages/envoy, the command's working directory.
	envoy string
	// root is the repository's root, two directories above envoy.
	root string
	// modulePath is the module path of packages/envoy/go.mod.
	modulePath string
}

// findRepository takes the repository's root from dir, which must be packages/envoy: it refuses a
// dir where go.mod or ../../.dispatch/architecture is absent, naming it.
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

// modulePath reads the module directive of a go.mod file.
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
