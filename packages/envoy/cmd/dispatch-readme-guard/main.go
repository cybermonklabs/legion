// Command dispatch-readme-guard refuses an edit to the Dispatch server README
// when the tree also adds a setting, a route, or a mounted path.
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
const testHooksDocument = "packages/contracts/schemas/dispatch-openapi-test-hooks.json"

const (
	kindSetting     = "setting"
	kindRoute       = "route"
	kindMountedPath = "mounted path"
)

type commandRunner func(dir, name string, args ...string) (stdout []byte, stderr string, exit int)
type binaryBuilder func(root, base, tmp string, command commandRunner) (cleanup func() error, err error)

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
	added, err := check(*base, stdout, command, build)
	if err != nil {
		fmt.Fprintf(stderr, "dispatch-readme-guard: %v\n", err)
		return 2
	}
	if len(added) == 0 {
		fmt.Fprintln(stdout, "dispatch-readme-guard: ok")
		return 0
	}
	fmt.Fprintf(stdout, "dispatch-readme-guard: leave %s unchanged when adding these identities:\n", readme)
	for _, entry := range added {
		fmt.Fprintf(stdout, "  %s\n", entry)
	}
	return 1
}

func check(base string, stdout io.Writer, command commandRunner, build binaryBuilder) (_ []string, err error) {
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
	_, detail, code = command("", "git", "-C", root, "diff", "--quiet", commit, "--", readme)
	switch code {
	case 0:
		return nil, nil
	case 1:
		// Only a README edit needs the two server builds.
	default:
		return nil, commandError("git diff for "+readme, detail, code)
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
	cleanup, err := build(root, commit, tmp, command)
	if cleanup != nil {
		defer func() { err = errors.Join(err, cleanup()) }()
	}
	if err != nil {
		return nil, err
	}

	before, compareMounted, err := readIdentities("base", filepath.Join(tmp, "base"), filepath.Join(tmp, "worktree"), command)
	if err != nil {
		return nil, err
	}
	after, _, err := readIdentities("head", filepath.Join(tmp, "head"), root, command)
	if err != nil {
		return nil, err
	}
	if !compareMounted {
		fmt.Fprintln(stdout, "dispatch-readme-guard: mounted paths were not compared because the base binary predates mounted-paths.")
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
	sort.Strings(added)
	return added, nil
}

func buildDispatchBinaries(root, base, tmp string, command commandRunner) (func() error, error) {
	worktree := filepath.Join(tmp, "worktree")
	_, detail, code := command("", "git", "-C", root, "worktree", "add", "--detach", worktree, base)
	// The caller keeps the worktree until its hook entries have been read.
	cleanup := func() error {
		_, removeDetail, removeCode := command("", "git", "-C", root, "worktree", "remove", "--force", worktree)
		// A failed add may never have registered the worktree. Keep its error.
		if code == 0 && removeCode != 0 {
			return commandError("remove the base worktree", removeDetail, removeCode)
		}
		return nil
	}
	if code != 0 {
		return cleanup, commandError("check out base commit "+base, detail, code)
	}
	for _, side := range []struct{ name, tree string }{{"base", worktree}, {"head", root}} {
		tagged, err := treeHoldsTestHooks(side.tree)
		if err != nil {
			return cleanup, fmt.Errorf("read %s build constraints: %w", side.name, err)
		}
		args := []string{"build"}
		if tagged {
			args = append(args, "-tags", "testhooks")
		}
		args = append(args, "-o", filepath.Join(tmp, side.name), "./cmd/dispatch")
		_, detail, code := command(filepath.Join(side.tree, "packages/envoy"), "go", args...)
		if code != 0 {
			return cleanup, commandError("build "+side.name+" envoy-dispatch", detail, code)
		}
	}
	return cleanup, nil
}

var testHooksBuildLine = regexp.MustCompile(`^//go:build (.*[^[:alnum:]_.])?testhooks([^[:alnum:]_.]|$)`)

// treeHoldsTestHooks uses the tag rule in packages/envoy/scripts/build-dispatch-build.sh.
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

type routeTable struct {
	Paths map[string]map[string]ignoredJSON `json:"paths"`
}

func readIdentities(side, bin, tree string, command commandRunner) (map[identity]struct{}, bool, error) {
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
		var routes routeTable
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
	if err := readTestHookIdentities(side, tree, ids); err != nil {
		return nil, false, err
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

// Both documents use the same method filter and identity columns, so moving a
// hook out of the public document does not count as adding a route.
func addRouteIdentities(ids map[identity]struct{}, scope, path string, item map[string]ignoredJSON) {
	for key := range item {
		method := strings.ToLower(key)
		switch method {
		case "get", "put", "post", "delete", "options", "head", "patch", "trace":
			ids[identity{kind: kindRoute, scope: scope, method: strings.ToUpper(method), path: path}] = struct{}{}
		}
	}
}

func readTestHookIdentities(side, tree string, ids map[identity]struct{}) error {
	path := filepath.Join(tree, testHooksDocument)
	// Only a missing entry directory means this tree has no hooks document.
	// A present but incomplete document must still fail the check.
	if _, err := os.Stat(openapifiles.Directory(path)); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return fmt.Errorf("read %s test-hook OpenAPI entries: %w", side, err)
	}
	out, err := openapifiles.Read(path)
	if err != nil {
		return fmt.Errorf("read %s test-hook OpenAPI entries: %w", side, err)
	}
	var routes routeTable
	if err := json.Unmarshal(out, &routes); err != nil {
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
