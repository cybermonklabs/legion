package clitest

import (
	"bytes"
	"context"
	"debug/buildinfo"
	"debug/elf"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

// Build declares how the executable Binary was built: with GoCommand, in the module at
// ModuleDir, from Package (a package pattern of that module, such as ./cmd/tool), with Tags,
// Flags, LinkMode (internal or external) and cgo on or off. Each entry of Flags is one word that
// starts with "-" and holds its value after "=", such as -trimpath or -ldflags=-X main.v=1; an
// -ldflags entry holds -linkmode=LinkMode, and without one the build gives -ldflags=-linkmode=
// LinkMode. Flags holds neither -o nor -tags. LinkDecidingImports lists the packages of Binary
// that decide how it links: net, os/user and plugin where it imports them, and each package
// outside the standard library with cgo files.
type Build struct {
	Binary              string
	ModuleDir           string
	Package             string
	GoCommand           string
	Tags                []string
	Flags               []string
	LinkDecidingImports []string
	LinkMode            string
	CGOEnabled          bool
}

// ReadCall is one call of the program under test. A Terminal call prints help or is refused,
// and reads nothing beyond its baseline until it exits. Any other call is ordinary: it parses,
// makes the marker system call of serverentry once, and then reads PostParseFile.
// PostParseFile is a file in $HOME, $XDG_CONFIG_HOME, $XDG_CACHE_HOME, $XDG_DATA_HOME,
// $XDG_STATE_HOME, $XDG_RUNTIME_DIR, $TMPDIR or $PWD, the call's own new directories; a relative
// path is read from $PWD. Before an ordinary call the harness writes PostParseContent, one or more
// bytes of printable ASCII, tabs and newlines, to PostParseFile, so the trace shows the bytes that
// the call reads from it.
type ReadCall struct {
	Name             string
	Args             []string
	WantExit         int
	Terminal         bool
	PostParseFile    string
	PostParseContent string
}

// ReadBoundaryCase declares the program under test, Target, and BaselinePackage, a package
// pattern of Target's module whose files hold only blank imports of Target.LinkDecidingImports
// and an empty func main. Env holds other settings, and Endpoints the settings that name what
// the program contacts; neither may set HOME, an XDG directory, TMPDIR or PWD, which the harness
// makes new for each call, nor GLIBC_TUNABLES, which the harness sets.
type ReadBoundaryCase struct {
	Target          Build
	BaselinePackage string
	Env             []string
	Endpoints       []Endpoint
	Calls           []ReadCall
}

// ReadBoundaryConformance proves on Linux that the program reads nothing until its arguments
// are parsed. It builds BaselinePackage as Target was built and requires the two executables to
// have the same Go version, build settings (other than vcs), ELF interpreter and shared libraries,
// and Target's settings to be the declared ones; otherwise it fails with UNKNOWN before it
// compares a trace. It traces each call and the baseline with strace -f -e
// trace=%file,%network,read,pread64,close, with HOME, each XDG directory, TMPDIR and the working
// directory new and empty but for an ordinary call's PostParseFile, and writes each trace to the
// test's ArtifactDir. Each run has GLIBC_TUNABLES=glibc.malloc.arena_max=8, so that in an
// external link glibc's allocator never reads /sys/devices/system/cpu/online to size its arenas,
// as it does once it holds more than eight. It compares only the file and network calls, and
// normalizes only the executable's own path and the cgroup directory below /sys/fs/cgroup.
// The baseline's calls are the union of three runs in the same network. A terminal call must exit
// WantExit, make no call beyond the baseline and no connect anywhere in its trace (a marker is
// left out, not counted), contact no recorder and leave HOME and the XDG directories empty; it
// runs again in a new user and network namespace with no route and must exit and print the same.
// An ordinary call must exit WantExit and make exactly one marker, with nothing beyond the
// baseline and no connect before it; after the marker it must open PostParseFile for reading,
// read bytes of PostParseContent from that descriptor before it closes it, and connect to no
// address but the Endpoints' recorders. A missing strace, user and network namespace, Go command,
// build or baseline, or a trace that holds no execve of the program, fails with UNKNOWN.
func ReadBoundaryConformance(t *testing.T, c ReadBoundaryCase) {
	t.Helper()
	if err := c.validate(); err != nil {
		unknown(t, err)
	}
	rb := prepareReadBoundary(t, c)
	for _, call := range c.Calls {
		t.Run(call.Name, func(t *testing.T) { rb.check(t, call) })
	}
}

const markerName = "serverentry-parsing-ended"

var linkDeciders = map[string]bool{"net": true, "os/user": true, "plugin": true}

var watchedDirs = []string{"HOME", "XDG_CONFIG_HOME", "XDG_CACHE_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_RUNTIME_DIR"}

const allocatorTunables = "GLIBC_TUNABLES=glibc.malloc.arena_max=8"

const (
	baselineRuns = 3
	buildTimeout = 10 * time.Minute
)

type readBoundary struct {
	c         ReadBoundaryCase
	h         *harness
	env       []string
	strace    string
	target    string
	base      string
	binaries  map[string]bool
	inventory map[string]bool
	baselines map[bool]map[string]bool
}

func prepareReadBoundary(t *testing.T, c ReadBoundaryCase) *readBoundary {
	t.Helper()
	unknownf := func(format string, a ...any) {
		t.Helper()
		t.Fatalf("clitest: "+format+": UNKNOWN", a...)
	}
	if runtime.GOOS != "linux" {
		unknownf("the trace runs on Linux alone, and this is %s", runtime.GOOS)
	}
	rb := &readBoundary{c: c, baselines: map[bool]map[string]bool{}, inventory: map[string]bool{}}
	var err error
	if rb.strace, err = exec.LookPath("strace"); err != nil {
		unknownf("strace is not on PATH (%v), so no call can be traced", err)
	}
	if out, err := rb.probeNamespace(); err != nil {
		unknownf("no new user and network namespace runs %s -V here: %v: %s", rb.strace, err, out)
	}
	b := c.Target
	if rb.target, err = filepath.Abs(b.Binary); err == nil {
		_, err = os.Stat(rb.target)
	}
	if err != nil {
		unknownf("Target.Binary %s cannot be read: %v", b.Binary, err)
	}
	ctx, cancel := context.WithTimeout(testwait.Context(t), buildTimeout)
	defer cancel()
	goCommand, err := exec.LookPath(b.GoCommand)
	if err != nil {
		unknownf("Target.GoCommand %s cannot be run: %v", b.GoCommand, err)
	}
	targetPkg, err := b.list(ctx, goCommand, c.Target.Package, false)
	if err != nil {
		unknownf("go list %s: %v", b.Package, err)
	}
	if problems := b.linkProblems(ctx, goCommand); len(problems) > 0 {
		unknownf("Target.LinkDecidingImports does not match the packages of %s: %s", b.Package, strings.Join(problems, "; "))
	}
	if problem := b.emptyMain(ctx, goCommand, c.BaselinePackage); problem != "" {
		unknownf("BaselinePackage %s is not an empty main of Target's link-deciding imports: %s", c.BaselinePackage, problem)
	}
	rb.base = filepath.Join(t.TempDir(), "baseline")
	args, _ := b.buildArgs(rb.base, c.BaselinePackage)
	build := exec.CommandContext(ctx, goCommand, args...)
	build.Dir, build.Env = b.ModuleDir, b.env()
	if out, err := build.CombinedOutput(); err != nil {
		t.Logf("%s %s printed:\n%s", b.GoCommand, strings.Join(args, " "), out)
		unknownf("%s %s, in %s with CGO_ENABLED=%s, did not build the baseline in link mode %s: %v", b.GoCommand, strings.Join(args, " "), b.ModuleDir, b.cgo(), b.LinkMode, err)
	}
	t.Logf("baseline built: %s %s (CGO_ENABLED=%s) in %s", b.GoCommand, strings.Join(args, " "), b.cgo(), b.ModuleDir)
	identity, problems := b.compare(rb.target, rb.base, targetPkg.ImportPath)
	if len(problems) > 0 {
		unknownf("the target is not the declared build, so no trace is compared: %s", strings.Join(problems, "; "))
	}
	t.Logf("target and baseline: %s", identity)
	rb.binaries = map[string]bool{rb.target: true, rb.base: true}
	started, err := startEndpoints(t, c.Endpoints)
	if err != nil {
		unknownf("%v", err)
	}
	for _, e := range started {
		rb.inventory[e.address] = true
	}
	rb.env = append(slices.Clone(c.Env), endpointEnv(started)...)
	rb.h = newRunner(t, rb.target, filepath.Base(rb.target), rb.env, endpointCounters(started))
	for _, noRoute := range []bool{false, true} {
		calls := map[string]bool{}
		for range baselineRuns {
			run := rb.trace(t, rb.base, nil, rb.newCallEnv(t), noRoute)
			files := slices.DeleteFunc(slices.Clone(run.records), record.onDescriptor)
			switch {
			case run.unknown != "":
				unknownf("the baseline's trace: %s", run.unknown)
			case run.exit != 0:
				unknownf("the baseline exited %d: %s", run.exit, run.stderr)
			case len(files) < 2:
				unknownf("strace recorded %d file and network calls of the baseline, so it cannot account for the program's runtime", len(files))
			}
			for _, rec := range files {
				calls[rec.String()] = true
			}
		}
		rb.baselines[noRoute] = calls
		t.Logf("baseline calls (%s, %d runs): %s", network(noRoute), baselineRuns, strings.Join(slices.Sorted(maps.Keys(calls)), "; "))
	}
	return rb
}

func network(noRoute bool) string {
	if noRoute {
		return "a network namespace with no route"
	}
	return "the test's network"
}

func (rb *readBoundary) probeNamespace() (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), runTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, rb.strace, "-V")
	if err := isolate(cmd, true); err != nil {
		return "", err
	}
	out, err := cmd.CombinedOutput()
	return string(out), err
}

type callEnv struct {
	dirs map[string]string
	work string
	vars []string
}

func (rb *readBoundary) newCallEnv(t *testing.T) callEnv {
	t.Helper()
	root := t.TempDir()
	env := callEnv{dirs: map[string]string{}, work: filepath.Join(root, "work")}
	for _, name := range append(slices.Clone(watchedDirs), "TMPDIR") {
		env.dirs[name] = filepath.Join(root, strings.ToLower(name))
	}
	for _, dir := range append(slices.Collect(maps.Values(env.dirs)), env.work) {
		if err := os.Mkdir(dir, 0o700); err != nil {
			unknown(t, err)
		}
	}
	env.vars = []string{"PATH=" + os.Getenv("PATH"), allocatorTunables}
	for _, name := range slices.Sorted(maps.Keys(env.dirs)) {
		env.vars = append(env.vars, name+"="+env.dirs[name])
	}
	env.vars = append(env.vars, rb.env...)
	return env
}

func (e callEnv) expand(file string) string {
	return e.resolve(os.Expand(file, func(name string) string {
		if name == "PWD" {
			return e.work
		}
		return e.dirs[name]
	}))
}

func (e callEnv) resolve(file string) string {
	if !filepath.IsAbs(file) {
		file = filepath.Join(e.work, file)
	}
	return filepath.Clean(file)
}

type record struct {
	call, subject, path, address string
	marker                       bool
	pid, rest                    string
	fd, result                   int
	returned                     bool
}

func (r record) String() string { return r.call + " " + r.subject }

func (r record) readOpened() bool {
	return r.opens() && (strings.Contains(r.rest, "O_RDONLY") || strings.Contains(r.rest, "O_RDWR")) &&
		!strings.Contains(r.rest, "O_PATH") && r.returned && r.result >= 0
}

func (r record) opens() bool {
	return r.call == "open" || r.call == "openat" || r.call == "openat2"
}

func (r record) onDescriptor() bool { return descriptorCalls[r.call] }

func (r record) reads() bool { return r.call == "read" || r.call == "pread64" }

func (r record) readData() string {
	if quoted := quotedArg.FindStringSubmatch(r.rest); quoted != nil {
		return unescape(quoted[1])
	}
	return ""
}

var descriptorCalls = map[string]bool{"read": true, "pread64": true, "close": true}

type traceRun struct {
	argv           string
	exit           int
	stdout, stderr string
	records        []record
	requests       []string
	connections    int
	unknown        string
}

var (
	traceLine     = regexp.MustCompile(`^(?:(\d+)\s+)?([a-z_0-9]+)\((.*)$`)
	resumedLine   = regexp.MustCompile(`^(?:(\d+)\s+)?<\.\.\. [a-z_0-9]+ resumed>(.*)$`)
	returnValue   = regexp.MustCompile(`\)\s+= (-?\d+)`)
	quotedArg     = regexp.MustCompile(`"((?:[^"\\]|\\.)*)"`)
	inetAddress   = regexp.MustCompile(`sin_port=htons\((\d+)\), sin_addr=inet_addr\("([^"]*)"\)`)
	inet6Address  = regexp.MustCompile(`sin6_port=htons\((\d+)\).*inet_pton\(AF_INET6, "([^"]*)"`)
	socketAddress = regexp.MustCompile(`sun_path=(@?)"((?:[^"\\]|\\.)*)"`)
)

func (rb *readBoundary) trace(t *testing.T, bin string, args []string, env callEnv, noRoute bool) traceRun {
	t.Helper()
	run := traceRun{argv: rb.h.display(args)}
	label := "call"
	if bin == rb.base {
		label = "baseline"
	}
	if noRoute {
		label += "-no-route"
	}
	file, err := os.CreateTemp(t.ArtifactDir(), label+"-*.strace")
	if err != nil {
		run.unknown = fmt.Sprintf("no file for the trace could be made: %v", err)
		return run
	}
	out := file.Name()
	if err := file.Close(); err != nil {
		run.unknown = fmt.Sprintf("no file for the trace could be made: %v", err)
		return run
	}
	ctx, cancel := context.WithTimeout(context.Background(), runTimeout)
	defer cancel()
	marks := rb.h.marks()
	cmd := exec.CommandContext(ctx, rb.strace, slices.Concat([]string{"-f", "-qq", "-e", "trace=%file,%network,read,pread64,close", "-o", out, "--", bin}, args)...)
	cmd.Env, cmd.Dir, cmd.WaitDelay = env.vars, env.work, time.Second
	inOwnGroup(cmd)
	if err := isolate(cmd, noRoute); err != nil {
		run.unknown = err.Error()
		return run
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err = cmd.Run()
	exited := ctx.Err() == nil
	groupEnded := cmd.Process == nil || waitGroup(ctx, cmd)
	run.stdout, run.stderr = stdout.String(), stderr.String()
	var exit *exec.ExitError
	switch {
	case !exited:
		run.unknown = fmt.Sprintf("did not exit within %s", runTimeout)
	case !groupEnded:
		run.unknown = fmt.Sprintf("exited, but a process it started was still running %s after the run began", runTimeout)
	case strings.HasPrefix(run.stderr, "strace: "):
		run.unknown = "strace: " + strings.TrimSpace(strings.TrimPrefix(run.stderr, "strace: "))
	case err == nil:
	case errors.As(err, &exit) && exit.ExitCode() >= 0:
		run.exit = exit.ExitCode()
	default:
		run.unknown = err.Error()
	}
	if run.unknown != "" {
		return run
	}
	data, err := os.ReadFile(out)
	if err != nil {
		run.unknown = fmt.Sprintf("strace wrote no trace (%v): %s", err, run.stderr)
		return run
	}
	execs := 0
	run.records, execs = rb.parse(string(data), bin)
	if execs == 0 {
		run.unknown = fmt.Sprintf("the trace holds no execve of %s", bin)
	}
	if run.requests, run.connections, err = rb.h.contactsSince(marks); err != nil && run.unknown == "" {
		run.unknown = fmt.Sprintf("the recorders' count after the run could not be read: %v", err)
	}
	return run
}

func (rb *readBoundary) parse(data, bin string) ([]record, int) {
	var records []record
	execs := 0
	pending := map[string]int{}
	for line := range strings.Lines(data) {
		line = strings.TrimSpace(line)
		if match := resumedLine.FindStringSubmatch(line); match != nil {
			if i, ok := pending[match[1]]; ok {
				delete(pending, match[1])
				records[i].rest += match[2]
				records[i].result, records[i].returned = returned(records[i].rest)
			}
			continue
		}
		match := traceLine.FindStringSubmatch(line)
		if match == nil {
			continue
		}
		args, unfinished := strings.CutSuffix(match[3], " <unfinished ...>")
		rec := record{pid: match[1], call: match[2], rest: args, fd: -1}
		rec.subject, _, _ = strings.Cut(args, ",")
		quoted := quotedArg.FindStringSubmatchIndex(args)
		switch {
		case rec.onDescriptor():
			if fields := strings.FieldsFunc(args, func(r rune) bool { return r == ',' || r == ')' || r == ' ' }); len(fields) > 0 {
				rec.subject = fields[0]
				if fd, err := strconv.Atoi(fields[0]); err == nil {
					rec.fd = fd
				}
			}
		case quoted != nil:
			rec.path = unescape(args[quoted[2]:quoted[3]])
			rec.subject = rec.path
			rec.rest = args[quoted[1]:]
		}
		switch {
		case rec.call == "connect":
			rec.address = connectAddress(args)
			rec.subject = rec.address
		case rec.call == "openat" && strings.HasPrefix(args, "-1, ") && rec.path == markerName:
			rec.marker = true
		case rec.call == "execve" && rec.path == bin:
			execs++
		}
		if unfinished {
			pending[rec.pid] = len(records)
		} else {
			rec.result, rec.returned = returned(rec.rest)
		}
		rec.subject = rb.normalize(rec.subject)
		records = append(records, rec)
	}
	return records, execs
}

func returned(rest string) (int, bool) {
	values := returnValue.FindAllStringSubmatch(rest, -1)
	if len(values) == 0 {
		return 0, false
	}
	n, err := strconv.Atoi(values[len(values)-1][1])
	return n, err == nil
}

func unescape(s string) string {
	if unquoted, err := strconv.Unquote(`"` + s + `"`); err == nil {
		return unquoted
	}
	return s
}

func connectAddress(args string) string {
	if match := socketAddress.FindStringSubmatch(args); match != nil {
		return match[1] + unescape(match[2])
	}
	if match := inetAddress.FindStringSubmatch(args); match != nil {
		return match[2] + ":" + match[1]
	}
	if match := inet6Address.FindStringSubmatch(args); match != nil {
		return "[" + match[2] + "]:" + match[1]
	}
	address, _, _ := strings.Cut(args, "}")
	return address
}

func (rb *readBoundary) normalize(subject string) string {
	if rb.binaries[subject] {
		return "<executable>"
	}
	if rest, ok := strings.CutPrefix(subject, "/sys/fs/cgroup/"); ok && rest != "" {
		return "/sys/fs/cgroup/<cgroup>/" + path.Base(rest)
	}
	return subject
}

func (rb *readBoundary) check(t *testing.T, call ReadCall) {
	t.Helper()
	env := rb.newCallEnv(t)
	if !call.Terminal {
		file := env.expand(call.PostParseFile)
		if !env.holds(file) {
			t.Fatalf("%s: %s is not a file in one of the call's new directories, so the harness does not write it: UNKNOWN", rb.h.display(call.Args), file)
		}
		err := os.MkdirAll(filepath.Dir(file), 0o700)
		if err == nil {
			err = os.WriteFile(file, []byte(call.PostParseContent), 0o600)
		}
		if err != nil {
			t.Fatalf("%s: %s cannot be written before the call: %v: UNKNOWN", rb.h.display(call.Args), file, err)
		}
	}
	run := rb.trace(t, rb.target, call.Args, env, false)
	if run.unknown != "" {
		t.Fatalf("%s: %s: UNKNOWN", run.argv, run.unknown)
	}
	rb.judge(t, call, run, env, false)
	if !call.Terminal {
		return
	}
	isolated := rb.newCallEnv(t)
	again := rb.trace(t, rb.target, call.Args, isolated, true)
	if again.unknown != "" {
		t.Fatalf("%s, in a network namespace with no route: %s: UNKNOWN", again.argv, again.unknown)
	}
	rb.judge(t, call, again, isolated, true)
	if again.exit == run.exit && again.stdout != run.stdout {
		t.Errorf("%s printed other than it prints in the test's network, in a network namespace with no route:\n  there: %q\n  here:  %q", run.argv, cut(run.stdout), cut(again.stdout))
	}
}

func (rb *readBoundary) judge(t *testing.T, call ReadCall, run traceRun, env callEnv, noRoute bool) {
	t.Helper()
	where := run.argv
	if noRoute {
		where += ", in a network namespace with no route,"
	}
	output := fmt.Sprintf("\n  stdout: %q\n  stderr: %q", cut(run.stdout), cut(run.stderr))
	if run.exit != call.WantExit {
		t.Errorf("%s exit %d, want %d%s", where, run.exit, call.WantExit, output)
	}
	if crashLine.MatchString(run.stdout + "\n" + run.stderr) {
		t.Errorf("%s the Go runtime ended it, with a panic or a fatal error%s", where, output)
	}
	var markers []int
	for i, rec := range run.records {
		if rec.marker {
			markers = append(markers, i)
		}
	}
	before, after := run.records, []record(nil)
	switch {
	case call.Terminal:
	case len(markers) == 1:
		before, after = run.records[:markers[0]], run.records[markers[0]+1:]
	default:
		t.Errorf("%s made %d marker calls (openat(-1, %q)), want exactly one, so where parsing ends is not known", where, len(markers), markerName)
	}
	span := "before the marker"
	if call.Terminal {
		span = "before it exited"
	}
	var extra, connects []string
	for _, rec := range before {
		switch {
		case rec.marker, rec.onDescriptor():
		case rec.call == "connect":
			connects = append(connects, rec.String())
		case rb.baselines[noRoute][rec.String()]:
		default:
			extra = append(extra, rec.String())
		}
	}
	if len(extra) > 0 {
		t.Errorf("%s %s, made calls beyond the baseline: %s", where, span, strings.Join(extra, "; "))
	}
	if len(connects) > 0 {
		t.Errorf("%s %s, connected: %s", where, span, strings.Join(connects, "; "))
	}
	if call.Terminal {
		if len(run.requests) > 0 || run.connections > 0 {
			t.Errorf("%s contacted the recorders: %d connection(s), requests %s", where, run.connections, strings.Join(run.requests, ", "))
		}
		for _, name := range watchedDirs {
			if entries, err := os.ReadDir(env.dirs[name]); err != nil || len(entries) > 0 {
				t.Errorf("%s left %d entries in %s (%v)", where, len(entries), name, err)
			}
		}
	} else if len(markers) == 1 {
		want, read := env.expand(call.PostParseFile), false
		open := map[int]bool{}
		var stray []string
		for _, rec := range after {
			switch {
			case rec.path != "" && env.resolve(rec.path) == want && rec.readOpened():
				open[rec.result] = true
			case rec.call == "close":
				delete(open, rec.fd)
			case rec.reads() && open[rec.fd] && rec.returned && rec.result > 0:
				data := rec.readData()
				read = read || data != "" && strings.Contains(call.PostParseContent, data)
			}
			if rec.call == "connect" && !rb.inventory[rec.address] {
				stray = append(stray, rec.address)
			}
		}
		if !read {
			t.Errorf("%s read no bytes of %s after the marker (an open for reading that succeeded, then a read of that descriptor that returned bytes of PostParseContent before its close), so the trace is not shown to see the command's reads", where, want)
		}
		if len(stray) > 0 {
			t.Errorf("%s after the marker, connected to an address that no Endpoint's recorder holds: %s", where, strings.Join(stray, "; "))
		}
	}
	t.Logf("%s exit %d, %d marker(s), %d calls %s, %d after, %d connection(s) to the recorders", where, run.exit, len(markers), len(before), span, len(after), run.connections)
}

func (c ReadBoundaryCase) validate() error {
	b := c.Target
	for field, value := range map[string]string{"Binary": b.Binary, "ModuleDir": b.ModuleDir, "Package": b.Package, "GoCommand": b.GoCommand} {
		if value == "" {
			return fmt.Errorf("Target.%s is empty, so the build is not declared", field)
		}
	}
	if b.LinkMode != "internal" && b.LinkMode != "external" {
		return fmt.Errorf("Target.LinkMode is %q, not internal or external", b.LinkMode)
	}
	if _, err := b.buildArgs("out", "pkg"); err != nil {
		return err
	}
	if c.BaselinePackage == "" {
		return errors.New("BaselinePackage is empty, so there is no baseline to trace")
	}
	if err := validateEndpoints(c.Endpoints, c.Env, "ReadBoundaryCase.Env"); err != nil {
		return err
	}
	owned := append(slices.Clone(watchedDirs), "TMPDIR", "PWD")
	for _, entry := range c.Env {
		name, _, _ := strings.Cut(entry, "=")
		switch {
		case slices.Contains(owned, name):
			return fmt.Errorf("ReadBoundaryCase.Env sets %s, which the harness makes new and empty for each call and checks", name)
		case name == "GLIBC_TUNABLES":
			return fmt.Errorf("ReadBoundaryCase.Env sets GLIBC_TUNABLES, which the harness sets to %s", strings.TrimPrefix(allocatorTunables, "GLIBC_TUNABLES="))
		}
	}
	for _, e := range c.Endpoints {
		if slices.Contains(owned, e.Variable) {
			return fmt.Errorf("the Endpoint %s sets a variable that the harness makes new and empty for each call and checks", e.Variable)
		}
	}
	names := map[string]bool{}
	kinds := map[string]bool{}
	for _, call := range c.Calls {
		unknownVars := false
		os.Expand(call.PostParseFile, func(name string) string {
			if name != "PWD" && name != "TMPDIR" && !slices.Contains(watchedDirs, name) {
				unknownVars = true
			}
			return ""
		})
		switch {
		case call.Name == "" || names[call.Name]:
			return fmt.Errorf("the call %q has no name of its own", call.Name)
		case call.Terminal && (call.PostParseFile != "" || call.PostParseContent != ""):
			return fmt.Errorf("the terminal call %s names a file it reads after parsing", call.Name)
		case !call.Terminal && call.PostParseFile == "":
			return fmt.Errorf("the ordinary call %s names no file it reads after parsing, so the trace is not shown to see its reads", call.Name)
		case unknownVars:
			return fmt.Errorf("the call %s names a variable in %q that is not one of the call's directories", call.Name, call.PostParseFile)
		case !call.Terminal && !inCallDir(call.PostParseFile):
			return fmt.Errorf("the call %s reads %q, which is not a file in one of the call's new directories, so the harness cannot write it before the call", call.Name, call.PostParseFile)
		case !call.Terminal && !traceable(call.PostParseContent):
			return fmt.Errorf("the call %s has PostParseContent %q, which is not one or more bytes of printable ASCII, tabs and newlines, so the trace cannot show the bytes it reads", call.Name, call.PostParseContent)
		}
		names[call.Name] = true
		switch {
		case call.Terminal && call.WantExit == 0:
			kinds["terminal call with exit 0, such as help"] = true
		case call.Terminal:
			kinds["refused call"] = true
		default:
			kinds["ordinary call"] = true
		}
	}
	for _, kind := range []string{"terminal call with exit 0, such as help", "refused call", "ordinary call"} {
		if !kinds[kind] {
			return fmt.Errorf("Calls holds no %s", kind)
		}
	}
	return nil
}

func inCallDir(file string) bool {
	const root = "\x00call/"
	if strings.ContainsRune(file, 0) {
		return false
	}
	expanded := os.Expand(file, func(name string) string { return root + name })
	switch {
	case strings.HasPrefix(expanded, root):
	case filepath.IsAbs(expanded):
		return false
	default:
		expanded = root + "PWD/" + expanded
	}
	rel, inRoot := strings.CutPrefix(filepath.Clean(expanded), root)
	dir, rest, _ := strings.Cut(rel, "/")
	return inRoot && rest != "" && (dir == "PWD" || dir == "TMPDIR" || slices.Contains(watchedDirs, dir))
}

func traceable(content string) bool {
	return content != "" && !strings.ContainsFunc(content, func(r rune) bool {
		return r != '\t' && r != '\n' && (r < ' ' || r > '~')
	})
}

func (e callEnv) holds(file string) bool {
	for _, dir := range append(slices.Collect(maps.Values(e.dirs)), e.work) {
		rel, err := filepath.Rel(dir, file)
		if err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

func (b Build) cgo() string {
	if b.CGOEnabled {
		return "1"
	}
	return "0"
}

func (b Build) env() []string { return append(os.Environ(), "CGO_ENABLED="+b.cgo()) }

func (b Build) buildArgs(out, pkg string) ([]string, error) {
	args := []string{"build", "-o", out}
	if len(b.Tags) > 0 {
		args = append(args, "-tags="+strings.Join(b.Tags, ","))
	}
	linkmode, ldflags := "-linkmode="+b.LinkMode, false
	for _, flag := range b.Flags {
		name, value, _ := strings.Cut(flag, "=")
		switch {
		case !strings.HasPrefix(flag, "-"):
			return nil, fmt.Errorf("Target.Flags holds %q, which is not one flag word", flag)
		case slices.Contains([]string{"-o", "--o", "-tags", "--tags"}, name):
			return nil, fmt.Errorf("Target.Flags holds %q; the output is Binary and the tags are Tags", flag)
		case name == "-ldflags" || name == "--ldflags":
			if !slices.Contains(strings.Fields(value), linkmode) {
				return nil, fmt.Errorf("Target.Flags holds %q, which does not give %s, the declared LinkMode", flag, linkmode)
			}
			ldflags = true
		}
		args = append(args, flag)
	}
	if !ldflags {
		args = append(args, "-ldflags="+linkmode)
	}
	return append(args, pkg), nil
}

type listedPackage struct {
	ImportPath string
	Name       string
	Dir        string
	Standard   bool
	GoFiles    []string
	CgoFiles   []string
	Imports    []string
}

func (b Build) goList(ctx context.Context, goCommand, pkg string, deps bool) ([]listedPackage, error) {
	args := []string{"list", "-json=ImportPath,Name,Dir,Standard,GoFiles,CgoFiles,Imports"}
	if deps {
		args = append(args, "-deps")
	}
	if len(b.Tags) > 0 {
		args = append(args, "-tags="+strings.Join(b.Tags, ","))
	}
	cmd := exec.CommandContext(ctx, goCommand, append(args, pkg)...)
	cmd.Dir, cmd.Env = b.ModuleDir, b.env()
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("%v: %s", err, stderr.String())
	}
	var listed []listedPackage
	decoder := json.NewDecoder(bytes.NewReader(out))
	for {
		var p listedPackage
		if err := decoder.Decode(&p); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return nil, err
		}
		listed = append(listed, p)
	}
	if len(listed) == 0 {
		return nil, errors.New("go list named no package")
	}
	return listed, nil
}

func (b Build) list(ctx context.Context, goCommand, pkg string, deps bool) (listedPackage, error) {
	listed, err := b.goList(ctx, goCommand, pkg, deps)
	if err != nil {
		return listedPackage{}, err
	}
	if len(listed) != 1 {
		return listedPackage{}, fmt.Errorf("the pattern names %d packages, not one", len(listed))
	}
	return listed[0], nil
}

func (b Build) linkProblems(ctx context.Context, goCommand string) []string {
	deps, err := b.goList(ctx, goCommand, b.Package, true)
	if err != nil {
		return []string{err.Error()}
	}
	var found []string
	for _, p := range deps {
		if linkDeciders[p.ImportPath] || (!p.Standard && len(p.CgoFiles) > 0) {
			found = append(found, p.ImportPath)
		}
	}
	declared := slices.Sorted(slices.Values(b.LinkDecidingImports))
	slices.Sort(found)
	if !slices.Equal(found, declared) {
		return []string{fmt.Sprintf("it links %q and declares %q", found, declared)}
	}
	return nil
}

func (b Build) emptyMain(ctx context.Context, goCommand, pkg string) string {
	p, err := b.list(ctx, goCommand, pkg, false)
	switch {
	case err != nil:
		return err.Error()
	case p.Name != "main":
		return fmt.Sprintf("its package is %s, not main", p.Name)
	case len(p.CgoFiles) > 0:
		return "it has cgo files"
	case len(p.GoFiles) == 0:
		return "it has no Go file"
	}
	fset := token.NewFileSet()
	var imports []string
	mains := 0
	for _, name := range p.GoFiles {
		file, err := parser.ParseFile(fset, filepath.Join(p.Dir, name), nil, parser.SkipObjectResolution)
		if err != nil {
			return err.Error()
		}
		for _, spec := range file.Imports {
			imported, _ := strconv.Unquote(spec.Path.Value)
			if spec.Name == nil || spec.Name.Name != "_" {
				return fmt.Sprintf("%s imports %s for use, not blank", name, imported)
			}
			imports = append(imports, imported)
		}
		for _, decl := range file.Decls {
			switch d := decl.(type) {
			case *ast.GenDecl:
				if d.Tok != token.IMPORT {
					return fmt.Sprintf("%s declares a %s", name, d.Tok)
				}
			case *ast.FuncDecl:
				if d.Recv != nil || d.Name.Name != "main" || d.Type.Params.NumFields() > 0 || d.Body == nil || len(d.Body.List) > 0 {
					return fmt.Sprintf("%s declares func %s, and an empty main declares only an empty func main", name, d.Name.Name)
				}
				mains++
			default:
				return fmt.Sprintf("%s holds a declaration that is not an import or func main", name)
			}
		}
	}
	slices.Sort(imports)
	declared := slices.Sorted(slices.Values(b.LinkDecidingImports))
	switch {
	case mains != 1:
		return fmt.Sprintf("it declares func main %d times", mains)
	case !slices.Equal(slices.Compact(imports), declared):
		return fmt.Sprintf("it imports %q, and Target.LinkDecidingImports is %q", imports, declared)
	}
	return ""
}

func (b Build) compare(target, baseline, importPath string) (string, []string) {
	var problems []string
	targetInfo, errTarget := buildinfo.ReadFile(target)
	baseInfo, errBase := buildinfo.ReadFile(baseline)
	if err := errors.Join(errTarget, errBase); err != nil {
		return "", []string{fmt.Sprintf("the build information cannot be read: %v", err)}
	}
	if targetInfo.GoVersion != baseInfo.GoVersion {
		problems = append(problems, fmt.Sprintf("the target was built by %s and the baseline by %s", targetInfo.GoVersion, baseInfo.GoVersion))
	}
	if targetInfo.Path != importPath {
		problems = append(problems, fmt.Sprintf("the target was built from %s, not %s", targetInfo.Path, importPath))
	}
	targetSettings, baseSettings := settings(targetInfo), settings(baseInfo)
	keys := maps.Clone(targetSettings)
	maps.Copy(keys, baseSettings)
	for _, key := range slices.Sorted(maps.Keys(keys)) {
		if targetSettings[key] != baseSettings[key] {
			problems = append(problems, fmt.Sprintf("the build setting %s is %q in the target and %q in the baseline", key, targetSettings[key], baseSettings[key]))
		}
	}
	if got := targetSettings["CGO_ENABLED"]; got != b.cgo() {
		problems = append(problems, fmt.Sprintf("the target has CGO_ENABLED=%q, and the declaration %s", got, b.cgo()))
	}
	if got := targetSettings["-tags"]; got != strings.Join(b.Tags, ",") {
		problems = append(problems, fmt.Sprintf("the target has the tags %q, and the declaration %q", got, strings.Join(b.Tags, ",")))
	}
	if got := targetSettings["-ldflags"]; !slices.Contains(strings.Fields(got), "-linkmode="+b.LinkMode) {
		problems = append(problems, fmt.Sprintf("the target has -ldflags %q, without -linkmode=%s", got, b.LinkMode))
	}
	targetInterp, targetLibs, errTarget := elfFacts(target)
	baseInterp, baseLibs, errBase := elfFacts(baseline)
	if err := errors.Join(errTarget, errBase); err != nil {
		return "", append(problems, fmt.Sprintf("the ELF headers cannot be read: %v", err))
	}
	switch {
	case targetInterp != baseInterp:
		problems = append(problems, fmt.Sprintf("the target's ELF interpreter is %q and the baseline's %q", targetInterp, baseInterp))
	case b.LinkMode == "external" && targetInterp == "":
		problems = append(problems, "the external link has no ELF interpreter")
	case b.LinkMode == "internal" && !b.CGOEnabled && targetInterp != "":
		problems = append(problems, fmt.Sprintf("the internal link without cgo has the ELF interpreter %q, not none", targetInterp))
	}
	if !slices.Equal(targetLibs, baseLibs) {
		problems = append(problems, fmt.Sprintf("the target needs the shared libraries %q and the baseline %q", targetLibs, baseLibs))
	}
	identity := fmt.Sprintf("%s, link mode %s, CGO_ENABLED=%s, tags %q, ELF interpreter %q, shared libraries %q, settings %q",
		targetInfo.GoVersion, b.LinkMode, b.cgo(), strings.Join(b.Tags, ","), targetInterp, targetLibs, targetSettings)
	return identity, problems
}

func settings(info *buildinfo.BuildInfo) map[string]string {
	m := map[string]string{}
	for _, setting := range info.Settings {
		if !strings.HasPrefix(setting.Key, "vcs") {
			m[setting.Key] = setting.Value
		}
	}
	return m
}

func elfFacts(file string) (string, []string, error) {
	f, err := elf.Open(file)
	if err != nil {
		return "", nil, err
	}
	defer func() { _ = f.Close() }()
	interp := ""
	for _, prog := range f.Progs {
		if prog.Type == elf.PT_INTERP {
			data, err := io.ReadAll(prog.Open())
			if err != nil {
				return "", nil, err
			}
			interp = strings.TrimRight(string(data), "\x00")
		}
	}
	libs, err := f.ImportedLibraries()
	if err != nil {
		return "", nil, err
	}
	slices.Sort(libs)
	return interp, libs, nil
}
