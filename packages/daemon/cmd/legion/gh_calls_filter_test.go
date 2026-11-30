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
// `[` or `lookup` and is no debug line, a partial line a debug line is glued onto (gh's spinner, a
// progress text), and the bytes of a final line with no newline.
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
// trip failed, and one answered within a microsecond, which is gh's on-disk cache. gh's own line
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
func ghFiltered(stream string, size int, keep bool) (string, ghRequests) {
	var out bytes.Buffer
	record := &ghCallRecord{}
	filter := &ghDebugFilter{out: &out, record: record, keep: keep}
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
		out, got := ghFiltered(stream, size, false)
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

// Under keep, the request lines are the caller's own output (`gh api --verbose`): the filter
// passes every byte on, request lines included, however the reads cut the stream, and counts the
// same requests from them.
func TestGhDebugFilterKeepsAVerboseCallsRequestLinesAndCountsThem(t *testing.T) {
	t.Parallel()
	stream, _ := ghDebugStream()
	for _, size := range []int{1, 7, len(stream)} {
		out, got := ghFiltered(stream, size, true)
		if out != stream {
			t.Errorf("reads of %d bytes: the caller read\n%q\nwant every byte\n%q", size, out, stream)
		}
		if want := map[string]int{"pulls/*": 1, "commits/*/check-runs": 1}; !maps.Equal(got.rest, want) || got.graphql != 1 || got.other != 1 {
			t.Errorf("reads of %d bytes: counted REST %v, GraphQL %d, other hosts %d; want REST %v, GraphQL 1, other hosts 1", size, got.rest, got.graphql, got.other, want)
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
		out, got := ghFiltered(stream, size, false)
		if out != "gh: a line of its own\n" {
			t.Errorf("reads of %d bytes: the caller read %q, want gh's own line alone", size, out)
		}
		if want := map[string]int{"issues/*": 1, "labels": 1}; !maps.Equal(got.rest, want) || got.graphql != 1 || got.cached != 1 {
			t.Errorf("reads of %d bytes: counted REST %v, GraphQL %d, cached %d; want REST %v, GraphQL 1, and cached 1, the 200µs one", size, got.rest, got.graphql, got.cached, want)
		}
	}
}
