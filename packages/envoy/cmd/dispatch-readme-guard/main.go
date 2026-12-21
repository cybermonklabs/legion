// Command dispatch-readme-guard refuses an edit to the Dispatch server README
// when the same change also adds a setting, a route, a mounted path, or a
// migration.
//
// On a run that checks a merged range, which the test leg marks with
// REGISTRY_MODE=merged-range (a merge group, a dispatch of main, the merge bot's
// group route: .github/scripts/ci-leg.sh), HEAD holds the changes the range
// lands on the first-parent line above the base. There each first-parent entry
// of base..HEAD is a change of its own, judged against the entry below it: a
// README edit is refused only beside an identity that its own entry adds, not
// one that an entry ahead of it adds, and an entry that changes only the README
// is judged without a build, since it can add no identity. An entry that edits
// the README is judged though a later entry puts the README back, since each
// entry is a merged change of its own. A merge of two parents is such an entry:
// one pull request merged onto the entry below, as each member of a train is.
// An entry of three parents or more with a parent after the first that the
// base's history lacks merges pull requests at once, as `jj new main A B C`
// makes, and is not judged as one change: each such parent is judged on its
// own, as its pull request's run judges its change, from its merge base with
// the entry's first parent, the base and any other such parent it holds, to
// that parent. What the merge commit itself adds beyond its parents is judged
// by none of them; an integration's own edits never land. Such a parent that is
// itself a merge of pull requests is one change, by design: a branch of
// stacked pull requests merges others too, and is one pull request's change,
// so an integration holds each pull request's head as a parent of its own. A
// merge of main into a branch, whose other parents the base's history holds,
// is an entry as before. The last entry also holds the working tree's edits,
// and above a merge of pull requests they are a change of their own. Every
// other run (a pull request's merge commit, a train's dispatch, a branch tip
// that a dispatch or a person checks) is one change, the working tree against
// base, since its first-parent commits need not be changes of their own: a
// branch can add a route in one commit and edit the README in the next, or
// merge a main that did both.
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"maps"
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

type commandRunner func(dir, name string, args ...string) (stdout []byte, stderr string, exit int)

// A binaryResolver names the envoy-dispatch built at revision, or from the working tree where
// revision is "".
type binaryResolver func(revision string) (string, error)

// A resolverOpener opens the builds the command was handed: head, the working tree's, and
// manifest, the declared builds of the revisions below it (declaredBuilds).
type resolverOpener func(head, manifest string) (binaryResolver, error)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr, execute, declaredBuilds))
}

func run(args []string, stdout, stderr io.Writer, command commandRunner, open resolverOpener) int {
	flags := flag.NewFlagSet("dispatch-readme-guard", flag.ContinueOnError)
	flags.SetOutput(stderr)
	base := flags.String("base", "", "the commit the change is merged onto")
	head := flags.String("head", "", "envoy-dispatch built from the working tree")
	builds := flags.String("builds", "", "the manifest of the declared builds below the working tree (revisions.bzl)")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if strings.TrimSpace(*base) == "" || *head == "" || *builds == "" || flags.NArg() != 0 {
		fmt.Fprintln(stderr, "usage: dispatch-readme-guard --base <commit> --head <envoy-dispatch> --builds <manifest.json>")
		return 2
	}
	resolve, err := open(*head, *builds)
	if err == nil {
		var refused []refusal
		if refused, err = check(*base, stdout, command, resolve); err == nil {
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

// A manifest is what revisions.bzl writes of the declared builds: the repository's state (base,
// none or unset), the change base it was fetched for, and each commit's build, as the file name
// beside the manifest, which is the build's key: commits of the same files name one build.
type manifest struct {
	State  string            `json:"state"`
	Base   string            `json:"base"`
	Builds map[string]string `json:"builds"`
}

// declaredBuilds opens the builds Bazel made: head, the working tree's go_binary, and those the
// manifest at path names. A revision it does not name fails, naming what the repository was
// fetched for: revisions.sh picks the revisions as check does, so a missing one means the two
// disagree or the repository was fetched for another base or checkout.
func declaredBuilds(head, path string) (binaryResolver, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read the declared builds: %w", err)
	}
	var declared manifest
	if err := json.Unmarshal(raw, &declared); err != nil {
		return nil, fmt.Errorf("read the declared builds %s: %w", path, err)
	}
	dir := filepath.Dir(path)
	return func(revision string) (string, error) {
		if revision == "" {
			return head, nil
		}
		if name, ok := declared.Builds[revision]; ok {
			return filepath.Join(dir, name), nil
		}
		return "", fmt.Errorf("no declared build of %s: the repository of builds (revisions.bzl) was fetched in state %q for the change base %q and holds builds of %v; Bazel fetches it again when LEGION_BASE_SHA, CI_COMPARISON_KIND, REGISTRY_MODE or REGISTRY_HEAD_SHA in its client environment changes, so name the base there (LEGION_BASE_SHA=<commit> bazel test ...)",
			revision, declared.State, declared.Base, slices.Sorted(maps.Keys(declared.Builds)))
	}, nil
}

// A refusal names the change that edits the README, by its commit and subject,
// and the identities it adds: an entry, or a pull request's head and the entry
// that merges it. Its name is "" where the run judges one change, and for the
// working tree's edits above an entry that merges pull requests.
type refusal struct {
	name  string
	added []string
}

// A step is one change: the revision below it and its own, "" for the working
// tree, its commit where it is an entry of a merged range or a pull request an
// entry merges, that entry (mergedBy) for a pull request, whether it edits the
// README, and whether the README is all it changes.
type step struct {
	entry, mergedBy, before, after string
	editsREADME                    bool
	onlyREADME                     bool
}

func check(base string, stdout io.Writer, command commandRunner, binary binaryResolver) ([]refusal, error) {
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
	split := os.Getenv("REGISTRY_MODE") == "merged-range"
	if !split {
		edited, err := readmeDiffers(root, command, commit)
		if err != nil || !edited {
			// Only a README edit needs server builds.
			return nil, err
		}
	}
	steps, err := changeSteps(root, commit, command, split)
	if err != nil {
		return nil, err
	}
	// A build is named in messages as "base", "head" or its commit.
	label := func(revision string) string {
		switch revision {
		case commit:
			return "base"
		case "":
			return "head"
		}
		return revision
	}

	var refused []refusal
	for _, s := range steps {
		if !s.editsREADME || s.onlyREADME {
			continue
		}
		// Only a README edit needs the migration list and the two server builds.
		migrations, err := addedMigrations(root, command, s.before, s.after)
		if err != nil {
			return nil, err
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
		added := migrations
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
				if s.mergedBy != "" {
					name += ", merged by " + s.mergedBy
				}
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

// addedMigrations lists the migrations a change adds, from before to after, or
// to the working tree where after is "", each as the identity a refusal names.
func addedMigrations(root string, command commandRunner, before, after string) ([]string, error) {
	args := []string{"-C", root, "diff", "--name-only", "-z", "--no-renames", "--diff-filter=A", before}
	if after != "" {
		args = append(args, after)
	}
	out, detail, code := command("", "git", append(args, "--", migrationsDir)...)
	if code != 0 {
		return nil, commandError("git diff for "+migrationsDir, detail, code)
	}
	var added []string
	for name := range strings.SplitSeq(string(out), "\x00") {
		if name != "" {
			added = append(added, identity{kind: kindMigration, path: filepath.Base(name)}.String())
		}
	}
	return added, nil
}

// changeSteps lists the changes to judge. Unless the run splits a merged range
// (split), that is one change, unnamed: the working tree against commit, which
// the caller has found edits the README. A run that splits lists the entries of
// commit..HEAD along the first parent, one entry or many, each against the one
// below it, with whether each edits the README and whether that is all it
// changes, whatever the README reads at HEAD. A merge of two parents is such an
// entry too: one pull request merged onto the entry below. An entry of three
// parents or more that merges pull requests (integratedParents) is no change of
// its own: each of its parents that commit's history lacks is judged as its own
// change instead, from where it leaves what lies below it (memberBase) to that
// parent, and the working tree's edits above the last entry are a change of
// their own. What the merge commit itself adds beyond its parents is judged
// by none of them: an integration's own edits never land, since each pull
// request lands by itself. A merged range with no entry, where HEAD is commit
// and any edit is the working tree's alone, is the one change too, where that
// edit touches the README.
func changeSteps(root, commit string, command commandRunner, split bool) ([]step, error) {
	whole := []step{{before: commit, after: "", editsREADME: true}}
	if !split {
		return whole, nil
	}
	out, detail, code := command("", "git", "-C", root, "rev-list", "--first-parent", "--reverse", "--parents", commit+"..HEAD")
	if code != 0 {
		return nil, commandError("list the entries of "+commit+"..HEAD", detail, code)
	}
	lines := strings.FieldsFunc(string(out), func(r rune) bool { return r == '\n' })
	if len(lines) == 0 {
		edited, err := readmeDiffers(root, command, commit)
		if err != nil || !edited {
			return nil, err
		}
		return whole, nil
	}
	steps := make([]step, 0, len(lines))
	before := commit
	for i, line := range lines {
		fields := strings.Fields(line)
		entry, last := fields[0], i == len(lines)-1
		after := entry
		if last {
			after = ""
		}
		members, err := integratedParents(root, commit, command, fields[1:])
		if err != nil {
			return nil, err
		}
		if len(members) == 0 {
			s, err := readStep(root, command, step{entry: entry, before: before, after: after})
			if err != nil {
				return nil, err
			}
			steps = append(steps, s)
			before = entry
			continue
		}
		for _, member := range members {
			below, err := memberBase(root, command, member, commit, fields[1], members)
			if err != nil {
				return nil, err
			}
			s, err := readStep(root, command, step{entry: member, mergedBy: entry, before: below, after: member})
			if err != nil {
				return nil, err
			}
			steps = append(steps, s)
		}
		if last {
			s, err := readStep(root, command, step{before: entry, after: ""})
			if err != nil {
				return nil, err
			}
			steps = append(steps, s)
		}
		before = entry
	}
	return steps, nil
}

// integratedParents lists the pull requests that an entry of the given parents
// merges: its parents after the first that commit's history lacks. It lists
// none for an entry of one or two parents, which is judged against the entry
// below it, and none for a merge of commits that commit's history holds, such
// as a merge of main into a branch.
func integratedParents(root, commit string, command commandRunner, parents []string) ([]string, error) {
	if len(parents) < 3 {
		return nil, nil
	}
	var members []string
	for _, parent := range parents[1:] {
		_, detail, code := command("", "git", "-C", root, "merge-base", "--is-ancestor", parent, commit)
		switch code {
		case 0:
		case 1:
			members = append(members, parent)
		default:
			return nil, commandError("read whether "+commit+" holds "+parent, detail, code)
		}
	}
	return members, nil
}

// memberBase finds where member, a pull request an entry merges, leaves what
// lies below it: the best common ancestor of member and a merge of the entry's
// first parent, the base (commit), and each other pull request of the entry
// that member holds. So a pull request that merged a main newer than the
// entry's first parent, or one stacked on another, is not charged with main's
// change or that pull request's.
func memberBase(root string, command commandRunner, member, commit, first string, members []string) (string, error) {
	below := []string{first, commit}
	if len(members) > 1 {
		out, detail, code := command("", "git", "-C", root, "rev-list", member, "^"+first)
		if code != 0 {
			return "", commandError("list the commits "+member+" holds that "+first+" lacks", detail, code)
		}
		own := make(map[string]bool)
		for _, held := range strings.Fields(string(out)) {
			own[held] = true
		}
		for _, other := range members {
			if other != member && own[other] {
				below = append(below, other)
			}
		}
	}
	out, detail, code := command("", "git", append([]string{"-C", root, "merge-base", member}, below...)...)
	if code != 0 {
		return "", commandError("find where "+member+" leaves "+strings.Join(below, " and "), detail, code)
	}
	return strings.TrimSpace(string(out)), nil
}

// readStep reads whether s edits the README, and whether that is all it changes.
func readStep(root string, command commandRunner, s step) (step, error) {
	var to []string
	if s.after != "" {
		to = []string{s.after}
	}
	edits, err := readmeDiffers(root, command, s.before, to...)
	if err != nil || !edits {
		return s, err
	}
	s.editsREADME = true
	args := append(append([]string{"-C", root, "diff", "--name-only", s.before}, to...), "--")
	out, detail, code := command("", "git", args...)
	if code != 0 {
		changer := "the working tree"
		if s.entry != "" {
			changer = "entry " + s.entry
		}
		return s, commandError("list the files "+changer+" changes", detail, code)
	}
	s.onlyREADME = strings.TrimSpace(string(out)) == readme
	return s, nil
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
