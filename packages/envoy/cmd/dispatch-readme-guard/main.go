// Command dispatch-readme-guard refuses an edit to the Dispatch server README whose added lines
// hold the literal name of a setting, the path of a route or the pattern of a mounted path that
// the tree adds. Each of those is documented in one generated place - a setting's row in
// cmd/dispatch/settings_<feature>.go, which `envoy-dispatch settings` prints and the configuration
// reference is generated from, and a route in the OpenAPI document - so a README sentence about a
// new one is a second copy that drifts. It reads names, not meaning: a sentence that speaks of an
// added identity without its name passes, and keeping the README to the generated places is left
// to its review. An edit whose added lines hold none of those names passes, a deletion of text
// about an identity the tree removes among them.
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
	"sort"
	"strings"
)

const readme = "packages/envoy/cmd/dispatch/README.md"

const (
	kindSetting     = "setting"
	kindRoute       = "route"
	kindMountedPath = "mounted path"
)

type commandRunner func(dir, name string, args ...string) (stdout []byte, stderr string, exit int)
type binaryBuilder func(root, base, tmp string, command commandRunner) error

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
	patch, detail, code := command("", "git", "-C", root, "diff", commit, "--", readme)
	switch code {
	case 0:
		if len(patch) == 0 {
			return nil, nil
		}
	default:
		return nil, commandError("git diff for "+readme, detail, code)
	}
	// Only a README edit needs the two server builds, and only the lines it adds can document an
	// identity the tree adds.
	documented := addedREADMEText(string(patch))

	tmp, err := os.MkdirTemp("", "dispatch-readme-guard-")
	if err != nil {
		return nil, fmt.Errorf("create the build directory: %w", err)
	}
	defer func() {
		if removeErr := os.RemoveAll(tmp); removeErr != nil {
			err = errors.Join(err, fmt.Errorf("remove the build directory: %w", removeErr))
		}
	}()
	if err := build(root, commit, tmp, command); err != nil {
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
		fmt.Fprintln(stdout, "dispatch-readme-guard: mounted paths were not compared because the base binary predates mounted-paths.")
	}
	var added []string
	for id := range after {
		if id.kind == kindMountedPath && !compareMounted {
			continue
		}
		if _, exists := before[id]; exists || !strings.Contains(documented, id.token()) {
			continue
		}
		added = append(added, id.String())
	}
	sort.Strings(added)
	return added, nil
}

// addedREADMEText is every line the patch adds, joined: the lines that start with one `+` and are
// not the `+++` header. A line the patch removes documents nothing, since it will not be in the
// README the reader reads.
func addedREADMEText(patch string) string {
	var added strings.Builder
	for line := range strings.Lines(patch) {
		if strings.HasPrefix(line, "+") && !strings.HasPrefix(line, "+++") {
			added.WriteString(line[1:])
		}
	}
	return added.String()
}

func buildDispatchBinaries(root, base, tmp string, command commandRunner) (err error) {
	worktree := filepath.Join(tmp, "worktree")
	_, detail, code := command("", "git", "-C", root, "worktree", "add", "--detach", worktree, base)
	defer func() {
		_, removeDetail, removeCode := command("", "git", "-C", root, "worktree", "remove", "--force", worktree)
		// A failed add may never have registered the worktree. Keep its error.
		if code == 0 && removeCode != 0 {
			err = errors.Join(err, commandError("remove the base worktree", removeDetail, removeCode))
		}
	}()
	if code != 0 {
		return commandError("check out base commit "+base, detail, code)
	}
	for _, side := range []struct{ name, tree string }{{"base", worktree}, {"head", root}} {
		_, detail, code := command(filepath.Join(side.tree, "packages/envoy"), "go", "build", "-o", filepath.Join(tmp, side.name), "./cmd/dispatch")
		if code != 0 {
			return commandError("build "+side.name+" envoy-dispatch", detail, code)
		}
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

// token is what a README sentence about this identity holds: a setting's name, and a route's or
// a mounted path's pattern. A sentence that documents the identity cannot leave it out, and a
// sentence that holds it is about it, so the guard reads an added line as documenting each
// identity whose token it holds.
func (id identity) token() string { return id.path }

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
