package main

import (
	"bytes"
	"context"
	"debug/elf"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/rogpeppe/go-internal/testscript"
	"github.com/sjawhar/envoy/internal/cmdtest"
)

// TestContractReads runs parts (3) and (4) of c-contract-reads from testdata/script/help_reads.txtar.
// Each call of envoy runs in a network namespace with no route, under strace -f -e
// trace=%file,%network. The trace splits at the stat of /dev/null/clikit-parsed that a testhooks
// build of clikit makes when parsing ends. The baseline is the empty main of testdata/emptymain,
// built with the same flags and traced the same way. strace or a namespace that is missing is
// UNKNOWN, and the test fails.
func TestContractReads(t *testing.T) {
	p := testscript.Params{
		Files: []string{filepath.Join("testdata", "script", "help_reads.txtar")},
		Setup: func(env *testscript.Env) error {
			env.Values[readsKey{}] = &readsState{t: env.T().(scriptT).T, baselines: map[string]map[string]bool{}}
			return nil
		},
		Cmds: map[string]func(*testscript.TestScript, bool, []string){
			"tracer": readsTracer,
			"interp": readsInterp,
			"leaves": readsLeaves,
			"call":   readsCall,
		},
	}
	if deadline, ok := t.Deadline(); ok {
		p.Deadline = deadline
	}
	testscript.RunT(scriptT{t}, p)
}

// scriptT gives each script's *testing.T to its commands: the fake servers of a call need it.
type scriptT struct{ *testing.T }

func (s scriptT) Run(name string, f func(testscript.T)) {
	s.T.Run(name, func(t *testing.T) { f(scriptT{t}) })
}

func (scriptT) Verbose() bool { return testing.Verbose() }

type readsKey struct{}

// traceModes gives the go build flags of each build mode. cmdtest looks a prebuilt binary up by
// these flags in Bazel, where pure = "on" and pure = "off" make the two modes.
var traceModes = map[string][]string{
	"static":  {"-tags", "testhooks,netgo,osusergo"},
	"dynamic": {"-tags", "testhooks", "-ldflags=-linkmode=external"},
}

const (
	parseMarker = "/dev/null/clikit-parsed"
	capNetAdmin = 12
	// unknownFlag is the unknown flag of each refused call.
	unknownFlag = "--no-such-flag-of-contract-reads"
)

var (
	traceLine = regexp.MustCompile(`^(?:\d+\s+)?([a-z_0-9]+)\((.*)$`)
	quoted    = regexp.MustCompile(`"([^"]*)"`)
	loopback  = regexp.MustCompile(`^https?://(127\.0\.0\.1:\d+)`)
	panicLine = regexp.MustCompile(`(?m)^panic: .*$`)
)

type readsState struct {
	t                *testing.T
	strace, netnsrun string
	mu               sync.Mutex
	baselines        map[string]map[string]bool
}

func state(ts *testscript.TestScript) *readsState { return ts.Value(readsKey{}).(*readsState) }

// report ends a command: a problem fails it, and with ! no problem fails it.
func report(ts *testscript.TestScript, neg bool, problems []string) {
	for _, problem := range problems {
		fmt.Fprintln(ts.Stderr(), problem)
	}
	switch {
	case neg && len(problems) == 0:
		ts.Fatalf("the check found no problem, and the script wants one")
	case !neg && len(problems) != 0:
		ts.Fatalf("%d problems", len(problems))
	}
}

func modeFlags(ts *testscript.TestScript, mode string) []string {
	flags, ok := traceModes[mode]
	if !ok {
		ts.Fatalf("build mode %q is none of static and dynamic", mode)
	}
	return flags
}

func (s *readsState) envoy(mode string) string {
	return cmdtest.BuildCommand(s.t, modeCommand(cmdtest.Command{Name: "envoy"}, mode))
}

func (s *readsState) emptymain(mode string) string {
	return cmdtest.BuildCommand(s.t, modeCommand(cmdtest.Command{Name: "emptymain", Target: "./testdata/emptymain"}, mode))
}

// modeCommand gives c the flags of mode. Outside Bazel, a dynamic build also sets CGO_ENABLED=1, so
// that a go without a C compiler fails the build instead of making a static binary.
func modeCommand(c cmdtest.Command, mode string) cmdtest.Command {
	c.Flags = slices.Clone(traceModes[mode])
	if _, declared := os.LookupEnv("ENVOY_TEST_BINARIES"); !declared && mode == "dynamic" {
		c.Env = append(os.Environ(), "CGO_ENABLED=1")
	}
	return c
}

// readsTracer finds strace (LEGION_PREPUSH_STRACE, else PATH) and checks that a network namespace
// with no route runs here. Either one missing is UNKNOWN.
func readsTracer(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) != 0 {
		ts.Fatalf("usage: tracer")
	}
	s := state(ts)
	strace, given := os.LookupEnv("LEGION_PREPUSH_STRACE")
	switch {
	case given && !filepath.IsAbs(strace):
		ts.Fatalf("UNKNOWN: LEGION_PREPUSH_STRACE=%q is not an absolute path", strace)
	case !given:
		var err error
		if strace, err = exec.LookPath("strace"); err != nil {
			ts.Fatalf("UNKNOWN: strace is not on PATH and LEGION_PREPUSH_STRACE is unset (%v), so no call can be traced", err)
		}
	}
	s.strace = strace
	s.netnsrun = cmdtest.BuildCommand(s.t, cmdtest.Command{Name: "netnsrun", Target: "./testdata/netnsrun"})
	cmd := exec.CommandContext(context.Background(), s.netnsrun, "-check", "--", strace, "-V")
	cmd.SysProcAttr = namespaceAttr()
	out, err := cmd.CombinedOutput()
	if err != nil {
		ts.Fatalf("UNKNOWN: no network namespace with no route runs strace here: %v: %s", err, out)
	}
	fmt.Fprintf(ts.Stdout(), "tracer: %s; %s", strace, out)
}

// namespaceAttr starts a process in a new user and network namespace. It maps the test's own user
// and group, and passes CAP_NET_ADMIN so that netnsrun can bring the loopback interface up.
func namespaceAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{
		Cloneflags:                 syscall.CLONE_NEWUSER | syscall.CLONE_NEWNET,
		UidMappings:                []syscall.SysProcIDMap{{ContainerID: os.Getuid(), HostID: os.Getuid(), Size: 1}},
		GidMappings:                []syscall.SysProcIDMap{{ContainerID: os.Getgid(), HostID: os.Getgid(), Size: 1}},
		GidMappingsEnableSetgroups: false,
		AmbientCaps:                []uintptr{capNetAdmin},
	}
}

func interpreter(path string) (string, error) {
	file, err := elf.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	for _, prog := range file.Progs {
		if prog.Type == elf.PT_INTERP {
			data, err := io.ReadAll(prog.Open())
			return strings.TrimRight(string(data), "\x00"), err
		}
	}
	return "", nil
}

// interpreterProblems compares the ELF interpreters of envoy in mode and of the baseline built in
// baselineMode. A static build has none; a dynamic build has one.
func (s *readsState) interpreterProblems(mode, baselineMode string) (string, []string) {
	envoy, err := interpreter(s.envoy(mode))
	if err != nil {
		return "", []string{fmt.Sprintf("read the ELF interpreter of envoy (%s): %v", mode, err)}
	}
	baseline, err := interpreter(s.emptymain(baselineMode))
	if err != nil {
		return "", []string{fmt.Sprintf("read the ELF interpreter of emptymain (%s): %v", baselineMode, err)}
	}
	var problems []string
	if envoy != baseline {
		problems = append(problems, fmt.Sprintf("different ELF interpreters: envoy (%s) has %q, the baseline emptymain (%s) has %q", mode, envoy, baselineMode, baseline))
	}
	if (mode == "static") != (envoy == "") {
		problems = append(problems, fmt.Sprintf("envoy (%s) has the ELF interpreter %q", mode, envoy))
	}
	return envoy, problems
}

// readsInterp: interp MODE [BASELINE_MODE].
func readsInterp(ts *testscript.TestScript, neg bool, args []string) {
	if len(args) < 1 || len(args) > 2 {
		ts.Fatalf("usage: interp MODE [BASELINE_MODE]")
	}
	baselineMode := args[len(args)-1]
	modeFlags(ts, args[0])
	modeFlags(ts, baselineMode)
	interp, problems := state(ts).interpreterProblems(args[0], baselineMode)
	if len(problems) == 0 {
		fmt.Fprintf(ts.Stdout(), "%s: envoy and emptymain (%s) have the ELF interpreter %q\n", args[0], baselineMode, interp)
	}
	report(ts, neg, problems)
}

type traced struct{ call, subject string }

func (c traced) String() string { return c.call + " " + c.subject }

type traceRun struct {
	exit           int
	stdout, stderr string
	before, after  []traced
	marked         bool
	reached        []string
	dirs           map[string]string
	unknown        error
}

// callEnv holds the directories of one call: HOME, each XDG_* directory, TMPDIR and the working
// directory, each new and empty except the example's ./envoy.json.
type callEnv struct {
	dirs map[string]string
	work string
}

var watched = []string{"HOME", "XDG_CONFIG_HOME", "XDG_CACHE_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_RUNTIME_DIR"}

func newCallEnv(t *testing.T) callEnv {
	root := t.TempDir()
	env := callEnv{dirs: map[string]string{}, work: filepath.Join(root, "work")}
	for _, name := range append(slices.Clone(watched), "TMPDIR") {
		env.dirs[name] = filepath.Join(root, name)
	}
	for _, dir := range append(mapValues(env.dirs), env.work) {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return env
}

func mapValues(m map[string]string) []string {
	var values []string
	for _, value := range m {
		values = append(values, value)
	}
	slices.Sort(values)
	return values
}

// expand replaces {HOME}, {XDG_CONFIG_HOME} and the other placeholders with the call's directories.
func (c callEnv) expand(args []string) []string {
	out := make([]string, len(args))
	for i, arg := range args {
		for name, dir := range c.dirs {
			arg = strings.ReplaceAll(arg, "{"+name+"}", dir)
		}
		out[i] = arg
	}
	return out
}

// trace runs bin with args in the namespace, under strace, against the example rig.
func (s *readsState) trace(bin string, env callEnv, args []string) traceRun {
	t := s.t
	rig := exampleRig(t)
	if err := os.WriteFile(filepath.Join(env.work, "envoy.json"), []byte(`{"envoy":{"url":"`+rig.Env["ENVOY_URL"]+`"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	vars := []string{"PATH=/usr/bin:/bin", "ENVOY_TEST_ANCESTRY=omp", "ENVOY_TEST_SOCKET_TIMEOUT=2s"}
	for name, value := range rig.Env {
		if name != "HOME" {
			vars = append(vars, name+"="+value)
		}
	}
	for name, dir := range env.dirs {
		vars = append(vars, name+"="+dir)
	}
	runner := []string{}
	sockets, err := os.MkdirTemp("", "reads-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockets) })
	seen := map[string]bool{}
	for _, value := range rig.Env {
		if match := loopback.FindStringSubmatch(value); match != nil && !seen[match[1]] {
			seen[match[1]] = true
			runner = append(runner, "-forward", match[1]+"="+forward(t, sockets, match[1]))
		}
	}
	out := filepath.Join(t.TempDir(), "trace")
	runner = append(runner, "--", s.strace, "-f", "-qq", "-e", "trace=%file,%network", "-o", out, "--", bin)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, s.netnsrun, append(runner, args...)...)
	cmd.SysProcAttr = namespaceAttr()
	cmd.Env, cmd.Dir, cmd.Stdin = vars, env.work, strings.NewReader("hello")
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	run := traceRun{dirs: env.dirs}
	err = cmd.Run()
	run.stdout, run.stderr = stdout.String(), stderr.String()
	var exited *exec.ExitError
	switch {
	case errors.As(err, &exited):
		run.exit = exited.ExitCode()
	case err != nil:
		run.unknown = fmt.Errorf("UNKNOWN: start the namespace runner: %v", err)
		return run
	}
	if strings.HasPrefix(run.stderr, "netnsrun: ") {
		run.unknown = fmt.Errorf("UNKNOWN: %s", strings.TrimSpace(run.stderr))
		return run
	}
	data, err := os.ReadFile(out)
	if err != nil {
		run.unknown = fmt.Errorf("UNKNOWN: strace wrote no trace (%v): %s", err, run.stderr)
		return run
	}
	execs := 0
	for line := range strings.Lines(string(data)) {
		match := traceLine.FindStringSubmatch(strings.TrimSpace(line))
		if match == nil {
			continue
		}
		subject := strings.SplitN(match[2], ",", 2)[0]
		if path := quoted.FindStringSubmatch(match[2]); path != nil {
			subject = path[1]
		}
		if match[1] == "execve" {
			if subject == bin {
				execs++
			}
			continue
		}
		call := traced{match[1], subject}
		switch {
		case !run.marked && subject == parseMarker:
			run.marked = true
		case run.marked:
			run.after = append(run.after, call)
		default:
			run.before = append(run.before, call)
		}
	}
	if execs == 0 {
		run.unknown = fmt.Errorf("UNKNOWN: the trace holds no execve of %s", bin)
	}
	for _, request := range rig.Socket.Requests() {
		run.reached = append(run.reached, "socket "+request.Method+" "+request.Path)
	}
	for _, request := range rig.Listener.Requests() {
		run.reached = append(run.reached, "listener "+request.Method+" "+request.Path)
	}
	for _, session := range rig.Broker.Sessions() {
		run.reached = append(run.reached, "broker trade for "+session)
	}
	return run
}

// forward serves a Unix socket in dir and joins each of its connections to the TCP address target,
// where a fake server of the rig listens outside the namespace.
func forward(t *testing.T, dir, target string) string {
	path := filepath.Join(dir, fmt.Sprintf("%d.sock", len(mustReadDir(t, dir))))
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				upstream, err := net.Dial("tcp", target)
				if err != nil {
					return
				}
				defer upstream.Close()
				go func() { _, _ = io.Copy(upstream, conn); _ = upstream.(*net.TCPConn).CloseWrite() }()
				_, _ = io.Copy(conn, upstream)
			}()
		}
	}()
	return path
}

func mustReadDir(t *testing.T, dir string) []os.DirEntry {
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	return entries
}

// baseline traces the empty main of mode once, the same way as envoy, and keeps its calls.
func (s *readsState) baseline(mode string) (map[string]bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if calls, ok := s.baselines[mode]; ok {
		return calls, nil
	}
	if s.strace == "" {
		return nil, errors.New("UNKNOWN: the script runs tracer first")
	}
	run := s.trace(s.emptymain(mode), newCallEnv(s.t), nil)
	switch {
	case run.unknown != nil:
		return nil, run.unknown
	case run.exit != 0:
		return nil, fmt.Errorf("UNKNOWN: the empty main (%s) exited %d: %s", mode, run.exit, run.stderr)
	case len(run.before) == 0:
		return nil, fmt.Errorf("UNKNOWN: strace recorded no file call of the empty main (%s), so it cannot show one of envoy", mode)
	}
	calls := map[string]bool{}
	for _, call := range run.before {
		calls[call.String()] = true
	}
	s.baselines[mode] = calls
	return calls, nil
}

// threadReads are reads that the C library of a dynamic build makes when a new thread first calls
// malloc (glibc sizes its arenas from the online CPUs). Whether a call makes them depends on thread
// timing, not on envoy's code, so the empty main cannot be relied on to make them. judge allows them
// in a dynamic build alone and names each one it allowed.
var threadReads = map[string]bool{"openat /sys/devices/system/cpu/online": true}

func beyond(calls []traced, baseline map[string]bool, mode string) (extra, allowed []string) {
	for _, call := range calls {
		switch {
		case baseline[call.String()]:
		case mode == "dynamic" && threadReads[call.String()]:
			allowed = append(allowed, call.String())
		default:
			extra = append(extra, call.String())
		}
	}
	return extra, allowed
}

// judge runs one call of kind help, ordinary or refused and gives its problems:
//   - each call: no panic line, and nothing beyond the baseline before the marker;
//   - help: exit 0, the marker, no request to a fake server, HOME and each XDG_* directory empty;
//   - ordinary: exit 0 and the marker; after the marker it may read what its command reads;
//   - refused: exit 2, nothing beyond the baseline in the whole trace, no request, the
//     directories empty.
func (s *readsState) judge(mode, kind string, args []string, dryRun bool) (string, []string) {
	baseline, err := s.baseline(mode)
	if err != nil {
		return "", []string{err.Error()}
	}
	env := newCallEnv(s.t)
	args = env.expand(args)
	run := s.trace(s.envoy(mode), env, args)
	name := fmt.Sprintf("%s envoy %s", mode, strings.Join(args, " "))
	if run.unknown != nil {
		return name, []string{name + ": " + run.unknown.Error()}
	}
	var problems []string
	add := func(format string, a ...any) { problems = append(problems, name+": "+fmt.Sprintf(format, a...)) }
	if line := panicLine.FindString(run.stderr); line != "" {
		add("%s", line)
	}
	extra, allowed := beyond(run.before, baseline, mode)
	if len(extra) != 0 {
		add("before the marker, beyond the baseline: %s", strings.Join(extra, "; "))
	}
	wantExit := map[string]int{"help": 0, "ordinary": 0, "refused": 2}[kind]
	if run.exit != wantExit {
		add("exit %d, want %d; stderr %q", run.exit, wantExit, run.stderr)
	}
	switch kind {
	case "help", "ordinary":
		if !run.marked {
			add("no stat of %s, so where parsing ends is unknown", parseMarker)
		}
	case "refused":
		if run.marked {
			add("a refused call stats %s", parseMarker)
		}
		extra, allowedAfter := beyond(run.after, baseline, mode)
		allowed = append(allowed, allowedAfter...)
		if len(extra) != 0 {
			add("beyond the baseline: %s", strings.Join(extra, "; "))
		}
	}
	if kind != "ordinary" || dryRun {
		if len(run.reached) != 0 {
			add("reached %s", strings.Join(run.reached, "; "))
		}
	}
	if kind != "ordinary" {
		for _, name := range watched {
			if entries, err := os.ReadDir(run.dirs[name]); err != nil || len(entries) != 0 {
				add("%s holds %d entries (%v)", name, len(entries), err)
			}
		}
	}
	summary := fmt.Sprintf("%s: exit %d, marker %t, %d calls before it, %d after, reached %d", name, run.exit, run.marked, len(run.before), len(run.after), len(run.reached))
	if len(allowed) != 0 {
		summary += fmt.Sprintf("; allowed the C library's %s", strings.Join(allowed, "; "))
	}
	return summary, problems
}

// readsCall: call MODE KIND ARGS... runs one call and judges it as KIND.
func readsCall(ts *testscript.TestScript, neg bool, args []string) {
	if len(args) < 2 || !slices.Contains([]string{"help", "ordinary", "refused"}, args[1]) {
		ts.Fatalf("usage: call MODE help|ordinary|refused ARGS...")
	}
	modeFlags(ts, args[0])
	summary, problems := state(ts).judge(args[0], args[1], args[2:], slices.Contains(args, "--dry-run"))
	fmt.Fprintln(ts.Stdout(), summary)
	report(ts, neg, problems)
}

type catalogueCommand struct {
	Path     []string  `json:"path"`
	Kind     string    `json:"kind"`
	Examples []example `json:"examples"`
}

// readsLeaves: leaves MODE [CATALOGUE] runs three calls for each leaf of the catalogue: envoy
// help --json of the binary, or the file CATALOGUE.
func readsLeaves(ts *testscript.TestScript, neg bool, args []string) {
	if len(args) < 1 || len(args) > 2 {
		ts.Fatalf("usage: leaves MODE [CATALOGUE]")
	}
	mode := args[0]
	modeFlags(ts, mode)
	s := state(ts)
	var raw []byte
	if len(args) == 2 {
		raw = []byte(ts.ReadFile(args[1]))
	} else {
		var err error
		if raw, err = exec.Command(s.envoy(mode), "help", "--json").Output(); err != nil {
			ts.Fatalf("envoy help --json (%s): %v", mode, err)
		}
	}
	var doc struct {
		Commands []catalogueCommand `json:"commands"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		ts.Fatalf("read the catalogue: %v", err)
	}
	var leaves []catalogueCommand
	for _, command := range doc.Commands {
		if command.Kind != "group" {
			leaves = append(leaves, command)
		}
	}
	if len(leaves) == 0 {
		report(ts, neg, []string{fmt.Sprintf("UNKNOWN: the catalogue (%s) lists %d commands and no leaf, so no call was traced", mode, len(doc.Commands))})
		return
	}
	_, problems := s.interpreterProblems(mode, mode)
	if len(problems) != 0 {
		report(ts, neg, problems)
		return
	}
	type job struct {
		kind   string
		args   []string
		dryRun bool
	}
	var jobs []job
	for _, leaf := range leaves {
		jobs = append(jobs, job{kind: "help", args: append(slices.Clone(leaf.Path), "--help")})
		ordinary, dryRun, note := ordinaryCall(leaf)
		if note != "" {
			fmt.Fprintf(ts.Stdout(), "%s %s: %s\n", mode, strings.Join(leaf.Path, " "), note)
		}
		if ordinary == nil {
			problems = append(problems, fmt.Sprintf("%s %s: %s", mode, strings.Join(leaf.Path, " "), note))
		} else {
			jobs = append(jobs, job{kind: "ordinary", args: ordinary, dryRun: dryRun})
		}
		jobs = append(jobs, job{kind: "refused", args: append(slices.Clone(leaf.Path), unknownFlag)})
	}
	summaries := make([]string, len(jobs))
	found := make([][]string, len(jobs))
	var wg sync.WaitGroup
	limit := make(chan struct{}, 4)
	for i, j := range jobs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			limit <- struct{}{}
			defer func() { <-limit }()
			summaries[i], found[i] = s.judge(mode, j.kind, j.args, j.dryRun)
		}()
	}
	wg.Wait()
	for i := range jobs {
		fmt.Fprintln(ts.Stdout(), summaries[i])
		problems = append(problems, found[i]...)
	}
	fmt.Fprintf(ts.Stdout(), "%s: %d leaves of %d commands, %d calls\n", mode, len(leaves), len(doc.Commands), len(jobs))
	report(ts, neg, problems)
}

// ordinaryCall gives the leaf's first example of class fake or dry-run, without its envoy word. A
// leaf with none (cobra's help and completion commands) runs its bare path, and the note says so.
func ordinaryCall(leaf catalogueCommand) (args []string, dryRun bool, note string) {
	for _, e := range leaf.Examples {
		if e.Class != "fake" && e.Class != "dry-run" {
			continue
		}
		words, err := exampleWords(e.Command)
		if err != nil || len(words) < 2 || words[0] != "envoy" {
			return nil, false, fmt.Sprintf("the example %q cannot run: %v", e.Command, err)
		}
		return words[1:], e.Class == "dry-run", ""
	}
	return slices.Clone(leaf.Path), false, "no example of class fake or dry-run; the ordinary call is the bare path"
}
