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
as a reason. A target whose own build failed keeps the verdict's failure class and log line, and
whether its class is infrastructure (infrastructureClasses), from which the reader names no member.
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
	Outcome  string   `json:"outcome"`
	Complete bool     `json:"complete"`
	Reasons  []string `json:"reasons"`
	Targets  []struct {
		Label    string   `json:"label"`
		Outcome  string   `json:"outcome"`
		Complete bool     `json:"complete"`
		Reasons  []string `json:"reasons"`
		Status   string   `json:"status"`
		// Failure is the target's own failed build: its class and log line (nativeFailure).
		Failure *struct {
			Class string `json:"class"`
			Log   string `json:"log"`
		} `json:"failure"`
	} `json:"targets"`
	// DeletedPackages is null where the build events held no canonical command line.
	DeletedPackages *[]string `json:"deleted_packages"`
}

// infrastructureClasses are the classes of a failed build (the verdict's failure class: Bazel's
// failure detail category and code, or the category alone for its zero code, UNKNOWN) that do not
// come from the target's own action exiting with an error, so FindCause names no member from one.
// They are, of the categories an action's failure carries, the codes that Bazel 8.9.0's
// src/main/protobuf/failure_details.proto gives an exit other than 1, a build failure: 34 (a remote
// error), 36 (the local environment), 37 (an unknown or internal failure), 39 (a remote cache's
// eviction), 33 (out of memory) and 8 (interrupted); and four it gives exit 1 that are still no
// action's own error: an action killed for memory or for time, and an input or output the remote
// cache lost more often than rewinding recovers. Any other class, spawn.NON_ZERO_EXIT among them,
// is the action's own.
var infrastructureClasses = []string{
	"spawn", "spawn.EXECUTION_FAILED", "spawn.REMOTE_CACHE_FAILED", "spawn.EXEC_IO_EXCEPTION", "spawn.REMOTE_CACHE_EVICTED",
	"spawn.SPAWN_LOG_IO_EXCEPTION", "spawn.OUT_OF_MEMORY", "spawn.TIMEOUT",
	"actionRewinding", "actionRewinding.LOST_INPUT_TOO_MANY_TIMES", "actionRewinding.LOST_OUTPUT_TOO_MANY_TIMES",
	"remoteExecution", "remoteExecution.CAPABILITIES_QUERY_FAILURE", "remoteExecution.LOG_DIR_CLEANUP_FAILURE",
	"remoteExecution.CLIENT_SERVER_INCOMPATIBLE", "remoteExecution.DOWNLOADED_INPUTS_DELETION_FAILURE",
	"remoteExecution.INCOMPLETE_OUTPUT_DOWNLOAD_CLEANUP_FAILURE", "remoteExecution.TOPLEVEL_OUTPUTS_DOWNLOAD_FAILURE",
	"execution", "execution.EXECUTION_LOG_WRITE_FAILURE", "execution.EXECROOT_CREATION_FAILURE",
	"execution.TEMP_ACTION_OUTPUT_DIRECTORY_DELETION_FAILURE", "execution.TEMP_ACTION_OUTPUT_DIRECTORY_CREATION_FAILURE",
	"execution.PERSISTENT_ACTION_OUTPUT_DIRECTORY_CREATION_FAILURE", "execution.LOCAL_OUTPUT_DIRECTORY_SYMLINK_FAILURE",
	"execution.LOCAL_TEMPLATE_EXPANSION_FAILURE", "execution.INPUT_DIRECTORY_CHECK_IO_EXCEPTION",
	"execution.EXTRA_ACTION_OUTPUT_CREATION_FAILURE", "execution.TEST_RUNNER_IO_EXCEPTION", "execution.FILE_WRITE_IO_EXCEPTION",
	"execution.TEST_OUT_ERR_IO_EXCEPTION", "execution.SYMLINK_TREE_MANIFEST_COPY_IO_EXCEPTION",
	"execution.SYMLINK_TREE_MANIFEST_LINK_IO_EXCEPTION", "execution.SYMLINK_TREE_CREATION_IO_EXCEPTION",
	"execution.SYMLINK_TREE_CREATION_COMMAND_EXCEPTION", "execution.ACTION_INPUT_READ_IO_EXCEPTION",
	"execution.DISCOVERED_INPUT_DOES_NOT_EXIST", "execution.SYMLINK_TREE_DELETION_IO_EXCEPTION",
	"filesystem", "filesystem.EMBEDDED_BINARIES_ENUMERATION_FAILURE", "filesystem.SERVER_PID_TXT_FILE_READ_FAILURE",
	"filesystem.SERVER_FILE_WRITE_FAILURE", "filesystem.FILESYSTEM_JNI_NOT_AVAILABLE", "filesystem.FAILED_TO_LOCK_INSTALL_BASE",
	"filesystem.REMOTE_FILE_EVICTED",
	"localExecution",
	"actionCache", "actionCache.INITIALIZATION_FAILURE",
	"sandbox", "sandbox.INITIALIZATION_FAILURE", "sandbox.EXECUTION_IO_EXCEPTION", "sandbox.SUBPROCESS_START_FAILED",
	"sandbox.COPY_INPUTS_IO_EXCEPTION", "sandbox.COPY_OUTPUTS_IO_EXCEPTION",
	"includeScanning", "includeScanning.INITIALIZE_INCLUDE_HINTS_ERROR", "includeScanning.SCANNING_IO_EXCEPTION",
	"includeScanning.INCLUDE_HINTS_FILE_NOT_IN_PACKAGE", "includeScanning.INCLUDE_HINTS_READ_FAILURE",
	"includeScanning.SYSTEM_PACKAGE_LOAD_FAILURE",
	"javaCompile", "javaCompile.JDEPS_READ_IO_EXCEPTION", "javaCompile.REDUCED_CLASSPATH_FALLBACK_CLEANUP_FAILURE",
	"cppCompile", "cppCompile.FIND_USED_HEADERS_IO_EXCEPTION", "cppCompile.COPY_OUT_ERR_FAILURE", "cppCompile.D_FILE_READ_FAILURE",
	"starlarkAction", "starlarkAction.UNUSED_INPUT_LIST_READ_FAILURE",
	"ninjaAction", "ninjaAction.INVALID_DEPFILE_DECLARED_DEPENDENCY", "ninjaAction.D_FILE_PARSE_FAILURE",
	"dynamicExecution", "dynamicExecution.XCODE_RELATED_PREREQ_UNMET",
	"failAction", "symlinkAction", "symlinkAction.LINK_LOG_IO_EXCEPTION", "cppLink", "ltoAction", "testAction",
	"worker", "worker.PREFETCH_FAILURE",
	"crash", "crash.CRASH_OOM",
	"interrupted", "interrupted.INTERRUPTED",
}

type failedTargetsInput struct {
	verdict, inputs, tools, executed, rules, workspace string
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
		target := mergebot.FailedTarget{Label: t.Label, Status: t.Status, Inputs: inputs}
		if f := t.Failure; f != nil {
			target.Class, target.Log, target.Infrastructure = f.Class, f.Log, slices.Contains(infrastructureClasses, f.Class)
		}
		file.Targets = append(file.Targets, target)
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
	return file
}

type failedRule struct {
	tags  []string
	local bool
}

// undeclaredState names what lets the test fail from a state no input shows, so its failure cannot
// show that a group whose members reach none of its inputs is not at fault: the tags no-sandbox and
// local, and local = True, run it outside Bazel's sandbox; requires-network lets it reach the
// network (bazel/go/services.bzl's SANDBOX_EXITS); job-service=<service> gives it a server the
// job's tests share (its JOB_SERVICE_TAG); external marks a test whose result its inputs do not
// decide, as service_test_tags keeps it on a service owner whose sandbox exits it takes away, since
// its tests still read the checkout and the host's tools.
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
