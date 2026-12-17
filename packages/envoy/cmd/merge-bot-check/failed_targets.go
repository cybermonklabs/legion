package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

const failedTargetsSummary = "Writes a test leg's failed-target file (mergebot.FailedTargetsFile) after its verdict failed."

const failedTargetsDescription = failedTargetsSummary + `
It runs in a test leg of ci.yaml on a merge group, and on the merge bot's staging run, after the
leg's verdict step (.github/scripts/leg-failed-targets.sh), and its file is the artifact
bazel-failed-<check run id> that ci-ok (merge-bot-check untouched) and the merge bot read.
Evidence: the verdict step's judgment (leg/ordinary/verdict.json, from bazel-cache verdict: each
target's outcome and native status, and the packages the command deleted), one file of bazel
query labels for each failed target (its line 1 the label, then the source files and BUILD files
of deps(label)), the same of the tools ci.yaml executes, ci.yaml's executed files
(ci-executed.json) and the checkout. A file it cannot show complete says so (complete false,
reason), and the run then cannot land on it.
Exit status: 0 the file is written, 1 it could not be written, 2 invalid arguments.`

// globalNames can change every target's actions while no graph edge reaches them.
var globalNames = []string{
	".bazelignore", ".bazelrc", ".bazelversion", "MODULE.bazel", "MODULE.bazel.lock", "REPO.bazel",
	"WORKSPACE", "WORKSPACE.bazel", "WORKSPACE.bzlmod", "bun.lock", "go.mod", "go.sum", "go.work",
	"go.work.sum", "package.json",
}

var failedStatuses = []string{"FAILED", "FAILED_TO_BUILD", "FLAKY", "REMOTE_FAILURE", "TIMEOUT"}

var starlarkLabel = regexp.MustCompile(`"(?:@@)?//([^":]*):([^"]+)"`)

// legVerdict mirrors nativeReport in tools/bazelci/cmd/bazel-cache/verdict.go, which envoy cannot
// import: the tools module depends on envoy.
type legVerdict struct {
	Outcome  string   `json:"outcome"`
	Complete bool     `json:"complete"`
	Reasons  []string `json:"reasons"`
	Targets  []struct {
		Label    string   `json:"label"`
		Outcome  string   `json:"outcome"`
		Complete bool     `json:"complete"`
		Reasons  []string `json:"reasons"`
		Status   string   `json:"status"`
	} `json:"targets"`
	// DeletedPackages is null where the build events held no canonical command line.
	DeletedPackages *[]string `json:"deleted_packages"`
}

type failedTargetsInput struct {
	verdict, inputs, tools, executed, workspace string
}

func runFailedTargets(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("failed-targets", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		_, _ = fmt.Fprintf(stderr, "usage: merge-bot-check failed-targets [flags]\n\n%s\n\nFlags:\n", failedTargetsDescription)
		fs.PrintDefaults()
	}
	var in failedTargetsInput
	var out string
	fs.StringVar(&in.verdict, "verdict", "", "the verdict step's judgment of the ordinary run (bazel-cache verdict's verdict.json)")
	fs.StringVar(&in.inputs, "inputs", "", "the directory of one bazel query file for each failed target")
	fs.StringVar(&in.tools, "tools", "", "the bazel query file of the tools ci.yaml executes")
	fs.StringVar(&in.executed, "executed", "", "ci.yaml's executed files (ci-executed.json)")
	fs.StringVar(&in.workspace, "workspace", os.Getenv("BUILD_WORKSPACE_DIRECTORY"), "the checkout's root")
	fs.StringVar(&out, "out", "", "the failed-target file to write")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() != 0 || in.verdict == "" || in.inputs == "" || in.executed == "" || in.workspace == "" || out == "" {
		_, _ = fmt.Fprintln(stderr, "failed-targets requires --verdict, --inputs, --executed, --workspace and --out, and takes no argument")
		return 2
	}
	file := failedTargetsFile(in)
	b, err := json.MarshalIndent(file, "", "  ")
	if err == nil {
		err = os.WriteFile(out, append(b, '\n'), 0o600)
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "cannot write %s: %v\n", out, err)
		return 1
	}
	_, _ = fmt.Fprintf(stdout, "failed-target file %s: complete %t", out, file.Complete)
	if file.Reason != "" {
		_, _ = fmt.Fprintf(stdout, ": %s", file.Reason)
	}
	_, _ = fmt.Fprintln(stdout)
	for _, t := range file.Targets {
		_, _ = fmt.Fprintf(stdout, "  %s %s, %d input files\n", t.Label, t.Status, len(t.Inputs))
	}
	return 0
}

func failedTargetsFile(in failedTargetsInput) mergebot.FailedTargetsFile {
	file := mergebot.FailedTargetsFile{
		Version: mergebot.FailedTargetsVersion, GlobalSuffixes: []string{".bzl"}, GlobalDirs: []string{},
		Packages: []string{}, Targets: []mergebot.FailedTarget{},
	}
	var reasons []string
	reason := func(format string, args ...any) { reasons = append(reasons, fmt.Sprintf(format, args...)) }

	var verdict legVerdict
	if b, err := os.ReadFile(in.verdict); err != nil {
		reason("the verdict is unreadable: %v", err)
	} else if err := json.Unmarshal(b, &verdict); err != nil {
		reason("the verdict is not JSON: %v", err)
	} else if !verdict.Complete {
		reason("the verdict is %s, complete false: %s", verdict.Outcome, strings.Join(verdict.Reasons, "; "))
	}
	deleted := []string{}
	if verdict.DeletedPackages == nil {
		reason("the verdict names no deleted packages: the run's build events hold no canonical command line, so the packages are unknown")
	} else {
		deleted = *verdict.DeletedPackages
	}
	queried, err := readQueryFiles(in.inputs)
	if err != nil {
		reason("%v", err)
	}
	shared, err := executedInputs(in.executed, in.tools)
	if err != nil {
		reason("%v", err)
	}
	for _, t := range verdict.Targets {
		if t.Outcome == "PASS" && t.Complete {
			continue
		}
		if t.Outcome != "FAIL" || !t.Complete {
			reason("%s is %s, complete %t: %s", t.Label, t.Outcome, t.Complete, strings.Join(t.Reasons, "; "))
		}
		target := mergebot.FailedTarget{Label: t.Label, Status: t.Status}
		if !slices.Contains(failedStatuses, target.Status) {
			reason("%s has the status %q, none of %s", t.Label, target.Status, strings.Join(failedStatuses, ", "))
		}
		own, ok := queried[t.Label]
		if !ok {
			reason("no query names the inputs of %s", t.Label)
		}
		inputs, missing := checkoutFiles(in.workspace, append(own, shared...))
		if len(missing) > 0 {
			reason("%s reads %s, which the checkout does not hold", t.Label, strings.Join(missing, ", "))
		}
		target.Inputs = inputs
		file.Targets = append(file.Targets, target)
	}
	slices.SortFunc(file.Targets, func(a, b mergebot.FailedTarget) int { return strings.Compare(a.Label, b.Label) })
	if len(file.Targets) == 0 {
		reason("the verdict names no failed target")
	}
	packages, err := bazelPackages(in.workspace, deleted)
	if err != nil {
		reason("%v", err)
	}
	file.Packages = packages
	names, err := moduleFileNames(in.workspace)
	if err != nil {
		reason("%v", err)
	}
	file.GlobalNames = append(slices.Clone(globalNames), names...)
	slices.Sort(file.GlobalNames)
	file.GlobalNames = slices.Compact(file.GlobalNames)
	file.Complete = len(reasons) == 0
	file.Reason = strings.Join(reasons, "; ")
	return file
}

func readQueryFiles(dir string) (map[string][]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("the inputs' queries are unreadable: %v", err)
	}
	queried := map[string][]string{}
	for _, entry := range entries {
		b, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			return nil, fmt.Errorf("the query %s is unreadable: %v", entry.Name(), err)
		}
		lines := strings.Split(strings.TrimSpace(string(b)), "\n")
		if lines[0] == "" {
			return nil, fmt.Errorf("the query %s names no target", entry.Name())
		}
		queried[lines[0]] = labelPaths(lines[1:])
	}
	return queried, nil
}

func labelPaths(labels []string) []string {
	var paths []string
	for _, label := range labels {
		label = strings.TrimPrefix(strings.TrimSpace(label), "@@")
		rest, ok := strings.CutPrefix(label, "//")
		if !ok {
			continue
		}
		pkg, name, ok := strings.Cut(rest, ":")
		if !ok {
			continue
		}
		paths = append(paths, path.Join(pkg, name))
	}
	return paths
}

// executedInputs is what ci.yaml executes and reads: every target of a run takes it as an input.
func executedInputs(executed, tools string) ([]string, error) {
	b, err := os.ReadFile(executed)
	if err != nil {
		return nil, fmt.Errorf("ci-executed.json is unreadable: %v", err)
	}
	var list struct{ Files, Data, Tools []string }
	if err := json.Unmarshal(b, &list); err != nil {
		return nil, fmt.Errorf("ci-executed.json is not JSON: %v", err)
	}
	if len(list.Files) == 0 {
		return nil, errors.New("ci-executed.json lists no file ci.yaml executes")
	}
	paths := append(slices.Clone(list.Files), list.Data...)
	if len(list.Tools) > 0 {
		if tools == "" {
			return nil, errors.New("ci-executed.json lists tools, and no query names their inputs")
		}
		b, err := os.ReadFile(tools)
		if err != nil {
			return nil, fmt.Errorf("the tools' query is unreadable: %v", err)
		}
		toolPaths := labelPaths(strings.Split(string(b), "\n"))
		if len(toolPaths) == 0 {
			return nil, errors.New("the tools' query names no file")
		}
		paths = append(paths, toolPaths...)
	}
	return paths, nil
}

// checkoutFiles is every path the paths reach, as mergebot.FailedTarget.Inputs asks (cause.go). A
// link is named by the path git records for it, so a change git lists reaches it. A path that
// cannot be resolved inside the checkout is missing, so the file cannot be complete.
func checkoutFiles(workspace string, paths []string) (files, missing []string) {
	root, err := filepath.EvalSymlinks(workspace)
	if err != nil {
		return nil, paths
	}
	w := inputWalk{root: root, seen: map[string]bool{}, walked: map[string]bool{}}
	for _, p := range paths {
		w.visit(p)
	}
	return slices.Sorted(maps.Keys(w.seen)), w.missing
}

type inputWalk struct {
	root    string
	seen    map[string]bool
	walked  map[string]bool
	missing []string
}

func (w *inputWalk) rel(full string) (string, bool) {
	r, err := filepath.Rel(w.root, full)
	if err != nil || r == ".." || strings.HasPrefix(r, "../") {
		return "", false
	}
	return filepath.ToSlash(r), true
}

// maxLinks is Linux's MAXSYMLINKS.
const maxLinks = 40

func (w *inputWalk) visit(p string) {
	w.seen[p] = true
	links := maxLinks
	if _, ok := w.follow("", p, &links); !ok {
		w.missing = append(w.missing, p)
		return
	}
	real, err := filepath.EvalSymlinks(filepath.Join(w.root, p))
	if err != nil {
		w.missing = append(w.missing, p)
		return
	}
	r, inside := w.rel(real)
	if !inside {
		w.missing = append(w.missing, p)
		return
	}
	w.seen[r] = true
	info, err := os.Stat(real)
	if err != nil {
		w.missing = append(w.missing, p)
		return
	}
	if !info.IsDir() || w.walked[r] {
		return
	}
	w.walked[r] = true
	entries, err := os.ReadDir(real)
	if err != nil {
		w.missing = append(w.missing, p)
		return
	}
	for _, entry := range entries {
		w.visit(path.Join(r, entry.Name()))
	}
}

// follow resolves rest from dir, a real directory ("" the checkout's root), as the kernel does: a
// link is followed where it is met, so a ".." after it applies to the link's target. Each link met
// is recorded by its git path. It is false where the path leaves the checkout, a link cannot be
// read, or more than maxLinks links would be followed.
func (w *inputWalk) follow(dir, rest string, links *int) (string, bool) {
	parts := strings.Split(rest, "/")
	for i, part := range parts {
		switch part {
		case "", ".":
			continue
		case "..":
			if dir == "" {
				return "", false
			}
			if dir = path.Dir(dir); dir == "." {
				dir = ""
			}
			continue
		}
		next := path.Join(dir, part)
		info, err := os.Lstat(filepath.Join(w.root, next))
		if err != nil {
			return path.Join(append([]string{next}, parts[i+1:]...)...), true
		}
		if info.Mode()&fs.ModeSymlink == 0 {
			dir = next
			continue
		}
		w.seen[next] = true
		if *links == 0 {
			return "", false
		}
		*links--
		target, err := os.Readlink(filepath.Join(w.root, next))
		if err != nil {
			return "", false
		}
		from := dir
		if filepath.IsAbs(target) {
			inside, ok := strings.CutPrefix(filepath.ToSlash(target), filepath.ToSlash(w.root)+"/")
			if !ok {
				return "", false
			}
			from, target = "", inside
		}
		resolved, ok := w.follow(from, filepath.ToSlash(target), links)
		if !ok {
			return "", false
		}
		dir = resolved
	}
	return dir, true
}

func bazelPackages(workspace string, deleted []string) ([]string, error) {
	out, err := exec.Command("git", "-C", workspace, "ls-files", "-z").Output()
	if err != nil {
		return nil, fmt.Errorf("git ls-files in %s: %v", workspace, err)
	}
	var packages []string
	for _, name := range bytes.Split(out, []byte{0}) {
		base := path.Base(string(name))
		if base != "BUILD" && base != "BUILD.bazel" {
			continue
		}
		dir := path.Dir(string(name))
		if dir == "." {
			dir = ""
		}
		if !slices.Contains(deleted, dir) {
			packages = append(packages, dir)
		}
	}
	slices.Sort(packages)
	packages = slices.Compact(packages)
	if len(packages) == 0 {
		return nil, fmt.Errorf("git ls-files in %s lists no BUILD file", workspace)
	}
	return packages, nil
}

// moduleFileNames is the base name of each file that MODULE.bazel names by label, directly or
// through the Starlark files it names: module extensions and repository rules read them, and no
// graph edge from a test reaches them.
func moduleFileNames(workspace string) ([]string, error) {
	var names []string
	seen := map[string]bool{"MODULE.bazel": true}
	queue := []string{"MODULE.bazel"}
	for len(queue) > 0 {
		file := queue[0]
		queue = queue[1:]
		b, err := os.ReadFile(filepath.Join(workspace, file))
		if err != nil {
			return nil, fmt.Errorf("%s is unreadable: %v", file, err)
		}
		for _, m := range starlarkLabel.FindAllStringSubmatch(string(b), -1) {
			p := path.Join(m[1], m[2])
			info, err := os.Stat(filepath.Join(workspace, p))
			if err != nil || !info.Mode().IsRegular() {
				continue
			}
			base := path.Base(p)
			switch {
			case strings.HasSuffix(base, ".bzl"):
				if !seen[p] {
					seen[p] = true
					queue = append(queue, p)
				}
			case base != "BUILD" && base != "BUILD.bazel":
				names = append(names, base)
			}
		}
	}
	return names, nil
}
