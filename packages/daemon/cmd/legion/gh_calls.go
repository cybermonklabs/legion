package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/term"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/ghroute"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
)

// `legion gh` records each call once (ghCallRecord) and writes it, when the call ends, as a line
// of its call log (appendGhCallLog) and, in a pod, as one JSON line, `"msg":"legion_gh_calls"`,
// on the container's log (ghContainerLog), which the agent that ran the call never reads;
// docs/deployment.md names the line's fields. gh is a program of its own, so no transport of this
// process sees its requests: gh's own request lines do (gh_calls_filter.go), which runGhChild
// reads out of gh's output (ghStreamsOf). A caller's own GH_DEBUG never reaches gh (ghChildKeeps),
// so the caller reads what it read before.
const ghDebugValue = "1"

// ghCallReportEvery is how often a call writes its line while gh runs, so a watch or a paged read
// writes one at least every minute. This package's tests set it shorter (TestMain).
var ghCallReportEvery = 50 * time.Second

// ghGuardCountsVar names, to the leak guard's own visibility reads, the file the call that runs
// the guard reads their counts from (ghCallRecord.openGuardFile).
const ghGuardCountsVar = "LEGION_GH_GUARD_COUNTS"

// ghStreamDrain bounds, once gh has exited, each wait for more of its output: a process gh started
// and left running can hold the pipe open with nothing to write.
const ghStreamDrain = 2 * time.Second

// ghLogWriteBound bounds a write to the container's log: a log nobody reads takes no line.
const ghLogWriteBound = 2 * time.Second

// ghLineMax is the most a line may be: a write of up to PIPE_BUF bytes to a pipe is never cut
// between two writers, so no other writer's bytes land inside the line. A line another writer to
// the same log left unfinished is still finished by this one.
const ghLineMax = 4096

// ghCallKind is which logs a call writes.
type ghCallKind int

const (
	// ghKindRun is a call gh runs, or one refused before it runs: a line of the call log, and its
	// line on the container's log.
	ghKindRun ghCallKind = iota
	// ghKindCredential is `legion gh auth git-credential`, git's credential helper: a line of the
	// call log, and a line on the container's log only where it read a fork from GitHub
	// (ghNoteForkRead), its one request.
	ghKindCredential
	// ghKindCheckRead is the shared check's own visibility read, which runGh answers with a guard
	// of its own (answerVisibilityRead): no line, since the gh reads that guard makes write lines
	// of their own.
	ghKindCheckRead
	// ghKindGuardRead is one of the leak guard's own visibility reads (ghVisibilityRead): no line
	// of the call log, since the call that ran the guard writes one naming the read's source; its
	// counts go to that call's line (handGuardCounts), or, where that call names no file for them,
	// on a line of its own.
	ghKindGuardRead
)

// The guard field beside ghCheckedOnlyVisibility and ghNoRulesVisibility, how much of the leak
// guard ran over the call: none for a call no guard read (the rate-limit read, the guard's own
// read, a call refused before the guard), whole, and refused for a call the guard did not clear.
const (
	ghGuardNone    = "none"
	ghGuardWhole   = "whole"
	ghGuardRefused = "refused"
)

// ghCallRecord is the one record of a call. runGh sets its facts before gh starts, and the
// reporter that writes the call's line while gh runs starts with gh (startReporting); only the
// request counts change after that, from the goroutine that reads gh's output, under mu.
type ghCallRecord struct {
	env   map[string]string
	start time.Time
	kind  ghCallKind

	command, owner, repository, appSlug string
	// guard is how much of the leak guard ran, and guardSource where its visibility answer came
	// from (leakguard.VisibilitySource).
	guard, guardSource string
	// guardREST and guardGraphQL are the guard's own visibility reads, and guardSent whether a
	// written line carried them.
	guardREST, guardGraphQL int
	guardSent               bool
	// uncounted is why gh's requests are not counted, "" where they are.
	uncounted string
	guardFile *os.File

	mu sync.Mutex
	gh ghRequests

	// sent is what written lines carried, and unwritten how many lines the log did not take since
	// the last it took. The reporter and end write them, one after the other.
	sent      ghRequests
	unwritten int
	sink      *os.File
	sinkRead  bool
	stop      chan struct{}
	stopped   chan struct{}
}

// ghCallLine is the line, one JSON object. Each count is what the call made since its previous
// line, so a sum of every line of a span counts each request once; final is the last line, the
// only one with status. A count gh's lines could not give (uncounted) is left out.
type ghCallLine struct {
	Msg            string         `json:"msg"`
	Time           string         `json:"time"`
	Started        string         `json:"started"`
	PID            int            `json:"pid"`
	Final          bool           `json:"final"`
	AppSlug        string         `json:"app_slug,omitempty"`
	Role           string         `json:"role"`
	Issue          string         `json:"issue"`
	Owner          string         `json:"owner,omitempty"`
	Repository     string         `json:"repository,omitempty"`
	Command        string         `json:"command"`
	VisibilityRead bool           `json:"visibility_read,omitempty"`
	Counted        bool           `json:"counted"`
	Uncounted      string         `json:"uncounted,omitempty"`
	REST           *int           `json:"rest,omitempty"`
	GraphQL        *int           `json:"graphql,omitempty"`
	OtherHosts     *int           `json:"other_hosts,omitempty"`
	Cached         *int           `json:"cached,omitempty"`
	RESTPaths      map[string]int `json:"rest_paths,omitempty"`
	Guard          string         `json:"guard,omitempty"`
	GuardSource    string         `json:"guard_source,omitempty"`
	GuardREST      int            `json:"guard_rest,omitempty"`
	GuardGraphQL   int            `json:"guard_graphql,omitempty"`
	Unwritten      int            `json:"unwritten,omitempty"`
	Seconds        float64        `json:"seconds"`
	Status         *int           `json:"status,omitempty"`
}

// ghGuardCounts is the line a guard's visibility read hands the call that ran the guard: its REST
// and GraphQL requests, the only ones it makes (leakguard's ghVisibility and graphQLVisibility).
type ghGuardCounts struct {
	REST    int `json:"rest"`
	GraphQL int `json:"graphql"`
}

func newGhCallRecord(env map[string]string) *ghCallRecord {
	c := &ghCallRecord{env: env, start: time.Now(), guard: ghGuardNone}
	if name := env["GIT_AUTHOR_NAME"]; strings.HasSuffix(name, "[bot]") && ghroute.CallerToken(env) == "" {
		c.appSlug = strings.TrimSuffix(name, "[bot]")
	}
	return c
}

func (c *ghCallRecord) countRequest(raw string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	u, err := url.Parse(raw)
	switch {
	case err != nil || !strings.EqualFold(u.Hostname(), "api.github.com"):
		c.gh.other++
	case u.Path == "/graphql":
		c.gh.graphql++
	default:
		c.gh.addREST(ghRESTKey(u.Path))
	}
}

func (c *ghCallRecord) countCached() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.gh.cached++
}

// guardAnswered is the guard's leakguard.Options.OnVisibility: the source of its answer, and the
// read through curl that gave it, which is no `legion gh` of its own to count itself.
func (c *ghCallRecord) guardAnswered(source leakguard.VisibilitySource) {
	c.guardSource = string(source)
	if source == leakguard.VisibilityFromCurl {
		c.guardREST++
	}
}

// guardRan notes how much of the guard ran over a call it answered with read and err.
func (c *ghCallRecord) guardRan(read leakguard.GhRead, err error) {
	switch {
	case err != nil:
		c.guard = ghGuardRefused
	case read == leakguard.GhReadCheckedOnly:
		c.guard = ghCheckedOnlyVisibility
	case read == leakguard.GhReadNoRules:
		c.guard = ghNoRulesVisibility
	default:
		c.guard = ghGuardWhole
	}
}

// visibility is the call log's visibility field: checked-only or no-rules where the guard read
// none, else the source of the answer it read.
func (c *ghCallRecord) visibility() string {
	if c.guard == ghCheckedOnlyVisibility || c.guard == ghNoRulesVisibility {
		return c.guard
	}
	return c.guardSource
}

// forkReads is ctx carrying to the credential helper's fork read the note that counts it
// (ghNoteForkRead).
func (c *ghCallRecord) forkReads(ctx context.Context) context.Context {
	return context.WithValue(ctx, ghForkReadKey{}, func(repo ghrepo.Repository) {
		c.repository, c.owner = repo.String(), ghCallOwner(c.env, c.env["GH_CONFIG_DIR"], "")
		c.mu.Lock()
		defer c.mu.Unlock()
		c.gh.addREST("repo")
	})
}

// ghForkReadKey is the context key of ghCallRecord.forkReads.
type ghForkReadKey struct{}

// ghNoteForkRead counts, on the line of the `legion gh auth git-credential` whose ctx carries
// one, the credential helper's read of repo from GitHub (readForkUpstream). `legion
// git-credential` carries none.
func ghNoteForkRead(ctx context.Context, repo ghrepo.Repository) {
	if note, ok := ctx.Value(ghForkReadKey{}).(func(ghrepo.Repository)); ok {
		note(repo)
	}
}

// openGuardFile makes the file the guard's visibility reads hand their counts to, under the role's
// state directory, and answers the environment the guard's children start from, which names it.
// Where it cannot be made the reads write lines of their own, and the guard starts from this
// process's environment (nil).
func (c *ghCallRecord) openGuardFile() []string {
	state := c.env["XDG_STATE_HOME"]
	if state == "" {
		return nil
	}
	dir := filepath.Join(state, "legion-gh")
	if !ghStateDir(dir, os.Getuid()) {
		return nil
	}
	file, err := os.CreateTemp(dir, "guard-reads-")
	if err != nil {
		return nil
	}
	c.guardFile = file
	return append(os.Environ(), ghGuardCountsVar+"="+file.Name())
}

// readGuardFile adds what the guard's visibility reads handed back to the call's counts, and
// removes the file.
func (c *ghCallRecord) readGuardFile() {
	file := c.guardFile
	if file == nil {
		return
	}
	c.guardFile = nil
	defer func() {
		_ = file.Close()
		_ = os.Remove(file.Name())
	}()
	data, err := io.ReadAll(io.LimitReader(file, 1<<20))
	if err != nil {
		return
	}
	for _, line := range bytes.Split(data, []byte("\n")) {
		var counts ghGuardCounts
		if len(line) > 0 && json.Unmarshal(line, &counts) == nil {
			c.guardREST += counts.REST
			c.guardGraphQL += counts.GraphQL
		}
	}
}

// handGuardCounts is a visibility read's hand-over of its counts to the call that ran the guard,
// and whether the file ghGuardCountsVar names took them: a regular file of this user's alone,
// which is no link. It hands over what no line of its own carried: a read that ran past
// ghCallReportEvery wrote one with what it had made by then.
func (c *ghCallRecord) handGuardCounts() bool {
	path := c.env[ghGuardCountsVar]
	if path == "" || c.uncounted != "" {
		return false
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return false
	}
	defer file.Close()
	if info, err := file.Stat(); err != nil || !info.Mode().IsRegular() || !ghPrivate(info, os.Getuid()) {
		return false
	}
	c.mu.Lock()
	left := c.gh.minus(c.sent)
	c.mu.Unlock()
	line, err := json.Marshal(ghGuardCounts{REST: left.restTotal(), GraphQL: left.graphql})
	if err != nil {
		return false
	}
	_, err = file.Write(append(line, '\n'))
	return err == nil
}

// startReporting starts the reporter, which writes the call's line every ghCallReportEvery until
// end. runGhChild starts it with gh, once every fact of the call is set.
func (c *ghCallRecord) startReporting() {
	c.stop, c.stopped = make(chan struct{}), make(chan struct{})
	go func() {
		defer close(c.stopped)
		ticker := time.NewTicker(ghCallReportEvery)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				c.report(false, 0)
			case <-c.stop:
				return
			}
		}
	}()
}

// end writes the call's logs, by its kind, with the status it exits with.
func (c *ghCallRecord) end(status int) {
	if c.stop != nil {
		close(c.stop)
		<-c.stopped
	}
	switch c.kind {
	case ghKindRun:
		appendGhCallLog(c.env, c.repository, c.command, c.visibility(), status)
	case ghKindCredential:
		appendGhCallLog(c.env, c.repository, c.command, c.visibility(), status)
		c.mu.Lock()
		made := c.gh.restTotal()
		c.mu.Unlock()
		if made == 0 {
			return
		}
	case ghKindCheckRead:
		return
	case ghKindGuardRead:
		if c.handGuardCounts() {
			return
		}
	}
	c.report(true, status)
	if c.sink != nil {
		_ = c.sink.Close()
	}
}

// report writes the call's line: what it made since its last line that was written.
func (c *ghCallRecord) report(final bool, status int) {
	c.mu.Lock()
	gh := c.gh
	gh.rest = maps.Clone(c.gh.rest)
	c.mu.Unlock()
	line := ghCallLine{
		Msg: "legion_gh_calls", Time: time.Now().UTC().Format(time.RFC3339Nano), Started: c.start.UTC().Format(time.RFC3339Nano),
		PID: os.Getpid(), Final: final, AppSlug: ghCallLogCut(c.appSlug),
		Role: ghCallLogCut(c.env["LEGION_ROLE"]), Issue: ghCallLogCut(c.env["LEGION_ISSUE"]),
		Owner: ghCallLogCut(c.owner), Repository: ghCallLogCut(c.repository), Command: ghCallLogCut(c.command),
		VisibilityRead: c.kind == ghKindGuardRead, Counted: c.uncounted == "", Uncounted: c.uncounted,
		Guard: c.guard, GuardSource: c.guardSource, Unwritten: c.unwritten,
		Seconds: time.Since(c.start).Seconds(),
	}
	if final {
		line.Status = &status
	}
	if line.Counted {
		d := gh.minus(c.sent)
		rest, graphql, other, cached := d.restTotal(), d.graphql, d.other, d.cached
		line.REST, line.GraphQL, line.OtherHosts, line.Cached, line.RESTPaths = &rest, &graphql, &other, &cached, d.rest
	}
	if !c.guardSent {
		line.GuardREST, line.GuardGraphQL = c.guardREST, c.guardGraphQL
	}
	data, err := json.Marshal(line)
	if err == nil && len(data) >= ghLineMax {
		// Every other field is bounded; the paths are what a line too long drops.
		line.RESTPaths = nil
		data, err = json.Marshal(line)
	}
	if err == nil && len(data) < ghLineMax && c.writeLine(append(data, '\n')) {
		c.sent, c.guardSent, c.unwritten = gh, true, 0
	} else if c.sink != nil {
		c.unwritten++
	}
}

// writeLine writes data, one line, on the container's log (ghContainerLog), and says whether it
// was written. A call with no such log writes nothing.
func (c *ghCallRecord) writeLine(data []byte) bool {
	if !c.sinkRead {
		c.sinkRead = true
		c.sink = ghContainerLog(c.env)
	}
	if c.sink == nil {
		return false
	}
	if err := c.sink.SetWriteDeadline(time.Now().Add(ghLogWriteBound)); err != nil {
		return false
	}
	_, err := c.sink.Write(data)
	return err == nil
}

// ghStreams is which of gh's output streams runGhChild reads through ghDebugFilter: none, its
// standard error alone, its standard output alone, or both through one pipe, written on to the
// caller's one file in the order gh wrote them; and keep, where the request lines are the
// caller's own output (`gh api --verbose`), which the filter passes on, and gh gets no GH_DEBUG.
type ghStreams struct {
	stdout, stderr, keep bool
}

// debug says whether gh runs under GH_DEBUG: where its standard error is read and its request
// lines are no output of the caller's.
func (s ghStreams) debug() bool { return s.stderr && !s.keep }

// ghStreamsOf is how runGhChild reads the output of a call of command, verbose where it is `gh
// api --verbose` (ghroute.Target.Verbose), and why it does not where its requests are not counted:
//
//   - a standard error that is a terminal, gh's to read its spinner and colour from, which a pipe
//     in its place would change;
//   - `gh attestation` under a terminal standard output, which prints more under GH_DEBUG
//     (pkg/cmd/attestation/io/handler.go:56-69);
//   - `gh api --verbose` with standard output a terminal, where its request lines are.
//
// A standard output and standard error that are one file, as an agent's shell gives a command,
// get one pipe for both: gh's two streams then reach the filter, and the file, in the order gh
// wrote them, which a pipe for one of them alone would not keep.
func ghStreamsOf(command []string, verbose bool) (ghStreams, string) {
	if term.IsTerminal(int(os.Stderr.Fd())) {
		return ghStreams{}, "standard error is a terminal, which gh reads its spinner and colour from"
	}
	if len(command) > 0 && command[0] == "attestation" && term.IsTerminal(int(os.Stdout.Fd())) {
		return ghStreams{}, "gh attestation under a terminal prints more under GH_DEBUG"
	}
	if out, errOut := ghStatOf(os.Stdout), ghStatOf(os.Stderr); out != nil && errOut != nil && os.SameFile(out, errOut) {
		return ghStreams{stdout: true, stderr: true, keep: verbose}, ""
	}
	if !verbose {
		return ghStreams{stderr: true}, ""
	}
	if term.IsTerminal(int(os.Stdout.Fd())) {
		return ghStreams{}, "gh api --verbose prints its requests on standard output, a terminal"
	}
	return ghStreams{stdout: true, keep: true}, ""
}

// ghStatOf is file's own fstat, nil where it has none.
func ghStatOf(file *os.File) os.FileInfo {
	info, err := file.Stat()
	if err != nil {
		return nil
	}
	return info
}

// ghStreamCopy is a pipe gh writes its output streams to, which this process reads through
// ghDebugFilter on to a copy of its own standard output or standard error. A write to that copy
// that fails, as one to a pipe its reader closed does, ends the reading, so gh's next write fails
// as it would have on that descriptor; this process, whose copy is no descriptor 1 or 2, lives to
// write the call's line rather than dying of SIGPIPE.
type ghStreamCopy struct {
	read, write, out *os.File
	filter           *ghDebugFilter
	exited           atomic.Bool
	done             chan struct{}
}

// newGhStreamCopy is the pipe for streams, read on to a copy of standard output where the pipe
// takes it, else of standard error.
func newGhStreamCopy(record *ghCallRecord, streams ghStreams) (*ghStreamCopy, error) {
	target := 2
	if streams.stdout {
		target = 1
	}
	fd, err := syscall.Dup(target)
	if err != nil {
		return nil, err
	}
	syscall.CloseOnExec(fd)
	out := os.NewFile(uintptr(fd), "the caller's output")
	read, write, err := os.Pipe()
	if err != nil {
		_ = out.Close()
		return nil, err
	}
	s := &ghStreamCopy{read: read, write: write, out: out, done: make(chan struct{})}
	s.filter = &ghDebugFilter{out: out, record: record, keep: streams.keep, onFail: func() { _ = read.Close() }}
	return s, nil
}

// abort closes the pipe of a gh that did not start.
func (s *ghStreamCopy) abort() {
	if s == nil {
		return
	}
	_ = s.write.Close()
	_ = s.read.Close()
	_ = s.out.Close()
}

// started closes this process's write end, which gh now holds, and reads the pipe until its end:
// until gh and every process it handed the pipe have closed it, or, once gh has exited (wait),
// until ghStreamDrain passes with nothing more to read.
func (s *ghStreamCopy) started() {
	if s == nil {
		return
	}
	_ = s.write.Close()
	go func() {
		defer close(s.done)
		buf := make([]byte, 64<<10)
		for {
			if s.exited.Load() {
				_ = s.read.SetReadDeadline(time.Now().Add(ghStreamDrain))
			}
			n, err := s.read.Read(buf)
			if n > 0 {
				s.filter.feed(buf[:n])
			}
			if err != nil {
				break
			}
		}
		s.filter.finish()
	}()
}

// wait, once gh has exited, waits for the pipe's end: every byte gh wrote is passed on, however
// slowly the caller reads it. What a process gh left running writes after the drain reaches no
// one: its writes fail as writes to a pipe nobody reads, where before they reached the caller.
func (s *ghStreamCopy) wait() {
	if s == nil {
		return
	}
	s.exited.Store(true)
	_ = s.read.SetReadDeadline(time.Now().Add(ghStreamDrain))
	<-s.done
	_ = s.read.Close()
	_ = s.out.Close()
}

// ghShimSearch bounds the walk up the process tree to the role's shim.
const ghShimSearch = 64

// ghIsShim says whether the `worker-shim` process at pid, above a call under env, is the role's
// shim whose standard error is the container's log (ghRoleShim). This package's tests replace it
// (TestMain), so that the `legion gh` they run writes only on a stand-in shim they name, and never
// on the log of a role's pod the tests run in.
var ghIsShim = ghRoleShim

// ghRoleShim takes a `worker-shim` above a role's process, one whose environment names its role
// (LEGION_ROLE, which a role's launch sets), as the role's shim, and none above any other.
func ghRoleShim(env map[string]string, _ int) bool {
	return env["LEGION_ROLE"] != ""
}

// ghContainerLog opens the container's log for a line: the standard error of the role's `legion
// worker-shim`, the nearest process above this one whose argv[1] is `worker-shim`, where ghIsShim
// takes it and that standard error is a pipe. In a pod that pipe is the role's stream of the
// `roles` container's log, which the launcher writes behind the role's prefix (internal/launcher's
// roleLog); the agent's tool calls read pipes of their own. In a tmux pane it is the pane's
// terminal, which is no pipe. The shim runs in the role's own user namespace as the role's user
// (internal/launcher's roleinit_linux.go), so this process may open /proc/<pid>/fd/2; it opens it
// without blocking, so a write the log does not take within ghLogWriteBound is given up.
func ghContainerLog(env map[string]string) *os.File {
	pid := os.Getppid()
	for range ghShimSearch {
		if pid <= 1 {
			return nil
		}
		proc := "/proc/" + strconv.Itoa(pid)
		argv, err := os.ReadFile(proc + "/cmdline")
		if err != nil {
			return nil
		}
		if args := strings.Split(string(argv), "\x00"); len(args) > 1 && args[1] == "worker-shim" {
			if !ghIsShim(env, pid) {
				return nil
			}
			return ghOpenPipe(proc + "/fd/2")
		}
		if pid = ghParentOf(proc); pid < 0 {
			return nil
		}
	}
	return nil
}

// ghParentOf is the parent pid /proc/<pid>/stat names, after the command's name in parentheses,
// which may hold any byte, and -1 where it cannot be read.
func ghParentOf(proc string) int {
	stat, err := os.ReadFile(proc + "/stat")
	if err != nil {
		return -1
	}
	at := bytes.LastIndexByte(stat, ')')
	if at < 0 {
		return -1
	}
	fields := strings.Fields(string(stat[at+1:]))
	if len(fields) < 2 {
		return -1
	}
	parent, err := strconv.Atoi(fields[1])
	if err != nil {
		return -1
	}
	return parent
}

// ghOpenPipe opens path for writing where it is a pipe, and nil otherwise: a terminal or a file is
// never opened.
func ghOpenPipe(path string) *os.File {
	if info, err := os.Stat(path); err != nil || info.Mode()&os.ModeNamedPipe == 0 {
		return nil
	}
	file, err := os.OpenFile(path, os.O_WRONLY|syscall.O_NONBLOCK|syscall.O_NOCTTY, 0)
	if err != nil {
		return nil
	}
	if info, err := file.Stat(); err != nil || info.Mode()&os.ModeNamedPipe == 0 {
		_ = file.Close()
		return nil
	}
	return file
}

// ghCallOwner is the owner whose installation's token the call runs with: the owner of the bundle's
// directory dir is, where it is one of LEGION_GH_OWNERS_DIR's, which a repository a configured
// rename moved is answered from too; else the owner the call names, as under a caller's token.
func ghCallOwner(env map[string]string, dir, named string) string {
	owners := env["LEGION_GH_OWNERS_DIR"]
	if ghroute.CallerToken(env) == "" && owners != "" && dir != "" && filepath.Dir(filepath.Clean(dir)) == filepath.Clean(owners) {
		return filepath.Base(dir)
	}
	return named
}
