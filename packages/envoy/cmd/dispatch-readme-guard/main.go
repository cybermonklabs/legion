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
//
// The command reads no git. It reads the range's facts, which bazel/git-range.sh
// writes before the build (the git_facts repository readme_guard_range,
// bazel/git_facts.bzl), and which name those changes:
//
//	dispatch-readme-guard --range <range>/state
//
// state is unset or none where the run names no base, unchanged where the
// README is the base's, or changed; under changed, steps holds each change to
// judge, and trees/<label>.tar the files of each revision below or at a change
// that it builds the server at (the base, base, or an entry of the range,
// entry-<n>), whose modules the directory range_modules_<label> beside range
// holds as a GOPROXY=file:// tree. The working tree, head, is the copy of the
// target's declared files that LEGION_TEST_CHECKOUT names (the source_tree
// tool), built with the go tool's module tree. A relative <range> is read below
// TEST_SRCDIR, as Bazel's runfiles path of the state file.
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

// The labels of the revisions a step names: the base, the working tree, and
// each entry of a merged range, entry-<n>.
const (
	labelBase = "base"
	labelHead = "head"
)

type commandRunner func(dir, name string, args ...string) (stdout []byte, stderr string, exit int)

// A binaryBuilder builds envoy-dispatch at the revision label names to the
// path out.
type binaryBuilder func(label, out string) error

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr, execute, nil))
}

// run judges the range the facts at --range name. With a nil build, it builds
// each revision with go (buildDispatchBinaries).
func run(args []string, stdout, stderr io.Writer, command commandRunner, build binaryBuilder) int {
	flags := flag.NewFlagSet("dispatch-readme-guard", flag.ContinueOnError)
	flags.SetOutput(stderr)
	statePath := flags.String("range", "", "the state file of the range's facts (bazel/git-range.sh)")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if strings.TrimSpace(*statePath) == "" || flags.NArg() != 0 {
		fmt.Fprintln(stderr, "usage: dispatch-readme-guard --range <range>/state")
		return 2
	}
	path := *statePath
	if !filepath.IsAbs(path) {
		path = filepath.Join(os.Getenv("TEST_SRCDIR"), path)
	}
	facts, err := readRange(filepath.Dir(path))
	if err != nil {
		fmt.Fprintf(stderr, "dispatch-readme-guard: %v\n", err)
		return 2
	}
	if build == nil {
		build = buildDispatchBinaries(facts.dir, os.Getenv("LEGION_TEST_CHECKOUT"))
	}
	refused, err := check(facts, stdout, command, build)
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

// A step is one change: the labels of the revision below it and of its own,
// its commit and subject where it is an entry of a merged range, whether it
// edits the README, and whether the README is all it changes.
type step struct {
	entry, subject, before, after string
	editsREADME, onlyREADME       bool
}

// rangeFacts are the facts of a range: the directory that holds them, whether
// the README differs from the base's, and the steps to judge where it does.
type rangeFacts struct {
	dir     string
	changed bool
	steps   []step
}

// readRange reads the facts bazel/git-range.sh wrote to dir. A run with no
// base, facts it cannot read, and a step that builds a revision the facts hold
// no tree of are errors: a guard that read no range has judged nothing.
func readRange(dir string) (rangeFacts, error) {
	facts := rangeFacts{dir: dir}
	raw, err := os.ReadFile(filepath.Join(dir, "state"))
	if err != nil {
		return facts, fmt.Errorf("read the range's state: %w", err)
	}
	switch state := strings.TrimSpace(string(raw)); state {
	case "unchanged":
		return facts, nil
	case "changed":
		facts.changed = true
	case "unset":
		return facts, errors.New("this run names no change base: LEGION_BASE_SHA is not set, so the README cannot be compared with the base's; the targets job writes the base to base.txt and the leg exports it to Bazel, whose range facts read it (bazel/git_facts.bzl); outside CI, run bazel test with --repo_env=LEGION_BASE_SHA=<commit>")
	case "none":
		return facts, errors.New("this run has no base (CI_COMPARISON_KIND=none), so the README cannot be compared with the base's")
	default:
		return facts, fmt.Errorf("the range's state is %q, which is no state bazel/git-range.sh writes", state)
	}
	raw, err = os.ReadFile(filepath.Join(dir, "steps"))
	if err != nil {
		return facts, fmt.Errorf("read the range's steps: %w", err)
	}
	fields := strings.Split(string(raw), "\x00")
	if len(fields) < 7 || fields[len(fields)-1] != "" || (len(fields)-1)%6 != 0 {
		return facts, fmt.Errorf("the range's steps are %d fields, not records of six ended by a NUL", len(fields)-1)
	}
	entries := map[string]string{}
	for i := 0; i+6 < len(fields); i += 6 {
		s := step{entry: fields[i], subject: fields[i+1], before: fields[i+2], after: fields[i+3]}
		for _, flagField := range []struct {
			value string
			into  *bool
		}{{fields[i+4], &s.editsREADME}, {fields[i+5], &s.onlyREADME}} {
			switch flagField.value {
			case "1":
				*flagField.into = true
			case "0":
			default:
				return facts, fmt.Errorf("step %d of the range holds %q where 1 or 0 belongs", i/6+1, flagField.value)
			}
		}
		for _, label := range []string{s.before, s.after} {
			if label != labelBase && label != labelHead && !strings.HasPrefix(label, "entry-") {
				return facts, fmt.Errorf("step %d of the range names the revision %q, which is no label bazel/git-range.sh writes", i/6+1, label)
			}
		}
		if strings.HasPrefix(s.after, "entry-") {
			entries[s.after] = s.entry
		}
		if s.editsREADME && !s.onlyREADME {
			for _, label := range []string{s.before, s.after} {
				if label == labelHead {
					continue
				}
				if info, err := os.Stat(filepath.Join(dir, "trees", label+".tar")); err != nil || !info.Mode().IsRegular() {
					return facts, fmt.Errorf("the range holds no tree of %s, which step %d builds the server at", label, i/6+1)
				}
			}
		}
		facts.steps = append(facts.steps, s)
	}
	for i, s := range facts.steps {
		if strings.HasPrefix(s.before, "entry-") {
			if _, ok := entries[s.before]; !ok {
				return facts, fmt.Errorf("step %d of the range starts at %s, which no step of the range ends at", i+1, s.before)
			}
		}
	}
	return facts, nil
}

func check(facts rangeFacts, stdout io.Writer, command commandRunner, build binaryBuilder) (_ []refusal, err error) {
	if !facts.changed {
		// Only a README edit needs server builds.
		return nil, nil
	}
	// Each revision is named as before: base, head, or the entry's commit.
	commits := map[string]string{}
	for _, s := range facts.steps {
		if strings.HasPrefix(s.after, "entry-") {
			commits[s.after] = s.entry
		}
	}
	name := func(label string) string {
		if commit, ok := commits[label]; ok {
			return commit
		}
		return label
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
	// Each revision is built once: an entry's own build is the build below the
	// entry after it.
	built := make(map[string]string)
	binary := func(label string) (string, error) {
		if bin, ok := built[label]; ok {
			return bin, nil
		}
		bin := filepath.Join(tmp, name(label))
		if err := build(label, bin); err != nil {
			return "", err
		}
		built[label] = bin
		return bin, nil
	}

	var refused []refusal
	for _, s := range facts.steps {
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
		before, compareMounted, err := readIdentities(name(s.before), beforeBin, true, command)
		if err != nil {
			return nil, err
		}
		after, _, err := readIdentities(name(s.after), afterBin, false, command)
		if err != nil {
			return nil, err
		}
		if !compareMounted {
			fmt.Fprintf(stdout, "dispatch-readme-guard: mounted paths were not compared because the %s binary predates mounted-paths.\n", name(s.before))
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
			refusedName := ""
			if s.entry != "" {
				refusedName = s.entry + " (" + s.subject + ")"
			}
			refused = append(refused, refusal{name: refusedName, added: added})
		}
	}
	return refused, nil
}

// buildDispatchBinaries builds envoy-dispatch with go: the working tree from
// root, the copy of the target's declared files, with the go tool's module tree
// (GOPROXY as the go tool sets it), and another revision from its tree in the
// range's facts, trees/<label>.tar, unpacked, with the module tree beside the
// facts, range_modules_<label>, as GOPROXY. Each builds in the workspace its
// tree's go.work makes, with -trimpath: a package's compile then does not hang
// on the directory of its tree, so one revision's build reuses each package the
// other compiled from the same bytes (the go tool's one build cache).
func buildDispatchBinaries(rangeDir, root string) binaryBuilder {
	return func(label, out string) error {
		tree := root
		env := os.Environ()
		if label != labelHead {
			tree = out + ".tree"
			if err := os.MkdirAll(tree, 0o755); err != nil {
				return fmt.Errorf("make the tree of %s: %w", label, err)
			}
			if output, err := exec.Command("tar", "-x", "-f", filepath.Join(rangeDir, "trees", label+".tar"), "-C", tree).CombinedOutput(); err != nil {
				return fmt.Errorf("unpack the tree of %s: %w: %s", label, err, strings.TrimSpace(string(output)))
			}
			proxy, err := filepath.Abs(filepath.Join(filepath.Dir(rangeDir), "range_modules_"+label))
			if err != nil {
				return fmt.Errorf("find the modules of %s: %w", label, err)
			}
			if info, err := os.Stat(proxy); err != nil || !info.IsDir() {
				return fmt.Errorf("the range holds no modules of %s at %s", label, proxy)
			}
			env = append(env, "GOPROXY=file://"+proxy)
		} else if root == "" {
			return errors.New("LEGION_TEST_CHECKOUT names no copy of the working tree to build the head from: the target names the source_tree tool")
		}
		cmd := exec.Command("go", "build", "-trimpath", "-o", out, "./cmd/dispatch")
		cmd.Dir = filepath.Join(tree, "packages/envoy")
		cmd.Env = env
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		if err := cmd.Run(); err != nil {
			code := -1
			if cmd.ProcessState != nil {
				code = cmd.ProcessState.ExitCode()
			}
			detail := strings.TrimSpace(stderr.String())
			if detail == "" {
				detail = err.Error()
			}
			return commandError("build "+filepath.Base(out)+" envoy-dispatch", detail, code)
		}
		return nil
	}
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
