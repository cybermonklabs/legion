// Command dispatch-modules makes Dispatch's lint of the module order and of the crossing between
// Dispatch's code and the code that stays in packages/envoy, from the module notes under
// .dispatch/architecture, and holds the committed lint to them. Run it from packages/envoy:
//
//	go run ./cmd/dispatch-modules write [--carry <move map>]
//	go run ./cmd/dispatch-modules check [--exact] [--base <commit>]
//	go run ./cmd/dispatch-modules patterns
//	go run ./cmd/dispatch-modules prove [--golangci-lint <path> | --rows]
//
// write prints the module rules, and an exclusion for each line of cmd/dispatch-modules/baseline.txt,
// between the marker comments of .golangci-boundaries.yml; prints the three crossing rules, and an
// exclusion for each line of cmd/dispatch-modules/crossing.txt, between those of
// .golangci-crossing.yml; writes internal/dispatch/tables/lint-packages.txt whole; and rewrites
// baseline.txt, crossing.txt and cmd/dispatch-modules/shared-kits.txt with their lines sorted. It
// changes no byte of the two lint files outside the markers.
//
// write --carry <move map> runs on the tree after a move map is applied, naming the map by its
// registry directory, tools/moves/registry/<id>, or its manifest.json, from packages/envoy. Before
// it makes write's outputs, it rewrites each line of the crossing list whose importing file or
// imported package the map moves into a line, of the same rule and remover, for each file and
// import path that holds that import after the map and that the rule refuses, and it renames a kit
// whose directory a file_rename of the map moves. It reads the map as check --base does, adds no
// other line or kit, and refuses a rewrite that adds to a list the map does not name among its
// non_go_targets, so its lists pass check --base against the map's base.
//
// check writes nothing. It fails on the notes' order problems; on a Go file that does not parse;
// on a non-test Go file under internal/dispatch, a cmd/dispatch* or dispatchwire that no module
// holds; where the committed list and write's cover different packages that the lint must load;
// where the committed sections of either lint file decide a file otherwise than write's rules and
// exclusions; on a refused import that no line of the baseline or of the crossing list holds; on a
// line of the crossing list that no import needs; and on a kit that no file of Dispatch's code
// imports. It reads the imports of every Go file of packages/envoy, test files and infra/ among
// them, whatever its build constraint. It prints a warning, which leaves its status as it is, for
// what a move leaves and the next write drops. check --exact also fails where a byte of a
// generated section, of the list or of a sorted list differs from write's. --base also fails on a
// line of the crossing list or a kit name that the base commit's list does not hold, but for a
// carried map's rewrite (shrinkOnly says which).
//
// patterns prints each pattern of the committed lint-packages.txt that covers a package that go's
// ... wildcard loads, in the list's order: the lint's input.
//
// prove plants the proof's rows in two scratch trees, each a copy of the notes and of the tracked
// files of packages/envoy, makes each tree's rules with write's code, and gives each row its
// expected set from Refusals. It checks with go list that each planted file loads, runs
// golangci-lint's depguard over each tree's fixture packages with each lint file, and fails where
// the reports and a row's expected set differ, or where a named row's literal, Rules and write's
// rules, or a planted file disagree. It takes golangci-lint from PATH, or the executable that
// --golangci-lint names (the golangci-lint //.github/scripts:dispatch_boundary installs), and
// refuses one whose release is not GolangciVersion of tools/quality/internal/tools/golangci.go,
// whether that executable is the stock build or a custom build of that release. prove --rows prints
// the rows and runs neither go list nor golangci-lint. prove writes nothing in the checkout.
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
  write [--carry <move map>]
                  print the module rules and the baseline's exclusions into .golangci-boundaries.yml and
                  the crossing rules and the crossing list's exclusions into .golangci-crossing.yml, write
                  internal/dispatch/tables/lint-packages.txt, and sort cmd/dispatch-modules/baseline.txt,
                  crossing.txt and shared-kits.txt; --carry, on the tree after a move map
                  (tools/moves/registry/<id> or its manifest.json) is applied, first rewrites the lines of
                  crossing.txt and the names of shared-kits.txt that the map moves
  check [--exact] [--base <commit>]
                  compare what the committed outputs decide with what write makes, writing nothing;
                  --exact also compares their bytes, and --base refuses a crossing line or a kit that
                  the commit's list does not hold and no move map the head adds rewrites
  patterns        print the patterns of internal/dispatch/tables/lint-packages.txt that cover a package
  prove           plant the proof's rows in two scratch trees, check that each loads, run golangci-lint's
                  depguard over them with each lint file and hold its reports to each row's expected
                  refusals; --golangci-lint <path> names the executable (else golangci-lint on PATH), and
                  --rows only prints the rows
`

// commands are the subcommands, each run with the working directory and its own arguments.
var commands = map[string]func(dir string, args []string, stdout io.Writer) error{
	"write":    runWrite,
	"check":    runCheck,
	"patterns": runPatterns,
	"prove":    runProve,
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
