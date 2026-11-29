package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/term"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/ghroute"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
)

// `legion gh` counts the requests each call's gh makes and writes one JSON line for the call,
// `"msg":"legion_gh_calls"`, on the container's log, which the agent that ran the call never
// reads. gh is a program of its own, so no transport of this process sees its requests: gh's own
// debug log does. runGh hands gh GH_DEBUG=1 (ghDebugValue) and reads gh's standard error through
// ghDebugFilter, which takes out exactly the lines that variable adds, counts each request they
// name, and passes every other byte on to the caller's standard error, unchanged and in order. A
// caller's own GH_DEBUG never reached gh (ghChildKeeps keeps it out), so the caller reads what it
// read before.
//
// The lines are gh 2.98.0's (cli/cli api/http_client.go:43-52 hands go-gh's client gh's standard
// error as its log under any GH_DEBUG; go-gh v2.13.0 pkg/api/http_client.go:92-108 wraps the
// transport in httpretty v0.1.4's logger with Time on and no header or body under any value but
// `api`, and its default flusher, NoBuffer, writes each line in a write of its own):
//
//	printer.go:596-602     "* Request at <time.Time>"
//	printer.go:97-112      "* Request to <URL>", the URL in colour where gh colours
//	httpretty.go:311-317   "* <error>", where the round trip failed
//	printer.go:596-602     "* Request took <time.Duration>"
//
// and two more of gh's own under any GH_DEBUG: `[git <args>]` for each git gh runs
// (internal/run/run.go:33-55,91-98), and, after `error connecting to <host>`, the DNS error itself,
// `lookup <host>…` (internal/ghcmd/cmd.go:281-288). They show no status, so a 304 is not told
// from any other answer; GH_DEBUG=api would print it, with each request's headers and body, which
// no line rule can tell from gh's own output. httpretty logs above go-gh's on-disk cache
// (http_client.go:78-108), so a request the cache answers is logged as one: it is counted, and
// counted again as cached where it took under ghCachedBelow, which no round trip to GitHub does.
//
// The count is made where the caller's standard error is no terminal. A terminal is gh's to read
// there: its spinner and its colour need one, and a pipe in its place would change what the
// caller sees. `gh attestation` under a terminal standard output prints more under GH_DEBUG
// (pkg/cmd/attestation/io/handler.go:56-69), so it is not counted there either. Nor is a call
// whose standard output and standard error are one file, as under `2>&1`: gh writes its output
// there itself and its standard error through this process, so a pipe would let the two reach
// that file out of the order gh wrote them in. The leak guard's own visibility reads are such
// calls, since the guard reads gh's two streams through one pipe, and they are counted: gh is
// handed one pipe for both, which keeps its order whole, and their output is the response's
// headers and one word, which no debug line rule takes for one of its own. Every other such
// call's line says why its count is missing (uncounted).
const ghDebugValue = "1"

// ghCachedBelow is the time under which a request gh logged was answered by gh's own cache: the
// round trip of a request to GitHub takes milliseconds at the least, and a read of the cache's file
// microseconds. A cache read the machine's load slows past it is counted as a request.
const ghCachedBelow = time.Millisecond

// ghCallReportEvery is how often a call writes its line while it runs, so a watch or a paged read
// writes one at least every minute. This package's tests set it shorter (TestMain).
var ghCallReportEvery = 50 * time.Second

// ghGuardCountsVar names, to the leak guard's own visibility reads, the file the call that runs
// the guard reads their counts from (ghCallRecord.guardFile): each read appends one JSON line of
// its counts there, and writes no line of its own. A read with no such file, such as one a push's
// pre-push hook makes, writes its own line.
const ghGuardCountsVar = "LEGION_GH_GUARD_COUNTS"

// ghStderrDrain bounds the wait for gh's standard error to end once gh has exited: a process gh
// started and left running can hold it open.
const ghStderrDrain = 2 * time.Second

// ghLogWriteBound bounds a write to the container's log: a log nobody reads takes no line.
const ghLogWriteBound = 2 * time.Second

// ghLineMax is the most a line may be: a write of up to PIPE_BUF bytes to a pipe is never cut
// between two writers, so no other writer's bytes land inside the line. A line another writer to
// the same log left unfinished is still finished by this one, which the launcher's prefix then
// reads as one line.
const ghLineMax = 4096

var (
	ghDebugAt   = regexp.MustCompile(`\* Request at \d{4}-\d\d-\d\d \d\d:\d\d:\d\d(?:\.\d+)? [+-]\d{4} \S+(?: m=[+-]\d+\.\d+)?\n$`)
	ghDebugTo   = regexp.MustCompile(`\* Request to (?:\x1b\[[0-9;]*m)*([^\s\x1b]+)(?:\x1b\[[0-9;]*m)*\n$`)
	ghDebugTook = regexp.MustCompile(`\* Request took (\S+)\n$`)
	ghDebugGit  = regexp.MustCompile(`^\[git(?: [^\n]*)?\]\n$`)
	ghDNSError  = regexp.MustCompile(`^error connecting to (\S+)\n$`)
)

// ghDebugRequestPrefix is how each of httpretty's three request lines starts.
const ghDebugRequestPrefix = "* Request "

// ghRequests is what gh's debug lines named: each REST request to api.github.com by ghRESTKey,
// its GraphQL requests, its requests to any other host, and how many of them all gh's cache
// answered.
type ghRequests struct {
	rest                   map[string]int
	graphql, other, cached int
}

func (r ghRequests) restTotal() int {
	total := 0
	for _, n := range r.rest {
		total += n
	}
	return total
}

func (r ghRequests) clone() ghRequests {
	c := r
	c.rest = make(map[string]int, len(r.rest))
	for key, n := range r.rest {
		c.rest[key] = n
	}
	return c
}

// minus is what r counted beyond sent, which an earlier line carried.
func (r ghRequests) minus(sent ghRequests) ghRequests {
	d := ghRequests{graphql: r.graphql - sent.graphql, other: r.other - sent.other, cached: r.cached - sent.cached}
	for key, n := range r.rest {
		if n -= sent.rest[key]; n != 0 {
			if d.rest == nil {
				d.rest = map[string]int{}
			}
			d.rest[key] = n
		}
	}
	return d
}

func (r *ghRequests) add(o ghRequests) {
	r.graphql += o.graphql
	r.other += o.other
	r.cached += o.cached
	for key, n := range o.rest {
		r.addREST(key, n)
	}
}

// ghRESTKeys bounds how many paths a call counts apart; the rest are counted under ghRESTOther.
const (
	ghRESTKeys   = 24
	ghRESTOther  = "(other)"
	ghRESTKeyMax = 64
)

func (r *ghRequests) addREST(key string, n int) {
	if r.rest == nil {
		r.rest = map[string]int{}
	}
	if _, ok := r.rest[key]; !ok && len(r.rest) >= ghRESTKeys {
		key = ghRESTOther
	}
	r.rest[key] += n
}

// ghRESTKey names a REST request by its path: a repository's path after the repository, at most
// four segments, `repo` for the repository itself; any other path by its first two segments after
// a slash. A segment that holds a digit, an id, a number or a commit, is written *.
func ghRESTKey(path string) string {
	segments := strings.Split(strings.Trim(path, "/"), "/")
	prefix, keep := "/", 2
	if len(segments) >= 3 && segments[0] == "repos" {
		segments, prefix, keep = segments[3:], "", 4
		if len(segments) == 0 {
			return "repo"
		}
	}
	segments = segments[:min(keep, len(segments))]
	for i, segment := range segments {
		if strings.ContainsAny(segment, "0123456789") {
			segments[i] = "*"
		}
	}
	key := prefix + strings.Join(segments, "/")
	if len(key) > ghRESTKeyMax {
		key = key[:ghRESTKeyMax]
	}
	return key
}

// ghDebugFilter reads gh's standard error (feed, then finish at its end): it passes every byte on
// to out but the lines GH_DEBUG adds, which it counts into record. A debug line is written whole
// in one write and ends in a newline, but it may follow a partial line of gh's own, its spinner's
// or a progress text, so the three request lines, whose shape nothing of gh's own has, are read
// at the end of any line; the others only as a line of their own. A partial line is passed on at
// once unless its end could start a debug line, which waits for its newline. A failed write to
// out ends the passing, as it ended gh's own write before.
type ghDebugFilter struct {
	out    io.Writer
	record *ghCallRecord
	// held is what was read and neither passed on nor dropped.
	held []byte
	// midLine says the line being read started with bytes already passed on, and begun holds the
	// first of them, up to ghBegunMax, so a line gh wrote in pieces is read whole where it ends.
	midLine bool
	begun   []byte
	// errorLine is a `* …` line read at a line's start while a request was open: the error line
	// of a failed round trip where a `took` line comes before any line of gh's own, and gh's own
	// otherwise. Request lines of other requests in flight may come between the two: httpretty
	// writes the lines of concurrent requests one by one.
	errorLine []byte
	// dnsHost is the host the last line named as `error connecting to`, whose `lookup` line
	// GH_DEBUG adds next.
	dnsHost string
	// open is how many requests gh logged that have no `took` line yet.
	open int
	// failed is a write to out that failed, after which nothing is passed on.
	failed bool
	// onFail, where set, is called once at the first failed write.
	onFail func()
}

// ghHoldMax bounds what the filter holds of a partial line: no debug line is that long.
const ghHoldMax = 16 << 10

func (f *ghDebugFilter) feed(p []byte) {
	f.held = append(f.held, p...)
	buf := f.held
	for len(buf) > 0 {
		end := bytes.IndexByte(buf, '\n')
		if end < 0 {
			keep := f.partialHold(buf)
			if passed := buf[:len(buf)-keep]; len(passed) > 0 {
				f.pass(passed)
				f.begin(passed)
			}
			buf = buf[len(buf)-keep:]
			break
		}
		f.line(buf[:end+1])
		buf = buf[end+1:]
	}
	f.held = f.held[:copy(f.held, buf)]
}

// ghBegunMax bounds what the filter keeps of a line's passed start: the one line it reads whole,
// gh's `error connecting to <host>`, is far shorter.
const ghBegunMax = 512

// begin notes b, passed on, as more of the line being read.
func (f *ghDebugFilter) begin(b []byte) {
	f.midLine = true
	f.begun = append(f.begun, b[:min(len(b), max(0, ghBegunMax-len(f.begun)))]...)
}

// finish passes on what is left at the end of gh's standard error.
func (f *ghDebugFilter) finish() {
	f.pass(f.held)
	f.held = nil
	f.flushErrorLine()
}

// partialHold is how many bytes at the end of a partial line could start a debug line, which the
// filter holds until the line ends. A start longer than ghHoldMax is no debug line's, and is
// passed on.
func (f *ghDebugFilter) partialHold(buf []byte) int {
	if !f.midLine && len(buf) <= ghHoldMax {
		if (f.open > 0 && startsOrPrefixes(buf, "* ")) || startsOrPrefixes(buf, "[git") ||
			(f.dnsHost != "" && startsOrPrefixes(buf, "lookup ")) {
			return len(buf)
		}
	}
	if at := bytes.Index(buf, []byte(ghDebugRequestPrefix)); at >= 0 && len(buf)-at <= ghHoldMax {
		return len(buf) - at
	}
	for n := min(len(ghDebugRequestPrefix)-1, len(buf)); n > 0; n-- {
		if bytes.HasSuffix(buf, []byte(ghDebugRequestPrefix[:n])) {
			return n
		}
	}
	return 0
}

// startsOrPrefixes says whether buf starts with word, or is the start of it.
func startsOrPrefixes(buf []byte, word string) bool {
	if len(buf) >= len(word) {
		return bytes.HasPrefix(buf, []byte(word))
	}
	return strings.HasPrefix(word, string(buf))
}

// line reads one line, which ends in its newline.
func (f *ghDebugFilter) line(seg []byte) {
	if f.errorLine != nil {
		if bytes.HasPrefix(seg, []byte(ghDebugRequestPrefix)) {
			if debug, took := f.requestLine(seg, true); debug {
				// A `took` line closes the held error line as a failed round trip's; another
				// request's line leaves it held.
				if took {
					f.errorLine = nil
				}
				return
			}
		}
		f.flushErrorLine()
	}
	host := f.dnsHost
	f.dnsHost = ""
	if debug, _ := f.requestLine(seg, false); debug {
		return
	}
	if !f.midLine {
		switch {
		case ghDebugGit.Match(seg):
			return
		case host != "" && bytes.HasPrefix(seg, []byte("lookup "+host)):
			return
		case f.open > 0 && bytes.HasPrefix(seg, []byte("* ")):
			f.errorLine = append([]byte(nil), seg...)
			return
		}
	}
	f.pass(seg)
	whole := seg
	if f.midLine {
		whole = append(f.begun, seg...)
	}
	f.midLine, f.begun = false, f.begun[:0]
	if m := ghDNSError.FindSubmatch(whole); m != nil {
		f.dnsHost = string(m[1])
	}
}

// requestLine reads seg as one of httpretty's three request lines at its end, counting it and
// passing on the bytes before it, and says whether it was one and whether it was a `took` line.
// failed says a held error line is open, so a `took` line closes a round trip that failed, which
// no cache answered whatever its time.
func (f *ghDebugFilter) requestLine(seg []byte, failed bool) (debug, took bool) {
	at := bytes.Index(seg, []byte(ghDebugRequestPrefix))
	if at < 0 {
		return false, false
	}
	end := func(loc []int) bool { return loc != nil && loc[1] == len(seg) }
	switch {
	case end(ghDebugAt.FindIndex(seg)):
		at = ghDebugAt.FindIndex(seg)[0]
	case end(ghDebugTo.FindIndex(seg)):
		m := ghDebugTo.FindSubmatchIndex(seg)
		at = m[0]
		f.open++
		f.record.countRequest(string(seg[m[2]:m[3]]))
	case end(ghDebugTook.FindIndex(seg)):
		m := ghDebugTook.FindSubmatchIndex(seg)
		d, err := time.ParseDuration(string(seg[m[2]:m[3]]))
		if err != nil {
			return false, false
		}
		at, took = m[0], true
		f.open = max(0, f.open-1)
		if d < ghCachedBelow && !failed {
			f.record.countCached()
		}
	default:
		return false, false
	}
	if at > 0 {
		f.pass(seg[:at])
		f.begin(seg[:at])
	}
	return true, took
}

func (f *ghDebugFilter) flushErrorLine() {
	if f.errorLine != nil {
		line := f.errorLine
		f.errorLine = nil
		f.pass(line)
		f.midLine = false
	}
}

func (f *ghDebugFilter) pass(b []byte) {
	if len(b) == 0 || f.failed {
		return
	}
	if f.errorLine != nil {
		f.flushErrorLine()
	}
	if _, err := f.out.Write(b); err != nil {
		f.failed = true
		if f.onFail != nil {
			f.onFail()
		}
	}
}

// ghCallRecord is what `legion gh` writes of one call on the container's log (ghCallLine): who
// made it, what it ran, the requests gh made, the leak guard's own visibility reads and how much
// of the guard ran, while it runs and once it ends.
type ghCallRecord struct {
	env   map[string]string
	start time.Time

	mu sync.Mutex
	// off is a call that writes no line: `auth git-credential`, which makes no request, and the
	// shared check's own visibility read, whose reads write lines of their own.
	off bool
	// visibilityRead is one of the guard's own reads, which hands its counts to the call that ran
	// the guard (ghGuardCountsVar).
	visibilityRead                      bool
	command, owner, repository, appSlug string
	guard, guardSource                  string
	uncounted                           string
	gh, guardReads                      ghRequests
	sentGh, sentGuard                   ghRequests
	unwritten                           int

	// reportMu keeps two lines from being written at once.
	reportMu sync.Mutex
	stop     chan struct{}
	stopped  chan struct{}
	sink     *os.File
	sinkRead bool
	// guardFile is the file the guard's visibility reads append their counts to.
	guardFile *os.File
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

// ghGuardCounts is the line a guard's visibility read hands the call that ran the guard.
type ghGuardCounts struct {
	REST    int `json:"rest"`
	GraphQL int `json:"graphql"`
	Other   int `json:"other_hosts"`
	Cached  int `json:"cached"`
}

// The guard field: how much of the guard ran over the call. none is a call that runs no guard (the
// rate-limit read, the guard's own visibility read); whole, checked-only and no-rules are
// leakguard.GhRead's three for a call the guard cleared; refused is a call it did not clear.
const (
	ghGuardNone        = "none"
	ghGuardWhole       = "whole"
	ghGuardCheckedOnly = "checked-only"
	ghGuardNoRules     = "no-rules"
	ghGuardRefused     = "refused"
)

// newGhCallRecord starts the record of a call, which writes its line every ghCallReportEvery
// until end.
func newGhCallRecord(env map[string]string) *ghCallRecord {
	c := &ghCallRecord{env: env, start: time.Now(), stop: make(chan struct{}), stopped: make(chan struct{})}
	if name := env["GIT_AUTHOR_NAME"]; strings.HasSuffix(name, "[bot]") && ghroute.CallerToken(env) == "" {
		c.appSlug = strings.TrimSuffix(name, "[bot]")
	}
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
	return c
}

func (c *ghCallRecord) set(update func(c *ghCallRecord)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	update(c)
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
		c.gh.addREST(ghRESTKey(u.Path), 1)
	}
}

func (c *ghCallRecord) countCached() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.gh.cached++
}

// ghCountable says whether gh's requests can be counted for a call of command, whether gh's
// standard output goes through the filter with its standard error (merged: the guard's own
// visibility read, whose two streams are one pipe), and why not where they cannot be counted
// (ghDebugValue's doc).
func ghCountable(command []string, visibilityRead bool) (counted, merged bool, why string) {
	if term.IsTerminal(int(os.Stderr.Fd())) {
		return false, false, "standard error is a terminal, which gh reads its spinner and colour from"
	}
	if len(command) > 0 && command[0] == "attestation" && term.IsTerminal(int(os.Stdout.Fd())) {
		return false, false, "gh attestation under a terminal prints more under GH_DEBUG"
	}
	// A device that is no terminal, /dev/null under `>/dev/null 2>&1`, keeps no order to change.
	out, errOut := ghStatOf(os.Stdout), ghStatOf(os.Stderr)
	if out != nil && errOut != nil && os.SameFile(out, errOut) && out.Mode()&os.ModeCharDevice == 0 {
		if visibilityRead {
			return true, true, ""
		}
		return false, false, "standard output and standard error are one file, which gh's two streams must reach in the order gh wrote them"
	}
	return true, false, ""
}

// ghStatOf is file's own fstat, nil where it has none.
func ghStatOf(file *os.File) os.FileInfo {
	info, err := file.Stat()
	if err != nil {
		return nil
	}
	return info
}

// openGuardFile makes the file the guard's visibility reads hand their counts to, under the role's
// state directory, and the environment the guard's children start from, which names it. Where it
// cannot be made the reads write lines of their own, and the guard starts from this process's
// environment.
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
	var sum ghRequests
	for _, line := range bytes.Split(data, []byte("\n")) {
		var counts ghGuardCounts
		if len(line) == 0 || json.Unmarshal(line, &counts) != nil {
			continue
		}
		sum.add(ghRequests{rest: map[string]int{"repo": counts.REST}, graphql: counts.GraphQL, other: counts.Other, cached: counts.Cached})
	}
	c.set(func(c *ghCallRecord) { c.guardReads.add(sum) })
}

// handGuardCounts is a visibility read's hand-over of its counts to the call that ran the guard,
// and whether the file ghGuardCountsVar names took them: a regular file of this user's alone,
// which is no link. It hands over what no line of its own carried: a read that ran past
// ghCallReportEvery wrote a line of its own with what it had made by then.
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
	left := c.gh.minus(c.sentGh)
	c.mu.Unlock()
	line, err := json.Marshal(ghGuardCounts{REST: left.restTotal(), GraphQL: left.graphql, Other: left.other, Cached: left.cached})
	if err != nil {
		return false
	}
	_, err = file.Write(append(line, '\n'))
	return err == nil
}

// end writes the call's last line, with the status it exits with, and stops its record.
func (c *ghCallRecord) end(status int) {
	close(c.stop)
	<-c.stopped
	c.readGuardFile()
	if c.visibilityRead && c.handGuardCounts() {
		return
	}
	c.report(true, status)
	if c.sink != nil {
		_ = c.sink.Close()
	}
}

// report writes the call's line: what it made since its last line that was written.
func (c *ghCallRecord) report(final bool, status int) {
	c.reportMu.Lock()
	defer c.reportMu.Unlock()
	c.mu.Lock()
	if c.off {
		c.mu.Unlock()
		return
	}
	gh, guard := c.gh.clone(), c.guardReads.clone()
	line := ghCallLine{
		Msg: "legion_gh_calls", Time: time.Now().UTC().Format(time.RFC3339Nano), Started: c.start.UTC().Format(time.RFC3339Nano),
		PID: os.Getpid(), Final: final, AppSlug: ghLineValue(c.appSlug),
		Role: ghLineValue(c.env["LEGION_ROLE"]), Issue: ghLineValue(c.env["LEGION_ISSUE"]),
		Owner: ghLineValue(c.owner), Repository: ghLineValue(c.repository), Command: ghLineValue(c.command),
		VisibilityRead: c.visibilityRead, Counted: c.uncounted == "", Uncounted: c.uncounted,
		Guard: c.guard, GuardSource: c.guardSource, Unwritten: c.unwritten,
		Seconds: time.Since(c.start).Seconds(),
	}
	sentGh, sentGuard := c.sentGh, c.sentGuard
	c.mu.Unlock()
	if final {
		line.Status = &status
	}
	if line.Counted {
		d := gh.minus(sentGh)
		rest, graphql, other, cached := d.restTotal(), d.graphql, d.other, d.cached
		line.REST, line.GraphQL, line.OtherHosts, line.Cached, line.RESTPaths = &rest, &graphql, &other, &cached, d.rest
	}
	g := guard.minus(sentGuard)
	line.GuardREST, line.GuardGraphQL = g.restTotal(), g.graphql
	data, err := json.Marshal(line)
	if err == nil && len(data) >= ghLineMax {
		line.RESTPaths = nil
		data, err = json.Marshal(line)
	}
	if err != nil || len(data) >= ghLineMax {
		return
	}
	written := c.writeLine(append(data, '\n'))
	c.mu.Lock()
	defer c.mu.Unlock()
	if written {
		c.sentGh, c.sentGuard, c.unwritten = gh, guard, 0
	} else if c.sink != nil {
		c.unwritten++
	}
}

// ghLineValue cuts a value of the line to its first 256 bytes, as the call log does.
func ghLineValue(value string) string {
	const max = 256
	if len(value) > max {
		return value[:max]
	}
	return value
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

// ghShimSearch bounds the walk up the process tree to the role's shim.
const ghShimSearch = 64

// ghIsShim says whether the process at pid, an ancestor of this one whose argv[1] is
// `worker-shim`, is the role's shim whose standard error is the container's log, for a call
// under env (ghRoleShim). This package's tests replace it (TestMain), so that a `legion gh` their
// copy of the binary runs takes only a stand-in shim the test names, and a test run inside a
// role's pod never writes on that pod's log.
var ghIsShim = ghRoleShim

// ghRoleShim takes a `worker-shim` above a role's process, one whose environment names its role
// (LEGION_ROLE, which a role's launch sets), as the role's shim, and none above any other.
func ghRoleShim(env map[string]string, _ int) bool {
	return env["LEGION_ROLE"] != ""
}

// ghContainerLog opens the container's log for a line: the standard error of the role's `legion
// worker-shim`, the nearest process above this one whose argv[1] is `worker-shim` and that ghIsShim
// takes, where that standard error is a pipe. In a pod that pipe is the role's stream of the
// `roles` container's log, which the launcher writes behind the role's prefix (internal/launcher's
// roleLog) and the cluster's log agent ships; the agent's tool calls read pipes of their own, so
// no line reaches the agent. In a tmux pane the shim's standard error is the pane's terminal, which
// is no pipe, so a pane writes no line. The shim runs in the role's own user namespace as the
// role's user (internal/launcher's roleinit_linux.go), so this process may open its descriptor
// (/proc/<pid>/fd/2); the pipe is opened without blocking, so a write that the log does not take
// within ghLogWriteBound is given up.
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

// ghGuardName is the guard field of a call the guard cleared, from how much of it ran.
func ghGuardName(read leakguard.GhRead) string {
	switch read {
	case leakguard.GhReadCheckedOnly:
		return ghGuardCheckedOnly
	case leakguard.GhReadNoRules:
		return ghGuardNoRules
	}
	return ghGuardWhole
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

// ghStderrCopy is gh's standard error as a pipe this process reads through ghDebugFilter, which
// passes gh's own bytes on to a copy of this process's standard error: a write to that copy that
// fails, as one to a pipe its reader closed does, ends the reading, so gh's next write fails as it
// did on this process's own descriptor, and this process, whose copy is no descriptor 2, lives to
// write the call's line rather than dying of SIGPIPE.
type ghStderrCopy struct {
	read, write, out *os.File
	record           *ghCallRecord
	done             chan struct{}
}

func newGhStderrCopy(record *ghCallRecord) (*ghStderrCopy, error) {
	fd, err := syscall.Dup(2)
	if err != nil {
		return nil, err
	}
	syscall.CloseOnExec(fd)
	out := os.NewFile(uintptr(fd), "standard error")
	read, write, err := os.Pipe()
	if err != nil {
		_ = out.Close()
		return nil, err
	}
	return &ghStderrCopy{read: read, write: write, out: out, record: record, done: make(chan struct{})}, nil
}

// abort closes the pipe of a gh that did not start.
func (s *ghStderrCopy) abort() {
	if s == nil {
		return
	}
	_ = s.write.Close()
	_ = s.read.Close()
	_ = s.out.Close()
}

// started closes this process's write end, which gh now holds, and reads gh's standard error until
// its end: until gh and every process it handed the pipe have closed it.
func (s *ghStderrCopy) started() {
	if s == nil {
		return
	}
	_ = s.write.Close()
	go func() {
		defer close(s.done)
		filter := &ghDebugFilter{out: s.out, record: s.record, onFail: func() { _ = s.read.Close() }}
		buf := make([]byte, 64<<10)
		for {
			n, err := s.read.Read(buf)
			if n > 0 {
				filter.feed(buf[:n])
			}
			if err != nil {
				break
			}
		}
		filter.finish()
	}()
}

// wait waits for gh's standard error to end, for at most ghStderrDrain once gh has exited: a
// process gh left running may hold the pipe. Past that bound this process goes on to its end, and
// what that process writes later, and what the filter still held, reaches no one: its writes then
// fail as writes to a pipe nobody reads, where before they reached the caller.
func (s *ghStderrCopy) wait() {
	if s == nil {
		return
	}
	timer := time.NewTimer(ghStderrDrain)
	defer timer.Stop()
	select {
	case <-s.done:
		_ = s.read.Close()
		_ = s.out.Close()
	case <-timer.C:
	}
}

// ghForkReadKey is the context key under which runGh hands `auth git-credential` the note of its
// fork read (ghNoteForkRead).
type ghForkReadKey struct{}

// ghNoteForkRead tells the call's record, where ctx carries one, that the credential helper is
// about to read repo from GitHub (readForkUpstream): one REST request with the role's token, which
// the call's line counts. `legion git-credential` carries none, and writes no line.
func ghNoteForkRead(ctx context.Context, repo ghrepo.Repository) {
	if note, ok := ctx.Value(ghForkReadKey{}).(func(ghrepo.Repository)); ok {
		note(repo)
	}
}
