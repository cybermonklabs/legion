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
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
)

const failedTargetsSummary = "Writes a test leg's failed-target file (mergebot.FailedTargetsFile) after its verdict failed."

const failedTargetsDescription = failedTargetsSummary + `
The leg-based CI used this command after a failed test leg. It writes the matching
bazel-failed-<check run id> artifact that untouched and the merge bot read.
Evidence: the verdict step's judgment (leg/ordinary/verdict.json, from bazel-cache verdict: each
target's outcome and native status, and the packages the command deleted), one file of bazel
query labels for each failed target (its line 1 the label, then the source files and BUILD files
of deps(label)), the same of the tools the workflow executes, the workflow's executed files
(ci-executed.json), the failed targets' own rules (their tags and local attribute, from bazel
query --output=streamed_jsonproto) and the checkout. A file it cannot show complete says so
(complete false, reason), and the run then cannot land on it: a failed test that can read a state
no input shows (outside the sandbox, on the network, on a server the job's tests share, or tagged
external, whose result its inputs do not decide) makes it so. Only a target whose outcome is FAIL
with a failed status goes in, and only when its files all read, its query naming the BUILD file of
its package; every other target is left out, as a reason. failed_targets_left_out counts the
failed targets left out because their files did not read whole or to fit the reader's size.
A target whose own build failed keeps the verdict's failure class, log line and the
spawn's exit and whether its class is infrastructure, from which the reader names no member,
as from a spawn a signal ended. The recorded out-of-memory kill counts (--oom-kills, from
oom-kills.json) go in as oom_kills. A count it could not read is null; a rise in either marks the file.
Each checkout file that .bazelrc, or a file it imports, names as an option value, such as the
--downloader_config file, and each file MODULE.bazel or a .bzl file it loads labels, goes in
global_files by its path, so a member reaches it only by that path; its base name goes in the
global names too, for an older reader. A file whose base name is a global name in every
directory, such as go.mod, stays a global name alone.
The optional --outputs directory holds separate logs for each failed test attempt.
The optional --tree file lists targets that depend on //:tree. The file keeps comparable failure records, named paths
for whole-tree targets, the leg's canonical Bazel options and separate leg and target defects.
The JSON writer drops records and named paths first, then other optional evidence, to fit the
reader's FailedTargetsLimit. If that is not enough, it leaves out the largest target entries.
Exit status: 0 the file is written, 1 it could not be written, 2 invalid arguments.`

var globalNames = []string{
	".bazelignore", ".bazelrc", ".bazelversion", "MODULE.bazel", "MODULE.bazel.lock", "REPO.bazel",
	"WORKSPACE", "WORKSPACE.bazel", "WORKSPACE.bzlmod", "bun.lock", "go.mod", "go.sum", "go.work",
	"go.work.sum", "package.json",
}

var starlarkLabel = regexp.MustCompile(`"(?:@@)?//([^":]*):([^"]+)"`)

type legVerdict struct {
	Outcome            string      `json:"outcome"`
	Complete           bool        `json:"complete"`
	Reasons            []string    `json:"reasons"`
	Targets            []legTarget `json:"targets"`
	DeletedPackages    *[]string   `json:"deleted_packages"`
	Options            []string    `json:"options"`
	InfrastructureExit int32       `json:"infrastructure_exit"`
}

type legTarget struct {
	Label    string   `json:"label"`
	Outcome  string   `json:"outcome"`
	Complete bool     `json:"complete"`
	Reasons  []string `json:"reasons"`
	Status   string   `json:"status"`
	Failure  *struct {
		Class string `json:"class"`
		Log   string `json:"log"`
		Exit  int32  `json:"exit"`
	} `json:"failure"`
}

func (t legTarget) failedTarget(inputs []string) mergebot.FailedTarget {
	target := mergebot.FailedTarget{Label: t.Label, Status: t.Status, Inputs: inputs}
	if f := t.Failure; f != nil {
		target.Class, target.Log, target.Exit, target.Infrastructure = f.Class, f.Log, f.Exit, mergebot.InfrastructureBuildFailureClass(f.Class)
	}
	return target
}

type failedTargetsInput struct {
	verdict, inputs, tools, executed, rules, oomKills, workspace string
	outputs, tree                                                string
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
	fs.StringVar(&in.tools, "tools", "", "the bazel query file of the tools the workflow executes")
	fs.StringVar(&in.executed, "executed", "", "the files the run executes outside Bazel (ci-executed.json, from executed-inputs)")
	fs.StringVar(&in.rules, "rules", "", "the failed targets' own rules (bazel query --output=streamed_jsonproto), for their tags and local attribute")
	fs.StringVar(&in.oomKills, "oom-kills", "", "the out-of-memory kill counts before and after the ordinary run")
	fs.StringVar(&in.outputs, "outputs", "", "directory of <n>.label and <n>.log pairs, with <n>.cut for a truncated log")
	fs.StringVar(&in.tree, "tree", "", "Bazel query labels of failed targets that depend on //:tree")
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
	b, file, err := limited(file, mergebotgithub.FailedTargetsLimit)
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
	legDefects := []string{}
	legDefect := func(format string, args ...any) {
		text := fmt.Sprintf(format, args...)
		reasons = append(reasons, text)
		legDefects = append(legDefects, text)
	}

	var verdict legVerdict
	if b, err := os.ReadFile(in.verdict); err != nil {
		legDefect("the verdict is unreadable: %v", err)
	} else if err := json.Unmarshal(b, &verdict); err != nil {
		legDefect("the verdict is not JSON: %v", err)
	} else if !verdict.Complete {
		legDefect("the verdict is %s, complete false: %s", verdict.Outcome, strings.Join(verdict.Reasons, "; "))
	}
	file.BazelOptions = verdict.Options
	deleted := []string{}
	if verdict.DeletedPackages == nil {
		legDefect("the verdict names no deleted packages: the run's build events hold no canonical command line, so the packages are unknown")
	} else {
		deleted = *verdict.DeletedPackages
	}
	queried, err := readQueryFiles(in.inputs)
	if err != nil {
		legDefect("%v", err)
	}
	shared, unfound, sharedErr := executedInputs(in.executed, in.tools)
	if sharedErr != nil {
		legDefect("%v", sharedErr)
	} else if files, missing := checkoutFiles(in.workspace, shared); len(missing) == 0 {
		files = append(files, unfound...)
		slices.Sort(files)
		files = slices.Compact(files)
		file.ExecutedFiles = &files
	}
	rules, rulesErr := readRules(in.rules)
	if rulesErr != nil {
		legDefect("%v", rulesErr)
	}
	wholeTree := readWholeTreeLabels(in.tree)
	outputs := indexFailedTargetOutputs(in.outputs)
	failed, leftOut := 0, 0
	for _, t := range verdict.Targets {
		if t.Outcome == "PASS" && t.Complete {
			continue
		}
		failed++
		if t.Outcome != "FAIL" || !t.Complete {
			legDefect("%s is %s, complete %t: %s", t.Label, t.Outcome, t.Complete, strings.Join(t.Reasons, "; "))
		}
		failedStatus := slices.Contains(mergebot.FailedStatuses, t.Status)
		if !failedStatus {
			legDefect("%s has the status %q, none of %s", t.Label, t.Status, strings.Join(mergebot.FailedStatuses, ", "))
		}
		if t.Outcome != "FAIL" || !failedStatus {
			legDefect("%s is left out, as it did not fail", t.Label)
			continue
		}
		own, ok := queried[t.Label]
		if !ok {
			legDefect("no query names the inputs of %s", t.Label)
		} else if !readsOwnBuildFile(t.Label, own) {
			legDefect("the query of %s names no BUILD file of its package", t.Label)
			ok = false
		}
		inputs, missing := checkoutFiles(in.workspace, append(own, shared...))
		if len(missing) > 0 {
			legDefect("%s reads %s, which the checkout does not hold", t.Label, strings.Join(missing, ", "))
		}
		if !ok || len(missing) > 0 || sharedErr != nil {
			legDefect("%s%s", t.Label, mergebot.LeftOutUnread)
			leftOut++
			continue
		}
		target := t.failedTarget(inputs)
		label := ruleLabel(t.Label)
		target.WholeTree = wholeTree[label]
		rule, ruleOK := rules[label]
		if rulesErr == nil {
			if !ruleOK {
				target.Defects = []string{"no rule read"}
				reasons = append(reasons, fmt.Sprintf("no rule of %s was read, so whether it can read a state no input shows is unknown", t.Label))
			} else if target.Defects = rule.undeclaredState(); len(target.Defects) > 0 {
				reasons = append(reasons, fmt.Sprintf("%s can read a state no input shows (%s)", t.Label, strings.Join(target.Defects, ", ")))
			}
		}
		if t.Status == "FAILED" {
			records, paths := readTargetFailureRecords(outputs[label], in.workspace, label, rule)
			target.Records = records
			if target.WholeTree {
				target.NamedPaths = paths
			}
		}
		file.Targets = append(file.Targets, target)
	}
	slices.SortFunc(file.Targets, func(a, b mergebot.FailedTarget) int { return strings.Compare(a.Label, b.Label) })
	if failed == 0 {
		legDefect("the verdict names no failed target")
	}
	packages, err := bazelPackages(in.workspace, deleted)
	if err != nil {
		legDefect("%v", err)
	}
	file.Packages = packages
	moduleFiles, err := moduleFilePaths(in.workspace)
	if err != nil {
		legDefect("%v", err)
	}
	rcFiles, rcDirs, err := bazelrcFilePaths(in.workspace)
	if err != nil {
		legDefect("%v", err)
	}
	file.GlobalNames = slices.Clone(globalNames)
	for _, p := range append(moduleFiles, rcFiles...) {
		base := path.Base(p)
		file.GlobalNames = append(file.GlobalNames, base)
		if !slices.Contains(globalNames, base) {
			file.GlobalFiles = append(file.GlobalFiles, p)
		}
	}
	slices.Sort(file.GlobalNames)
	file.GlobalNames = slices.Compact(file.GlobalNames)
	slices.Sort(file.GlobalFiles)
	file.GlobalFiles = slices.Compact(file.GlobalFiles)
	file.GlobalDirs = append(file.GlobalDirs, rcDirs...)
	slices.Sort(file.GlobalDirs)
	file.GlobalDirs = slices.Compact(file.GlobalDirs)
	file.Complete = len(reasons) == 0
	file.Reason = strings.Join(reasons, "; ")
	file.LegDefects = &legDefects
	file.LeftOut = &leftOut
	var oom oomReading
	if in.oomKills != "" {
		oom = readOOMReading(in.oomKills)
		file.OOMKills = oom.Kills()
		file.OOMControl = oom.Control
	}
	file.Infrastructure = legInfrastructure(verdict, oom)
	file.InfrastructureExit = verdict.InfrastructureExit
	return file
}

type oomReading struct {
	mergebot.OOMReading
	given bool
}

func readOOMReading(name string) oomReading {
	var oom oomReading
	if b, err := os.ReadFile(name); err != nil || json.Unmarshal(b, &oom) != nil {
		return oomReading{given: true}
	}
	oom.given = true
	return oom
}

func legInfrastructure(verdict legVerdict, oom oomReading) string {
	if verdict.InfrastructureExit != 0 {
		return fmt.Sprintf("Bazel exited %d, none of 0, 1 and 3", verdict.InfrastructureExit)
	}
	if slices.ContainsFunc(verdict.Targets, func(t legTarget) bool { return t.Status == "FAILED_TO_BUILD" }) {
		for _, count := range []struct {
			counts mergebot.OOMCounter
			source string
		}{{oom.VMStat, "/proc/vmstat oom_kill"}, {oom.Cgroup, "the job cgroup's memory.events oom_kill"}} {
			if n := count.counts.Rise(); n != nil && *n > 0 {
				noun := "processes"
				if *n == 1 {
					noun = "process"
				}
				return fmt.Sprintf("the kernel's out-of-memory killer ended %d %s while the run lasted (%s %d to %d)", *n, noun, count.source, *count.counts.Before, *count.counts.After)
			}
		}
		if oom.given && oom.VMStat.Rise() == nil && oom.Cgroup.Rise() == nil {
			return "the kernel's out-of-memory kill counts did not read before and after the run, so a kill during it cannot be ruled out"
		}
	}
	for _, t := range verdict.Targets {
		if mark := t.failedTarget(nil).BuildFailureMark(); mark != "" {
			return mark
		}
	}
	return ""
}

type failedRule struct {
	class string
	tags  []string
	local bool
}

func (r failedRule) undeclaredState() []string {
	var found []string
	if r.local {
		found = append(found, "local = True")
	}
	for _, tag := range r.tags {
		if tag == "no-sandbox" || tag == "local" || tag == "requires-network" || tag == "external" || strings.HasPrefix(tag, "job-service=") {
			found = append(found, tag)
		}
	}
	return found
}

func readRules(name string) (rules map[string]failedRule, err error) {
	if name == "" {
		return nil, errors.New("no rules of the failed targets were read (--rules), so whether each can read a state no input shows is unknown")
	}
	f, err := os.Open(name)
	if err != nil {
		return nil, fmt.Errorf("the failed targets' rules are unreadable: %v", err)
	}
	defer func() {
		if closeErr := f.Close(); closeErr != nil && err == nil {
			rules, err = nil, fmt.Errorf("the failed targets' rules are unreadable: %v", closeErr)
		}
	}()
	rules = map[string]failedRule{}
	dec := json.NewDecoder(f)
	for {
		var target struct {
			Rule *struct {
				Name      string `json:"name"`
				Class     string `json:"ruleClass"`
				Attribute []struct {
					Name            string   `json:"name"`
					StringListValue []string `json:"stringListValue"`
					BooleanValue    bool     `json:"booleanValue"`
				} `json:"attribute"`
			} `json:"rule"`
		}
		if err := dec.Decode(&target); errors.Is(err, io.EOF) {
			return rules, nil
		} else if err != nil {
			return nil, fmt.Errorf("the failed targets' rules are not query JSON: %v", err)
		}
		if target.Rule == nil {
			continue
		}
		rule := failedRule{class: target.Rule.Class}
		for _, a := range target.Rule.Attribute {
			switch a.Name {
			case "tags":
				rule.tags = a.StringListValue
			case "local":
				rule.local = a.BooleanValue
			}
		}
		rules[ruleLabel(target.Rule.Name)] = rule
	}
}

func ruleLabel(label string) string {
	return strings.TrimPrefix(strings.TrimPrefix(label, "@@"), "@")
}

func readsOwnBuildFile(label string, inputs []string) bool {
	rest, ok := strings.CutPrefix(ruleLabel(label), "//")
	if !ok {
		return false
	}
	pkg, _, _ := strings.Cut(rest, ":")
	return slices.Contains(inputs, path.Join(pkg, "BUILD.bazel")) || slices.Contains(inputs, path.Join(pkg, "BUILD"))
}

func limited(file mergebot.FailedTargetsFile, limit int) ([]byte, mergebot.FailedTargetsFile, error) {
	data, err := json.Marshal(file)
	if err != nil || len(data)+len("\n") <= limit {
		return data, file, err
	}
	if file.ExecutedFiles != nil {
		file.ExecutedFiles = nil
		data, err = json.Marshal(file)
		if err != nil || len(data)+len("\n") <= limit {
			return data, file, err
		}
	}
	copied := false
	if slices.ContainsFunc(file.Targets, func(t mergebot.FailedTarget) bool {
		return len(t.Records) != 0 || len(t.NamedPaths) != 0
	}) {
		file.Targets = slices.Clone(file.Targets)
		copied = true
		for i := range file.Targets {
			file.Targets[i].Records, file.Targets[i].NamedPaths = nil, nil
		}
		data, err = json.Marshal(file)
		if err != nil || len(data)+len("\n") <= limit {
			return data, file, err
		}
	}
	hasTargetMetadata := slices.ContainsFunc(file.Targets, func(t mergebot.FailedTarget) bool {
		return t.WholeTree || len(t.Defects) != 0
	})
	if hasTargetMetadata || file.LegDefects != nil || len(file.BazelOptions) != 0 {
		if hasTargetMetadata {
			if !copied {
				file.Targets = slices.Clone(file.Targets)
			}
			for i := range file.Targets {
				file.Targets[i].WholeTree, file.Targets[i].Defects = false, nil
			}
		}
		file.LegDefects, file.BazelOptions = nil, nil
		data, err = json.Marshal(file)
		if err != nil || len(data)+len("\n") <= limit {
			return data, file, err
		}
	}
	sizes := make([]int, len(file.Targets))
	smallest := make([]int, len(file.Targets))
	for i, target := range file.Targets {
		encoded, err := json.Marshal(target)
		if err != nil {
			return nil, file, err
		}
		sizes[i], smallest[i] = len(",")+len(encoded), i
	}
	slices.SortStableFunc(smallest, func(a, b int) int { return sizes[a] - sizes[b] })
	all, before := len(file.Targets), 0
	if file.LeftOut != nil {
		before = *file.LeftOut
	}
	for keep := all - 1; keep >= 0; keep-- {
		cut := file
		leftOut := before + all - keep
		cut.Complete, cut.Targets, cut.LeftOut = false, []mergebot.FailedTarget{}, &leftOut
		cut.Reason = fmt.Sprintf("%d of the leg's %d failed targets are left out, those whose entries are largest, so the file fits within the %d bytes the merge bot reads", all-keep, all, limit)
		if file.Reason != "" {
			cut.Reason = file.Reason + "; " + cut.Reason
		}
		head, err := json.Marshal(cut)
		if err != nil {
			return nil, file, err
		}
		size := len(head)
		if keep > 0 {
			size -= len(",")
		}
		for _, i := range smallest[:keep] {
			size += sizes[i]
		}
		if size+len("\n") > limit {
			continue
		}
		kept := slices.Clone(smallest[:keep])
		slices.Sort(kept)
		for _, i := range kept {
			cut.Targets = append(cut.Targets, file.Targets[i])
		}
		data, err := json.Marshal(cut)
		return data, cut, err
	}
	return nil, file, fmt.Errorf("not even a file with no failed target fits within %d bytes", limit)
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

func executedInputs(executed, tools string) (paths, missing []string, err error) {
	b, err := os.ReadFile(executed)
	if err != nil {
		return nil, nil, fmt.Errorf("ci-executed.json is unreadable: %v", err)
	}
	var list struct{ Files, Data, Tools, Missing []string }
	if err := json.Unmarshal(b, &list); err != nil {
		return nil, nil, fmt.Errorf("ci-executed.json is not JSON: %v", err)
	}
	if list.Files == nil {
		return nil, nil, errors.New("ci-executed.json does not state which files were executed")
	}
	paths = append(slices.Clone(list.Files), list.Data...)
	if len(list.Tools) > 0 {
		if tools == "" {
			return nil, nil, errors.New("ci-executed.json lists tools, and no query names their inputs")
		}
		b, err := os.ReadFile(tools)
		if err != nil {
			return nil, nil, fmt.Errorf("the tools' query is unreadable: %v", err)
		}
		toolPaths := labelPaths(strings.Split(string(b), "\n"))
		if len(toolPaths) == 0 {
			return nil, nil, errors.New("the tools' query names no file")
		}
		paths = append(paths, toolPaths...)
	}
	return paths, list.Missing, nil
}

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

func moduleFilePaths(workspace string) ([]string, error) {
	var files []string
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
				files = append(files, p)
			}
		}
	}
	return files, nil
}

func bazelrcFilePaths(workspace string) (files, dirs []string, err error) {
	seen := map[string]bool{".bazelrc": true}
	queue := []string{".bazelrc"}
	for len(queue) > 0 {
		file := queue[0]
		queue = queue[1:]
		b, err := os.ReadFile(filepath.Join(workspace, file))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, nil, fmt.Errorf("%s is unreadable: %v", file, err)
		}
		for _, line := range strings.Split(string(b), "\n") {
			fields := strings.Fields(line)
			if len(fields) < 2 || strings.HasPrefix(fields[0], "#") {
				continue
			}
			for _, field := range fields[1:] {
				if strings.HasPrefix(field, "#") {
					break
				}
				var values []string
				if !strings.HasPrefix(field, "-") {
					values = append(values, field)
				}
				for rest, ok := field, true; ok; {
					if _, rest, ok = strings.Cut(rest, "="); ok {
						values = append(values, rest)
					}
				}
				for _, value := range values {
					value = strings.Trim(value, `"'`)
					p, ok := checkoutFileNamed(workspace, value)
					if !ok {
						if pkg, ok := checkoutPackageLabeled(workspace, value); ok {
							dirs = append(dirs, pkg)
						}
						continue
					}
					if seen[p] {
						continue
					}
					seen[p] = true
					files = append(files, p)
					if fields[0] == "import" || fields[0] == "try-import" {
						queue = append(queue, p)
					}
				}
			}
		}
	}
	return files, dirs, nil
}

func checkoutPackageLabeled(workspace, value string) (string, bool) {
	if rest := strings.TrimLeft(value, "@"); strings.HasPrefix(rest, "//") {
		value = rest
	}
	rest, ok := strings.CutPrefix(value, "//")
	if !ok {
		return "", false
	}
	pkg, _, _ := strings.Cut(rest, ":")
	if pkg == "" || !filepath.IsLocal(pkg) || path.Clean(pkg) != pkg {
		return "", false
	}
	for _, build := range []string{"BUILD.bazel", "BUILD"} {
		if info, err := os.Stat(filepath.Join(workspace, pkg, build)); err == nil && info.Mode().IsRegular() {
			return pkg, true
		}
	}
	return "", false
}

func checkoutFileNamed(workspace, value string) (string, bool) {
	value = strings.TrimPrefix(value, "%workspace%/")
	if rest := strings.TrimLeft(value, "@"); strings.HasPrefix(rest, "//") {
		value = rest
	}
	if rest, ok := strings.CutPrefix(value, "//"); ok {
		pkg, name, ok := strings.Cut(rest, ":")
		if !ok {
			return "", false
		}
		value = path.Join(pkg, name)
	}
	if value == "" || !filepath.IsLocal(value) {
		return "", false
	}
	p := path.Clean(value)
	info, err := os.Stat(filepath.Join(workspace, p))
	if err != nil || !info.Mode().IsRegular() {
		return "", false
	}
	return p, true
}
