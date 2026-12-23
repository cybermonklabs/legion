package main

import (
	"bytes"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestTheCacheTable(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                 string
		method, host, uri    string
		headers              http.Header
		first, second        ghRelayReply
		validator, value     string
		charged, revalidated int
	}{
		{name: "none then 200 with ETag", first: ghRelayOK(), validator: "If-None-Match", value: ghRelayETag, charged: 1, revalidated: 1},
		{name: "none then Last-Modified only", first: ghRelayReply{Headers: http.Header{"Last-Modified": {"Thu, 01 Jan 2026 00:00:00 GMT"}}, Body: ghRelayBody, Conditional: true}, validator: "If-Modified-Since", value: "Thu, 01 Jan 2026 00:00:00 GMT", charged: 1, revalidated: 1},
		{name: "200 with no validator", first: ghRelayReply{Body: ghRelayBody}, charged: 2},
		{name: "Set-Cookie forbids storage", first: ghRelayReply{Headers: http.Header{"Etag": {ghRelayETag}, "Set-Cookie": {"fixture=value"}}, Body: ghRelayBody, Conditional: true}, charged: 2},
		{name: "response no-store", first: ghRelayReply{Headers: http.Header{"Etag": {ghRelayETag}, "Cache-Control": {"private, no-store"}}, Body: ghRelayBody, Conditional: true}, charged: 2},
		{name: "request no-store", headers: http.Header{"Cache-Control": {"no-store"}}, first: ghRelayOK(), charged: 2},
		{name: "Cookie bypasses storage", headers: http.Header{"Cookie": {"fixture=value"}}, first: ghRelayOK(), charged: 2},
		{name: "OTP bypasses storage", headers: http.Header{"X-Github-Otp": {"fixture-otp"}}, first: ghRelayOK(), charged: 2},
		{name: "no Authorization bypasses storage", headers: http.Header{"Authorization": {""}}, first: ghRelayOK(), charged: 2},
		{name: "404 is not stored", first: ghRelayReply{Status: 404, Headers: http.Header{"Etag": {ghRelayETag}}, Body: `{"message":"Not Found"}`}, charged: 2},
		{name: "fresh ETag replaced by changed 200", first: ghRelayOK(), second: ghRelayReply{Headers: http.Header{"Etag": {`"changed"`}}, Body: `{"changed":true}`}, validator: "If-None-Match", value: ghRelayETag, charged: 2},
		{name: "fresh ETag removed by 403", first: ghRelayOK(), second: ghRelayReply{Status: 403, Body: `{"message":"Forbidden"}`}, validator: "If-None-Match", value: ghRelayETag, charged: 2},
		{name: "fresh ETag removed by 404", first: ghRelayOK(), second: ghRelayReply{Status: 404, Body: `{"message":"Not Found"}`}, validator: "If-None-Match", value: ghRelayETag, charged: 2},
		{name: "fresh ETag removed by 500", first: ghRelayOK(), second: ghRelayReply{Status: 500, Body: `{"message":"fixture failure"}`}, validator: "If-None-Match", value: ghRelayETag, charged: 2},
		{name: "rate_limit never stored or charged", uri: "/rate_limit", first: ghRelayOK()},
		{name: "GraphQL GET is never stored or charged", uri: "/graphql", first: ghRelayOK()},
		{name: "POST is charged but never stored", method: "POST", first: ghRelayOK(), charged: 2},
		{name: "another host is passed unchanged", host: "results-receiver.actions.githubusercontent.com", first: ghRelayOK()},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			env, proxy := ghRelayRig(t)
			method, host, uri := row.method, row.host, row.uri
			if method == "" {
				method = "GET"
			}
			if host == "" {
				host = "api.github.com"
			}
			if uri == "" {
				uri = "/repos/acme/widgets/commits/main"
			}
			request := ghRelayRequest{Method: method, Host: host, URI: uri, Headers: row.headers}
			ghRelaySetRequests(t, env, request)
			second := row.second
			if second.Status == 0 && second.Headers == nil && second.Body == "" {
				second = row.first
			}
			proxy.relayReplies(host, method, uri, row.first, second)
			var lines []map[string]any
			for i := range 2 {
				run := ghRelayRun(t, env, "api", "repos/acme/widgets/commits/main")
				want := row.first
				if i == 1 {
					want = second
				}
				wantCode := 0
				if want.Status >= 400 {
					wantCode = 1
				}
				if run.code != wantCode {
					t.Fatalf("response %d: exit %d, want %d: %s", i, run.code, wantCode, run.stderr)
				}
				if run.stdout != want.Body {
					t.Errorf("response %d changed body: got %d bytes, want %d", i, len(run.stdout), len(want.Body))
				}
				lines = append(lines, run.lines(t)...)
			}
			requests := proxy.relayTake()
			if len(requests) != 2 {
				t.Fatalf("upstream saw %d requests, want two", len(requests))
			}
			for _, name := range []string{"If-None-Match", "If-Modified-Since"} {
				want := ""
				if name == row.validator {
					want = row.value
				}
				if got := requests[1].headers.Get(name); got != want {
					t.Errorf("missing intended cache behavior: second request %s=%q, want %q", name, got, want)
				}
			}
			ghRelayWantTotals(t, lines, row.charged, row.revalidated)
			if row.second.Status >= 400 {
				// An error invalidates the old entry; a third read must not reuse its validator.
				proxy.relayReplies(host, method, uri, ghRelayReply{Body: `{}`})
				_ = ghRelayRun(t, env, "api", "repos/acme/widgets/commits/main")
				third := proxy.relayTake()
				if len(third) != 1 || third[0].headers.Get("If-None-Match") != "" {
					t.Errorf("error response left the old validator reusable: %+v", third)
				}
			} else if changed := row.second.Headers.Get("ETag"); changed != "" {
				_ = ghRelayRun(t, env, "api", "repos/acme/widgets/commits/main")
				third := proxy.relayTake()
				if len(third) != 1 || third[0].headers.Get("If-None-Match") != changed {
					t.Errorf("changed 200 did not replace the old validator: %+v", third)
				}
			}
		})
	}
}

func TestTheCacheKeepsNoAnswerOverItsBound(t *testing.T) {
	t.Parallel()
	env, proxy := ghRelayRig(t)
	uri := "/repos/acme/widgets/commits/main"
	reply := ghRelayOK()
	reply.Body = strings.Repeat("x", 8*1024*1024+1)
	proxy.relayReplies("api.github.com", "GET", uri, reply)
	for range 2 {
		run := ghRelayRun(t, env, "api", "repos/acme/widgets/commits/main")
		if run.code != 0 || run.stdout != reply.Body {
			t.Errorf("oversized response was not streamed whole: exit %d, %d bytes", run.code, len(run.stdout))
		}
	}
	requests := proxy.relayTake()
	if len(requests) != 2 || requests[1].headers.Get("If-None-Match") != "" {
		t.Errorf("oversized response was stored: %+v", requests)
	}
	ghRelayRequireSocket(t, env)
}

func TestTheCacheLeavesTheCallersValidatorAndTheStoredAnswerUnchanged(t *testing.T) {
	t.Parallel()
	env, proxy := ghRelayRig(t)
	request := ghRelayRequest{Method: "GET", Host: "api.github.com", URI: "/repos/acme/widgets/commits/main"}
	proxy.relayReplies(request.Host, request.Method, request.URI, ghRelayOK())
	ghRelaySetRequests(t, env, request)
	first := ghRelayRun(t, env, "api", "--include", "repos/acme/widgets/commits/main")
	request.Headers = http.Header{"If-None-Match": {`"callers-validator"`}}
	ghRelaySetRequests(t, env, request)
	proxy.relayReplies(request.Host, request.Method, request.URI, ghRelayReply{Status: 304, Headers: http.Header{"Etag": {`"callers-validator"`}}})
	own := ghRelayRun(t, env, "api", "--include", "repos/acme/widgets/commits/main")
	if own.code != 0 || !strings.Contains(own.stdout, "304 Not Modified") || strings.Contains(own.stdout, ghRelayBody) {
		t.Errorf("caller did not get its own 304 unchanged: exit %d, stdout %q", own.code, own.stdout)
	}
	ghRelayWantTotals(t, own.lines(t), 0, 1)
	request.Headers = nil
	ghRelaySetRequests(t, env, request)
	proxy.relayReplies(request.Host, request.Method, request.URI, ghRelayOK())
	last := ghRelayRun(t, env, "api", "--include", "repos/acme/widgets/commits/main")
	if last.code != 0 || !strings.Contains(last.stdout, ghRelayBody) || !strings.Contains(last.stdout, "X-Fixture-Response: stored-headers") || strings.Contains(last.stdout, "not-the-stored-headers") {
		t.Errorf("relay did not preserve the stored 200 headers/body: first %q, last %q", first.stdout, last.stdout)
	}
	again := ghRelayRun(t, env, "api", "--include", "repos/acme/widgets/commits/main")
	if again.code != 0 || !strings.Contains(again.stdout, ghRelayBody) {
		t.Error("stored answer was lost after its 304")
	}
	requests := proxy.relayTake()
	if len(requests) != 4 {
		t.Fatalf("upstream received %d requests, want four", len(requests))
	}
	if requests[1].headers.Get("If-None-Match") != `"callers-validator"` || requests[2].headers.Get("If-None-Match") != ghRelayETag || requests[3].headers.Get("If-None-Match") != ghRelayETag {
		t.Errorf("caller or 304 response displaced the cached validator: %+v", requests)
	}
}

func TestRelayKeepsOneTokensAnswersFromAnother(t *testing.T) {
	t.Parallel()
	for _, change := range []string{"token", "Accept", "Accept-Encoding", "X-GitHub-Api-Version", "query"} {
		t.Run(change, func(t *testing.T) {
			t.Parallel()
			env, proxy := ghRelayRig(t)
			request := ghRelayRequest{Method: "GET", Host: "api.github.com", URI: "/repos/acme/widgets/commits/main"}
			proxy.relayReplies(request.Host, request.Method, request.URI, ghRelayOK())
			ghRelaySetRequests(t, env, request)
			_ = ghRelayRun(t, env, "api", "repos/acme/widgets/commits/main")
			if change == "token" {
				ghRelayRewriteToken(t, env["GH_CONFIG_DIR"], "fixture-second-token")
			} else if change == "query" {
				request.URI += "?per_page=2"
			} else {
				request.Headers = http.Header{change: {"fixture-different"}}
			}
			second := ghRelayOK()
			second.Body = `{"identity":"second"}`
			proxy.relayReplies(request.Host, request.Method, request.URI, second)
			ghRelaySetRequests(t, env, request)
			run := ghRelayRun(t, env, "api", "repos/acme/widgets/commits/main")
			if run.code != 0 || run.stdout != second.Body {
				t.Errorf("different cache key received another key's answer: exit %d, stdout %q", run.code, run.stdout)
			}
			requests := proxy.relayTake()
			if len(requests) != 2 || requests[1].headers.Get("If-None-Match") != "" {
				t.Errorf("different key reused a validator: %+v", requests)
			}
			ghRelayRequireSocket(t, env)
		})
	}
}

func TestTwoSessionsOfOnePodShareTheCache(t *testing.T) {
	t.Parallel()
	env, proxy := ghRelayRig(t)
	proxy.relayReplies("api.github.com", "GET", "/repos/acme/widgets/commits/main", ghRelayOK())
	for _, session := range []string{"first-session", "second-session"} {
		env["DISPATCH_SESSION_ID"] = session
		run := ghRelayRun(t, env, "api", "repos/acme/widgets/commits/main")
		if run.code != 0 || run.stdout != ghRelayBody {
			t.Errorf("session %s received exit %d, stdout %q", session, run.code, run.stdout)
		}
	}
	requests := proxy.relayTake()
	if len(requests) != 2 || requests[1].headers.Get("If-None-Match") != ghRelayETag {
		t.Errorf("second session did not revalidate the shared cache: %+v", requests)
	}
}

func TestTheCacheHoldsNoToken(t *testing.T) {
	t.Parallel()
	env, proxy := ghRelayRig(t)
	proxy.relayReplies("api.github.com", "GET", "/repos/acme/widgets/commits/main", ghRelayOK())
	_ = ghRelayRun(t, env, "api", "repos/acme/widgets/commits/main")
	var entries int
	err := filepath.WalkDir(filepath.Join(env["XDG_CACHE_HOME"], "legion-gh"), func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !entry.Type().IsRegular() {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if entry.Name() != ".lock" && entry.Name() != ".size" {
			entries++
		}
		if bytes.Contains(data, []byte("ghs_acme_write")) {
			t.Errorf("cache file %s holds the token", entry.Name())
		}
		if bytes.Contains(data, []byte(ghRelayBody)) {
			t.Errorf("cache file %s holds the unsealed answer", entry.Name())
		}
		return nil
	})
	if err != nil || entries == 0 {
		t.Errorf("missing intended sealed cache behavior: entries=%d, error=%v", entries, err)
	}
}

// If this test fails because it is brittle, delete it.
func TestRealGhRevalidatesARepeatedReadAndServesTheStoredAnswer(t *testing.T) {
	t.Parallel()
	candidates, _ := realGHCandidates()
	if len(candidates) == 0 {
		t.Skip("no real gh installed; stand-in cache table still runs")
	}
	env, proxy := ghRelayRig(t)
	env["LEGION_GH_PATH"] = candidates[0]
	proxy.relayReplies("api.github.com", "GET", "/repos/acme/widgets/commits/main", ghRelayOK())
	var first string
	var lines []map[string]any
	for i := range 2 {
		run := ghRelayRun(t, env, "api", "repos/acme/widgets/commits/main")
		if run.code != 0 {
			t.Fatalf("real gh = exit %d: %s", run.code, run.stderr)
		}
		if i == 0 {
			first = run.stdout
		} else if run.stdout != first {
			t.Errorf("revalidated output changed: first %q, second %q", first, run.stdout)
		}
		if run.stdout != ghRelayBody {
			t.Errorf("real gh did not receive the stored answer: %q", run.stdout)
		}
		lines = append(lines, run.lines(t)...)
	}
	requests := proxy.relayTake()
	if len(requests) != 2 || requests[1].headers.Get("If-None-Match") != ghRelayETag {
		t.Errorf("real gh's repeated request was not revalidated: %+v", requests)
	}
	ghRelayWantTotals(t, lines, 1, 1)
}

func ghRelayEntryFiles(t *testing.T, env map[string]string) map[string][]byte {
	t.Helper()
	entries := make(map[string][]byte)
	dir := filepath.Join(env["XDG_CACHE_HOME"], "legion-gh")
	err := filepath.WalkDir(dir, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !entry.Type().IsRegular() || strings.HasPrefix(entry.Name(), ".") {
			return nil
		}
		data, err := os.ReadFile(path)
		if err == nil {
			entries[path] = data
		}
		return err
	})
	if err != nil || len(entries) == 0 {
		t.Fatalf("missing intended cache behavior: no stored entries in %s: %v", dir, err)
	}
	return entries
}

func TestAnEntryChangedOnDiskIsAMissAndIsRemoved(t *testing.T) {
	t.Parallel()
	env, proxy := ghRelayRig(t)
	uri := "/repos/acme/widgets/commits/main"
	proxy.relayReplies("api.github.com", "GET", uri, ghRelayOK())
	first := ghRelayRun(t, env, "api", "repos/acme/widgets/commits/main")
	if first.code != 0 {
		t.Fatalf("first call failed: %s", first.stderr)
	}
	entries := ghRelayEntryFiles(t, env)
	for path, data := range entries {
		if len(data) == 0 {
			t.Fatalf("stored entry %s is empty", path)
		}
		data[len(data)-1] ^= 1
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	_ = proxy.relayTake()
	// No new validator: the corrupt entry must be removed, not overwritten by a new store.
	proxy.relayReplies("api.github.com", "GET", uri, ghRelayReply{Body: `{"fresh":true}`})
	second := ghRelayRun(t, env, "api", "repos/acme/widgets/commits/main")
	if second.code != 0 || second.stdout != `{"fresh":true}` {
		t.Errorf("corrupt entry did not become a nonfatal miss: exit %d, stdout %q", second.code, second.stdout)
	}
	requests := proxy.relayTake()
	if len(requests) != 1 || requests[0].headers.Get("If-None-Match") != "" {
		t.Errorf("corrupt entry supplied a validator: %+v", requests)
	}
	for path := range entries {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("corrupt entry remains: %s: %v", path, err)
		}
	}
}

func TestAnEntryMovedToAnotherKeyIsAMissAndIsRemoved(t *testing.T) {
	t.Parallel()
	for _, variant := range []string{"URL", "content encoding"} {
		for _, validator := range []string{"ETag", "Last-Modified"} {
			t.Run(variant+"/"+validator, func(t *testing.T) {
				t.Parallel()
				cache := ghCacheBoundary(t)
				source := ghCacheBoundaryRequest(t, "/original")
				source.Header.Set("Accept-Encoding", "gzip")
				read := cache.request(source, nil)
				header := http.Header{}
				header.Set(validator, "original-validator")
				_, capture := read.response(&http.Response{StatusCode: http.StatusOK, Header: header,
					ContentLength: int64(len(ghRelayBody)), Body: http.NoBody})
				if capture == nil {
					t.Fatal("eligible source has no capture")
				}
				_, _ = capture.Write([]byte(ghRelayBody))
				capture.store()
				target := ghCacheBoundaryRequest(t, "/original")
				target.Header.Set("Accept-Encoding", "gzip")
				if variant == "URL" {
					target.URL.Path = "/other"
				} else {
					target.Header.Set("Accept-Encoding", "identity")
				}
				path := filepath.Join(cache.dir, ghCacheKey(target))
				if err := os.Rename(filepath.Join(cache.dir, read.name), path); err != nil {
					t.Fatal(err)
				}
				var cacheErrors int
				miss := cache.request(target, func() { cacheErrors++ })
				if miss == nil || miss.entry != nil || cacheErrors == 0 ||
					target.Header.Get("If-None-Match") != "" || target.Header.Get("If-Modified-Since") != "" {
					t.Fatalf("renamed entry supplied another key's validator: headers=%v errors=%d", target.Header, cacheErrors)
				}
				fresh := &http.Response{StatusCode: http.StatusOK, Header: http.Header{},
					Body: io.NopCloser(strings.NewReader("fresh answer"))}
				response, capture := miss.response(fresh)
				body, err := io.ReadAll(response.Body)
				_ = response.Body.Close()
				if response != fresh || capture != nil || err != nil || string(body) != "fresh answer" {
					t.Fatalf("renamed entry changed the caller's answer: body=%q error=%v", body, err)
				}
				if _, err := os.Stat(path); !os.IsNotExist(err) {
					t.Errorf("renamed entry remains: %v", err)
				}
			})
		}
	}
}

func TestUnsafeCacheEntriesDoNotStopStoresOrTrimming(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"non-private", "foreign", "link", "directory"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			cache := ghCacheBoundary(t)
			now := cache.now()
			cache.now = func() time.Time { return now }
			if !ghStateDir(cache.dir, cache.uid) {
				t.Fatal("cache directory")
			}
			path := filepath.Join(cache.dir, strings.Repeat("f", 64))
			outside := filepath.Join(t.TempDir(), "outside")
			const untouched = "not a cache entry"
			if err := os.WriteFile(outside, []byte(untouched), 0o600); err != nil {
				t.Fatal(err)
			}
			switch kind {
			case "link":
				if err := os.Symlink(outside, path); err != nil {
					t.Fatal(err)
				}
			case "directory":
				if err := os.Mkdir(path, 0o700); err != nil {
					t.Fatal(err)
				}
			default:
				if err := os.WriteFile(path, []byte(untouched), 0o600); err != nil {
					t.Fatal(err)
				}
				if kind == "foreign" {
					if os.Geteuid() != 0 {
						t.Skip("changing a file's owner needs root")
					}
					if err := os.Chown(path, cache.uid+1, -1); err != nil {
						t.Fatal(err)
					}
				} else if err := os.Chmod(path, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			unsafe, err := os.Lstat(path)
			if err != nil {
				t.Fatal(err)
			}
			body := strings.Repeat("x", 1024)
			first := ghCacheBoundaryStore(t, cache, "/first", body)
			info, err := os.Stat(first)
			if err != nil {
				t.Fatal(err)
			}
			cache.totalBound = 2 * info.Size()
			ghCacheBoundaryHit(t, cache, "/first", body)
			now = now.Add(time.Minute)
			second := ghCacheBoundaryStore(t, cache, "/second", body)
			now = now.Add(time.Minute)
			third := ghCacheBoundaryStore(t, cache, "/third", body)
			if _, err := os.Stat(first); !os.IsNotExist(err) {
				t.Errorf("unsafe entry prevented least-recently-used eviction: %v", err)
			}
			ghCacheBoundaryHit(t, cache, "/second", body)
			ghCacheBoundaryHit(t, cache, "/third", body)
			now = now.Add(time.Hour)
			ghCacheBoundaryStore(t, cache, "/fresh", body)
			ghCacheBoundaryHit(t, cache, "/fresh", body)
			for _, expired := range []string{second, third} {
				if _, err := os.Stat(expired); !os.IsNotExist(err) {
					t.Errorf("unsafe entry prevented expiry: %v", err)
				}
			}
			if total, known, err := cache.total(); err != nil || !known || total > cache.totalBound {
				t.Errorf("owned entries exceed their total bound: total=%d known=%t error=%v", total, known, err)
			}
			after, err := os.Lstat(path)
			if err != nil || !os.SameFile(unsafe, after) || unsafe.Mode() != after.Mode() || !ghOwnedBy(after, int(unsafe.Sys().(*syscall.Stat_t).Uid)) {
				t.Errorf("store changed an unsafe entry: %v", err)
			}
			if data, err := os.ReadFile(outside); err != nil || string(data) != untouched {
				t.Errorf("store followed an unsafe link: %q, %v", data, err)
			}
			if kind == "non-private" || kind == "foreign" {
				if data, err := os.ReadFile(path); err != nil || string(data) != untouched {
					t.Errorf("store changed an unowned or non-private file: %q, %v", data, err)
				}
			}
		})
	}
}

func TestAnEntryOpensOnlyWithItsOwnToken(t *testing.T) {
	t.Parallel()
	env, proxy := ghRelayRig(t)
	uri := "/repos/acme/widgets/commits/main"
	proxy.relayReplies("api.github.com", "GET", uri, ghRelayOK())
	first := ghRelayRun(t, env, "api", "repos/acme/widgets/commits/main")
	if first.code != 0 {
		t.Fatalf("first call failed: %s", first.stderr)
	}
	firstEntries := ghRelayEntryFiles(t, env)
	ghRelayRewriteToken(t, env["GH_CONFIG_DIR"], "fixture-second-token")
	second := ghRelayOK()
	second.Body = `{"identity":"second"}`
	proxy.relayReplies("api.github.com", "GET", uri, second)
	if run := ghRelayRun(t, env, "api", "repos/acme/widgets/commits/main"); run.code != 0 {
		t.Fatalf("second identity failed: %s", run.stderr)
	}
	var copied []string
	for path := range ghRelayEntryFiles(t, env) {
		if _, old := firstEntries[path]; old {
			continue
		}
		for _, data := range firstEntries {
			if err := os.WriteFile(path, data, 0o600); err != nil {
				t.Fatal(err)
			}
			copied = append(copied, path)
			break
		}
	}
	if len(copied) == 0 {
		t.Fatal("missing intended token-separated cache entries: second identity has no entry of its own")
	}
	_ = proxy.relayTake()
	proxy.relayReplies("api.github.com", "GET", uri, ghRelayReply{Body: `{"fresh":"second"}`})
	run := ghRelayRun(t, env, "api", "repos/acme/widgets/commits/main")
	if run.code != 0 || run.stdout != `{"fresh":"second"}` {
		t.Errorf("second identity opened another token's sealed entry: exit %d, stdout %q", run.code, run.stdout)
	}
	requests := proxy.relayTake()
	if len(requests) != 1 || requests[0].headers.Get("If-None-Match") != "" {
		t.Errorf("wrong-token entry supplied a validator: %+v", requests)
	}
	for path := range firstEntries {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("second identity changed the first identity's entry: %v", err)
		}
	}
	for _, path := range copied {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("wrong-token entry was not removed: %v", err)
		}
	}
}
