package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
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
It runs in a test leg of ci.yaml on a merge group or the merge bot's staging run, after the leg's
verdict step (.github/scripts/ci-leg.sh failed-targets), and its file is the artifact
bazel-failed-<check run id> that ci-ok (merge-bot-check untouched) and the merge bot read.
Evidence: the verdict step's judgment (leg/ordinary/verdict.json), the ordinary run's build events,
one file of bazel query labels for each failed target (its line 1 the label, then the source files
and BUILD files of deps(label)), the same of the tools ci.yaml executes, ci.yaml's executed files
(ci-executed.json) and the checkout. A file it cannot show complete says so (complete false,
reason), and the run then cannot land on it.
Exit status: 0 the file is written, 1 it could not be written, 2 invalid arguments.`

// globalNames are the files of Bazel's own configuration, and the files the module extensions of
// this repository read by name, whose change can change every target's actions while no graph
// edge reaches them. failedTargetsFile adds the files MODULE.bazel and the Starlark files it names
// read by label.
var globalNames = []string{
	".bazelignore", ".bazelrc", ".bazelversion", "MODULE.bazel", "MODULE.bazel.lock", "REPO.bazel",
	"WORKSPACE", "WORKSPACE.bazel", "WORKSPACE.bzlmod", "bun.lock", "go.mod", "go.sum", "go.work",
	"go.work.sum", "package.json",
}

// failedStatuses are the test summary statuses a failed target of the file may have
// (mergebot.FailedTargetsFile).
var failedStatuses = []string{"FAILED", "FAILED_TO_BUILD", "FLAKY", "REMOTE_FAILURE", "TIMEOUT"}

var starlarkLabel = regexp.MustCompile(`"(?:@@)?//([^":]*):([^"]+)"`)

type legVerdict struct {
	Outcome  string   `json:"outcome"`
	Complete bool     `json:"complete"`
	Reasons  []string `json:"reasons"`
	Targets  []struct {
		Label    string   `json:"label"`
		Outcome  string   `json:"outcome"`
		Complete bool     `json:"complete"`
		Reasons  []string `json:"reasons"`
	} `json:"targets"`
}

type failedTargetsInput struct {
	verdict, bep, inputs, tools, executed, workspace string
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
	fs.StringVar(&in.verdict, "verdict", "", "the verdict step's judgment of the ordinary run (verdict.json)")
	fs.StringVar(&in.bep, "bep", "", "the ordinary run's build events (bep.json)")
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
	if fs.NArg() != 0 || in.verdict == "" || in.bep == "" || in.inputs == "" || in.executed == "" || in.workspace == "" || out == "" {
		_, _ = fmt.Fprintln(stderr, "failed-targets requires --verdict, --bep, --inputs, --executed, --workspace and --out, and takes no argument")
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

// failedTargetsFile is the leg's failed-target file. Each fault that keeps it from showing every
// failed target and the files it reads is a reason, and any reason makes it incomplete.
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
	events, err := readBuildEvents(in.bep)
	if err != nil {
		reason("%v", err)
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
		target := mergebot.FailedTarget{Label: t.Label, Status: events.status(t.Label)}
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
	packages, err := bazelPackages(in.workspace, events.deletedPackages)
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

// buildEvents is what failedTargetsFile reads of the ordinary run's build events: each test's
// summary status, each target that failed to build, and the packages the command deleted.
type buildEvents struct {
	summaries       map[string][]string
	unbuilt         map[string]bool
	deletedPackages []string
}

func (e buildEvents) status(label string) string {
	for _, s := range e.summaries[label] {
		if s != "PASSED" {
			return s
		}
	}
	if e.unbuilt[label] {
		return "FAILED_TO_BUILD"
	}
	if len(e.summaries[label]) > 0 {
		return "PASSED"
	}
	return ""
}

func readBuildEvents(name string) (buildEvents, error) {
	e := buildEvents{summaries: map[string][]string{}, unbuilt: map[string]bool{}}
	f, err := os.Open(name)
	if err != nil {
		return e, fmt.Errorf("the build events are unreadable: %v", err)
	}
	defer func() { _ = f.Close() }()
	type event struct {
		ID struct {
			TestSummary     *struct{ Label string } `json:"testSummary"`
			TargetCompleted *struct{ Label string } `json:"targetCompleted"`
			OptionsParsed   *struct{}               `json:"optionsParsed"`
		} `json:"id"`
		TestSummary *struct {
			OverallStatus string `json:"overallStatus"`
		} `json:"testSummary"`
		Completed *struct {
			Success bool `json:"success"`
		} `json:"completed"`
		Aborted       json.RawMessage `json:"aborted"`
		OptionsParsed *struct {
			CmdLine []string `json:"cmdLine"`
		} `json:"optionsParsed"`
	}
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 1<<20), 64<<20)
	for scanner.Scan() {
		var ev event
		if err := json.Unmarshal(scanner.Bytes(), &ev); err != nil {
			return e, fmt.Errorf("a build event is not JSON: %v", err)
		}
		switch {
		case ev.ID.TestSummary != nil && ev.TestSummary != nil:
			e.summaries[ev.ID.TestSummary.Label] = append(e.summaries[ev.ID.TestSummary.Label], ev.TestSummary.OverallStatus)
		case ev.ID.TargetCompleted != nil && (ev.Completed == nil || !ev.Completed.Success || len(ev.Aborted) > 0):
			e.unbuilt[ev.ID.TargetCompleted.Label] = true
		case ev.ID.OptionsParsed != nil && ev.OptionsParsed != nil:
			for _, option := range ev.OptionsParsed.CmdLine {
				if list, ok := strings.CutPrefix(option, "--deleted_packages="); ok {
					e.deletedPackages = append(e.deletedPackages, strings.Split(list, ",")...)
				}
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return e, fmt.Errorf("the build events are unreadable: %v", err)
	}
	return e, nil
}

// readQueryFiles reads each file of dir: its line 1 a failed target's label, and each line after
// it a label bazel query printed for that target.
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

// labelPaths is the checkout path of each label of the main repository among labels.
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

// executedInputs is what ci.yaml executes and reads, which every target of a run takes as an
// input: ci-executed.json's files and data, and the source and BUILD files of its tools, which
// tools names as bazel query labels.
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

// checkoutFiles is paths, each symlink a path crosses and the file it ends at, and each file under
// a path that is a directory, sorted, every one relative to workspace; missing names each path the
// checkout does not hold.
func checkoutFiles(workspace string, paths []string) (files, missing []string) {
	root, err := filepath.EvalSymlinks(workspace)
	if err != nil {
		return nil, paths
	}
	seen := map[string]bool{}
	add := func(p string) { seen[filepath.ToSlash(p)] = true }
	for _, p := range paths {
		parts := strings.Split(p, "/")
		for i := range parts {
			prefix := strings.Join(parts[:i+1], "/")
			info, err := os.Lstat(filepath.Join(workspace, prefix))
			if err != nil || info.Mode()&fs.ModeSymlink == 0 {
				continue
			}
			add(prefix)
			if target, err := filepath.EvalSymlinks(filepath.Join(workspace, prefix)); err == nil {
				if rel, err := filepath.Rel(root, target); err == nil && rel != ".." && !strings.HasPrefix(rel, "../") {
					add(rel)
				}
			}
		}
		info, err := os.Stat(filepath.Join(workspace, p))
		if err != nil {
			missing = append(missing, p)
			continue
		}
		add(p)
		if !info.IsDir() {
			continue
		}
		_ = filepath.WalkDir(filepath.Join(workspace, p), func(name string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return nil
			}
			if rel, err := filepath.Rel(workspace, name); err == nil {
				add(rel)
			}
			return nil
		})
	}
	for p := range seen {
		files = append(files, p)
	}
	slices.Sort(files)
	return files, missing
}

// bazelPackages is every package of the checkout: each directory of a tracked BUILD or BUILD.bazel
// file, "" for the root, but those the command deleted (--deleted_packages).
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

// moduleFileNames is the base name of each file that MODULE.bazel names by label, and of each
// file named by a Starlark file it names, transitively: the files the module extensions and
// repository rules read, which no graph edge from a test reaches.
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
