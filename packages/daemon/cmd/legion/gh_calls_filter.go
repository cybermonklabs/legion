package main

import (
	"bytes"
	"io"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/term"
)

// gh 2.98.0's request lines, which httpretty v0.1.4 writes, each in a write of its own, under
// go-gh v2.13.0's logger (pkg/api/http_client.go:92-108): with any GH_DEBUG on gh's standard
// error (cli/cli api/http_client.go:43-52), and under `gh api --verbose` on its standard output
// (pkg/cmd/api/api.go:392-405), among the request's and response's headers and body:
//
//	printer.go:596-602     "* Request at <time.Time>", the time with its monotonic reading
//	printer.go:97-112      "* Request to <URL>", the URL in colour where gh colours
//	httpretty.go:311-317   "* <error>", where the round trip failed
//	printer.go:596-602     "* Request took <time.Duration>"
//
// Any GH_DEBUG adds two more lines of gh's own: `[git <args>]` for each git gh runs
// (internal/run/run.go:33-55,91-98), and, after `error connecting to <host>`, the DNS error
// itself, `lookup <host>…` (internal/ghcmd/cmd.go:281-288). None shows a status, so a 304 is not
// told from any other answer. httpretty logs above go-gh's on-disk cache (http_client.go:78-108),
// so a request the cache answers is logged as one: it is counted, and counted again as cached where
// it took under ghCachedBelow.
var (
	ghDebugAt   = regexp.MustCompile(`\* Request at \d{4}-\d\d-\d\d \d\d:\d\d:\d\d(?:\.\d+)? [+-]\d{4} \S+ m=[+-]\d+\.\d+\n$`)
	ghDebugTo   = regexp.MustCompile(`^\* Request to (?:\x1b\[[0-9;]*m)*(https?://[^\x00-\x1f\x7f]+)(?:\x1b\[[0-9;]*m)*\n$`)
	ghDebugTook = regexp.MustCompile(`^\* Request took (\S+)\n$`)
	ghDebugGit  = regexp.MustCompile(`^\[git(?: [^\n]*)?\]\n$`)
	ghDNSError  = regexp.MustCompile(`^error connecting to (\S+)\n$`)
)

// ghCachedBelow is the time under which a request gh logged was answered by gh's own cache: a
// round trip to GitHub takes milliseconds at the least, a read of the cache's file microseconds. A
// cache read the machine's load slows past it is counted as a request alone.
const ghCachedBelow = time.Millisecond

// ghRequests is what gh's request lines named: each REST request to api.github.com by ghRESTKey,
// its GraphQL requests, its requests to any other host, and how many of them gh's cache answered.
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

// ghRESTKeys bounds how many paths a call counts apart; the rest are counted under ghRESTOther.
const (
	ghRESTKeys   = 24
	ghRESTOther  = "(other)"
	ghRESTKeyMax = 64
)

func (r *ghRequests) addREST(key string) {
	if r.rest == nil {
		r.rest = map[string]int{}
	}
	if _, ok := r.rest[key]; !ok && len(r.rest) >= ghRESTKeys {
		key = ghRESTOther
	}
	r.rest[key]++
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

// ghLineKind is what ghRequestState.read reads a line as.
type ghLineKind int

const (
	ghOwnLine ghLineKind = iota
	ghAtLine
	ghToLine
	ghTookLine
	// ghErrorLine is a `* ` line at a line's start while a request is open: a failed round trip's
	// error line where a `took` line comes before any other line of gh's own.
	ghErrorLine
)

// ghRequestState is what the request lines read so far on one of gh's streams say of the requests
// in flight, by the one set of rules both readers of gh's output keep (ghDebugFilter,
// ghRequestCounter). A `to` line is one only at a line's start, after an `at` line whose `to` has
// not come, and with a URL of no control character: url.URL.String writes a query as it was
// given, a space, a quote and non-ASCII text among it. A `took` line is one only at a line's start
// while a request is open, and an `at` line only with its time's monotonic reading. httpretty
// writes the lines of concurrent requests one by one, so another request's lines may come between
// a request's own.
type ghRequestState struct {
	record          *ghCallRecord
	pendingAt, open int
	// failing says a failed round trip's error line may be open: an error line was read, and only
	// request lines since.
	failing bool
}

// read reads line, whole and ending in its newline, where atStart says it starts at a line's start
// and glued that an `at` line may follow bytes of gh's own on its line, and counts what it says.
// It answers the line's kind and, for an `at` line, where in line it starts.
func (s *ghRequestState) read(line []byte, atStart, glued bool) (ghLineKind, int) {
	if atStart && s.pendingAt > 0 && bytes.HasPrefix(line, []byte("* Request to ")) {
		if m := ghDebugTo.FindSubmatch(line); m != nil {
			s.pendingAt--
			s.open++
			s.record.countRequest(string(m[1]))
			return ghToLine, 0
		}
	}
	if atStart && s.open > 0 && bytes.HasPrefix(line, []byte("* Request took ")) {
		if m := ghDebugTook.FindSubmatch(line); m != nil {
			if took, err := time.ParseDuration(string(m[1])); err == nil {
				s.open--
				if took < ghCachedBelow && !s.failing {
					s.record.countCached()
				}
				s.failing = false
				return ghTookLine, 0
			}
		}
	}
	if (atStart || glued) && bytes.Contains(line, []byte("* Request at ")) {
		if m := ghDebugAt.FindIndex(line); m != nil && (glued || m[0] == 0) {
			s.pendingAt++
			return ghAtLine, m[0]
		}
	}
	if atStart && s.open > 0 && bytes.HasPrefix(line, []byte("* ")) {
		s.failing = true
		return ghErrorLine, 0
	}
	s.failing = false
	return ghOwnLine, -1
}

// ghPasser writes what a reader of gh's output passes on to the caller. A failed write ends the
// passing, as it ends gh's own write to a caller who stopped reading: onFail, where set, is called
// at it.
type ghPasser struct {
	out    io.Writer
	failed bool
	onFail func()
}

func (p *ghPasser) write(b []byte) {
	if len(b) == 0 || p.failed {
		return
	}
	if _, err := p.out.Write(b); err != nil {
		p.failed = true
		if p.onFail != nil {
			p.onFail()
		}
	}
}

// ghDebugFilter reads gh's standard error under GH_DEBUG (Write, then finish at its end), counts
// each request its request lines name, and passes on every byte but the lines GH_DEBUG adds,
// in order. A debug line is written whole and ends in a newline, but an `at` line may follow a
// partial line of gh's own (a progress text): it is read at the end of any line, and every other
// debug line only as a line of its own. A partial line is passed on at once unless its end could
// start a debug line, which waits for its newline. A line of gh's own that has a debug line's shape
// where one could come, such as one quoting a GH_DEBUG capture, is taken for one.
type ghDebugFilter struct {
	ghPasser
	state ghRequestState
	// held is what was read and neither passed on nor dropped.
	held []byte
	// inLine says bytes of the stream's line being read were passed on already, so the held bytes
	// do not start a line: the fact every debug line's line start is read from.
	inLine bool
	// begun holds the start of gh's own line where it is open, its start passed on, up to
	// ghBegunMax, so the one line read whole, `error connecting to`, is read whole where gh wrote it
	// in pieces, debug lines between them. A debug line leaves it as it is.
	begun []byte
	// errorLine is a held error line (ghErrorLine).
	errorLine []byte
	// dnsHost is the host the last line named as `error connecting to`, whose `lookup` line
	// GH_DEBUG adds next.
	dnsHost string
}

// ghHoldMax bounds what a reader holds of a partial line: no request line is that long.
const ghHoldMax = 16 << 10

// ghBegunMax bounds what the filter keeps of a line's passed start: `error connecting to <host>`
// is far shorter.
const ghBegunMax = 512

// Write reads p, the next bytes of gh's standard error, and takes them whole: it answers len(p)
// and no error, whether or not the caller took what it passed on (ghPasser).
func (f *ghDebugFilter) Write(p []byte) (int, error) {
	f.held = append(f.held, p...)
	buf := f.held
	for len(buf) > 0 {
		end := bytes.IndexByte(buf, '\n')
		if end < 0 {
			keep := f.partialHold(buf)
			if passed := buf[:len(buf)-keep]; len(passed) > 0 {
				f.pass(passed)
				f.inLine = true
			}
			buf = buf[len(buf)-keep:]
			break
		}
		f.line(buf[:end+1])
		buf = buf[end+1:]
	}
	f.held = f.held[:copy(f.held, buf)]
	return len(p), nil
}

// finish passes on what is left at the end of the stream.
func (f *ghDebugFilter) finish() {
	f.pass(f.held)
	f.held = nil
	f.flushErrorLine()
}

// ghDebugged is env with GH_DEBUG, under which gh writes its request lines on its standard error,
// and the maker of the filter that reads that stream (ghDebugFilter) over out, which takes gh's own
// bytes, and record, which takes the counts. Both readers of a gh's standard error under GH_DEBUG
// take the two from here, so neither hands gh GH_DEBUG without the filter that takes its lines
// out: runGhChild's stream copy (newGhStreamCopy) and the guard's in-process visibility read
// (ghGuardRead), which makes a filter, with a record, at each run of its gh. It appends to env.
func ghDebugged(env []string) ([]string, func(out ghPasser, record *ghCallRecord) *ghDebugFilter) {
	return append(env, "GH_DEBUG="+ghDebugValue), func(out ghPasser, record *ghCallRecord) *ghDebugFilter {
		return &ghDebugFilter{ghPasser: out, state: ghRequestState{record: record}}
	}
}

// partialHold is how many bytes at the end of a partial line could start a debug line, which the
// filter holds until the line ends. A start longer than ghHoldMax is no debug line's.
func (f *ghDebugFilter) partialHold(buf []byte) int {
	if !f.inLine && len(buf) <= ghHoldMax {
		if (f.state.open > 0 && startsOrPrefixes(buf, "* ")) || startsOrPrefixes(buf, "[git") ||
			(f.dnsHost != "" && startsOrPrefixes(buf, "lookup ")) {
			return len(buf)
		}
	}
	const request = "* Request "
	if at := bytes.Index(buf, []byte(request)); at >= 0 && len(buf)-at <= ghHoldMax {
		return len(buf) - at
	}
	for n := min(len(request)-1, len(buf)); n > 0; n-- {
		if bytes.HasSuffix(buf, []byte(request[:n])) {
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

// line reads one line of the stream, which ends in its newline.
func (f *ghDebugFilter) line(seg []byte) {
	atStart := !f.inLine
	kind, at := f.state.read(seg, atStart, true)
	f.inLine = false
	switch kind {
	case ghAtLine, ghToLine:
		// Another request's line leaves a held error line held.
		if at > 0 {
			f.pass(seg[:at])
		}
		return
	case ghTookLine:
		f.errorLine = nil
		return
	case ghErrorLine:
		f.flushErrorLine()
		f.errorLine = slices.Clone(seg)
		return
	}
	f.flushErrorLine()
	host := f.dnsHost
	f.dnsHost = ""
	if atStart && (ghDebugGit.Match(seg) || (host != "" && bytes.HasPrefix(seg, []byte("lookup "+host)))) {
		return
	}
	f.write(seg)
	whole := seg
	if len(f.begun) > 0 {
		whole = append(f.begun, seg...)
	}
	f.begun = f.begun[:0]
	if bytes.HasPrefix(whole, []byte("error connecting to ")) {
		if m := ghDNSError.FindSubmatch(whole); m != nil {
			f.dnsHost = string(m[1])
		}
	}
}

// flushErrorLine passes on a held error line as gh's own: a line of gh's own came before any
// `took` line.
func (f *ghDebugFilter) flushErrorLine() {
	if f.errorLine != nil {
		line := f.errorLine
		f.errorLine = nil
		f.write(line)
	}
}

// pass passes on bytes of gh's own that read never sees as a line: a partial line's, and those an
// `at` line follows on its line. They end an error line's run of request lines as an own line
// does, and are more of gh's own open line (begun).
func (f *ghDebugFilter) pass(b []byte) {
	if len(b) == 0 {
		return
	}
	f.flushErrorLine()
	f.state.failing = false
	f.write(b)
	f.begun = append(f.begun, b[:min(len(b), max(0, ghBegunMax-len(f.begun)))]...)
}

// ghRequestCounter reads `gh api --verbose`'s standard output, the caller's own output, which it
// passes on whole as it comes (Write), and counts each request httpretty's lines there name: each
// a line of its own, never one in the response's body that merely holds such text.
type ghRequestCounter struct {
	ghPasser
	state ghRequestState
	// line is the start of the line being read, up to ghHoldMax, and long says the line is longer,
	// so no request line.
	line []byte
	long bool
}

// Write reads p, the next bytes of gh's standard output, and takes them whole: it answers len(p)
// and no error, whether or not the caller took them (ghPasser).
func (c *ghRequestCounter) Write(p []byte) (int, error) {
	n := len(p)
	c.write(p)
	for len(p) > 0 {
		end := bytes.IndexByte(p, '\n')
		if end < 0 {
			if !c.long && len(c.line)+len(p) <= ghHoldMax {
				c.line = append(c.line, p...)
			} else {
				c.line, c.long = c.line[:0], true
			}
			return n, nil
		}
		if !c.long && len(c.line)+end+1 <= ghHoldMax {
			c.state.read(append(c.line, p[:end+1]...), true, false)
		}
		c.line, c.long = c.line[:0], false
		p = p[end+1:]
	}
	return n, nil
}

func (c *ghRequestCounter) finish() {}

// ghStreams is which of gh's output streams runGhChild reads, and how: none
// (ghStreamsDirect), its standard error through ghDebugFilter under GH_DEBUG (ghStreamsDebug),
// or, for `gh api --verbose`, its standard output through ghRequestCounter (ghStreamsVerbose).
// gh's standard output passes through no filter: it reaches the caller's file whole. Where the
// caller's two streams are one file, a line of gh's standard error can reach it at another place
// among gh's standard output than gh wrote it, since one of the two reaches the file through this
// process.
type ghStreams int

const (
	ghStreamsDirect ghStreams = iota
	ghStreamsDebug
	ghStreamsVerbose
)

// Why a call's requests are not counted (ghCallRecord.uncounted).
const (
	// ghUncountedTerminal: gh reads its spinner and colour from a terminal standard error, which a
	// pipe in its place would change.
	ghUncountedTerminal = "standard error is a terminal, which gh reads its spinner and colour from"
	// ghUncountedAttestation: `gh attestation` under a terminal standard output prints more under
	// GH_DEBUG (pkg/cmd/attestation/io/handler.go:56-69).
	ghUncountedAttestation = "gh attestation with a terminal standard output prints more under GH_DEBUG"
	// ghUncountedVerboseTerminal: `gh api --verbose` prints its request lines on a terminal
	// standard output, which a pipe in its place would change.
	ghUncountedVerboseTerminal = "gh api --verbose prints its requests on standard output, a terminal"
	// ghUncountedNoPipe: the pipe to read gh's output through could not be made.
	ghUncountedNoPipe = "no pipe could be made to read gh's output through"
)

// ghStreamsOf is how runGhChild reads the output of a call of command, verbose where it is `gh
// api --verbose` (ghroute.Target.Verbose), whose standard output and standard error are stdout and
// stderr, and why it reads none (ghUncounted…).
func ghStreamsOf(command []string, verbose bool, stdout, stderr *os.File) (ghStreams, string) {
	switch {
	case verbose && term.IsTerminal(int(stdout.Fd())):
		return ghStreamsDirect, ghUncountedVerboseTerminal
	case verbose:
		return ghStreamsVerbose, ""
	case term.IsTerminal(int(stderr.Fd())):
		return ghStreamsDirect, ghUncountedTerminal
	case len(command) > 0 && command[0] == "attestation" && term.IsTerminal(int(stdout.Fd())):
		return ghStreamsDirect, ghUncountedAttestation
	}
	return ghStreamsDebug, ""
}

// ghPipe makes the pipe gh writes the stream ghStreams names to. This package's tests replace it
// (TestMain) to make none.
var ghPipe = os.Pipe

// ghStreamCopy is a pipe gh writes one of its output streams to, which this process reads
// (ghDebugFilter, ghRequestCounter) on to a copy of its own descriptor of that stream. A write to
// that copy that fails, as one to a pipe its reader closed does, ends the reading, so gh's next
// write fails as it would have on that descriptor; this process, whose copy is no descriptor 1 or
// 2, lives to write the call's line rather than dying of SIGPIPE.
type ghStreamCopy struct {
	read, write, out *os.File
	reader           interface {
		io.Writer
		finish()
	}
	exited atomic.Bool
	done   chan struct{}
}

// newGhStreamCopy makes the pipe for the stream streams names and sets it on child, with all that
// stream asks: the descriptor of this process's it copies, the reader, and, for gh's standard
// error, GH_DEBUG in child's environment. Where tail is not nil and the stream is gh's standard
// error, what the filter passes on is kept in tail too, as it reaches the caller (runGhChild reads
// gh's TLS handshake timeout line off it). Where it makes none it leaves child as it was.
func newGhStreamCopy(record *ghCallRecord, streams ghStreams, child *exec.Cmd, tail *ghStderrTail) (*ghStreamCopy, error) {
	target, stream := 2, &child.Stderr
	if streams == ghStreamsVerbose {
		target, stream = 1, &child.Stdout
	}
	fd, err := syscall.Dup(target)
	if err != nil {
		return nil, err
	}
	syscall.CloseOnExec(fd)
	out := os.NewFile(uintptr(fd), "the caller's output")
	read, write, err := ghPipe()
	if err != nil {
		_ = out.Close()
		return nil, err
	}
	s := &ghStreamCopy{read: read, write: write, out: out, done: make(chan struct{})}
	passer := ghPasser{out: out, onFail: func() { _ = read.Close() }}
	switch streams {
	case ghStreamsVerbose:
		s.reader = &ghRequestCounter{ghPasser: passer, state: ghRequestState{record: record}}
	default:
		if tail != nil {
			passer.out = io.MultiWriter(out, tail)
		}
		env, filter := ghDebugged(slices.Clone(child.Env))
		child.Env, s.reader = env, filter(passer, record)
	}
	*stream = write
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
				_, _ = s.reader.Write(buf[:n])
			}
			if err != nil {
				break
			}
		}
		s.reader.finish()
	}()
}

// wait, once gh has exited, waits for the pipe's end: every byte gh wrote is passed on, however
// slowly the caller reads it. What a process gh left running writes after the drain reaches no
// one: its writes fail as writes to a pipe nobody reads.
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
