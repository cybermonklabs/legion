package githubrate

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

// untaggedLines makes counter log its untagged-path lines (SetUntaggedLog) as JSON into a buffer,
// and answers a reader of the records written since its last read.
func untaggedLines(t *testing.T, counter *Counter) func() []map[string]any {
	t.Helper()
	var out bytes.Buffer
	counter.SetUntaggedLog(slog.New(slog.NewJSONHandler(&out, nil)))
	return func() []map[string]any {
		t.Helper()
		var records []map[string]any
		for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
			if line == "" {
				continue
			}
			var record map[string]any
			if err := json.Unmarshal([]byte(line), &record); err != nil {
				t.Fatalf("an untagged-path line is not JSON: %q: %v", line, err)
			}
			records = append(records, record)
		}
		out.Reset()
		return records
	}
}

// readPullUntagged and listIssuesUntagged are two code paths that call GitHub with no caller
// kind, each a frame the line for its path names.
func readPullUntagged(t *testing.T, client *http.Client, base string) {
	t.Helper()
	call(t, client, base+"/repos/acme/widgets/pulls/1", "Bearer ghs_first", "")
}

func listIssuesUntagged(t *testing.T, client *http.Client, base string) {
	t.Helper()
	call(t, client, base+"/repos/acme/widgets/issues", "Bearer ghs_first", "")
}

// wantUntaggedLine fails t unless record is the line of one untagged path: its message, WARN, the
// request's method and path, the installation it counted under, and a stack naming frame.
func wantUntaggedLine(t *testing.T, record map[string]any, path, installation, frame string) {
	t.Helper()
	if record["msg"] != UntaggedMsg || record["level"] != "WARN" || record["method"] != http.MethodGet ||
		record["path"] != path || record["installation"] != installation {
		t.Fatalf("untagged-path line %v: want msg %q, level WARN, method GET, path %q, installation %q", record, UntaggedMsg, path, installation)
	}
	stack, _ := record["stack"].([]any)
	var frames []string
	for _, entry := range stack {
		text, _ := entry.(string)
		frames = append(frames, text)
	}
	if len(frames) == 0 || !strings.Contains(strings.Join(frames, "\n"), frame) {
		t.Fatalf("untagged-path line names the stack %q; want a frame of %s", frames, frame)
	}
	for _, text := range frames {
		function, _, _ := strings.Cut(text, " ")
		for _, hidden := range []string{"net/http.", "runtime.", "(*Counter).", "countingTransport."} {
			if strings.Contains(function, hidden) || strings.HasSuffix(function, ".RoundTrip") {
				t.Fatalf("untagged-path line's stack holds %q, a frame of the transport and not of the caller: %q", text, frames)
			}
		}
	}
}

// fakePath is the path of the fake GitHub's URL, base: a fake of githubtest.Serve has a path of
// its own, which the request's path, and so an untagged-path line's, starts with.
func fakePath(t *testing.T, base string) string {
	t.Helper()
	parsed, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	return parsed.Path
}

// observingTransport is a transport around another, as a program wraps the Counter's transport
// to watch each request (Dispatch's githubapp client does).
type observingTransport struct{ next http.RoundTripper }

func (o observingTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	return o.next.RoundTrip(request)
}

// readPullThroughAWrapper calls GitHub with no caller kind through a transport that wraps the
// Counter's.
func readPullThroughAWrapper(t *testing.T, client *http.Client, base string) {
	t.Helper()
	call(t, client, base+"/repos/acme/widgets/pulls/3", "Bearer ghs_first", "")
}

// Where the Counter's transport is not the outermost one, the untagged-path line still leaves out
// every transport frame, the wrapper's RoundTrip and net/http's frames above it as well as the
// Counter's own, so its frames start at the code that made the call.
func TestAnUntaggedLineSkipsAWrappingTransport(t *testing.T) {
	reset := time.Now().Add(time.Hour).Truncate(time.Second)
	_, server := newLimitServer(t, byPath(reset))
	counter := NewCounter()
	counter.Register("ghs_first", "101")
	lines := untaggedLines(t, counter)
	client := &http.Client{Transport: observingTransport{next: counter.Transport(server.URL, nil)}}

	readPullThroughAWrapper(t, client, server.URL)
	got := lines()
	if len(got) != 1 {
		t.Fatalf("an untagged call through a wrapping transport logged %d lines, want 1: %v", len(got), got)
	}
	wantUntaggedLine(t, got[0], fakePath(t, server.URL)+"/repos/acme/widgets/pulls/3", "101", "readPullThroughAWrapper")
}

// funcTransport is a RoundTripper made of a function, as Dispatch's REST client builds its
// transports (githubapp's restTransport): the function's own frame, a closure, runs between the
// RoundTrip method and the transport it wraps.
type funcTransport func(*http.Request) (*http.Response, error)

func (f funcTransport) RoundTrip(request *http.Request) (*http.Response, error) { return f(request) }

// Where a closure wraps the Counter's transport, the untagged-path line leaves out the closure's
// frame with the RoundTrip that runs it: every frame inside the outermost RoundTrip runs the call
// and none makes it, so the line's first frame is the function that sent the request.
func TestAnUntaggedLineSkipsAClosureTransport(t *testing.T) {
	reset := time.Now().Add(time.Hour).Truncate(time.Second)
	_, server := newLimitServer(t, byPath(reset))
	counter := NewCounter()
	counter.Register("ghs_first", "101")
	lines := untaggedLines(t, counter)
	counted := counter.Transport(server.URL, nil)
	client := &http.Client{Transport: funcTransport(func(request *http.Request) (*http.Response, error) {
		return counted.RoundTrip(request)
	})}

	readPullThroughAWrapper(t, client, server.URL)
	got := lines()
	if len(got) != 1 {
		t.Fatalf("an untagged call through a closure transport logged %d lines, want 1: %v", len(got), got)
	}
	wantUntaggedLine(t, got[0], fakePath(t, server.URL)+"/repos/acme/widgets/pulls/3", "101", "readPullThroughAWrapper")
	stack, _ := got[0]["stack"].([]any)
	first, _ := stack[0].(string)
	if !strings.HasPrefix(first, "github.com/sjawhar/envoy/githubrate.sendIn ") {
		t.Fatalf("the untagged-path line's first frame is %q, want the function that sent the request (githubrate.sendIn): %q", first, stack)
	}
}

func TestAnUntaggedPathIsLoggedOnceAcrossTransportOutcomes(t *testing.T) {
	reset := time.Now().Add(time.Hour).Truncate(time.Second)
	_, server := newLimitServer(t, byPath(reset))
	counter := NewCounter()
	counter.Register("ghs_first", "101")
	lines := untaggedLines(t, counter)
	broken := errors.New("connection lost")
	attempts := 0
	client := &http.Client{Transport: counter.Transport(server.URL, funcTransport(func(request *http.Request) (*http.Response, error) {
		attempts++
		if attempts == 1 {
			return nil, broken
		}
		return http.DefaultTransport.RoundTrip(request)
	}))}
	const path = "/repos/acme/widgets/pulls/1"
	for i := range 2 {
		request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Authorization", "Bearer ghs_first")
		response, err := client.Do(request)
		if i == 0 {
			if !errors.Is(err, broken) {
				t.Fatalf("first call: %v, want the transport error", err)
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		response.Body.Close()
		if response.StatusCode != http.StatusOK {
			t.Fatalf("second call: status %d, want 200", response.StatusCode)
		}
	}
	got := lines()
	if len(got) != 1 {
		t.Fatalf("one path with two transport outcomes logged %d warnings, want 1: %v", len(got), got)
	}
	wantUntaggedLine(t, got[0], fakePath(t, server.URL)+path, "101", "TestAnUntaggedPathIsLoggedOnceAcrossTransportOutcomes")
}

// A call that carries no caller kind still counts under Other, and the Counter logs one WARN line
// for its code path, naming the request and the frames that made it: the first call of each path
// alone, so a path that calls often logs once, and a tagged call logs nothing. A call the App's
// JWT signs with no caller kind is a path like any other.
func TestAnUntaggedCallLogsItsPathOnce(t *testing.T) {
	reset := time.Now().Add(time.Hour).Truncate(time.Second)
	_, server := newLimitServer(t, byPath(reset))
	counter := NewCounter()
	counter.Register("ghs_first", "101")
	lines := untaggedLines(t, counter)
	client := &http.Client{Transport: counter.Transport(server.URL, nil)}

	// Each round calls from the same lines, so a path the first round logged is the same path in
	// the second, which logs only the two paths the first round did not take.
	for round := range 2 {
		readPullUntagged(t, client, server.URL)
		call(t, client, server.URL+"/repos/acme/widgets/pulls/2", "Bearer ghs_first", "api")
		if round == 1 {
			listIssuesUntagged(t, client, server.URL)
			callIn(t, client, WithApp(context.Background(), "4242"), server.URL+"/app/installations/101/access_tokens", "Bearer app-jwt")
		}
		got := lines()
		if round == 0 {
			if len(got) != 1 {
				t.Fatalf("an untagged call and a tagged call logged %d lines, want 1: %v", len(got), got)
			}
			wantUntaggedLine(t, got[0], fakePath(t, server.URL)+"/repos/acme/widgets/pulls/1", "101", "readPullUntagged")
			continue
		}
		if len(got) != 2 {
			t.Fatalf("the first path again, a second untagged path and an untagged App call logged %d lines, want 2: %v", len(got), got)
		}
		wantUntaggedLine(t, got[0], fakePath(t, server.URL)+"/repos/acme/widgets/issues", "101", "listIssuesUntagged")
		wantUntaggedLine(t, got[1], fakePath(t, server.URL)+"/app/installations/101/access_tokens", "app-4242", "TestAnUntaggedCallLogsItsPathOnce")
	}
	core, _ := counter.Own("101")
	wantCounts(t, "installation 101's own core calls", core, map[string]int{Other: 3, "api": 2})
	wantCounts(t, "the App's calls", counter.AppJWT(), map[string]int{Other: 1})
}

// nestedUntagged calls GitHub with no caller kind through bits frames below itself, each frame
// calling the next from one of two lines as the next bit of path says, so each path below
// 1<<bits is a code path of its own.
func nestedUntagged(t *testing.T, client *http.Client, url string, path, bits int) {
	t.Helper()
	switch {
	case bits == 0:
		call(t, client, url, "Bearer ghs_first", "")
	case path&1 == 0:
		nestedUntagged(t, client, url, path>>1, bits-1)
	default:
		nestedUntagged(t, client, url, path>>1, bits-1)
	}
}

// A Counter holds at most UntaggedPathLimit untagged paths: the call that finds the limit reached
// logs one line that says so, and no later path logs anything, so a caller that makes a new path
// on every call cannot grow the Counter or the log without bound.
func TestUntaggedPathsStopAtTheirLimit(t *testing.T) {
	reset := time.Now().Add(time.Hour).Truncate(time.Second)
	_, server := newLimitServer(t, byPath(reset))
	counter := NewCounter()
	counter.Register("ghs_first", "101")
	lines := untaggedLines(t, counter)
	client := &http.Client{Transport: counter.Transport(server.URL, nil)}
	const bits = 7 // 128 paths, past the limit

	for path := range UntaggedPathLimit {
		nestedUntagged(t, client, server.URL+"/repos/acme/widgets", path, bits)
	}
	if got := lines(); len(got) != UntaggedPathLimit {
		t.Fatalf("%d untagged paths logged %d lines, want one each", UntaggedPathLimit, len(got))
	}
	nestedUntagged(t, client, server.URL+"/repos/acme/widgets", UntaggedPathLimit, bits)
	nestedUntagged(t, client, server.URL+"/repos/acme/widgets", UntaggedPathLimit+1, bits)
	got := lines()
	if len(got) != 1 || got[0]["msg"] != UntaggedLimitMsg || got[0]["level"] != "WARN" {
		t.Fatalf("two paths past the limit logged %v; want one %q line at WARN", got, UntaggedLimitMsg)
	}
	core, _ := counter.Own("101")
	wantCounts(t, "installation 101's own core calls", core, map[string]int{Other: UntaggedPathLimit + 2})
}
