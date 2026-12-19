// Command dispatch-readme-guard refuses an edit to the Dispatch server README
// when the same change also adds a setting, a route, or a mounted path.
//
// On a run that checks a merged range, which the test leg marks with
// REGISTRY_MODE=merged-range (a merge group, a dispatch of main, the merge bot's
// group route: .github/scripts/ci-leg.sh), HEAD holds one commit for each pull
// request the range lands, each on the entry ahead of it. There each
// first-parent entry of base..HEAD is a change of its own, judged against the
// entry below it: a README edit is refused only beside an identity that its own
// entry adds, not one that an entry ahead of it adds, and an entry that changes
// only the README is judged without a build, since it can add no identity. The
// last entry also holds the working tree's edits. Every other run (a pull
// request's merge commit, a train's dispatch, a branch tip that a dispatch or a
// person checks) is one change, the working tree against base, since its
// first-parent commits need not be changes of their own: a branch can add a
// route in one commit and edit the README in the next, or merge a main that did
// both.
package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/openapifiles"
)

const readme = "packages/envoy/cmd/dispatch/README.md"

// testHooksDocument is the test hooks' OpenAPI document, whose committed entries hold the hook
// routes a tree's dispatchd-test serves: neither public document a build prints lists them.
const testHooksDocument = "packages/contracts/schemas/dispatch-openapi-test-hooks.json"

const (
	kindSetting     = "setting"
	kindRoute       = "route"
	kindMountedPath = "mounted path"
)

type commandRunner func(dir, name string, args ...string) (stdout []byte, stderr string, exit int)

// A binaryBuilder builds envoy-dispatch at revision, or from the working tree at
// root where revision is "", to the path out.
type binaryBuilder func(root, revision, out string, command commandRunner) error

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr, execute, buildDispatchBinaries))
}

func run(args []string, stdout, stderr io.Writer, command commandRunner, build binaryBuilder) int {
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
	refused, err := check(*base, stdout, command, build)
	if err != nil {
		fmt.Fprintf(stderr, "dispatch-readme-guard: %v\n", err)
		return 2
	}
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

// A refusal names the entry that edits the README, by its commit and subject,
// and the identities it adds. Its name is "" where the run judges one change.
type refusal struct {
	name  string
	added []string
}

// A step is one change: the revision below it and its own, "" for the working
// tree, its commit where it is an entry of a merged range, whether it edits the
// README, and whether the README is all it changes.
type step struct {
	entry, before, after string
	editsREADME          bool
	onlyREADME           bool
}

func check(base string, stdout io.Writer, command commandRunner, build binaryBuilder) (_ []refusal, err error) {
	out, detail, code := command("", "git", "rev-parse", "--show-toplevel")
	if code != 0 {
		return nil, commandError("find the repository root", detail, code)
	}
	root := strings.TrimSuffix(string(out), "\n")
	out, detail, code = command("", "git", "-C", root, "rev-parse", "--verify", "--quiet", "--end-of-options", base+"^{commit}")
	if code != 0 {
		return nil, commandError(fmt.Sprintf("read base commit %q", base), detail, code)
	}
	commit := strings.TrimSpace(string(out))
	edited, err := readmeDiffers(root, command, commit)
	if err != nil || !edited {
		// Only a README edit needs server builds.
		return nil, err
	}
	steps, err := changeSteps(root, commit, command, os.Getenv("REGISTRY_MODE") == "merged-range")
	if err != nil {
		return nil, err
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
	// Each revision is built once, as "base", "head" or its commit: an entry's
	// own build is the build below the entry after it.
	label := func(revision string) string {
		switch revision {
		case commit:
			return "base"
		case "":
			return "head"
		}
		return revision
	}
	built := make(map[string]string)
	binary := func(revision string) (string, error) {
		if bin, ok := built[revision]; ok {
			return bin, nil
		}
		bin := filepath.Join(tmp, label(revision))
		if err := build(root, revision, bin, command); err != nil {
			return "", err
		}
		built[revision] = bin
		return bin, nil
	}

	var refused []refusal
	for _, s := range steps {
		if !s.editsREADME || s.onlyREADME {
			continue
		}
		beforeBin, err := binary(s.before)
		if err != nil {
			return nil, err
		}
		afterBin, err := binary(s.after)
		if err != nil {
			return nil, err
		}
		before, compareMounted, err := readIdentities(label(s.before), beforeBin, true, command)
		if err != nil {
			return nil, err
		}
		after, _, err := readIdentities(label(s.after), afterBin, false, command)
		if err != nil {
			return nil, err
		}
		if !compareMounted {
			fmt.Fprintf(stdout, "dispatch-readme-guard: mounted paths were not compared because the %s binary predates mounted-paths.\n", label(s.before))
		}
		var added []string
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
			name := ""
			if s.entry != "" {
				out, detail, code := command("", "git", "-C", root, "log", "-1", "--format=%s", s.entry)
				if code != 0 {
					return nil, commandError("read the subject of "+s.entry, detail, code)
				}
				name = s.entry + " (" + strings.TrimSpace(string(out)) + ")"
			}
			refused = append(refused, refusal{name: name, added: added})
		}
	}
	return refused, nil
}

// readmeDiffers reports whether the README differs between from and to, or
// between from and the working tree where to is omitted.
func readmeDiffers(root string, command commandRunner, from string, to ...string) (bool, error) {
	args := append(append([]string{"-C", root, "diff", "--quiet", from}, to...), "--", readme)
	_, detail, code := command("", "git", args...)
	switch code {
	case 0:
		return false, nil
	case 1:
		return true, nil
	}
	return false, commandError("git diff for "+readme, detail, code)
}

// changeSteps lists the changes to judge, which the caller has found edit the
// README between commit and the working tree. Unless the run splits a merged
// range (split), that is one change, unnamed: the working tree against commit.
// A run that splits lists the entries of commit..HEAD along the first parent,
// one entry or many, each against the one below it, with whether each edits the
// README and whether that is all it changes. A merged range with no entry, where
// HEAD is commit and the edit is the working tree's alone, is the one change too.
func changeSteps(root, commit string, command commandRunner, split bool) ([]step, error) {
	whole := []step{{before: commit, after: "", editsREADME: true}}
	if !split {
		return whole, nil
	}
	out, detail, code := command("", "git", "-C", root, "rev-list", "--first-parent", "--reverse", commit+"..HEAD")
	if code != 0 {
		return nil, commandError("list the entries of "+commit+"..HEAD", detail, code)
	}
	entries := strings.Fields(string(out))
	if len(entries) == 0 {
		return whole, nil
	}
	steps := make([]step, 0, len(entries))
	before := commit
	for i, entry := range entries {
		after, to := entry, []string{entry}
		if i == len(entries)-1 {
			after, to = "", nil
		}
		s := step{entry: entry, before: before, after: after}
		edits, err := readmeDiffers(root, command, before, to...)
		if err != nil {
			return nil, err
		}
		if edits {
			s.editsREADME = true
			args := append(append([]string{"-C", root, "diff", "--name-only", before}, to...), "--")
			out, detail, code := command("", "git", args...)
			if code != 0 {
				return nil, commandError("list the files entry "+entry+" changes", detail, code)
			}
			s.onlyREADME = strings.TrimSpace(string(out)) == readme
		}
		steps = append(steps, s)
		before = entry
	}
	return steps, nil
}

func buildDispatchBinaries(root, revision, out string, command commandRunner) (err error) {
	tree := root
	if revision != "" {
		tree = out + ".worktree"
		_, detail, code := command("", "git", "-C", root, "worktree", "add", "--detach", tree, revision)
		defer func() {
			_, removeDetail, removeCode := command("", "git", "-C", root, "worktree", "remove", "--force", tree)
			// A failed add may never have registered the worktree. Keep its error.
			if code == 0 && removeCode != 0 {
				err = errors.Join(err, commandError("remove the worktree of "+revision, removeDetail, removeCode))
			}
		}()
		if code != 0 {
			return commandError("check out commit "+revision, detail, code)
		}
	}
	tagged, err := treeHoldsTestHooks(tree)
	if err != nil {
		return fmt.Errorf("read the build constraints of %s: %w", filepath.Base(out), err)
	}
	// A tree that holds the testhooks tag is built as dispatchd-test, so its settings list the
	// DISPATCH_TEST_* settings its test hooks take, as a tree from before the tag lists them untagged.
	args := []string{"build"}
	if tagged {
		args = append(args, "-tags", "testhooks")
	}
	args = append(args, "-o", out, "./cmd/dispatch")
	_, detail, code := command(filepath.Join(tree, "packages/envoy"), "go", args...)
	if code != 0 {
		return commandError("build "+filepath.Base(out)+" envoy-dispatch", detail, code)
	}
	return copyTestHookEntries(tree, out)
}

var testHooksBuildLine = regexp.MustCompile(`^//go:build (.*[^[:alnum:]_.])?testhooks([^[:alnum:]_.]|$)`)

// treeHoldsTestHooks uses the tag rule in packages/envoy/scripts/build-dispatch-build.sh: the tree
// holds the tag when a Go file of its packages/envoy/cmd/dispatch names testhooks in its build line.
// Build constraints end at the package clause, so the rest of each file is not read.
func treeHoldsTestHooks(tree string) (bool, error) {
	directory := filepath.Join(tree, "packages/envoy/cmd/dispatch")
	entries, err := os.ReadDir(directory)
	if err != nil {
		return false, err
	}
	files := 0
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") {
			continue
		}
		files++
		tagged, err := fileHoldsTestHooks(filepath.Join(directory, entry.Name()))
		if err != nil || tagged {
			return tagged, err
		}
	}
	if files == 0 {
		return false, fmt.Errorf("%s has no Go files", directory)
	}
	return false, nil
}

func fileHoldsTestHooks(path string) (bool, error) {
	file, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer file.Close()
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		line := scanner.Text()
		if strings.HasPrefix(line, "package ") {
			break
		}
		if testHooksBuildLine.MatchString(line) {
			return true, nil
		}
	}
	if err := scanner.Err(); err != nil {
		return false, fmt.Errorf("read %s: %w", path, err)
	}
	return false, nil
}

// copyTestHookEntries writes tree's test hooks' document, assembled from its committed entries, to
// out's hooksFile, where readIdentities reads the hook routes beside the build's own tables. A tree
// with no entry directory has no hooks document and writes none; a present but incomplete document
// fails the check.
func copyTestHookEntries(tree, out string) error {
	path := filepath.Join(tree, testHooksDocument)
	if _, err := os.Stat(openapifiles.Directory(path)); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return fmt.Errorf("read the test-hook OpenAPI entries of %s: %w", filepath.Base(out), err)
	}
	document, err := openapifiles.Read(path)
	if err != nil {
		return fmt.Errorf("read the test-hook OpenAPI entries of %s: %w", filepath.Base(out), err)
	}
	if err := os.WriteFile(hooksFile(out), document, 0o644); err != nil {
		return fmt.Errorf("keep the test-hook OpenAPI document of %s: %w", filepath.Base(out), err)
	}
	return nil
}

// hooksFile is where copyTestHookEntries keeps the test hooks' document of the build at bin.
func hooksFile(bin string) string { return bin + ".test-hooks.json" }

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
			addRouteIdentities(ids, scope, path, item)
		}
		if len(ids) == before {
			return nil, false, fmt.Errorf("%s printed no rows", label)
		}
	}
	if err := readTestHookIdentities(side, hooksFile(bin), ids); err != nil {
		return nil, false, err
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

// addRouteIdentities adds each operation of item at path. The public documents and the hooks'
// document use the same method filter and identity columns, so a hook that moves out of the public
// document into the hooks' document does not count as an added route.
func addRouteIdentities(ids map[identity]struct{}, scope, path string, item map[string]ignoredJSON) {
	for key := range item {
		method := strings.ToLower(key)
		switch method {
		case "get", "put", "post", "delete", "options", "head", "patch", "trace":
			ids[identity{kind: kindRoute, scope: scope, method: strings.ToUpper(method), path: path}] = struct{}{}
		}
	}
}

// readTestHookIdentities adds the hook routes of the test hooks' document kept at path
// (copyTestHookEntries), each at the version its path names; a build kept no such file where its
// tree has no hooks document.
func readTestHookIdentities(side, path string, ids map[identity]struct{}) error {
	document, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return fmt.Errorf("read %s test-hook OpenAPI document: %w", side, err)
	}
	var routes struct {
		Paths map[string]map[string]ignoredJSON `json:"paths"`
	}
	if err := json.Unmarshal(document, &routes); err != nil {
		return fmt.Errorf("read %s test-hook OpenAPI JSON: %w", side, err)
	}
	for path, item := range routes.Paths {
		var scope string
		switch {
		case path == "/api/v1" || strings.HasPrefix(path, "/api/v1/"):
			scope = "v1"
		case path == "/api/v2" || strings.HasPrefix(path, "/api/v2/"):
			scope = "v2"
		default:
			continue
		}
		addRouteIdentities(ids, scope, path, item)
	}
	return nil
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
