package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/sjawhar/legion/daemon/internal/launcher"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// shimCwd and shimHead begin the two lines the shim prints on role-init's stdout.
const (
	shimCwd  = "reviewclonereplay shim: cwd "
	shimHead = "reviewclonereplay shim: head "
)

// treeHash is the SHA-256 of each of names under root, in order: each directory's whole tree, each
// file's path, length and bytes, and the absence of a name that is not there.
func treeHash(root string, names ...string) (string, error) {
	sum := sha256.New()
	for _, name := range names {
		top := filepath.Join(root, name)
		err := filepath.WalkDir(top, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				if path == top && errors.Is(err, fs.ErrNotExist) {
					fmt.Fprintf(sum, "absent %s\n", name)
					return nil
				}
				return err
			}
			rel, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			if entry.IsDir() {
				fmt.Fprintf(sum, "directory %s\n", rel)
				return nil
			}
			body, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			fmt.Fprintf(sum, "file %s %d\n", rel, len(body))
			sum.Write(body)
			return nil
		})
		if err != nil {
			return "", err
		}
	}
	return hex.EncodeToString(sum.Sum(nil)), nil
}

// binaryRecord is one binary's record: its name, where it came from, its path, whether it is
// expected to hold the fix, its `legion version`, what stopped its step, "" where it ran, and each
// launch.
type binaryRecord struct {
	Name     string         `json:"name"`
	Source   string         `json:"source"`
	Legion   string         `json:"legion"`
	Fixed    bool           `json:"fixed"`
	Version  string         `json:"version"`
	Error    string         `json:"error"`
	Launches []launchRecord `json:"launches"`
}

// launchKind is what a launch does: a plain one, the forced failure, or the forced failure with a
// process planted in role-init's user namespace.
type launchKind string

const (
	launchPlain   launchKind = "plain"
	launchForced  launchKind = "forced failure"
	launchPlanted launchKind = "forced failure with a planted leak"
)

// launchRecord is one launch of role-init as it ran. Exit is role-init's own (-1 where a signal
// ended it, Signal naming it), StatusFD what it wrote on descriptor 3, and ShimExit and ShimSignal
// the wait status read from it, none where it wrote none. Before, After and AfterKill are the
// censuses before role-init started, once it had exited and been reaped (settle), and once the
// harness had killed every process the counting rule found after it (Killed, by pid).
// RemakeLines are the lines of stderr that say the review clone is made again, VerifiedLines those
// that say where it stands, each with its index among stderr's lines. Error is what kept the
// harness from running the launch whole, "" where it did.
type launchRecord struct {
	N             int           `json:"n"`
	Kind          launchKind    `json:"kind"`
	Argv          []string      `json:"argv"`
	Env           []string      `json:"env"`
	Error         string        `json:"error"`
	Seconds       float64       `json:"seconds"`
	TimedOut      bool          `json:"timed_out"`
	Exit          int           `json:"exit"`
	Signal        string        `json:"signal"`
	StatusFD      string        `json:"status_fd"`
	ShimExit      *int          `json:"shim_exit"`
	ShimSignal    string        `json:"shim_signal"`
	ShimCwd       string        `json:"shim_cwd"`
	ShimHead      string        `json:"shim_head"`
	RemakeLines   []indexedLine `json:"remake_lines"`
	VerifiedLines []indexedLine `json:"verified_lines"`
	Before        censusRecord  `json:"before"`
	Peak          peakRecord    `json:"peak"`
	After         censusRecord  `json:"after"`
	Killed        []int         `json:"killed"`
	AfterKill     censusRecord  `json:"after_kill"`
	SharedBefore  string        `json:"shared_before"`
	SharedAfter   string        `json:"shared_after"`
	Refs          refsRecord    `json:"refs"`
	Fault         *faultRecord  `json:"fault,omitempty"`
	Planted       *plantRecord  `json:"planted,omitempty"`
	Stdout        string        `json:"stdout"`
	Stderr        string        `json:"stderr"`
}

type indexedLine struct {
	Index int    `json:"index"`
	Text  string `json:"text"`
}

// refsRecord is the review clone's refs after a launch, "" for a ref it does not hold: the head
// under review, the default branch's, and the stale ref of the branch origin deleted.
type refsRecord struct {
	HeadUnderReview string `json:"head_under_review"`
	OriginMain      string `json:"origin_main"`
	StaleRef        string `json:"stale_ref"`
}

// plantRecord is the planted process as the harness started it: whether the provision reached its
// first fetch, nsenter's argv, whether it started and whether it stood in role-init's user
// namespace before the harness released the fetch, whether the harness had to end it by the pid it
// kept because the rule's kill did not, and what went wrong.
type plantRecord struct {
	Reached         bool     `json:"reached"`
	Argv            []string `json:"argv"`
	Started         bool     `json:"started"`
	Joined          bool     `json:"joined"`
	KilledByKeptPID bool     `json:"killed_by_kept_pid"`
	Error           string   `json:"error"`
}

func binaryCommand(args []string) int {
	flags := flag.NewFlagSet("binary", flag.ExitOnError)
	work := flags.String("work", "", "the Job's work directory, on its disk volume")
	name := flags.String("name", "", "the binary's name in the result")
	legion := flags.String("legion", "", "the legion binary under test")
	source := flags.String("source", "", "where the binary came from: a commit built here, or an image")
	fixed := flags.Bool("fixed", false, "the binary is expected to hold the fix: run the forced failure and the planted leak too")
	_ = flags.Parse(args)
	if *work == "" || !regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`).MatchString(*name) || *legion == "" || flags.NArg() > 0 {
		usage()
	}
	record := runBinary(*work, *name, *legion, *source, *fixed)
	if record.Error != "" {
		logf("binary %s: %s", *name, record.Error)
	}
	return writeRecord(filepath.Join(*work, outDir, *name+".json"), record)
}

// binaryRun is one binary's launches: the work directory, this binary's own directory under it,
// the binary and this program, the image's tools, the state's record, role-init's cover and
// TMPDIR, the harness's own processes and user namespace, and the environment of its reads of the
// review clone.
type binaryRun struct {
	dir, legion, self string
	tools             tools
	state             stateRecord
	cover             launcher.RoleCover
	tmp               string
	known             map[int]bool
	own               nsID
	inspect           []string
}

func runBinary(work, name, legion, source string, fixed bool) binaryRecord {
	record := binaryRecord{Name: name, Source: source, Legion: legion, Fixed: fixed}
	fail := func(err error) binaryRecord {
		record.Error = err.Error()
		return record
	}
	logf("binary %s: %s, %s", name, source, legion)
	raw, err := os.ReadFile(filepath.Join(work, outDir, stateFile))
	if err != nil {
		return fail(fmt.Errorf("read the state step's record: %w", err))
	}
	var state stateRecord
	if err := json.Unmarshal(raw, &state); err != nil {
		return fail(fmt.Errorf("read the state step's record: %w", err))
	}
	if state.Error != "" {
		return fail(fmt.Errorf("the state step failed: %s", state.Error))
	}
	t, err := imageTools()
	if err != nil {
		return fail(err)
	}
	self, err := os.Executable()
	if err != nil {
		return fail(fmt.Errorf("find this program: %w", err))
	}
	ctx, cancel := context.WithTimeout(context.Background(), versionWait)
	version, err := exec.CommandContext(ctx, legion, "version").CombinedOutput()
	cancel()
	record.Version = strings.TrimSpace(string(version))
	if err != nil {
		record.Version = fmt.Sprintf("unread: %v: %s", err, record.Version)
	}
	logf("binary %s: legion version: %s", name, record.Version)
	ownFile, err := os.Open("/proc/self/ns/user")
	if err != nil {
		return fail(fmt.Errorf("hold the container's user namespace: %w", err))
	}
	defer func() { _ = ownFile.Close() }()
	own, err := nsOfFile(ownFile)
	if err != nil {
		return fail(fmt.Errorf("read the container's user namespace: %w", err))
	}
	scenario := filepath.Join(work, scenarioDir)
	if err := os.RemoveAll(scenario); err != nil {
		return fail(fmt.Errorf("clear the scenario the binary before left: %w", err))
	}
	if err := copyTree(filepath.Join(work, pristineDir), scenario); err != nil {
		return fail(err)
	}
	dir := filepath.Join(work, runsDir, name)
	if exists(dir) {
		return fail(fmt.Errorf("%s is there already: each binary's name is its own", dir))
	}
	cover, err := launcher.LayOutRole(filepath.Join(dir, "layout"), role)
	if err != nil {
		return fail(fmt.Errorf("lay out role-init's cover: %w", err))
	}
	b := &binaryRun{
		dir: dir, legion: legion, self: self, tools: t, state: state, cover: cover,
		tmp: filepath.Join(dir, "tmp"), known: ownPIDs(), own: own,
		inspect: inspectEnv(harnessEnv(t.path(), filepath.Join(scenario, "home"))),
	}
	kinds := []launchKind{launchPlain, launchPlain}
	if fixed {
		kinds = append(kinds, launchForced, launchPlanted)
	}
	for i, kind := range kinds {
		launch := b.launch(i+1, kind)
		logLaunch(name, launch)
		record.Launches = append(record.Launches, launch)
	}
	return record
}

// launch runs launch n, of kind, and records it.
func (b *binaryRun) launch(n int, kind launchKind) launchRecord {
	record := launchRecord{N: n, Kind: kind, Exit: -1}
	fail := func(format string, args ...any) launchRecord {
		record.Error = fmt.Sprintf(format, args...)
		return record
	}
	dir := filepath.Join(b.dir, "launch-"+strconv.Itoa(n))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fail("make %s: %v", dir, err)
	}
	path, fault := b.tools.path(), ""
	if kind != launchPlain {
		fault = filepath.Join(dir, "fault")
		if err := layOutFault(fault, b.self, b.tools.git, kind == launchPlanted); err != nil {
			return fail("lay out the forced failure: %v", err)
		}
		path = filepath.Join(fault, "bin") + string(os.PathListSeparator) + path
	}
	argv, err := launcher.RoleInitArgv(launcher.RoleInitConfig{
		RoleCover: b.cover, Role: role, Generation: uint64(n), StatusFD: statusFD, Argv: []string{b.self, "shim"},
	})
	if err != nil {
		return fail("write role-init's argv: %v", err)
	}
	argv[0] = b.legion
	record.Argv = argv
	record.Env = []string{
		"LEGION_WORKSPACE=" + b.state.ReviewClone,
		"LEGION_ROLE=" + role,
		"LEGION_ISSUE=" + issue,
		"LEGION_DEFAULT_BRANCH=" + defaultBranch,
		workspace.ReviewHeadEnv + "=" + b.state.Commits.Head,
		"TMPDIR=" + b.tmp,
		"HOME=" + b.cover.Home,
		"PATH=" + path,
	}
	record.SharedBefore = b.sharedRecord()
	record.Before = takeCensus(b.known, namespaces{own: b.own}, true)
	stdoutPath, stderrPath := filepath.Join(dir, "role-init.stdout"), filepath.Join(dir, "role-init.stderr")
	stdout, err := os.Create(stdoutPath)
	if err != nil {
		return fail("make role-init's stdout: %v", err)
	}
	defer func() { _ = stdout.Close() }()
	stderr, err := os.Create(stderrPath)
	if err != nil {
		return fail("make role-init's stderr: %v", err)
	}
	defer func() { _ = stderr.Close() }()
	attr, err := launcher.RoleNamespaceAttr()
	if err != nil {
		return fail("role-init's namespaces: %v", err)
	}
	read, write, err := os.Pipe()
	if err != nil {
		return fail("role-init's status pipe: %v", err)
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env, cmd.Stdout, cmd.Stderr = record.Env, stdout, stderr
	cmd.ExtraFiles = []*os.File{write}
	cmd.SysProcAttr = attr
	began := time.Now()
	err = cmd.Start()
	_ = write.Close()
	if err != nil {
		_ = read.Close()
		return fail("start role-init: %v", err)
	}
	ns := namespaces{own: b.own}
	if held, err := os.Open("/proc/" + strconv.Itoa(cmd.Process.Pid) + "/ns/user"); err != nil {
		record.Error = fmt.Sprintf("hold role-init's user namespace: %v", err)
	} else {
		defer func() { _ = held.Close() }()
		if ns.role, err = nsOfFile(held); err != nil {
			record.Error = fmt.Sprintf("read role-init's user namespace: %v", err)
		}
	}
	stopSampling, peaks := make(chan struct{}), make(chan peakRecord, 1)
	go func() { peaks <- samplePeak(b.known, ns, stopSampling) }()
	var status []byte
	ended := make(chan struct{})
	go func() {
		status, _ = io.ReadAll(read)
		_ = read.Close()
		_ = cmd.Wait()
		close(ended)
	}()
	deadline := time.AfterFunc(launchDeadline, func() { _ = cmd.Process.Kill() })
	var planted *plantedProcess
	if kind == launchPlanted {
		planted = plant(fault, cmd.Process.Pid, ns.role, ended)
		record.Planted = &planted.record
	}
	<-ended
	record.TimedOut = !deadline.Stop()
	record.Seconds = time.Since(began).Seconds()
	close(stopSampling)
	peak := <-peaks
	record.Exit = cmd.ProcessState.ExitCode()
	if wait, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); ok && wait.Signaled() {
		record.Signal = wait.Signal().String()
	}
	record.StatusFD = string(status)
	if value, err := strconv.ParseUint(strings.TrimSpace(record.StatusFD), 10, 32); err == nil {
		wait := syscall.WaitStatus(value)
		code := wait.ExitStatus()
		record.ShimExit = &code
		if wait.Signaled() {
			record.ShimSignal = wait.Signal().String()
		}
	}
	record.After = b.settle(ns, record.Before)
	record.Peak = peakRecord{
		Role:      max(peak.Role, record.Before.Role, record.After.Role),
		Container: max(peak.Container, record.Before.Container, record.After.Container),
	}
	// Every process the rule found after role-init is ended here, so no launch starts beside one an
	// earlier launch left; the planted process is found and ended this way, never by the pid the
	// harness kept.
	for _, p := range record.After.Processes {
		if err := syscall.Kill(p.PID, syscall.SIGKILL); err == nil {
			record.Killed = append(record.Killed, p.PID)
		}
	}
	if planted != nil {
		planted.end()
	}
	record.AfterKill = b.settle(ns, record.Before)
	record.SharedAfter = b.sharedRecord()
	record.Refs = b.reviewRefs()
	out, _ := os.ReadFile(stdoutPath)
	record.Stdout = string(out)
	for _, line := range strings.Split(record.Stdout, "\n") {
		if cwd, ok := strings.CutPrefix(line, shimCwd); ok {
			record.ShimCwd = cwd
		}
		if head, ok := strings.CutPrefix(line, shimHead); ok {
			record.ShimHead = head
		}
	}
	errOut, _ := os.ReadFile(stderrPath)
	record.Stderr = string(errOut)
	for i, line := range strings.Split(record.Stderr, "\n") {
		if strings.Contains(line, "made again") {
			record.RemakeLines = append(record.RemakeLines, indexedLine{Index: i, Text: line})
		}
		if strings.Contains(line, " verified at ") {
			record.VerifiedLines = append(record.VerifiedLines, indexedLine{Index: i, Text: line})
		}
	}
	if fault != "" {
		record.Fault = readFault(fault)
	}
	return record
}

// settle waits up to settleWait for the counts to come back to before's, and answers the last
// census: after role-init's exit, for the end of its PID namespace to have taken the processes of
// the role in it; after the harness's kill, for the processes it killed to be gone. A process that
// outlives the wait, as the planted one does role-init, is in the census it answers.
func (b *binaryRun) settle(ns namespaces, before censusRecord) censusRecord {
	until := time.Now().Add(settleWait)
	for {
		census := takeCensus(b.known, ns, true)
		if (census.Role == before.Role && census.Container == before.Container) || !time.Now().Before(until) {
			return census
		}
		time.Sleep(sampleEvery)
	}
}

// sharedRecord is the hash of the shared clone's refs and .git/shallow, "" where they cannot be
// read.
func (b *binaryRun) sharedRecord() string {
	sum, err := treeHash(b.state.SharedClone, ".git/refs", ".git/packed-refs", ".git/shallow")
	if err != nil {
		logf("hash the shared clone's refs and .git/shallow: %v", err)
		return ""
	}
	return sum
}

func (b *binaryRun) reviewRefs() refsRecord {
	read := func(ref string) string {
		at, err := run(b.inspect, b.state.ReviewClone, b.tools.git, "rev-parse", "--verify", "--quiet", ref)
		if err != nil {
			return ""
		}
		return at
	}
	return refsRecord{HeadUnderReview: read(reviewHeadRef), OriginMain: read(originMainRef), StaleRef: read(b.state.StaleRef)}
}

func logLaunch(name string, l launchRecord) {
	shim := "none"
	if l.ShimExit != nil {
		shim = "exit " + strconv.Itoa(*l.ShimExit)
		if l.ShimSignal != "" {
			shim += ", signal " + l.ShimSignal
		}
	}
	describeAll := func(list []process) string {
		parts := make([]string, 0, len(list))
		for _, p := range list {
			part := fmt.Sprintf("%d:%s [%s]", p.PID, p.Comm, p.Cmdline)
			if p.Place != "" {
				part += " in " + p.Place
			}
			if p.Error != "" {
				part += " unread: " + p.Error
			}
			parts = append(parts, part)
		}
		return strings.Join(parts, ", ")
	}
	fmt.Printf("== %s launch %d (%s)\n", name, l.N, l.Kind)
	fmt.Printf("argv: %s\nenv: %s\n", strings.Join(l.Argv, " "), strings.Join(l.Env, " "))
	if l.Error != "" {
		fmt.Printf("the harness could not run it whole: %s\n", l.Error)
	}
	fmt.Printf("role-init: exit %d %s, %.1f s, its bound reached %t; descriptor 3 [%s], the shim's %s\n", l.Exit, l.Signal, l.Seconds, l.TimedOut, strings.TrimSpace(l.StatusFD), shim)
	fmt.Printf("the role's processes: before %d, peak %d, after %d, after the kill %d; the container's: before %d, peak %d, after %d, after the kill %d\n",
		l.Before.Role, l.Peak.Role, l.After.Role, l.AfterKill.Role, l.Before.Container, l.Peak.Container, l.After.Container, l.AfterKill.Container)
	fmt.Printf("the role's after it: [%s]; killed %v; unread: [%s]; the container's others: [%s]\n",
		describeAll(l.After.Processes), l.Killed, describeAll(l.After.Unread), describeAll(l.After.Others))
	fmt.Printf("the shared clone's refs and .git/shallow: before %s, after %s\n", l.SharedBefore, l.SharedAfter)
	fmt.Printf("the review clone's refs: head-under-review %q, origin/main %q, the stale ref %q\n", l.Refs.HeadUnderReview, l.Refs.OriginMain, l.Refs.StaleRef)
	if l.Fault != nil {
		fmt.Printf("the forced failure: first fetch %t, child pid %q, held %t, reached %t, released %t\n", l.Fault.FirstFetch, l.Fault.ChildPID, l.Fault.Held, l.Fault.Reached, l.Fault.Released)
	}
	if l.Planted != nil {
		fmt.Printf("the planted process: %s; reached %t, started %t, joined %t, killed by the kept pid %t; %s\n",
			strings.Join(l.Planted.Argv, " "), l.Planted.Reached, l.Planted.Started, l.Planted.Joined, l.Planted.KilledByKeptPID, l.Planted.Error)
	}
	fmt.Printf("role-init's stdout:\n%s\nrole-init's stderr:\n%s\n", l.Stdout, l.Stderr)
}

// shim prints the directory it starts in, which role-init makes the reviewer's clone, and the
// commit the first git on PATH reads as HEAD there, then exits 0.
func shim() {
	wd, err := os.Getwd()
	if err != nil {
		wd = "unread: " + err.Error()
	}
	fmt.Println(shimCwd + wd)
	head, err := exec.Command("git", "rev-parse", "HEAD").CombinedOutput()
	if err != nil {
		fmt.Printf("%sunread: %v: %s\n", shimHead, err, strings.TrimSpace(string(head)))
	} else {
		fmt.Println(shimHead + strings.TrimSpace(string(head)))
	}
	os.Exit(0)
}
