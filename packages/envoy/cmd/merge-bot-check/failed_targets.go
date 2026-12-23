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
It runs in a test leg of ci.yaml on a merge group, and on the merge bot's staging run, after the
leg's verdict step (.github/scripts/leg-failed-targets.sh), and its file is the artifact
bazel-failed-<check run id> that ci-ok (merge-bot-check untouched) and the merge bot read.
Evidence: the verdict step's judgment (leg/ordinary/verdict.json, from bazel-cache verdict: each
target's outcome and native status, and the packages the command deleted), one file of bazel
query labels for each failed target (its line 1 the label, then the source files and BUILD files
of deps(label)), the same of the tools ci.yaml executes, ci.yaml's executed files
(ci-executed.json), the failed targets' own rules (their tags and local attribute, from bazel
query --output=streamed_jsonproto) and the checkout. A file it cannot show complete says so
(complete false, reason), and the run then cannot land on it: a failed test that can read a state
no input shows (outside the sandbox, on the network, on a server the job's tests share, or tagged
external, whose result its inputs do not decide) makes it so. Only a target whose outcome is FAIL
with a failed status goes in, and only when its files all read; every other target is left out,
as a reason. A target whose own build failed keeps the verdict's failure class, log line and the
spawn's exit, and whether its class is infrastructure (every class but the action's own error,
ownFailureClasses), from which the reader names no member, as from a spawn a signal ended. The
out-of-memory kill counts the ordinary run recorded (--oom-kills, ci-leg.sh's oom-kills.json) go
in as oom_kills, null for a count it could not read; a rise in either marks the file.
The file is compact JSON within the reader's FailedTargetsLimit; past it the targets whose entries
are largest are left out.
Exit status: 0 the file is written, 1 it could not be written, 2 invalid arguments.`

// globalNames can change every target's actions while no graph edge reaches them.
var globalNames = []string{
	".bazelignore", ".bazelrc", ".bazelversion", "MODULE.bazel", "MODULE.bazel.lock", "REPO.bazel",
	"WORKSPACE", "WORKSPACE.bazel", "WORKSPACE.bzlmod", "bun.lock", "go.mod", "go.sum", "go.work",
	"go.work.sum", "package.json",
}

var starlarkLabel = regexp.MustCompile(`"(?:@@)?//([^":]*):([^"]+)"`)

// legVerdict mirrors nativeReport in tools/bazelci/cmd/bazel-cache/verdict.go, which envoy cannot
// import: the tools module depends on envoy.
type legVerdict struct {
	Outcome  string      `json:"outcome"`
	Complete bool        `json:"complete"`
	Reasons  []string    `json:"reasons"`
	Targets  []legTarget `json:"targets"`
	// DeletedPackages is null where the build events held no canonical command line.
	DeletedPackages *[]string `json:"deleted_packages"`
	// InfrastructureExit is Bazel's exit where it is none of 0, 1 and 3, else 0.
	InfrastructureExit int32 `json:"infrastructure_exit"`
}

// legTarget mirrors nativeTargetVerdict: one target of a legVerdict.
type legTarget struct {
	Label    string   `json:"label"`
	Outcome  string   `json:"outcome"`
	Complete bool     `json:"complete"`
	Reasons  []string `json:"reasons"`
	Status   string   `json:"status"`
	// Failure is the target's own failed build: its class, log line and spawn exit (nativeFailure).
	Failure *struct {
		Class string `json:"class"`
		Log   string `json:"log"`
		Exit  int32  `json:"exit"`
	} `json:"failure"`
}

// failedTarget is the target's entry in the file, with the inputs given: its label and status, and
// its own failed build's class, log line and spawn exit, with whether the class is infrastructure.
func (t legTarget) failedTarget(inputs []string) mergebot.FailedTarget {
	target := mergebot.FailedTarget{Label: t.Label, Status: t.Status, Inputs: inputs}
	if f := t.Failure; f != nil {
		target.Class, target.Log, target.Exit, target.Infrastructure = f.Class, f.Log, f.Exit, infrastructureClass(f.Class)
	}
	return target
}

// ownFailureClasses are the classes of a failed build (the verdict's failure class: Bazel's failure
// detail category and code) that come from the target's own action exiting with an error:
// spawn.NON_ZERO_EXIT, a process that ran on its inputs and exited nonzero, as a compile error does.
// Every other class is infrastructure (infrastructureClass), and FindCause names no member from it:
// a remote, cache, file-system, sandbox, worker, out-of-memory, timeout or lost-input failure, an
// internal error, and a class that Bazel 8.9.0's src/main/protobuf/failure_details.proto does not
// hold, whose meaning no list can know. Of Bazel's codes, many that are no action's own error still
// end a build with exit 1 (worker.NO_RESPONSE, execution.ACTION_INPUT_LOST, sandbox's Docker
// failures), so the exit code cannot draw the line. A class read as infrastructure that was a
// member's fault splits a group whose member could have left alone; a class read as the member's
// that was infrastructure would remove a member that broke nothing.
var ownFailureClasses = []string{"spawn.NON_ZERO_EXIT"}

// infrastructureClass says a failed build's class is infrastructure: a class, and none of
// ownFailureClasses. A failure with no class is neither, and the reader names no member from it.
func infrastructureClass(class string) bool {
	return class != "" && !slices.Contains(ownFailureClasses, class)
}

type failedTargetsInput struct {
	verdict, inputs, tools, executed, rules, oomKills, workspace string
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
	fs.StringVar(&in.rules, "rules", "", "the failed targets' own rules (bazel query --output=streamed_jsonproto), for their tags and local attribute")
	fs.StringVar(&in.oomKills, "oom-kills", "", "the out-of-memory kill counts before and after the ordinary run (ci-leg.sh's oom-kills.json)")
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
	shared, sharedErr := executedInputs(in.executed, in.tools)
	if sharedErr != nil {
		reason("%v", sharedErr)
	}
	rules, rulesErr := readRules(in.rules)
	if rulesErr != nil {
		reason("%v", rulesErr)
	}
	failed := 0
	for _, t := range verdict.Targets {
		if t.Outcome == "PASS" && t.Complete {
			continue
		}
		failed++
		if t.Outcome != "FAIL" || !t.Complete {
			reason("%s is %s, complete %t: %s", t.Label, t.Outcome, t.Complete, strings.Join(t.Reasons, "; "))
		}
		failedStatus := slices.Contains(mergebot.FailedStatuses, t.Status)
		if !failedStatus {
			reason("%s has the status %q, none of %s", t.Label, t.Status, strings.Join(mergebot.FailedStatuses, ", "))
		}
		if t.Outcome != "FAIL" || !failedStatus {
			// A test that never ran (a run cut or crashed before it) or a pass the
			// verdict could not show whole failed nothing a member could have broken: kept, it
			// would name a member alone whose change caused nothing.
			reason("%s is left out, as it did not fail", t.Label)
			continue
		}
		own, ok := queried[t.Label]
		if !ok {
			reason("no query names the inputs of %s", t.Label)
		}
		inputs, missing := checkoutFiles(in.workspace, append(own, shared...))
		if len(missing) > 0 {
			reason("%s reads %s, which the checkout does not hold", t.Label, strings.Join(missing, ", "))
		}
		if !ok || len(missing) > 0 || sharedErr != nil {
			// The reader removes a member that a failed target names alone, so a target whose inputs
			// did not read whole could name one where another member's change reaches it through
			// what did not read.
			reason("%s is left out, as the files it reads did not read whole", t.Label)
			continue
		}
		if rulesErr == nil {
			if rule, ok := rules[ruleLabel(t.Label)]; !ok {
				reason("no rule of %s was read, so whether it can read a state no input shows is unknown", t.Label)
			} else if found := rule.undeclaredState(); len(found) > 0 {
				reason("%s can read a state no input shows (%s)", t.Label, strings.Join(found, ", "))
			}
		}
		file.Targets = append(file.Targets, t.failedTarget(inputs))
	}
	slices.SortFunc(file.Targets, func(a, b mergebot.FailedTarget) int { return strings.Compare(a.Label, b.Label) })
	if failed == 0 {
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
	var oom oomReading
	if in.oomKills != "" {
		oom = readOOMReading(in.oomKills)
		file.OOMKills = &mergebot.OOMKills{Machine: oom.VMStat.rise(), Cgroup: oom.Cgroup.rise()}
		file.OOMControl = oom.Control
	}
	file.Infrastructure = legInfrastructure(verdict, oom)
	return file
}

// oomReading is ci-leg.sh's oom-kills.json: each count of the kernel's out-of-memory kills before
// and after the ordinary run, the machine's (/proc/vmstat) and the job cgroup's (memory.events),
// nil where the step could not read it, and control, what the planted kill that shows each count
// can see one did: `ran`, or `not_run (exit N)` where it could not run and the counts are used as
// read, unproven. A file that cannot be read gives every count nil. given says the writer was told
// where the counts are (--oom-kills), so a count with no reading is missing evidence, not a writer
// that reads none.
type oomReading struct {
	VMStat  oomCounts `json:"vmstat"`
	Cgroup  oomCounts `json:"cgroup"`
	Control string    `json:"control"`
	given   bool
}

type oomCounts struct {
	Before *int `json:"before"`
	After  *int `json:"after"`
}

// rise is how much the count rose over the run, nil where it was not read on both sides of it, or
// fell, which no count of the kernel's does: a reading that cannot be trusted is no reading.
func (c oomCounts) rise() *int {
	if c.Before == nil || c.After == nil || *c.After < *c.Before {
		return nil
	}
	n := *c.After - *c.Before
	return &n
}

func readOOMReading(name string) oomReading {
	var oom oomReading
	if b, err := os.ReadFile(name); err != nil || json.Unmarshal(b, &oom) != nil {
		return oomReading{given: true}
	}
	oom.given = true
	return oom
}

// legInfrastructure is why the leg's failure may be infrastructure's (FailedTargetsFile's
// infrastructure), empty where it is not. It is the one rule of an unknown cause for the whole
// verdict: Bazel's exit was none of 0, 1 and 3; or a target of the verdict failed to build, and the
// kernel's out-of-memory killer ended a process while the run lasted, by the machine's count or the
// job cgroup's, or neither count read, since such a kill can end the compiler or linker that
// rules_go's builder runs, after which the builder exits 1 as for a compile error; or a target of
// the verdict failed to build with a failure that names no member
// (FailedTarget.UnknownBuildFailure: an infrastructure class, a spawn a signal ended, no class or
// no log line). It reads every target of the verdict, so a target that the file leaves out, for
// inputs that did not read whole, or that limited cuts to the reader's size, still marks it. The
// out-of-memory counts mark no file whose failures are all failed tests: R5 names the member a
// failed test reaches, whatever else the runner's kernel killed.
func legInfrastructure(verdict legVerdict, oom oomReading) string {
	if verdict.InfrastructureExit != 0 {
		return fmt.Sprintf("Bazel exited %d, none of 0, 1 and 3", verdict.InfrastructureExit)
	}
	if slices.ContainsFunc(verdict.Targets, func(t legTarget) bool { return t.Status == "FAILED_TO_BUILD" }) {
		for _, count := range []struct {
			counts oomCounts
			source string
		}{{oom.VMStat, "/proc/vmstat oom_kill"}, {oom.Cgroup, "the job cgroup's memory.events oom_kill"}} {
			if n := count.counts.rise(); n != nil && *n > 0 {
				noun := "processes"
				if *n == 1 {
					noun = "process"
				}
				return fmt.Sprintf("the kernel's out-of-memory killer ended %d %s while the run lasted (%s %d to %d)", *n, noun, count.source, *count.counts.Before, *count.counts.After)
			}
		}
		// Missing evidence is an unknown cause: with neither count read on both sides of the run, a
		// kill during it cannot be ruled out. One count that reads is enough to rule it out.
		if oom.given && oom.VMStat.rise() == nil && oom.Cgroup.rise() == nil {
			return "the kernel's out-of-memory kill counts did not read before and after the run, so a kill during it cannot be ruled out"
		}
	}
	for _, t := range verdict.Targets {
		if why := t.failedTarget(nil).UnknownBuildFailure(); why != "" {
			return fmt.Sprintf("%s failed to build %s", t.Label, why)
		}
	}
	return ""
}

type failedRule struct {
	tags  []string
	local bool
}

// undeclaredState names what lets the test fail from a state no input shows, so its failure cannot
// show that a group whose members reach none of its inputs is not at fault: the tags no-sandbox and
// local, and local = True, run it outside Bazel's sandbox; requires-network lets it reach the
// network (bazel/go/services.bzl's SANDBOX_EXITS); job-service=<service>, a tag of the targets of
// heads before the macros dropped job_services, gave it a server the job's tests share; external
// marks a test whose result its inputs do not decide, as service_test_tags keeps it on a service
// owner whose sandbox exits it takes away, since its tests still read the checkout and the host's
// tools.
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

// readRules reads `bazel query --output=streamed_jsonproto` of the failed targets: each rule's tags
// and local attribute, by label.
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
		var rule failedRule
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

// ruleLabel is a main-repository label as both the verdict and a query write it.
func ruleLabel(label string) string {
	return strings.TrimPrefix(strings.TrimPrefix(label, "@@"), "@")
}

// limited is file's compact JSON within limit bytes with the newline it is written with, and the
// file it encodes. Past the limit it keeps whole the failed targets whose entries are smallest that
// fit, in label order, and is not complete: a target it leaves out is a failure it does not
// explain, so no group lands on it, and each target it keeps still names every member whose change
// reaches it. Where not one target fits, the file holds none.
func limited(file mergebot.FailedTargetsFile, limit int) ([]byte, mergebot.FailedTargetsFile, error) {
	data, err := json.Marshal(file)
	if err != nil || len(data)+len("\n") <= limit {
		return data, file, err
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
	all := len(file.Targets)
	for keep := all - 1; keep >= 0; keep-- {
		cut := file
		cut.Complete, cut.Targets = false, []mergebot.FailedTarget{}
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
