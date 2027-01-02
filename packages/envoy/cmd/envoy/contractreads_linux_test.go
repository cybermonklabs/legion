package main

import (
	"bytes"
	"cmp"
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
// trace=%file,%network,read,close. A read counts only as a read of the file whose open returned its
// descriptor, before the close of that descriptor. The trace splits at the stat of /dev/null/clikit-parsed that a testhooks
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
			"tracer":   readsTracer,
			"interp":   readsInterp,
			"leaves":   readsLeaves,
			"call":     readsCall,
			"heldcall": readsHeldCall,
			"oldforms": readsOldForms,
		},
	}
	if deadline, ok := t.Deadline(); ok {
		p.Deadline = deadline
	}
	testscript.RunT(scriptT{t}, p)
}

type scriptT struct{ *testing.T }

func (s scriptT) Run(name string, f func(testscript.T)) {
	s.T.Run(name, func(t *testing.T) { f(scriptT{t}) })
}

func (scriptT) Verbose() bool { return testing.Verbose() }

type readsKey struct{}

var traceModes = map[string][]string{
	"static":  {"-tags", "testhooks,netgo,osusergo"},
	"dynamic": {"-tags", "testhooks", "-ldflags=-linkmode=external"},
}

const (
	parseMarker = "/dev/null/clikit-parsed"
	capNetAdmin = 12
	unknownFlag = "--no-such-flag-of-contract-reads"
)

var (
	traceLine = regexp.MustCompile(`^(?:(\d+)\s+)?([a-z_0-9]+)\((.*)$`)
	resumed   = regexp.MustCompile(`^(?:(\d+)\s+)?<\.\.\. ([a-z_0-9]+) resumed>`)
	returned  = regexp.MustCompile(` = (-?\d+)(?: .*)?$`)
	leadingFD = regexp.MustCompile(`^(\d+)[,)]`)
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

func modeCommand(c cmdtest.Command, mode string) cmdtest.Command {
	c.Flags = slices.Clone(traceModes[mode])
	if _, declared := os.LookupEnv("ENVOY_TEST_BINARIES"); !declared && mode == "dynamic" {
		c.Env = append(os.Environ(), "CGO_ENABLED=1")
	}
	return c
}

func readsTracer(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) != 0 {
		ts.Fatalf("usage: tracer")
	}
	s := state(ts)
	strace, given := os.LookupEnv("LEGION_STRACE")
	switch {
	case given && !filepath.IsAbs(strace):
		ts.Fatalf("UNKNOWN: LEGION_STRACE=%q is not an absolute path", strace)
	case !given:
		var err error
		if strace, err = exec.LookPath("strace"); err != nil {
			ts.Fatalf("UNKNOWN: strace is not on PATH and LEGION_STRACE is unset (%v), so no call can be traced", err)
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
	exit                    int
	stdout, stderr          string
	before, after           []traced
	marked                  bool
	execs                   int
	reached                 []string
	filesBefore, filesAfter []string
	unknown                 error
}

type callEnv struct {
	dirs  map[string]string
	work  string
	noRig bool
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

func (c callEnv) vars(rig map[string]string) []string {
	vars := []string{"PATH=/usr/bin:/bin", "ENVOY_TEST_ANCESTRY=omp", "ENVOY_TEST_SOCKET_TIMEOUT=2s", "GLIBC_TUNABLES=glibc.malloc.arena_max=8"}
	for name, value := range rig {
		if name != "HOME" && !c.noRig {
			vars = append(vars, name+"="+value)
		}
	}
	for name, dir := range c.dirs {
		vars = append(vars, name+"="+dir)
	}
	return vars
}

func (c callEnv) files() []string {
	var paths []string
	for _, name := range watched {
		_ = filepath.WalkDir(c.dirs[name], func(path string, _ os.DirEntry, err error) error {
			switch {
			case err != nil:
				paths = append(paths, path+": "+err.Error())
			case path != c.dirs[name]:
				paths = append(paths, path)
			}
			return nil
		})
	}
	return paths
}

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

func (s *readsState) trace(bin string, env callEnv, args []string) traceRun {
	t := s.t
	prepared := newExampleCall(t, env.work, !env.noRig)
	rig := prepared.rig
	vars := env.vars(rig.Env)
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
	runner = append(runner, "--", s.strace, "-f", "-qq", "-e", "trace=%file,%network,read,close", "-o", out, "--", bin)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, s.netnsrun, append(runner, args...)...)
	cmd.SysProcAttr = namespaceAttr()
	cmd.Env, cmd.Dir, cmd.Stdin = vars, env.work, strings.NewReader(prepared.stdin)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	var run traceRun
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
	parseTrace(&run, string(data), bin)
	if run.execs == 0 {
		run.unknown = fmt.Errorf("UNKNOWN: the trace holds no execve of %s", bin)
	}
	run.reached = prepared.reached()
	return run
}

func parseTrace(run *traceRun, data, bin string) {
	files, opening := map[string]string{}, map[string]string{}
	for line := range strings.Lines(data) {
		line = strings.TrimSpace(line)
		if match := resumed.FindStringSubmatch(line); match != nil {
			if path, ok := opening[match[1]]; ok && isOpen(match[2]) {
				delete(opening, match[1])
				noteOpen(files, path, line)
			}
			continue
		}
		match := traceLine.FindStringSubmatch(line)
		if match == nil {
			continue
		}
		pid, name, args := match[1], match[2], match[3]
		var call traced
		switch name {
		case "close", "read":
			fd := leadingFD.FindStringSubmatch(args)
			if fd == nil {
				continue
			}
			path, ok := files[fd[1]]
			if name == "close" {
				delete(files, fd[1])
			}
			if name == "close" || !ok {
				continue
			}
			call = traced{"read", path}
		default:
			subject := strings.SplitN(args, ",", 2)[0]
			if path := quoted.FindStringSubmatch(args); path != nil {
				subject = path[1]
			}
			if name == "execve" {
				if subject == bin {
					run.execs++
				}
				continue
			}
			if isOpen(name) {
				if strings.HasSuffix(line, "<unfinished ...>") {
					opening[pid] = subject
				} else {
					noteOpen(files, subject, line)
				}
			}
			call = traced{name, subject}
		}
		switch {
		case !run.marked && call.subject == parseMarker:
			run.marked = true
		case run.marked:
			run.after = append(run.after, call)
		default:
			run.before = append(run.before, call)
		}
	}
}

func isOpen(name string) bool { return name == "open" || name == "openat" || name == "openat2" }

func noteOpen(files map[string]string, path, line string) {
	if fd := returned.FindStringSubmatch(line); fd != nil && fd[1] != "-1" {
		files[fd[1]] = path
	}
}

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

func beyond(calls []traced, baseline map[string]bool) []string {
	var extra []string
	for _, call := range calls {
		if !baseline[call.String()] {
			extra = append(extra, call.String())
		}
	}
	return extra
}

type callCase struct {
	mode, kind, program string
	args                []string
	dryRun, noRig       bool
	settingsPipe        bool
	held                []byte
}

func (s *readsState) judge(mode, kind string, args []string, dryRun bool) (string, []string) {
	summary, _, problems := s.judgeCase(callCase{mode: mode, kind: kind, args: args, dryRun: dryRun})
	return summary, problems
}

func (s *readsState) judgeCase(c callCase) (string, string, []string) {
	program := cmp.Or(c.program, "envoy")
	baseline, err := s.baseline(c.mode)
	if err != nil {
		return "", "", []string{err.Error()}
	}
	env := newCallEnv(s.t)
	env.noRig = c.noRig
	rights := filepath.Join(env.dirs["XDG_STATE_HOME"], program, "rights.json")
	if c.held != nil {
		if err := os.MkdirAll(filepath.Dir(rights), 0o700); err != nil {
			s.t.Fatal(err)
		}
		if err := os.WriteFile(rights, c.held, 0o600); err != nil {
			s.t.Fatal(err)
		}
	}
	if c.settingsPipe {
		settingsFile := filepath.Join(env.dirs["XDG_CONFIG_HOME"], "legion", "envoy.json")
		if err := os.MkdirAll(filepath.Dir(settingsFile), 0o700); err != nil {
			s.t.Fatal(err)
		}
		if err := syscall.Mkfifo(settingsFile, 0o600); err != nil {
			s.t.Fatal(err)
		}
	}
	filesBefore := env.files()
	args := env.expand(c.args)
	run := s.trace(s.program(program, c.mode), env, args)
	run.filesBefore, run.filesAfter = filesBefore, env.files()
	name := fmt.Sprintf("%s %s %s", c.mode, program, strings.Join(args, " "))
	if run.unknown != nil {
		return name, run.stdout, []string{name + ": " + run.unknown.Error()}
	}
	mayTry := ""
	if program != "envoy" {
		mayTry = rights
	}
	summary := fmt.Sprintf("%s: exit %d, marker %t, %d calls before it, %d after, reached %d", name, run.exit, run.marked, len(run.before), len(run.after), len(run.reached))
	if mayTry != "" {
		summary += fmt.Sprintf(", rights file read %t", slices.Contains(run.after, traced{"read", mayTry}))
	}
	if planted := plantedFile(args); planted != "" {
		at := func(calls []traced) bool {
			return slices.ContainsFunc(calls, func(call traced) bool { return call.subject == planted })
		}
		summary += fmt.Sprintf(", planted file before the marker %t, after it %t", at(run.before), at(run.after))
	}
	problems := verdict(name, c.kind, c.dryRun, run, baseline, mayTry, c.held != nil)
	if program == "envoy" {
		for _, call := range slices.Concat(run.before, run.after) {
			if call.subject == rights {
				problems = append(problems, fmt.Sprintf("%s: envoy declares no right, and the call opened or tried its file of held rights: %s", name, call))
				break
			}
		}
	}
	return summary, run.stdout, problems
}

func plantedFile(args []string) string {
	for _, arg := range args {
		if value, ok := strings.CutPrefix(arg, "--test-read="); ok {
			if _, path, found := strings.Cut(value, ":file:"); found {
				return path
			}
		}
	}
	return ""
}

func (s *readsState) program(name, mode string) string {
	if name == "envoy" {
		return s.envoy(mode)
	}
	return cmdtest.BuildCommand(s.t, modeCommand(cmdtest.Command{Name: name, Target: "./testdata/" + name}, mode))
}

func verdict(name, kind string, dryRun bool, run traceRun, baseline map[string]bool, mayTry string, held bool) []string {
	var problems []string
	add := func(format string, a ...any) { problems = append(problems, name+": "+fmt.Sprintf(format, a...)) }
	if line := panicLine.FindString(run.stderr); line != "" {
		add("%s", line)
	}
	extra := beyond(run.before, baseline)
	if len(extra) != 0 {
		add("before the marker, beyond the baseline: %s", strings.Join(extra, "; "))
	}
	wantExit := map[string]int{"help": 0, "ordinary": 0, "refused": 2}[kind]
	if run.exit != wantExit {
		add("exit %d, want %d; stderr %q", run.exit, wantExit, run.stderr)
	}
	if kind == "help" {
		var extra []string
		tried, read := false, false
		for _, call := range run.after {
			switch {
			case baseline[call.String()]:
			case mayTry != "" && call.subject == mayTry:
				tried, read = true, read || call.call == "read"
			default:
				extra = append(extra, call.String())
			}
		}
		if len(extra) != 0 {
			add("after the marker, beyond the baseline: %s", strings.Join(extra, "; "))
		}
		if mayTry != "" && !tried {
			add("after the marker, no open or try of %s", mayTry)
		}
		if mayTry != "" && held && !read {
			add("after the marker, no read of %s on the descriptor its open returned", mayTry)
		}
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
		extra := beyond(run.after, baseline)
		if len(extra) != 0 {
			add("beyond the baseline: %s", strings.Join(extra, "; "))
		}
	}
	if kind != "ordinary" || dryRun {
		if len(run.reached) != 0 {
			add("reached %s", strings.Join(run.reached, "; "))
		}
	}
	if kind != "ordinary" && !slices.Equal(run.filesBefore, run.filesAfter) {
		add("paths under HOME and the XDG_* directories were %q before the call and %q after it", run.filesBefore, run.filesAfter)
	}
	return problems
}

func readsCall(ts *testscript.TestScript, neg bool, args []string) {
	if len(args) < 2 || !slices.Contains([]string{"help", "ordinary", "refused"}, args[1]) {
		ts.Fatalf("usage: call MODE help|ordinary|refused ARGS...")
	}
	modeFlags(ts, args[0])
	summary, problems := state(ts).judge(args[0], args[1], args[2:], slices.Contains(args, "--dry-run"))
	fmt.Fprintln(ts.Stdout(), summary)
	report(ts, neg, problems)
}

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
	var jobs []callCase
	for _, leaf := range leaves {
		jobs = append(jobs, callCase{mode: mode, kind: "help", args: append(slices.Clone(leaf.Path), "--help")})
		ordinary, dryRun, note := ordinaryCall(leaf)
		if note != "" {
			fmt.Fprintf(ts.Stdout(), "%s %s: %s\n", mode, strings.Join(leaf.Path, " "), note)
		}
		if ordinary == nil {
			problems = append(problems, fmt.Sprintf("%s %s: %s", mode, strings.Join(leaf.Path, " "), note))
		} else {
			jobs = append(jobs, callCase{mode: mode, kind: "ordinary", args: ordinary, dryRun: dryRun})
		}
		jobs = append(jobs, callCase{mode: mode, kind: "refused", args: append(slices.Clone(leaf.Path), unknownFlag)})
	}
	problems = append(problems, s.judgeAll(ts, jobs)...)
	fmt.Fprintf(ts.Stdout(), "%s: %d leaves of %d commands, %d calls\n", mode, len(leaves), len(doc.Commands), len(jobs))
	report(ts, neg, problems)
}

func (s *readsState) judgeAll(ts *testscript.TestScript, jobs []callCase) []string {
	summaries := make([]string, len(jobs))
	found := make([][]string, len(jobs))
	var wg sync.WaitGroup
	limit := make(chan struct{}, 4)
	for i, job := range jobs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			limit <- struct{}{}
			defer func() { <-limit }()
			summaries[i], _, found[i] = s.judgeCase(job)
		}()
	}
	wg.Wait()
	var problems []string
	for i := range jobs {
		fmt.Fprintln(ts.Stdout(), summaries[i])
		problems = append(problems, found[i]...)
	}
	return problems
}

func readsHeldCall(ts *testscript.TestScript, neg bool, args []string) {
	if len(args) < 4 || !slices.Contains([]string{"help", "ordinary", "refused"}, args[1]) {
		ts.Fatalf("usage: heldcall MODE help|ordinary|refused HELD ARGS...")
	}
	modeFlags(ts, args[0])
	c := callCase{mode: args[0], kind: args[1], held: []byte(ts.ReadFile(args[2])), args: args[3:]}
	summary, _, problems := state(ts).judgeCase(c)
	fmt.Fprintln(ts.Stdout(), summary)
	report(ts, neg, problems)
}

func readsOldForms(ts *testscript.TestScript, neg bool, args []string) {
	if len(args) != 1 {
		ts.Fatalf("usage: oldforms MODE")
	}
	modeFlags(ts, args[0])
	s := state(ts)
	var jobs []callCase
	for _, row := range specMigration(s.t).Rows {
		switch row.Class {
		case "retired name":
		case "unchanged":
			jobs = append(jobs, callCase{mode: args[0], kind: "help", args: callArgs(s.t, row.Old), settingsPipe: true})
		default:
			jobs = append(jobs, callCase{mode: args[0], kind: "refused", args: rowCall(s.t, row).args, settingsPipe: true})
		}
	}
	if len(jobs) == 0 {
		report(ts, neg, []string{"UNKNOWN: the migration table gives no old form, so no call was traced"})
		return
	}
	problems := s.judgeAll(ts, jobs)
	fmt.Fprintf(ts.Stdout(), "%s: %d old forms\n", args[0], len(jobs))
	report(ts, neg, problems)
}

func TestEachTracedCallSetsTheMallocArenaLimit(t *testing.T) {
	vars := newCallEnv(t).vars(map[string]string{"ENVOY_URL": "http://127.0.0.1:9"})
	if !slices.Contains(vars, "GLIBC_TUNABLES=glibc.malloc.arena_max=8") {
		t.Fatalf("a traced call's environment has no fixed malloc arena limit: %q", vars)
	}
}

func TestAReadOfTheOnlineCPUsIsBeyondTheBaseline(t *testing.T) {
	online := traced{"openat", "/sys/devices/system/cpu/online"}
	if extra := beyond([]traced{online}, map[string]bool{}); !slices.Equal(extra, []string{online.String()}) {
		t.Errorf("%s beyond an empty baseline gives %q, want it named", online, extra)
	}
}

// TestAHelpCallThatOpensOrTriesAPathAfterTheMarkerFails is the control of c-contract-reads part (3)
// for help: a successful open and an open that fails with ENOENT, each after the marker and beyond
// the baseline, each fail an envoy help call; a program with held rights may try its one file and
// no other; an ordinary call may read after the marker.
func TestAHelpCallThatOpensOrTriesAPathAfterTheMarkerFails(t *testing.T) {
	const rights, other = "/s/XDG_STATE_HOME/envoy/rights.json", "/s/XDG_STATE_HOME/envoy/held.json"
	var run traceRun
	parseTrace(&run, strings.Join([]string{
		`101 execve("/bin/envoy", ["envoy", "help"], 0x0 /* 3 vars */) = 0`,
		`101 openat(AT_FDCWD, "/sys/kernel/mm/transparent_hugepage/hpage_pmd_size", O_RDONLY) = 3`,
		`102 newfstatat(AT_FDCWD, "` + parseMarker + `", 0xc000012345, 0) = -1 ENOTDIR (Not a directory)`,
		`102 openat(AT_FDCWD, "` + rights + `", O_RDONLY|O_CLOEXEC) = -1 ENOENT (No such file or directory)`,
		`103 openat(AT_FDCWD, "` + other + `", O_RDONLY|O_CLOEXEC <unfinished ...>`,
		`103 <... openat resumed>) = 3`,
	}, "\n"), "/bin/envoy")
	baseline := map[string]bool{"openat /sys/kernel/mm/transparent_hugepage/hpage_pmd_size": true}
	if !run.marked || run.execs != 1 || len(run.before) != 1 || len(run.after) != 2 {
		t.Fatalf("parsed %d execs, marker %t, before %v, after %v; want 1, true, one call and two", run.execs, run.marked, run.before, run.after)
	}
	problems := strings.Join(verdict("static envoy help", "help", false, run, baseline, "", false), "\n")
	for _, path := range []string{rights, other} {
		if !strings.Contains(problems, "after the marker, beyond the baseline") || !strings.Contains(problems, path) {
			t.Errorf("an envoy help call that opens or tries %s after the marker passes: problems %q", path, problems)
		}
	}
	problems = strings.Join(verdict("static rightsprog help", "help", false, run, baseline, rights, false), "\n")
	if strings.Contains(problems, rights) || !strings.Contains(problems, other) {
		t.Errorf("a help that may try %s: problems %q, want only %s named", rights, problems, other)
	}
	var none traceRun
	parseTrace(&none, strings.Join([]string{`101 execve("/bin/rightsprog", ["rightsprog", "help"], 0x0 /* 3 vars */) = 0`, `102 newfstatat(AT_FDCWD, "` + parseMarker + `", 0xc000012345, 0) = -1 ENOTDIR (Not a directory)`}, "\n"), "/bin/rightsprog")
	if problems := verdict("static rightsprog help", "help", false, none, baseline, rights, false); len(problems) != 1 || !strings.Contains(problems[0], "no open or try of "+rights) {
		t.Errorf("a help with held rights that never opens its file: problems %q, want one naming %s", problems, rights)
	}
	if problems := verdict("static envoy topic list", "ordinary", false, run, baseline, "", false); len(problems) != 0 {
		t.Errorf("an ordinary call that reads after the marker: problems %q, want none", problems)
	}
}

// TestAReadCountsOnlyOnTheDescriptorOfTheOpenBeforeItsClose is the trace rule of c-help-rights: a
// help with held rights passes when it opens its file and reads the descriptor that open returned,
// and fails when it reads nothing on that descriptor before its close.
func TestAReadCountsOnlyOnTheDescriptorOfTheOpenBeforeItsClose(t *testing.T) {
	const rights, other = "/s/XDG_STATE_HOME/rightsprog/rights.json", "/s/XDG_STATE_HOME/rightsprog/other.json"
	start := []string{
		`101 execve("/bin/rightsprog", ["rightsprog", "help"], 0x0 /* 3 vars */) = 0`,
		`101 read(0, "hello", 512) = 5`,
		`102 newfstatat(AT_FDCWD, "` + parseMarker + `", 0xc000012345, 0) = -1 ENOTDIR (Not a directory)`,
	}
	for _, tc := range []struct {
		name  string
		lines []string
		after []traced
		want  string
	}{
		{"an open and a read of its descriptor", []string{
			`102 openat(AT_FDCWD, "` + rights + `", O_RDONLY|O_CLOEXEC) = 3`,
			`102 read(3, "{\"rights\":[\"person\"]}", 512) = 21`,
			`102 close(3) = 0`,
		}, []traced{{"openat", rights}, {"read", rights}}, ""},
		{"an open and a read, each split by another thread", []string{
			`102 openat(AT_FDCWD, "` + rights + `", O_RDONLY|O_CLOEXEC <unfinished ...>`,
			`103 read(0, "", 512) = 0`,
			`102 <... openat resumed>) = 5`,
			`102 read(5, <unfinished ...>`,
			`102 <... read resumed>"{}", 512) = 2`,
		}, []traced{{"openat", rights}, {"read", rights}}, ""},
		{"an open and a close with no read", []string{
			`102 openat(AT_FDCWD, "` + rights + `", O_RDONLY|O_CLOEXEC) = 3`,
			`102 close(3) = 0`,
			`102 read(3, "", 512) = -1 EBADF (Bad file descriptor)`,
		}, []traced{{"openat", rights}}, "no read of " + rights},
		{"a read of a descriptor that another open took after the close", []string{
			`102 openat(AT_FDCWD, "` + rights + `", O_RDONLY|O_CLOEXEC) = 3`,
			`102 close(3) = 0`,
			`102 openat(AT_FDCWD, "` + other + `", O_RDONLY|O_CLOEXEC) = 3`,
			`102 read(3, "{}", 512) = 2`,
		}, []traced{{"openat", rights}, {"openat", other}, {"read", other}}, "no read of " + rights},
		{"a read of another descriptor", []string{
			`102 openat(AT_FDCWD, "` + rights + `", O_RDONLY|O_CLOEXEC) = 3`,
			`102 read(4, "{}", 512) = 2`,
		}, []traced{{"openat", rights}}, "no read of " + rights},
		{"a failed open", []string{
			`102 openat(AT_FDCWD, "` + rights + `", O_RDONLY|O_CLOEXEC) = -1 ENOENT (No such file or directory)`,
			`102 read(-1, "", 512) = -1 EBADF (Bad file descriptor)`,
		}, []traced{{"openat", rights}}, "no read of " + rights},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var run traceRun
			parseTrace(&run, strings.Join(append(slices.Clone(start), tc.lines...), "\n"), "/bin/rightsprog")
			if !run.marked || len(run.before) != 0 || !slices.Equal(run.after, tc.after) {
				t.Fatalf("marker %t, before %v, after %v; want true, no call and %v", run.marked, run.before, run.after, tc.after)
			}
			problems := verdict("static rightsprog help", "help", false, run, map[string]bool{}, rights, true)
			switch {
			case tc.want == "" && len(problems) != 0:
				t.Errorf("problems %q, want none", problems)
			case tc.want != "" && !slices.ContainsFunc(problems, func(p string) bool { return strings.Contains(p, tc.want) }):
				t.Errorf("problems %q, want one with %q", problems, tc.want)
			}
		})
	}
}
