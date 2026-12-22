// Command dispatch-readme-guard refuses an edit to the Dispatch server README
// when the same change also adds a setting, a route, a mounted path, or a
// migration.
//
// On a run that checks a merged range, which the test leg marks with
// REGISTRY_MODE=merged-range (a merge group, a dispatch of main, the merge bot's
// group route: .github/scripts/ci-leg.sh), HEAD holds one commit for each pull
// request the range lands, each on the entry ahead of it. There each
// first-parent entry of base..HEAD is a change of its own, judged against the
// entry below it: a README edit is refused only beside an identity that its own
// entry adds, not one that an entry ahead of it adds, and an entry that changes
// only the README is judged without a build, since it can add no identity. An
// entry that edits the README is judged though a later entry puts the README
// back, since each entry is a merged change of its own. The
// last entry also holds the working tree's edits. Every other run (a pull
// request's merge commit, a train's dispatch, a branch tip that a dispatch or a
// person checks) is one change, the working tree against base, since its
// first-parent commits need not be changes of their own: a branch can add a
// route in one commit and edit the README in the next, or merge a main that did
// both.
//
// The command reads no git. The repository of declared builds (revisions.bzl)
// picks the changes as said above, with revisions.sh, and hands them over in its
// steps file: for each change it judges, the builds below and at it, their names
// in messages, the migrations it adds and the change's own name. The command
// runs each pair of builds and compares the identities they print.
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
)

const readme = "packages/envoy/cmd/dispatch/README.md"

const (
	kindSetting     = "setting"
	kindRoute       = "route"
	kindMountedPath = "mounted path"
	kindMigration   = "migration"
)

type commandRunner func(dir, name string, args ...string) (stdout []byte, stderr string, exit int)

// A stepsOpener reads the changes to judge: head is the working tree's build, and
// steps the steps file of the repository of declared builds (declaredSteps).
type stepsOpener func(head, steps string) ([]step, error)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr, execute, declaredSteps))
}

func run(args []string, stdout, stderr io.Writer, command commandRunner, open stepsOpener) int {
	flags := flag.NewFlagSet("dispatch-readme-guard", flag.ContinueOnError)
	flags.SetOutput(stderr)
	head := flags.String("head", "", "envoy-dispatch built from the working tree")
	builds := flags.String("builds", "", "the steps file of the declared builds below the working tree (revisions.bzl)")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if *head == "" || *builds == "" || flags.NArg() != 0 {
		fmt.Fprintln(stderr, "usage: dispatch-readme-guard --head <envoy-dispatch> --builds <steps>")
		return 2
	}
	steps, err := open(*head, *builds)
	if err == nil {
		var refused []refusal
		if refused, err = check(steps, stdout, command); err == nil {
			return report(stdout, refused)
		}
	}
	fmt.Fprintf(stderr, "dispatch-readme-guard: %v\n", err)
	return 2
}

// report prints the run's verdict and returns its exit code.
func report(stdout io.Writer, refused []refusal) int {
	if len(refused) == 0 {
		fmt.Fprintln(stdout, "dispatch-readme-guard: ok")
		return 0
	}
	for _, entry := range refused {
		if entry.name == "" {
			fmt.Fprintf(stdout, "dispatch-readme-guard: leave %s unchanged when adding these identities:\n", readme)
		} else {
			fmt.Fprintf(stdout, "dispatch-readme-guard: entry %s: leave %s unchanged when adding these identities:\n", entry.name, readme)
		}
		for _, id := range entry.added {
			fmt.Fprintf(stdout, "  %s\n", id)
		}
	}
	return 1
}

// A step is one change the command judges: the builds below it and at it, each
// with its name in messages ("base", "head" or an entry's commit), the file
// names of the migrations it adds, and its own name: "" where the run judges one
// change, an entry's commit and subject in a merged range.
type step struct {
	name                    string
	before, after           string
	beforeLabel, afterLabel string
	migrations              []string
}

// declaredSteps reads the steps file at path, which revisions.sh writes beside
// its state file and the builds: one tab-separated line a step, the keys of its
// builds below and at it (each build's file name beside the steps file; none at
// it for the working tree's, head), their names, its migrations (/-separated)
// and its name. A repository fetched with no base fails, naming what it lacks:
// the command judges a change against its base, so a run with none judges
// nothing.
func declaredSteps(head, path string) ([]step, error) {
	dir := filepath.Dir(path)
	state, err := os.ReadFile(filepath.Join(dir, "state"))
	if err != nil {
		return nil, fmt.Errorf("read the declared builds' state: %w", err)
	}
	switch s := strings.TrimSpace(string(state)); s {
	case "base":
	case "none":
		return nil, fmt.Errorf("this run has no base (CI_COMPARISON_KIND=none), and the guard judges a change against its base: the repository of builds (revisions.bzl) read none, so it holds no change to judge")
	case "unset":
		return nil, fmt.Errorf("no change base: LEGION_BASE_SHA is unset in Bazel's environment, which the repository of builds (revisions.bzl) reads. CI's test legs export it (.github/scripts/ci-leg.sh); outside CI, run LEGION_BASE_SHA=<commit> bazel test //packages/envoy/cmd/dispatch-readme-guard:readme_guard, or pass --repo_env=LEGION_BASE_SHA=<commit>")
	default:
		return nil, fmt.Errorf("the declared builds' state is %q, not base, none or unset", s)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read the declared builds: %w", err)
	}
	var steps []step
	for line := range strings.Lines(string(raw)) {
		fields := strings.SplitN(strings.TrimSuffix(line, "\n"), "\t", 6)
		if len(fields) != 6 || !isKey(fields[0]) || (fields[1] != "" && !isKey(fields[1])) || fields[2] == "" || fields[3] == "" {
			return nil, fmt.Errorf("read the declared builds %s: %q is no step: two build keys (the second empty for the working tree's), their names, the migrations and the change's name", path, line)
		}
		s := step{
			name: fields[5], before: filepath.Join(dir, fields[0]), after: head,
			beforeLabel: fields[2], afterLabel: fields[3],
		}
		if fields[1] != "" {
			s.after = filepath.Join(dir, fields[1])
		}
		for migration := range strings.SplitSeq(fields[4], "/") {
			if migration != "" {
				s.migrations = append(s.migrations, migration)
			}
		}
		steps = append(steps, s)
	}
	return steps, nil
}

// isKey reports whether s is a build's key, the sha256 of its tree, which names
// its file beside the steps file.
func isKey(s string) bool {
	if len(s) != 64 {
		return false
	}
	for _, c := range s {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// A refusal names the entry that edits the README, by its commit and subject,
// and the identities it adds. Its name is "" where the run judges one change.
type refusal struct {
	name  string
	added []string
}

func check(steps []step, stdout io.Writer, command commandRunner) ([]refusal, error) {
	var refused []refusal
	for _, s := range steps {
		before, compareMounted, err := readIdentities(s.beforeLabel, s.before, true, command)
		if err != nil {
			return nil, err
		}
		after, _, err := readIdentities(s.afterLabel, s.after, false, command)
		if err != nil {
			return nil, err
		}
		if !compareMounted {
			fmt.Fprintf(stdout, "dispatch-readme-guard: mounted paths were not compared because the %s binary predates mounted-paths.\n", s.beforeLabel)
		}
		var added []string
		for _, migration := range s.migrations {
			added = append(added, identity{kind: kindMigration, path: migration}.String())
		}
		for id := range after {
			if id.kind == kindMountedPath && !compareMounted {
				continue
			}
			if _, exists := before[id]; !exists {
				added = append(added, id.String())
			}
		}
		if len(added) > 0 {
			sort.Strings(added)
			refused = append(refused, refusal{name: s.name, added: added})
		}
	}
	return refused, nil
}

// An identity holds only the columns used to compare a row, not its description
// or the package that declares it. Scope is the API version or the mount's mux.
type identity struct{ kind, scope, method, path string }

func (id identity) String() string {
	switch {
	case id.scope == "":
		return id.kind + " " + id.path
	case id.method == "":
		return id.kind + " " + id.scope + " " + id.path
	default:
		return id.kind + " " + id.scope + " " + id.method + " " + id.path
	}
}

// ignoredJSON lets the decoder read operation names without copying their bodies.
type ignoredJSON struct{}

func (*ignoredJSON) UnmarshalJSON([]byte) error { return nil }

// readIdentities reads the identities the binary bin prints, side naming it in
// errors. A binary that is the side below a change (below) may predate
// mounted-paths; then the second result is false and mounted paths are not read.
func readIdentities(side, bin string, below bool, command commandRunner) (map[identity]struct{}, bool, error) {
	ids := make(map[identity]struct{})
	var settings struct {
		Settings []struct{ Name string } `json:"settings"`
	}
	out, detail, code := command("", bin, "settings")
	if err := decodeTable(&settings, side+" settings", out, detail, code); err != nil {
		return nil, false, err
	}
	if len(settings.Settings) == 0 {
		return nil, false, fmt.Errorf("%s settings printed no rows", side)
	}
	for _, row := range settings.Settings {
		if row.Name == "" {
			return nil, false, fmt.Errorf("%s settings printed a row without a name", side)
		}
		ids[identity{kind: kindSetting, path: row.Name}] = struct{}{}
	}

	for _, version := range []string{"1", "2"} {
		var routes struct {
			Paths map[string]map[string]ignoredJSON `json:"paths"`
		}
		label := side + " openapi --version " + version
		out, detail, code := command("", bin, "openapi", "--version", version, "--out", "-")
		if err := decodeTable(&routes, label, out, detail, code); err != nil {
			return nil, false, err
		}
		before := len(ids)
		scope := "v" + version
		for path, item := range routes.Paths {
			for key := range item {
				method := strings.ToLower(key)
				switch method {
				case "get", "put", "post", "delete", "options", "head", "patch", "trace":
					ids[identity{kind: kindRoute, scope: scope, method: strings.ToUpper(method), path: path}] = struct{}{}
				}
			}
		}
		if len(ids) == before {
			return nil, false, fmt.Errorf("%s printed no rows", label)
		}
	}

	var mounts struct {
		Paths []struct{ Mux, Method, Pattern string } `json:"paths"`
	}
	out, detail, code = command("", bin, "mounted-paths")
	if below && code == 2 && strings.Contains(detail, "unknown subcommand") {
		return ids, false, nil
	}
	if err := decodeTable(&mounts, side+" mounted-paths", out, detail, code); err != nil {
		return nil, false, err
	}
	if len(mounts.Paths) == 0 {
		return nil, false, fmt.Errorf("%s mounted-paths printed no rows", side)
	}
	for _, row := range mounts.Paths {
		if row.Mux == "" || row.Pattern == "" {
			return nil, false, fmt.Errorf("%s mounted-paths printed a row without a mux or pattern", side)
		}
		ids[identity{kind: kindMountedPath, scope: row.Mux, method: row.Method, path: row.Pattern}] = struct{}{}
	}
	return ids, true, nil
}

func decodeTable(dst any, label string, out []byte, detail string, code int) error {
	if code != 0 {
		return commandError(label, detail, code)
	}
	if err := json.Unmarshal(out, dst); err != nil {
		return fmt.Errorf("read %s JSON: %w", label, err)
	}
	return nil
}

// repositoryVariables are the variables git rev-parse --local-env-vars lists as local to a
// repository, less GIT_CONFIG_PARAMETERS and GIT_CONFIG_COUNT, which carry settings that git itself
// passes on to a command it runs in another repository. A git hook's commands can inherit GIT_DIR,
// GIT_WORK_TREE and GIT_INDEX_FILE, which would point the guard's git at the hook's repository.
var repositoryVariables = []string{
	"GIT_DIR", "GIT_WORK_TREE", "GIT_IMPLICIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_COMMON_DIR",
	"GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_GRAFT_FILE",
	"GIT_NO_REPLACE_OBJECTS", "GIT_REPLACE_REF_BASE", "GIT_SHALLOW_FILE", "GIT_PREFIX", "GIT_CONFIG",
}

func withoutRepositoryVariables(environ []string) []string {
	return slices.DeleteFunc(environ, func(entry string) bool {
		name, _, _ := strings.Cut(entry, "=")
		return slices.Contains(repositoryVariables, name)
	})
}

func execute(dir, name string, args ...string) ([]byte, string, int) {
	var stderr bytes.Buffer
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	cmd.Env = withoutRepositoryVariables(cmd.Environ())
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	code := cmd.ProcessState.ExitCode()
	detail := strings.TrimSpace(stderr.String())
	if err != nil && code <= 0 {
		// A process that never starts, or fails while its output is read,
		// must not look like a successful command.
		return out, err.Error(), -1
	}
	return out, detail, code
}

func commandError(action, detail string, code int) error {
	if detail == "" {
		return fmt.Errorf("%s: exit %d", action, code)
	}
	return fmt.Errorf("%s: exit %d: %s", action, code, detail)
}
