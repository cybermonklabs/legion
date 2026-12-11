// Command dispatch-readme-guard refuses an edit to the Dispatch server README
// when the same change also adds a setting, a route, a mounted path, or a
// migration.
//
// What it judges as one change depends on the run, which GitHub Actions names
// in GITHUB_EVENT_NAME and GITHUB_REF. A pull request, a merge group, a
// scheduled run, a workflow_dispatch of any other ref and a run outside
// Actions are judged from --base to the checkout's tree. A workflow_dispatch
// of refs/heads/main, which main-bypass-check.yaml starts after a push the
// merge queue never tested, is judged one first-parent commit of --base..HEAD
// at a time, each against its own first parent: each commit on main's
// first-parent line is one merged change, as its pull request's run judged
// it, and the range of one push can hold several. Judged as one change, a pull
// request that adds a route and a later one that edits the README would be
// refused although each passed alone; a commit that does both is still
// refused. main hands run os.Getenv, and a test hands it the environment of
// the run it checks, since the tests themselves run in CI, on main as well.
package main

import (
	"bytes"
	"encoding/json"
	"errors"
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
const migrationsDir = "packages/envoy/internal/dispatch/store/migrations/"

const (
	kindSetting     = "setting"
	kindRoute       = "route"
	kindMountedPath = "mounted path"
	kindMigration   = "migration"
)

type environment func(name string) string
type commandRunner func(dir, name string, args ...string) (stdout []byte, stderr string, exit int)

// A binaryBuilder builds envoy-dispatch at base and at head into tmp. An empty
// head is the checkout's own tree.
type binaryBuilder func(root, base, head, tmp string, command commandRunner) error

func main() {
	os.Exit(run(os.Args[1:], os.Getenv, os.Stdout, os.Stderr, execute, buildDispatchBinaries))
}

func run(args []string, getenv environment, stdout, stderr io.Writer, command commandRunner, build binaryBuilder) int {
	flags := flag.NewFlagSet("dispatch-readme-guard", flag.ContinueOnError)
	flags.SetOutput(stderr)
	base := flags.String("base", "", "the commit the change is merged onto")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if strings.TrimSpace(*base) == "" || flags.NArg() != 0 {
		fmt.Fprintln(stderr, "usage: dispatch-readme-guard --base <commit>")
		return 2
	}
	if getenv("GITHUB_EVENT_NAME") == "workflow_dispatch" && getenv("GITHUB_REF") == "refs/heads/main" {
		return checkEachCommit(*base, stdout, stderr, command, build)
	}
	added, err := check(*base, stdout, command, build)
	if err != nil {
		fmt.Fprintf(stderr, "dispatch-readme-guard: %v\n", err)
		return 2
	}
	if len(added) == 0 {
		fmt.Fprintln(stdout, "dispatch-readme-guard: ok")
		return 0
	}
	refuse(stdout, "", added)
	return 1
}

func refuse(stdout io.Writer, label string, added []string) {
	fmt.Fprintf(stdout, "dispatch-readme-guard: %sleave %s unchanged when adding these identities:\n", label, readme)
	for _, entry := range added {
		fmt.Fprintf(stdout, "  %s\n", entry)
	}
}

// check judges the range from base to the checkout's tree as one change.
func check(base string, stdout io.Writer, command commandRunner, build binaryBuilder) ([]string, error) {
	root, commit, err := readBase(base, command)
	if err != nil {
		return nil, err
	}
	return compare(root, commit, "", "", stdout, command, build)
}

// checkEachCommit judges each first-parent commit from base to HEAD against
// its own first parent, as one change each, and reports each refused commit by
// its short sha and subject. It exits 2 when it could not check a commit,
// whatever the others' verdicts, since the range was not judged whole; else 1
// when it refused one.
func checkEachCommit(base string, stdout, stderr io.Writer, command commandRunner, build binaryBuilder) int {
	root, commit, err := readBase(base, command)
	if err != nil {
		fmt.Fprintf(stderr, "dispatch-readme-guard: %v\n", err)
		return 2
	}
	out, detail, code := command("", "git", "-C", root, "rev-list", "--first-parent", "--reverse", "--no-commit-header", "--format=%H %P%x00%h %s", commit+"..HEAD")
	if code != 0 {
		fmt.Fprintf(stderr, "dispatch-readme-guard: %v\n", commandError("list the commits from "+commit+" to HEAD", detail, code))
		return 2
	}
	lines := slices.Collect(strings.Lines(string(out)))
	fmt.Fprintf(stdout, "dispatch-readme-guard: judging each of the %d first-parent commits from %s to HEAD against its own first parent\n", len(lines), commit)
	refused, failed := false, false
	for i, line := range lines {
		shas, label, _ := strings.Cut(strings.TrimSuffix(line, "\n"), "\x00")
		fields := strings.Fields(shas)
		if len(fields) < 2 {
			// git shows the oldest commit a shallow fetch holds, and a root
			// commit, with no parents: the range is not in the checkout whole.
			fmt.Fprintf(stderr, "dispatch-readme-guard: %s: its first parent is not in this checkout, so the commit cannot be judged against it\n", label)
			failed = true
			continue
		}
		// The newest commit is the checkout's own tree, judged and built where
		// it stands, as a pull request's merge commit is.
		head := fields[0]
		if i == len(lines)-1 {
			head = ""
		}
		added, err := compare(root, fields[1], head, label+": ", stdout, command, build)
		if err != nil {
			fmt.Fprintf(stderr, "dispatch-readme-guard: %s: %v\n", label, err)
			failed = true
			continue
		}
		if len(added) != 0 {
			refuse(stdout, label+": ", added)
			refused = true
		}
	}
	switch {
	case failed:
		return 2
	case refused:
		return 1
	}
	fmt.Fprintln(stdout, "dispatch-readme-guard: ok")
	return 0
}

// readBase answers the repository's root and the commit base names.
func readBase(base string, command commandRunner) (root, commit string, err error) {
	out, detail, code := command("", "git", "rev-parse", "--show-toplevel")
	if code != 0 {
		return "", "", commandError("find the repository root", detail, code)
	}
	root = strings.TrimSuffix(string(out), "\n")
	out, detail, code = command("", "git", "-C", root, "rev-parse", "--verify", "--quiet", "--end-of-options", base+"^{commit}")
	if code != 0 {
		return "", "", commandError(fmt.Sprintf("read base commit %q", base), detail, code)
	}
	return root, strings.TrimSpace(string(out)), nil
}

// compare answers what head adds to base where it also edits the README; an
// empty head is the checkout's tree. label names the change in what it prints.
func compare(root, base, head, label string, stdout io.Writer, command commandRunner, build binaryBuilder) (_ []string, err error) {
	revs := []string{base}
	if head != "" {
		revs = append(revs, head)
	}
	_, detail, code := command("", "git", slices.Concat([]string{"-C", root, "diff", "--quiet"}, revs, []string{"--", readme})...)
	switch code {
	case 0:
		return nil, nil
	case 1:
		// Only a README edit needs the migration list and the two server builds.
	default:
		return nil, commandError("git diff for "+readme, detail, code)
	}

	out, detail, code := command("", "git", slices.Concat([]string{"-C", root, "diff", "--name-only", "-z", "--no-renames", "--diff-filter=A"}, revs, []string{"--", migrationsDir})...)
	if code != 0 {
		return nil, commandError("git diff for "+migrationsDir, detail, code)
	}
	var added []string
	for name := range strings.SplitSeq(string(out), "\x00") {
		if name != "" {
			id := identity{kind: kindMigration, path: filepath.Base(name)}
			added = append(added, id.String())
		}
	}

	tmp, err := os.MkdirTemp("", "dispatch-readme-guard-")
	if err != nil {
		return nil, fmt.Errorf("create the build directory: %w", err)
	}
	defer func() {
		if removeErr := os.RemoveAll(tmp); removeErr != nil {
			err = errors.Join(err, fmt.Errorf("remove the build directory: %w", removeErr))
		}
	}()
	if err := build(root, base, head, tmp, command); err != nil {
		return nil, err
	}

	before, compareMounted, err := readIdentities("base", filepath.Join(tmp, "base"), command)
	if err != nil {
		return nil, err
	}
	after, _, err := readIdentities("head", filepath.Join(tmp, "head"), command)
	if err != nil {
		return nil, err
	}
	if !compareMounted {
		fmt.Fprintf(stdout, "dispatch-readme-guard: %smounted paths were not compared because the base binary predates mounted-paths.\n", label)
	}
	for id := range after {
		if id.kind == kindMountedPath && !compareMounted {
			continue
		}
		if _, exists := before[id]; !exists {
			added = append(added, id.String())
		}
	}
	sort.Strings(added)
	return added, nil
}

func buildDispatchBinaries(root, base, head, tmp string, command commandRunner) error {
	if err := buildDispatchBinary(root, "base", base, tmp, command); err != nil {
		return err
	}
	return buildDispatchBinary(root, "head", head, tmp, command)
}

// buildDispatchBinary builds envoy-dispatch at commit into tmp/side, in a
// worktree of the commit; an empty commit is the checkout's tree, built where
// it stands.
func buildDispatchBinary(root, side, commit, tmp string, command commandRunner) (err error) {
	tree := root
	if commit != "" {
		tree = filepath.Join(tmp, side+"-worktree")
		_, detail, code := command("", "git", "-C", root, "worktree", "add", "--detach", tree, commit)
		defer func() {
			_, removeDetail, removeCode := command("", "git", "-C", root, "worktree", "remove", "--force", tree)
			// A failed add may never have registered the worktree. Keep its error.
			if code == 0 && removeCode != 0 {
				err = errors.Join(err, commandError("remove the "+side+" worktree", removeDetail, removeCode))
			}
		}()
		if code != 0 {
			return commandError("check out "+side+" commit "+commit, detail, code)
		}
	}
	_, detail, code := command(filepath.Join(tree, "packages/envoy"), "go", "build", "-o", filepath.Join(tmp, side), "./cmd/dispatch")
	if code != 0 {
		return commandError("build "+side+" envoy-dispatch", detail, code)
	}
	return nil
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

func readIdentities(side, bin string, command commandRunner) (map[identity]struct{}, bool, error) {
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
	if side == "base" && code == 2 && strings.Contains(detail, "unknown subcommand") {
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

func execute(dir, name string, args ...string) ([]byte, string, int) {
	var stderr bytes.Buffer
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	code := cmd.ProcessState.ExitCode()
	detail := strings.TrimSpace(stderr.String())
	if err != nil && code <= 0 {
		// A process that never starts, or fails while its output is read,
		// must not look like a successful command or a Git diff exit 1.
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
