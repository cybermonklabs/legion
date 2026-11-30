package main

import (
	"bytes"
	"io"
	"regexp"
	"strings"
	"time"
)

// gh 2.98.0's request lines, which httpretty v0.1.4 writes, each in a write of its own, under
// go-gh v2.13.0's logger (pkg/api/http_client.go:92-108): with any GH_DEBUG on gh's standard
// error (cli/cli api/http_client.go:43-52), and under `gh api --verbose` on its standard output
// (pkg/cmd/api/api.go:392-405):
//
//	printer.go:596-602     "* Request at <time.Time>"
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
	ghDebugAt   = regexp.MustCompile(`\* Request at \d{4}-\d\d-\d\d \d\d:\d\d:\d\d(?:\.\d+)? [+-]\d{4} \S+(?: m=[+-]\d+\.\d+)?\n$`)
	ghDebugTo   = regexp.MustCompile(`\* Request to (?:\x1b\[[0-9;]*m)*([^\s\x1b]+)(?:\x1b\[[0-9;]*m)*\n$`)
	ghDebugTook = regexp.MustCompile(`\* Request took (\S+)\n$`)
	ghDebugGit  = regexp.MustCompile(`^\[git(?: [^\n]*)?\]\n$`)
	ghDNSError  = regexp.MustCompile(`^error connecting to (\S+)\n$`)
)

// ghDebugRequestPrefix is how each of httpretty's three request lines starts.
const ghDebugRequestPrefix = "* Request "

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

// ghDebugFilter reads a stream of gh's (feed, then finish at its end) and counts each request its
// request lines name into record. Where keep is set the lines are the caller's own output (`gh api
// --verbose`): every byte is passed on to out as it comes. Otherwise the lines are GH_DEBUG's, and
// every byte but theirs is passed on, unchanged and in order. A debug line is written whole and
// ends in a newline, but it may follow a partial line of gh's own (its spinner, a progress text,
// a write to its other stream where both are one pipe), so the three request lines, a shape
// nothing of gh's own has, are read at the end of any line, and the others only as a line of their
// own. A partial line is passed on at once unless its end could start a debug line, which waits
// for its newline. A failed write to out ends the passing, as it ended gh's own write before.
type ghDebugFilter struct {
	out    io.Writer
	record *ghCallRecord
	keep   bool
	// held is what was read and neither passed on nor dropped; under keep, the start of the line
	// being read, already passed on, up to ghHoldMax.
	held []byte
	// midLine says the line being read started with bytes already passed on, and begun holds the
	// first of them, up to ghBegunMax, so the one line read whole, `error connecting to`, is read
	// whole where gh wrote it in pieces.
	midLine bool
	begun   []byte
	// errorLine is a `* …` line read at a line's start while a request was open: the error line
	// of a failed round trip where a `took` line comes before any line of gh's own, and gh's own
	// otherwise. httpretty writes the lines of concurrent requests one by one, so another
	// request's lines may come between the two.
	errorLine []byte
	// dnsHost is the host the last line named as `error connecting to`, whose `lookup` line
	// GH_DEBUG adds next.
	dnsHost string
	// open is how many requests gh logged that have no `took` line yet.
	open int
	// failed is a write to out that failed, after which nothing is passed on; onFail, where set,
	// is called at it.
	failed bool
	onFail func()
}

// ghHoldMax bounds what the filter holds of a partial line: no debug line is that long.
const ghHoldMax = 16 << 10

// ghBegunMax bounds what the filter keeps of a line's passed start: `error connecting to <host>`
// is far shorter.
const ghBegunMax = 512

func (f *ghDebugFilter) feed(p []byte) {
	if f.keep {
		f.pass(p)
		f.countKept(p)
		return
	}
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

// countKept counts the request lines of p, which feed has passed on whole: it reads each line
// whole, holding its start across reads up to ghHoldMax, past which the line is no request line.
func (f *ghDebugFilter) countKept(p []byte) {
	for len(p) > 0 {
		end := bytes.IndexByte(p, '\n')
		if end < 0 {
			if len(f.held)+len(p) <= ghHoldMax {
				f.held = append(f.held, p...)
			} else {
				f.midLine, f.held = true, f.held[:0]
			}
			return
		}
		if !f.midLine {
			f.requestLine(append(f.held, p[:end+1]...), false)
		}
		f.midLine, f.held = false, f.held[:0]
		p = p[end+1:]
	}
}

// begin notes b, passed on, as more of the line being read.
func (f *ghDebugFilter) begin(b []byte) {
	f.midLine = true
	f.begun = append(f.begun, b[:min(len(b), max(0, ghBegunMax-len(f.begun)))]...)
}

// finish passes on what is left at the end of the stream.
func (f *ghDebugFilter) finish() {
	if !f.keep {
		f.pass(f.held)
	}
	f.held = nil
	f.flushErrorLine()
}

// partialHold is how many bytes at the end of a partial line could start a debug line, which the
// filter holds until the line ends. A start longer than ghHoldMax is no debug line's.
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
	at, took := f.requestLine(seg, f.errorLine != nil)
	if f.errorLine != nil {
		if at == 0 {
			// A `took` line closes the held error line as a failed round trip's; another
			// request's line leaves it held.
			if took {
				f.errorLine = nil
			}
			return
		}
		f.flushErrorLine()
	}
	host := f.dnsHost
	f.dnsHost = ""
	if at >= 0 {
		if at > 0 {
			f.pass(seg[:at])
			f.begin(seg[:at])
		}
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
	if bytes.HasPrefix(whole, []byte("error connecting to ")) {
		if m := ghDNSError.FindSubmatch(whole); m != nil {
			f.dnsHost = string(m[1])
		}
	}
}

// requestLine reads the end of seg, a line, as one of httpretty's three request lines, counts it,
// and answers where in seg it starts, -1 where it is none, and whether it is a `took` line. failed
// says a held error line is open, so a `took` line closes a round trip that failed, which no cache
// answered whatever its time. Each pattern ends at the line's end.
func (f *ghDebugFilter) requestLine(seg []byte, failed bool) (at int, took bool) {
	if !bytes.Contains(seg, []byte(ghDebugRequestPrefix)) {
		return -1, false
	}
	if m := ghDebugAt.FindIndex(seg); m != nil {
		return m[0], false
	}
	if m := ghDebugTo.FindSubmatchIndex(seg); m != nil {
		f.open++
		f.record.countRequest(string(seg[m[2]:m[3]]))
		return m[0], false
	}
	if m := ghDebugTook.FindSubmatchIndex(seg); m != nil {
		d, err := time.ParseDuration(string(seg[m[2]:m[3]]))
		if err != nil {
			return -1, false
		}
		f.open = max(0, f.open-1)
		if d < ghCachedBelow && !failed {
			f.record.countCached()
		}
		return m[0], true
	}
	return -1, false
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
