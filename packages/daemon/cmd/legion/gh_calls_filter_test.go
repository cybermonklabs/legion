package main

import (
	"bytes"
	"maps"
	"slices"
	"strings"
	"testing"
)

// ghOwnStderrParts is what a gh writes to standard error of its own, beside its GH_DEBUG lines, in
// the shapes ghDebugFilter must pass on byte for byte: whole lines, a line that starts with `*`,
// `[` or `lookup` and is no debug line, a partial line a debug line is glued onto (a progress
// text), and the bytes of a final line with no newline.
var ghOwnStderrParts = []string{
	"! Warning: a note of gh's own\n",
	"* a bullet gh prints itself\n",
	"[a bracketed note]\n",
	"Downloading", // a partial line, which a debug line follows
	" done\n",
	"error connecting to api.github.com\n",
	"check your internet connection or https://githubstatus.com\n",
	"lookup is a word a line of gh's own may start with\n",
	"no newline at the end",
}

// ghDebugAtLine is httpretty's first line of a request, as gh 2.98.0 printed it.
const ghDebugAtLine = "* Request at 2026-11-29 21:20:21.669212072 +0000 UTC m=+0.108311120\n"

// ghDebugStream interleaves gh's own stderr with the GH_DEBUG=1 lines of gh 2.98.0, and is
// ghOwnStderrParts joined once those lines are taken out. Its requests: two REST reads of
// acme/widgets (one with a query), one GraphQL request, one request to another host whose round
// trip failed, and one answered in under a millisecond, which is gh's on-disk cache. gh's own line
// that starts with `* ` comes while a request is open, where the error line of a failed round trip
// comes, and is no debug line because the line after it is no `took` line.
func ghDebugStream() (stream, own string) {
	parts := []string{
		"[git remote -v]\n",
		"[git config --get-regexp ^remote\\..*\\.gh-resolved$]\n",
		ghDebugAtLine, "* Request to https://api.github.com/repos/acme/widgets/pulls/12?per_page=100\n", "* Request took 196.520363ms\n",
		ghOwnStderrParts[0],
		ghDebugAtLine, "* Request to \x1b[34mhttps://api.github.com/graphql\x1b[0m\n",
		ghOwnStderrParts[1],
		ghOwnStderrParts[2],
		"* Request took 1.2s\n",
		ghOwnStderrParts[3],
		ghDebugAtLine, // glued onto gh's own partial line
		"* Request to https://api.github.com/repos/acme/widgets/commits/0a1b2c3d4e5f60718293a4b5c6d7e8f901234567/check-runs\n",
		"* Request took 850µs\n",
		ghOwnStderrParts[4],
		ghDebugAtLine, "* Request to https://uploads.github.com/repos/acme/widgets/releases/1/assets\n",
		"* \x1b[31munexpected EOF\x1b[0m\n",
		"* Request took 3ms\n",
		ghOwnStderrParts[5],
		"lookup api.github.com on 10.0.0.10:53: no such host\n",
		ghOwnStderrParts[6],
		ghOwnStderrParts[7],
		ghOwnStderrParts[8],
	}
	return strings.Join(parts, ""), strings.Join(ghOwnStderrParts, "")
}

// ghFiltered is what ghDebugFilter passes on of stream, read in pieces of size bytes, and what it
// counted.
func ghFiltered(stream string, size int) (string, ghRequests) {
	var out bytes.Buffer
	record := &ghCallRecord{}
	filter := &ghDebugFilter{ghPasser: ghPasser{out: &out}, state: ghRequestState{record: record}}
	for chunk := range slices.Chunk([]byte(stream), size) {
		filter.feed(chunk)
	}
	filter.finish()
	return out.String(), record.gh
}

// The filter passes every byte that is not a GH_DEBUG line on, unchanged and in order, however the
// reads cut the stream (one byte at a time, a few, all of it at once), takes out every debug line
// gh 2.98.0 writes — a request's three lines (its colour too), the error line of a failed round
// trip, a git command gh ran, and the lookup line it adds under a DNS error — and counts each
// request: REST by its path after the repository, GraphQL, other hosts, and the ones gh's cache
// answered.
func TestGhDebugFilterPassesGhsOwnBytesAndCountsItsRequests(t *testing.T) {
	t.Parallel()
	stream, own := ghDebugStream()
	for _, size := range []int{1, 2, 7, 64, len(stream)} {
		out, got := ghFiltered(stream, size)
		if out != own {
			t.Errorf("reads of %d bytes: the caller read\n%q\nwant gh's own bytes alone\n%q", size, out, own)
		}
		wantREST := map[string]int{"pulls/*": 1, "commits/*/check-runs": 1}
		if !maps.Equal(got.rest, wantREST) || got.graphql != 1 || got.other != 1 || got.cached != 1 {
			t.Errorf("reads of %d bytes: counted REST %v, GraphQL %d, other hosts %d, cached %d; want REST %v, GraphQL 1, other hosts 1, cached 1",
				size, got.rest, got.graphql, got.other, got.cached, wantREST)
		}
	}
}

// ghOddQueries are requests whose query holds a space, a quote and non-ASCII text, which gh's
// request line holds as given (url.URL.String copies a query as it is), and the REST path each is
// counted under.
var ghOddQueries = map[string]string{
	"https://api.github.com/search/issues?q=label:\"bug\"":                          "/search/issues",
	"https://api.github.com/repos/acme/widgets/issues?labels=good first issue":      "issues",
	"https://api.github.com/repos/acme/widgets/labels?q=café":                       "labels",
	"\x1b[34mhttps://api.github.com/repos/acme/widgets/pulls?head=a b \"c\"\x1b[0m": "pulls",
}

// ghOddRequests is each of ghOddQueries as gh's three request lines, in a fixed order, and the
// REST paths they count.
func ghOddRequests() (string, map[string]int) {
	var b strings.Builder
	counted := map[string]int{}
	for _, url := range slices.Sorted(maps.Keys(ghOddQueries)) {
		b.WriteString(ghDebugAtLine + "* Request to " + url + "\n* Request took 90ms\n")
		counted[ghOddQueries[url]]++
	}
	return b.String(), counted
}

// Lines of gh's own standard error that hold a request line's text where no request line can be
// pass on, and count nothing: a `to` no `at` came before, a `took` while no request is open, an
// `at` without its time's monotonic reading, and, once an `at` is taken with its `to` to come and
// once a request is open, a `to` and a `took` that do not start their line. Requests whose query
// holds a space, a quote or non-ASCII text are taken out and counted.
func TestGhDebugFilterPassesGhsOwnLinesThatOnlyHoldRequestText(t *testing.T) {
	t.Parallel()
	ownBefore := "* Request to https://api.github.com/x\n" +
		"* Request took 312.5ms\n" +
		"* Request at 2026-11-29 21:20:21.669212072 +0000 UTC\n"
	midTo := "gh: a message that ends * Request to https://api.github.com/x\n"
	midTook := "a log line * Request took 3ms\n"
	odd, oddCounted := ghOddRequests()
	stream := ownBefore +
		ghDebugAtLine + midTo + // an `at` taken, its `to` to come
		"* Request to https://api.github.com/repos/acme/widgets/pulls/1\n" + midTook + // a request open
		"* Request took 90ms\n" + odd
	want := ownBefore + midTo + midTook
	wantREST := maps.Clone(oddCounted)
	wantREST["pulls/*"]++
	for _, size := range []int{1, 7, len(stream)} {
		out, got := ghFiltered(stream, size)
		if out != want {
			t.Errorf("reads of %d bytes: the caller read\n%q\nwant gh's own lines\n%q", size, out, want)
		}
		if !maps.Equal(got.rest, wantREST) || got.graphql != 0 || got.other != 0 || got.cached != 0 {
			t.Errorf("reads of %d bytes: counted REST %v, GraphQL %d, other hosts %d, cached %d; want REST %v alone", size, got.rest, got.graphql, got.other, got.cached, wantREST)
		}
	}
}

// An `at` line glued onto gh's own partial line leaves that line gh's: where the line is `error
// connecting to <host>`, written in two pieces about a request's lines, and a git line GH_DEBUG
// adds, it is read whole, and the git line and the `lookup` line GH_DEBUG adds after it are taken
// out.
func TestGhDebugFilterReadsGhsOwnLineWholeAcrossARequestsLines(t *testing.T) {
	t.Parallel()
	request := "* Request to https://api.github.com/graphql\n* Request took 40ms\n"
	for _, stream := range []string{
		"error conn" + ghDebugAtLine + request + "ecting to h\n" + "lookup h on 10.0.0.10:53: no such host\n",
		"error conn" + ghDebugAtLine + request + "[git status]\n" + "ecting to h\n" + "lookup h on 10.0.0.10:53: no such host\n",
	} {
		for _, size := range []int{1, 7, len(stream)} {
			out, got := ghFiltered(stream, size)
			if out != "error connecting to h\n" {
				t.Errorf("%q in reads of %d bytes: the caller read %q, want gh's own line alone", stream, size, out)
			}
			if got.graphql != 1 {
				t.Errorf("%q in reads of %d bytes: counted GraphQL %d, want 1", stream, size, got.graphql)
			}
		}
	}
}

// Bytes of gh's own that a line's rules never read, a partial line's and those an `at` line is
// glued after, end an error line's run as a line of gh's own does: the error line is gh's, and a
// `took` line under a millisecond after them is a cache answer. While gh's own line is open with a
// request's lines after it, a `* ` line starting its own line is the failed round trip's error
// line, held and taken out with its `took` line, which then counts no cache answer.
func TestGhDebugFilterReadsAnErrorLineByTheBytesAroundIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, stream, out string
		rest              map[string]int
		cached            int
	}{
		{
			name: "an error line, then a partial line an `at` line is glued after",
			stream: ghDebugAtLine + "* Request to https://api.github.com/graphql\n" + "* err\n" + "progress" + ghDebugAtLine +
				"* Request to https://api.github.com/repos/acme/widgets/pulls/1\n" + "* Request took 500µs\n",
			out: "* err\nprogress", rest: map[string]int{"pulls/*": 1}, cached: 1,
		},
		{
			name: "gh's own line open, then a request whose round trip failed",
			stream: "abc" + ghDebugAtLine + "* Request to https://api.github.com/graphql\n" +
				"* \x1b[31munexpected EOF\x1b[0m\n" + "* Request took 500µs\n" + "def\n",
			out: "abcdef\n", cached: 0,
		},
	} {
		for _, size := range []int{1, 7, len(tc.stream)} {
			out, got := ghFiltered(tc.stream, size)
			if out != tc.out || !maps.Equal(got.rest, tc.rest) || got.graphql != 1 || got.cached != tc.cached {
				t.Errorf("%s, in reads of %d bytes: the caller read %q, and REST %v, GraphQL %d, cached %d were counted; want %q, REST %v, GraphQL 1, cached %d",
					tc.name, size, out, got.rest, got.graphql, got.cached, tc.out, tc.rest, tc.cached)
			}
		}
	}
}

// ghVerboseStream is what `gh api --verbose` prints on standard output for three requests: one
// answered by GitHub, whose body holds request text in a line of its own, inside a line, and an
// `at` line glued after text with a `to` line after it; one gh's cache answered; and one whose
// round trip failed in under a millisecond; then ghOddRequests.
var ghVerboseStream = ghDebugAtLine +
	"* Request to https://api.github.com/repos/acme/widgets/pulls/1\n" +
	"> GET /repos/acme/widgets/pulls/1 HTTP/1.1\n> Accept: */*\n\n" +
	"< HTTP/2.0 200 OK\n< Content-Type: application/json\n\n" +
	"{\"body\": \"see * Request to https://api.github.com/y\"}\n" +
	"* Request to https://api.github.com/z\n" +
	"quoted: " + ghDebugAtLine +
	"* Request to https://api.github.com/w\n" +
	"* Request took 120ms\n" +
	ghDebugAtLine +
	"* Request to https://api.github.com/repos/acme/widgets/pulls/2\n" +
	"> GET /repos/acme/widgets/pulls/2 HTTP/1.1\n\n" +
	"< HTTP/2.0 200 OK\n\n" +
	"* Request took 850µs\n" +
	ghDebugAtLine +
	"* Request to https://api.github.com/graphql\n" +
	"> POST /graphql HTTP/1.1\n\n" +
	"* proxyconnect tcp: dial tcp 127.0.0.1:1: connect: connection refused\n" +
	"* Request took 553.56µs\n" +
	func() string { odd, _ := ghOddRequests(); return odd }()

// The counter of `gh api --verbose`'s standard output passes every byte on, however the reads cut
// it, and counts the requests httpretty's lines name there: never request text in the response's
// body, and a request whose round trip failed as no cache answer, whatever its time, by the rule
// the filter keeps.
func TestGhRequestCounterPassesAVerboseCallsOutputWholeAndCountsItsRequests(t *testing.T) {
	t.Parallel()
	for _, size := range []int{1, 7, len(ghVerboseStream)} {
		var out bytes.Buffer
		record := &ghCallRecord{}
		counter := &ghRequestCounter{ghPasser: ghPasser{out: &out}, state: ghRequestState{record: record}}
		for chunk := range slices.Chunk([]byte(ghVerboseStream), size) {
			counter.feed(chunk)
		}
		counter.finish()
		if out.String() != ghVerboseStream {
			t.Errorf("reads of %d bytes: the caller read\n%q\nwant every byte\n%q", size, out.String(), ghVerboseStream)
		}
		got := record.gh
		_, want := ghOddRequests()
		want["pulls/*"] += 2
		if !maps.Equal(got.rest, want) || got.graphql != 1 || got.other != 0 || got.cached != 1 {
			t.Errorf("reads of %d bytes: counted REST %v, GraphQL %d, other hosts %d, cached %d; want REST %v, GraphQL 1, other hosts 0, cached 1",
				size, got.rest, got.graphql, got.other, got.cached, want)
		}
	}
}

// A REST request is counted by its path after the repository, up to four segments, each segment
// that holds a digit (an id, a number, a commit) written *, and a request outside a repository by
// its first two segments after a slash.
func TestGhRESTKeyNamesThePathAfterTheRepository(t *testing.T) {
	t.Parallel()
	for path, want := range map[string]string{
		"/repos/acme/widgets":                                 "repo",
		"/repos/acme/widgets/pulls":                           "pulls",
		"/repos/acme/widgets/pulls/12/files":                  "pulls/*/files",
		"/repos/acme/widgets/actions/runs/123/jobs":           "actions/runs/*/jobs",
		"/repos/acme/widgets/actions/runs/123/attempts/2/log": "actions/runs/*/attempts",
		"/repos/acme/widgets/commits/main/check-runs":         "commits/main/check-runs",
		"/search/issues":                                      "/search/issues",
		"/rate_limit":                                         "/rate_limit",
		"/repositories/123456/pulls":                          "/repositories/*",
	} {
		if got := ghRESTKey(path); got != want {
			t.Errorf("ghRESTKey(%q) = %q, want %q", path, got, want)
		}
	}
}

// A failed round trip's error line is held through the request lines of other requests in flight,
// which httpretty writes between it and its `took` line, and is taken out at the next `took`
// line, a request that failed being no cache answer whatever its time. gh's own line after it is
// passed on, and a request that took under a millisecond with no error line open is a cache
// answer.
func TestGhDebugFilterHoldsAnErrorLineThroughAnotherRequestsLines(t *testing.T) {
	t.Parallel()
	stream := strings.Join([]string{
		ghDebugAtLine, "* Request to https://api.github.com/repos/acme/widgets/issues/2\n",
		ghDebugAtLine, "* Request to https://api.github.com/graphql\n",
		"* \x1b[31mdial tcp 140.82.112.6:443: connect: connection refused\x1b[0m\n",
		ghDebugAtLine, "* Request to https://api.github.com/repos/acme/widgets/labels\n",
		"* Request took 400µs\n",
		"gh: a line of its own\n",
		"* Request took 300ms\n",
		"* Request took 200µs\n",
	}, "")
	for _, size := range []int{1, 5, len(stream)} {
		out, got := ghFiltered(stream, size)
		if out != "gh: a line of its own\n" {
			t.Errorf("reads of %d bytes: the caller read %q, want gh's own line alone", size, out)
		}
		if want := map[string]int{"issues/*": 1, "labels": 1}; !maps.Equal(got.rest, want) || got.graphql != 1 || got.cached != 1 {
			t.Errorf("reads of %d bytes: counted REST %v, GraphQL %d, cached %d; want REST %v, GraphQL 1, and cached 1, the 200µs one", size, got.rest, got.graphql, got.cached, want)
		}
	}
}

// Where two `* ` lines come while a request is open, the first is gh's own and passed on, the
// second is the failed round trip's error line, and the `took` line after them closes a request
// that failed, no cache answer however short its time.
func TestGhDebugFilterCountsAFailureAfterTwoErrorLinesAsNoCacheAnswer(t *testing.T) {
	t.Parallel()
	stream := ghDebugAtLine + "* Request to https://api.github.com/graphql\n" +
		"* gh's own\n" + "* \x1b[31munexpected EOF\x1b[0m\n" + "* Request took 500µs\n"
	for _, size := range []int{1, 5, len(stream)} {
		out, got := ghFiltered(stream, size)
		if out != "* gh's own\n" || got.graphql != 1 || got.cached != 0 {
			t.Errorf("reads of %d bytes: the caller read %q and GraphQL %d, cached %d were counted; want %q, GraphQL 1, cached 0", size, out, got.graphql, got.cached, "* gh's own\n")
		}
	}
}
