package main

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestLegionGhQuotaReceiptsFromChildRelay(t *testing.T) {
	t.Parallel()
	env, proxy := ghRelayRig(t)
	const (
		acmeToken  = "ghs_quota_fixture_acme"
		otherToken = "ghs_quota_fixture_other"
		refusalID  = "ABCD:1234:AB12:4567:CAFEBABE"
		private    = "never serialize this fixture text"
	)
	root := env["LEGION_GH_OWNERS_DIR"]
	writeQuotaFixtureHosts(t, filepath.Join(root, "acme"), "101", acmeToken, acmeToken)
	writeQuotaFixtureHosts(t, filepath.Join(root, "example-org"), "202", otherToken, otherToken)
	reset := time.Now().Add(time.Hour).Unix()
	const acme = "/repos/acme/widgets/commits/main"
	const other = "/repos/example-org/widgets/commits/main"

	for _, row := range []struct {
		name, path, auth, fixture, class, requestID string
		isCacheHit, gzipBody, noBudget              bool
		status, used, remaining                     int
	}{
		{name: "actual 82 percent", path: acme, auth: acmeToken, fixture: "101", status: 200, used: 82, remaining: 18},
		{name: "304 served as cached 200", path: acme, auth: acmeToken, isCacheHit: true, status: 200, used: 82, remaining: 18},
		// The refusal rule: a top-level non-rate message comes first, whatever X-RateLimit-Remaining
		// says, so this 403 is no rate refusal; its receipt still names GitHub's request id.
		{name: "permission 403 with no request remaining on other installation", path: other, auth: otherToken, fixture: "202", status: 403, used: 100, requestID: refusalID},
		{name: "secondary from compressed body alone", path: acme, auth: acmeToken, fixture: "101", status: 403, used: 83, remaining: 17, class: "secondary", gzipBody: true},
		{name: "permission 403 still reports budget, not a refusal", path: acme, auth: acmeToken, fixture: "101", status: 403, used: 84, remaining: 16},
		{name: "429 without budget fields", path: acme, auth: acmeToken, fixture: "101", status: 429, class: "secondary", noBudget: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			header := quotaFixtureHeaders(row.used, row.remaining, reset)
			if row.noBudget {
				header = make(http.Header)
			}
			header.Set("X-Fixture-Private", private)
			header.Set("X-GitHub-Request-Id", private)
			if row.requestID != "" {
				header.Set("X-GitHub-Request-Id", row.requestID)
			}
			reply := ghRelayReply{Status: row.status, Headers: header, Body: ghRelayBody}
			if row.status == 200 {
				header.Set("ETag", ghRelayETag)
				reply.Conditional = true
			} else if row.class == "secondary" {
				reply.Body = `{"message":"You have exceeded a secondary rate limit. ` + private + `"}`
			} else {
				reply.Body = `{"message":"Resource not accessible by integration. ` + private + `"}`
			}
			if row.gzipBody {
				var encoded bytes.Buffer
				writer := gzip.NewWriter(&encoded)
				if _, err := writer.Write([]byte(reply.Body)); err != nil {
					t.Fatal(err)
				}
				if err := writer.Close(); err != nil {
					t.Fatal(err)
				}
				header.Set("Content-Encoding", "gzip")
				reply.Body = encoded.String()
			}
			proxy.relayReplies("api.github.com", "GET", row.path, reply)
			ghRelaySetRequests(t, env, ghRelayRequest{URI: row.path})
			run := ghRelayRun(t, env, "api", "--include", row.path[1:])
			wantExit := 0
			if row.status >= 400 {
				wantExit = 1
			}
			if run.code != wantExit || !strings.Contains(run.stdout, fmt.Sprintf("HTTP/1.1 %d", row.status)) || !strings.HasSuffix(run.stdout, reply.Body) {
				t.Fatalf("relay changed gh's answer: exit=%d stdout=%q stderr=%q", run.code, run.stdout, run.stderr)
			}
			requests := proxy.relayTake()
			if len(requests) != 1 || requests[0].uri != row.path || requests[0].headers.Get("Authorization") != "token "+row.auth {
				t.Fatalf("expected just the planned request with the routed installation credential; got %d requests", len(requests))
			}
			receipts := ghQuotaFixtureLines(t, run)
			if row.isCacheHit {
				if requests[0].headers.Get("If-None-Match") != ghRelayETag || len(receipts) != 0 {
					t.Fatalf("expected upstream 304 and no receipt for its cached 200; got %v", receipts)
				}
				ghRelayWantTotals(t, run.lines(t), 0, 1)
				return
			}
			if strings.Contains(run.log.String(), private) || strings.Contains(run.log.String(), row.auth) || strings.Contains(run.stderr, `"source":"response"`) {
				t.Fatal("quota receipt leaked upstream data or reached caller stderr")
			}
			if len(receipts) != 1 {
				t.Fatalf("got %d quota receipts, want one", len(receipts))
			}
			want := ghQuotaFixtureSample(row.fixture, row.status, row.used, row.remaining, reset)
			if row.noBudget {
				want = map[string]any{"source": "response", "resource": "unknown", "installation": row.fixture, "status": float64(429)}
			}
			if row.class != "" {
				want["msg"], want["class"] = "github_quota_refusal", row.class
			}
			if row.requestID != "" {
				want["request_id"] = row.requestID
			}
			want["caller"], want["method"] = "legion_gh:api", http.MethodGet
			wantQuotaReceipt(t, receipts[0], want)
		})
	}
}

// TestLegionGhQuotaWritesTheRulesNonRateKind: an answer the refusal rule reads as a refusal of no
// rate (a 401, or a 403 of one of GitHub's non-rate messages) makes the relay write one
// github_quota_non_rate_refusal receipt that names the rule's kind, as githubrate's LogRefusal
// writes one for Dispatch, the broker and the airlock, beside any legion_gh_quota_response receipt
// of its budget. An answer with no budget headers writes it too. A rate refusal and a 422 of a
// validation failure write none. The named revert: legion-relay-drops-the-non-rate-kind.
func TestLegionGhQuotaWritesTheRulesNonRateKind(t *testing.T) {
	t.Parallel()
	const (
		token     = "ghs_non_rate_fixture"
		requestID = "ABCD:1234:AB12:4567:FEEDFACE"
		private   = "never serialize this non-rate fixture text"
		path      = "/repos/acme/widgets/commits/main"
	)
	reset := time.Now().Add(time.Hour).Unix()
	for _, row := range []struct {
		name, body, kind, resource string
		status                     int
		graphQL, noBudget          bool
	}{
		{name: "permission 403 with its budget", status: 403, body: `{"message":"Resource not accessible by integration. ` + private + `"}`, kind: "permission", resource: "core"},
		{name: "permission 403 with no budget headers", status: 403, body: `{"message":"Must have admin rights to Repository. ` + private + `"}`, kind: "permission", resource: "unknown", noBudget: true},
		{name: "SAML enforcement 403", status: 403, body: `{"message":"Resource protected by organization SAML enforcement. ` + private + `"}`, kind: "saml_enforcement", resource: "core"},
		{name: "401 of a credential GitHub does not take", status: 401, body: `{"message":"Bad credentials. ` + private + `"}`, kind: "unauthorized", resource: "core"},
		{name: "GraphQL permission 403", graphQL: true, status: 403, body: `{"message":"Resource not accessible by integration. ` + private + `"}`, kind: "permission", resource: "graphql"},
		{name: "secondary 403 writes none", status: 403, body: `{"message":"You have exceeded a secondary rate limit. ` + private + `"}`},
		{name: "validation 422 writes none", status: 422, body: `{"message":"Validation Failed. ` + private + `"}`},
	} {
		t.Run(row.name, func(t *testing.T) {
			env, proxy := ghRelayRig(t)
			method, uri, args := "GET", path, []string{"api", "--include", path[1:]}
			if row.graphQL {
				method, uri, args = "POST", "/graphql", []string{"api", "--include", "graphql"}
				writeQuotaFixtureHosts(t, env["GH_CONFIG_DIR"], "101", token, token)
				ghRelaySetRequests(t, env, ghRelayRequest{Method: method, URI: uri, Body: `{"query":"{ viewer { login } }"}`})
			} else {
				writeQuotaFixtureHosts(t, filepath.Join(env["LEGION_GH_OWNERS_DIR"], "acme"), "101", token, token)
				ghRelaySetRequests(t, env, ghRelayRequest{URI: uri})
			}
			header := quotaFixtureHeaders(84, 16, reset)
			if row.graphQL {
				header.Set("X-RateLimit-Resource", "graphql")
			}
			if row.noBudget {
				header = make(http.Header)
			}
			header.Set("Content-Type", "application/json")
			header.Set("X-GitHub-Request-Id", requestID)
			proxy.relayReplies("api.github.com", method, uri, ghRelayReply{Status: row.status, Headers: header, Body: row.body})
			run := ghRelayRun(t, env, args...)
			if run.code != 1 || !strings.Contains(run.stdout, fmt.Sprintf("HTTP/1.1 %d", row.status)) || !strings.HasSuffix(run.stdout, row.body) {
				t.Fatalf("relay changed gh's answer: exit=%d stdout=%q stderr=%q", run.code, run.stdout, run.stderr)
			}
			if requests := proxy.relayTake(); len(requests) != 1 || requests[0].uri != uri {
				t.Fatalf("expected just the planned request; got %d requests", len(requests))
			}
			if strings.Contains(run.log.String(), private) || strings.Contains(run.log.String(), token) {
				t.Fatal("a quota receipt leaked upstream data")
			}
			var nonRate []map[string]any
			for text := range strings.Lines(run.log.String()) {
				if !strings.Contains(text, `"msg":"github_quota_non_rate_refusal"`) {
					continue
				}
				var receipt map[string]any
				if err := json.Unmarshal([]byte(text), &receipt); err != nil {
					t.Fatalf("non-rate receipt is not one JSON line: %v", err)
				}
				nonRate = append(nonRate, receipt)
			}
			if row.kind == "" {
				if len(nonRate) != 0 {
					t.Fatalf("the rule reads no refusal of no rate in this answer, but the relay wrote %v", nonRate)
				}
				return
			}
			if len(nonRate) != 1 {
				t.Fatalf("got %d github_quota_non_rate_refusal receipts, want one of kind %s; log:\n%s", len(nonRate), row.kind, run.log.String())
			}
			wantQuotaReceipt(t, nonRate[0], map[string]any{
				"msg": "github_quota_non_rate_refusal", "source": "response", "installation": "101", "resource": row.resource,
				"status": float64(row.status), "kind": row.kind, "request_id": requestID, "caller": "legion_gh:api", "method": method,
			})
		})
	}
}

func TestLegionGhGraphQLQuotaReceiptsFromChildRelay(t *testing.T) {
	t.Parallel()
	env, proxy := ghRelayRig(t)
	const token = "ghs_graphql_quota_fixture"
	const private = "private data must not reach the quota log"
	const primary = `{"data":null,"errors":[{"type":"RATE_LIMITED","message":"API rate limit exceeded for installation ` + private + `"}]}`
	const secondary = `{"data":null,"errors":[{"message":"You have exceeded a secondary rate limit. ` + private + `"}]}`
	writeQuotaFixtureHosts(t, env["GH_CONFIG_DIR"], "101", token, token)
	ghRelaySetRequests(t, env, ghRelayRequest{Method: "POST", URI: "/graphql", Body: `{"query":"{ viewer { login } }"}`})
	reset := time.Now().Add(time.Hour).Unix()

	for _, row := range []struct {
		name, body, class, coding                string
		status                                   int
		retryAfter, noBudget, truncated, unknown bool
	}{
		{name: "primary typed error", body: primary, class: "primary", noBudget: true},
		{name: "primary typed forbidden", body: primary, class: "primary", status: http.StatusForbidden},
		{name: "typed too many requests", body: primary, class: "primary", status: http.StatusTooManyRequests},
		// The refusal rule: only a non-rate message, not an error type, makes a 403 non-rate, and with
		// no limit in its headers or its body the refusal is unclassified.
		{name: "forbidden typed error with no message", body: `{"errors":[{"type":"FORBIDDEN"}]}`, class: "unclassified", status: http.StatusForbidden},
		// The refusal rule: a body not read whole is a gap, classed by its headers alone; a 403 whose
		// headers name no limit is unclassified.
		{name: "truncated forbidden typed error", body: strings.TrimSuffix(primary, "}"), class: "unclassified", status: http.StatusForbidden, unknown: true},
		{name: "provider secondary wording", body: secondary, class: "secondary"},
		{name: "served despite Retry-After", body: `{"data":{"viewer":{"login":"` + private + `"}}}`, retryAfter: true},
		{name: "nested data and permission text", body: `{"data":{"errors":[{"type":"RATE_LIMITED","message":"You have exceeded a secondary rate limit."}]},"errors":[{"type":"FORBIDDEN","message":"Resource not accessible by integration for repository 'secondary rate limit'.","extensions":{"type":"RATE_LIMITED"}}]}`},
		// The refusal rule: an error with neither type nor message is no GraphQL envelope, so the body
		// is a gap.
		{name: "exact provider field names and type", body: `{"Errors":[{"type":"RATE_LIMITED"}],"errors":[{"Type":"RATE_LIMITED"},{"type":"rate_limited"}],"message":"You have exceeded a secondary rate limit."}`, unknown: true},
		{name: "gzip stays encoded", body: primary, class: "primary", coding: "gzip"},
		{name: "gzip ends during trailer", body: primary, coding: "gzip", truncated: true, unknown: true},
		{name: "unsupported content encoding", body: primary, coding: "br", unknown: true, noBudget: true},
		{name: "JSON ends after an error entry", body: strings.TrimSuffix(primary, "}"), unknown: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			status := row.status
			if status == 0 {
				status = http.StatusOK
			}
			header := quotaFixtureHeaders(86, 14, reset)
			if row.noBudget {
				header = make(http.Header)
			}
			header.Set("X-RateLimit-Resource", "graphql")
			header.Set("Content-Type", "application/json")
			if row.retryAfter {
				header.Set("Retry-After", "7")
			}
			if row.coding != "" {
				header.Set("Content-Encoding", row.coding)
			}
			body := row.body
			if row.coding == "gzip" {
				var encoded bytes.Buffer
				writer := gzip.NewWriter(&encoded)
				if _, err := io.WriteString(writer, body); err != nil {
					t.Fatal(err)
				}
				if err := writer.Close(); err != nil {
					t.Fatal(err)
				}
				body = encoded.String()
				if row.truncated {
					body = body[:len(body)-5]
				}
			}
			proxy.relayReplies("api.github.com", "POST", "/graphql", ghRelayReply{Status: status, Headers: header, Body: body})
			run := ghRelayRun(t, env, "api", "--include", "graphql")
			shown, payload, ok := strings.Cut(run.stdout, "\r\n\r\n")
			wantExit := 0
			if status >= 400 {
				wantExit = 1
			}
			if run.code != wantExit || !ok || !strings.HasPrefix(shown, fmt.Sprintf("HTTP/1.1 %d ", status)) || payload != body ||
				(row.coding != "" && !strings.Contains(shown+"\r\n", "\r\nContent-Encoding: "+row.coding+"\r\n")) {
				t.Fatalf("relay changed the HTTP %d reply: exit=%d headers=%q body bytes=%d want=%d stderr=%q", status, run.code, shown, len(payload), len(body), run.stderr)
			}
			requests := proxy.relayTake()
			if len(requests) != 1 || requests[0].uri != "/graphql" || requests[0].auth != "token "+token {
				t.Fatalf("expected one direct GraphQL call with the routed token; got %d", len(requests))
			}
			if strings.Contains(run.log.String(), private) || strings.Contains(run.log.String(), token) ||
				strings.Contains(run.stderr, private) || strings.Contains(run.stderr, token) || wantExit == 0 && run.stderr != "" {
				t.Fatal("quota inspection leaked upstream data or wrote to caller stderr")
			}
			receipts := ghQuotaFixtureLines(t, run)
			if !row.noBudget || row.class != "" {
				if len(receipts) == 0 || receipts[0]["msg"] == "legion_gh_quota_gap" {
					t.Fatalf("missing GraphQL response receipt: %v", receipts)
				}
				want := ghQuotaFixtureSample("101", status, 86, 14, reset)
				want["resource"] = "graphql"
				want["method"] = http.MethodPost
				if row.noBudget {
					for _, key := range []string{"used", "remaining", "limit", "reset_timestamp_seconds"} {
						delete(want, key)
					}
				}
				if row.class != "" {
					want["msg"], want["class"] = "github_quota_refusal", row.class
				}
				wantQuotaReceipt(t, receipts[0], want)
				receipts = receipts[1:]
			}
			if row.unknown {
				if len(receipts) != 1 {
					t.Fatalf("want one GraphQL inspection gap, got %v", receipts)
				}
				wantQuotaReceipt(t, receipts[0], map[string]any{
					"msg": "legion_gh_quota_gap", "source": "response", "installation": "101",
					"caller": "legion_gh:api", "method": http.MethodPost,
					"resource": "graphql", "status": float64(status), "uninspected": float64(1),
				})
			} else if len(receipts) != 0 {
				t.Errorf("unexpected extra GraphQL receipt: %v", receipts)
			}
		})
	}
}

func TestLegionGhGraphQLQuotaStreamsDataBeforeLateRefusal(t *testing.T) {
	t.Parallel()
	env, proxy := ghRelayRig(t)
	const token = "ghs_graphql_quota_stream_fixture"
	writeQuotaFixtureHosts(t, env["GH_CONFIG_DIR"], "101", token, token)
	prefix := `{"data":{"nodes":[` + strings.Repeat(`{"name":"private streamed data"},`, 64<<10) + `null]}`
	const tail = `,"errors":[{"type":"RATE_LIMITED"}]}`
	release := make(chan struct{})
	resume := sync.OnceFunc(func() { close(release) })
	reset := time.Now().Add(time.Hour).Unix()
	header := quotaFixtureHeaders(99, 1, reset)
	header.Set("X-RateLimit-Resource", "graphql")
	header.Set("Content-Type", "application/json")
	proxy.relayReplies("api.github.com", "POST", "/graphql", ghRelayReply{Headers: header, Prefix: prefix, After: release, Body: tail})
	seen := filepath.Join(t.TempDir(), "prefix")
	ghRelaySetRequests(t, env, ghRelayRequest{Method: "POST", URI: "/graphql", Body: `{"query":"{ viewer { login } }"}`, PrefixFile: seen, PrefixSize: len(prefix)})
	_, wait := ghShim(t, t.TempDir(), "", env, "", "api", "graphql")
	waited := false
	t.Cleanup(func() {
		resume()
		if !waited {
			wait()
		}
	})
	got := testwait.Until(t, "the child reading all initial data while the provider holds back the final errors", func() (string, bool) {
		data, _ := os.ReadFile(seen)
		return string(data), len(data) == len(prefix)
	})
	if got != prefix {
		t.Fatal("caller read changed data before the provider sent its errors")
	}
	resume()
	run := wait()
	waited = true
	if requests := proxy.relayTake(); len(requests) != 1 || requests[0].uri != "/graphql" || requests[0].auth != "token "+token {
		t.Fatalf("expected one direct request with the routed token; got %d", len(requests))
	}
	if run.code != 0 || run.stdout != prefix+tail || run.stderr != "" {
		t.Fatalf("relay changed the streamed reply: exit=%d body bytes=%d stderr=%q", run.code, len(run.stdout), run.stderr)
	}
	if strings.Contains(run.log.String(), "private streamed data") {
		t.Fatal("streamed data reached the quota log")
	}
	receipts := ghQuotaFixtureLines(t, run)
	if len(receipts) != 1 {
		t.Fatalf("got %d quota receipts, want one late GraphQL refusal", len(receipts))
	}
	want := ghQuotaFixtureSample("101", http.StatusOK, 99, 1, reset)
	want["msg"], want["class"], want["resource"] = "github_quota_refusal", "unclassified", "graphql"
	want["method"] = http.MethodPost
	wantQuotaReceipt(t, receipts[0], want)
}

func TestLegionGhQuotaStreamsHTTPRefusalsWithoutReadingAhead(t *testing.T) {
	t.Parallel()
	const token = "ghs_http_quota_stream_fixture"
	const path = "/repos/acme/widgets/pulls/7"
	const prefix = `{"message":"`
	for _, row := range []struct {
		name, tail, class string
		status, remaining int
	}{
		{"permission", `Resource not accessible by integration"}`, "", http.StatusForbidden, 14},
		{"permission quoting a repository name", `Resource not accessible by integration for repository 'secondary rate limit'."}`, "", http.StatusForbidden, 14},
		{"secondary", `You have exceeded a secondary rate limit."}`, "secondary", http.StatusForbidden, 14},
		// The refusal rule's class order: X-RateLimit-Remaining 0 is primary before any wording.
		{"exhausted primary wins over secondary wording", `You have exceeded a secondary rate limit."}`, "primary", http.StatusTooManyRequests, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			env, proxy := ghRelayRig(t)
			writeQuotaFixtureHosts(t, env["GH_CONFIG_DIR"], "101", token, token)
			release := make(chan struct{})
			resume := sync.OnceFunc(func() { close(release) })
			reset := time.Now().Add(time.Hour).Unix()
			headers := quotaFixtureHeaders(100-row.remaining, row.remaining, reset)
			headers.Set("Content-Type", "application/json")
			proxy.relayReplies("api.github.com", "GET", path, ghRelayReply{
				Status: row.status, Headers: headers, Prefix: prefix, After: release, Body: row.tail,
			})
			seen := filepath.Join(t.TempDir(), "prefix")
			ghRelaySetRequests(t, env, ghRelayRequest{URI: path, PrefixFile: seen, PrefixSize: len(prefix)})
			_, wait := ghShim(t, t.TempDir(), "", env, "", "api", "--include", path[1:])
			waited := false
			t.Cleanup(func() {
				resume()
				if !waited {
					wait()
				}
			})
			got := testwait.Until(t, "the child reading the HTTP refusal prefix before the upstream sends its tail", func() (string, bool) {
				data, _ := os.ReadFile(seen)
				return string(data), len(data) == len(prefix)
			})
			if got != prefix {
				t.Fatalf("caller read %q before the upstream continued, want %q", got, prefix)
			}
			resume()
			run := wait()
			waited = true
			if run.code != 1 || !strings.Contains(run.stdout, fmt.Sprintf("HTTP/1.1 %d", row.status)) || !strings.HasSuffix(run.stdout, prefix+row.tail) {
				t.Fatalf("relay changed the streamed HTTP answer: exit=%d stdout=%q stderr=%q", run.code, run.stdout, run.stderr)
			}
			receipts := ghQuotaFixtureLines(t, run)
			if len(receipts) != 1 {
				t.Fatalf("got %d receipts, want one", len(receipts))
			}
			want := ghQuotaFixtureSample("101", row.status, 100-row.remaining, row.remaining, reset)
			if row.class != "" {
				want["msg"], want["class"] = "github_quota_refusal", row.class
			}
			wantQuotaReceipt(t, receipts[0], want)
		})
	}
}

func TestLegionGhQuotaInspectsConcatenatedGzipRefusal(t *testing.T) {
	t.Parallel()
	const token = "ghs_http_quota_gzip_fixture"
	const path = "/repos/acme/widgets/pulls/7"
	const refusal = `You have exceeded a secondary rate limit."}`
	const beyondBound = 96 << 10
	for _, row := range []struct {
		name, tail, class string
		truncated         bool
		padding, level    int
	}{
		{"rate refusal", refusal, "secondary", false, 0, gzip.DefaultCompression},
		{"permission only", `Resource not accessible by integration"}`, "", false, 0, gzip.DefaultCompression},
		// The refusal rule: a body not read whole is a gap, classed by its headers alone; a 403 whose
		// headers name no limit is unclassified.
		{"truncated refusal", refusal, "unclassified", true, 0, gzip.DefaultCompression},
		{"decoded limit before broken trailer", refusal, "unclassified", true, beyondBound, gzip.DefaultCompression},
		{"wire limit before broken trailer", refusal, "unclassified", true, beyondBound, gzip.NoCompression},
	} {
		t.Run(row.name, func(t *testing.T) {
			env, proxy := ghRelayRig(t)
			writeQuotaFixtureHosts(t, env["GH_CONFIG_DIR"], "101", token, token)
			var encoded bytes.Buffer
			for _, member := range []string{`{"message":"`, row.tail + strings.Repeat(" ", row.padding)} {
				gz, err := gzip.NewWriterLevel(&encoded, row.level)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := io.WriteString(gz, member); err != nil {
					t.Fatal(err)
				}
				if err := gz.Close(); err != nil {
					t.Fatal(err)
				}
			}
			reset := time.Now().Add(time.Hour).Unix()
			headers := quotaFixtureHeaders(86, 14, reset)
			headers.Set("Content-Encoding", "gzip")
			headers.Set("Content-Type", "application/json")
			body := encoded.String()
			if row.truncated {
				body = body[:len(body)-5]
			}
			proxy.relayReplies("api.github.com", "GET", path, ghRelayReply{
				Status: http.StatusForbidden, Headers: headers, Body: body,
			})
			ghRelaySetRequests(t, env, ghRelayRequest{URI: path})
			run := ghRelayRun(t, env, "api", "--include", path[1:])
			if run.code != 1 || !strings.HasSuffix(run.stdout, body) {
				t.Fatalf("relay changed the concatenated gzip reply: exit=%d stdout=%q", run.code, run.stdout)
			}
			receipts := ghQuotaFixtureLines(t, run)
			wantCount := 1
			if row.truncated {
				wantCount++
			}
			if len(receipts) != wantCount {
				t.Fatalf("got %d receipts, want %d: %v", len(receipts), wantCount, receipts)
			}
			want := ghQuotaFixtureSample("101", http.StatusForbidden, 86, 14, reset)
			if row.class != "" {
				want["msg"], want["class"] = "github_quota_refusal", row.class
			}
			at := receipts[0]["observed_timestamp_seconds"]
			wantQuotaReceipt(t, receipts[0], want)
			if row.truncated {
				if receipts[1]["observed_timestamp_seconds"] != at {
					t.Error("inspection gap did not retain the response's observation time")
				}
				wantQuotaReceipt(t, receipts[1], map[string]any{
					"msg": "legion_gh_quota_gap", "source": "response", "installation": "101",
					"caller": "legion_gh:api", "method": http.MethodGet,
					"resource": "core", "status": float64(403), "uninspected": float64(1),
				})
			}
		})
	}
}

func TestLegionGhQuotaRejectsUnboundInstallation(t *testing.T) {
	t.Parallel()
	const token = "ghs_quota_fixture_bundle"
	const foreign = "ghp_quota_fixture_caller"
	for _, row := range []struct {
		name, metadataToken, header, host string
		callerToken                       bool
		unusedAirlock, activeAirlock      bool
		outsideBundle                     bool
		replacedBundle                    bool
	}{
		{name: "caller environment wins even for matching bytes", metadataToken: token, callerToken: true},
		{name: "caller token with unused lower-case airlock", metadataToken: token, callerToken: true, unusedAirlock: true},
		{name: "caller token through the airlock", metadataToken: token, callerToken: true, activeAirlock: true},
		{name: "outgoing bearer differs from bundle", metadataToken: token, header: "Bearer " + foreign},
		{name: "bundle token differs from the lease metadata", metadataToken: foreign},
		{name: "no installation metadata"},
		{name: "metadata outside routed bundle", metadataToken: token, outsideBundle: true},
		{name: "caller replaces both bundle paths", metadataToken: token, replacedBundle: true},
		{name: "another upstream host", metadataToken: token, host: "results-receiver.actions.githubusercontent.com"},
	} {
		t.Run(row.name, func(t *testing.T) {
			env, proxy := ghRelayRig(t)
			dir := env["GH_CONFIG_DIR"]
			if row.outsideBundle {
				dir = t.TempDir()
				env["GH_CONFIG_DIR"] = dir
			}
			if row.replacedBundle {
				root := t.TempDir()
				env["LEGION_TEST_SHIM_QUOTA_OTHER_ROOT"] = root
				dir = filepath.Join(root, "acme")
				if err := os.Mkdir(dir, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			writeQuotaFixtureHosts(t, dir, "101", token, row.metadataToken)
			const uri = "/repos/acme/widgets"
			args := []string{"api", "repos/acme/widgets"}
			if row.outsideBundle {
				args = []string{"api", "user"}
			}
			if row.callerToken {
				env["GH_TOKEN"], env["GH_HOST"] = token, "github.com"
				env[leakguard.VisibilityReadVar] = "acme/widgets"
				args = leakguard.VisibilityReadWithHeadersArgs("acme/widgets")
			}
			if row.unusedAirlock || row.activeAirlock {
				airlock := strings.Replace(proxy.url, "://", "://"+cipheraddr.AirlockProxyUser+":placeholder@", 1)
				env["https_proxy"] = airlock
				if row.activeAirlock {
					env["HTTPS_PROXY"], env["https_proxy"] = airlock, proxy.url
				}
			}
			host := row.host
			if host == "" {
				host = "api.github.com"
			}
			request := ghRelayRequest{Host: host, URI: uri}
			if row.header != "" {
				request.Headers = http.Header{"Authorization": {row.header}}
			}
			reset := time.Now().Add(time.Hour).Unix()
			proxy.relayReplies(host, "GET", uri, ghRelayReply{Headers: quotaFixtureHeaders(82, 18, reset), Body: `{"visibility":"private"}`})
			ghRelaySetRequests(t, env, request)
			run := ghRelayRun(t, env, args...)
			requests := proxy.relayTake()
			wantAuth := row.header
			if wantAuth == "" {
				wantAuth = "token " + token
			}
			if run.code != 0 || len(requests) != 1 || requests[0].headers.Get("Authorization") != wantAuth {
				t.Fatalf("control did not send one request with its intended credential: exit=%d requests=%d stderr=%q", run.code, len(requests), run.stderr)
			}
			if row.unusedAirlock || row.activeAirlock {
				connects := proxy.takeConnects()
				if len(connects) != 1 || (connects[0].auth != "") != row.activeAirlock {
					t.Fatalf("control selected the wrong proxy: %+v", connects)
				}
			}
			receipts := ghQuotaFixtureLines(t, run)
			if row.host != "" || row.activeAirlock {
				if len(receipts) != 0 {
					t.Fatalf("request outside the direct quota source produced receipts: %v", receipts)
				}
				return
			}
			if len(receipts) != 1 {
				t.Fatalf("got %d quota receipts, want one unattributed sample", len(receipts))
			}
			want := ghQuotaFixtureSample("", 200, 82, 18, reset)
			if row.callerToken {
				want["caller"] = "legion_gh:guard_read"
			}
			wantQuotaReceipt(t, receipts[0], want)
		})
	}
}

func TestLegionGhQuotaSeparatesBrokerAndDirectProxyUsers(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, user string
		wantDirect bool
	}{
		{name: "decorated broker", user: "agent-secrets+fixture-session+fixture-machine+fixture-run"},
		{name: "ordinary proxy with matching prefix", user: "agent-secrets+ordinary-proxy", wantDirect: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			env, proxy := ghRelayRig(t)
			const path = "/repos/acme/widgets/commits/main"
			const proxyPassword = "fixture-proxy-password"
			routed := filepath.Join(env["LEGION_GH_OWNERS_DIR"], "acme")
			writeQuotaFixtureHosts(t, routed, "101", airlockPlaceholder, airlockPlaceholder)
			env["HTTPS_PROXY"] = strings.Replace(proxy.url, "://", "://"+row.user+":"+proxyPassword+"@", 1)
			reset := time.Now().Add(time.Hour).Unix()
			proxy.relayReplies("api.github.com", http.MethodGet, path, ghRelayReply{
				Headers: quotaFixtureHeaders(82, 18, reset), Body: ghRelayBody,
			})
			ghRelaySetRequests(t, env, ghRelayRequest{URI: path})
			run := ghRelayRun(t, env, "api", "--include", path[1:])
			requests, connects := proxy.relayTake(), proxy.takeConnects()
			if run.code != 0 || !strings.HasSuffix(run.stdout, ghRelayBody) || len(requests) != 1 || len(connects) != 1 {
				t.Fatalf("fixture sent %d upstream requests via %d proxy connections, exit %d, want one successful request through the proxy",
					len(requests), len(connects), run.code)
			}
			wantProxyAuth := "Basic " + base64.StdEncoding.EncodeToString([]byte(row.user+":"+proxyPassword))
			if connects[0].auth != wantProxyAuth || requests[0].uri != path ||
				requests[0].headers.Get("Authorization") != "token "+airlockPlaceholder {
				t.Fatal("fixture did not send the selected proxy username and routed token")
			}
			if requests[0].headers.Get("Proxy-Authorization") != "" ||
				strings.Contains(run.log.String()+run.stdout+run.stderr, proxyPassword) {
				t.Fatal("fixture leaked the proxy credential")
			}
			receipts := ghQuotaFixtureLines(t, run)
			if !row.wantDirect {
				if len(receipts) != 0 {
					t.Fatalf("broker-proxied request produced %d direct quota receipts, want none", len(receipts))
				}
				return
			}
			if len(receipts) != 1 {
				t.Fatalf("direct GitHub request produced %d direct quota receipts, want one", len(receipts))
			}
			wantQuotaReceipt(t, receipts[0], ghQuotaFixtureSample("101", 200, 82, 18, reset))
		})
	}
}

func TestLegionGhQuotaExcludesOverview(t *testing.T) {
	t.Parallel()
	env, proxy := ghRelayRig(t)
	const token = "ghs_quota_fixture_overview"
	writeQuotaFixtureHosts(t, env["GH_CONFIG_DIR"], "101", token, token)
	reset := time.Now().Add(time.Hour).Unix()
	proxy.relayReplies("api.github.com", "GET", "/rate_limit", ghRelayReply{Headers: quotaFixtureHeaders(82, 18, reset), Body: ghRelayBody})
	run := ghRelayRun(t, env, "api", "rate_limit")
	requests := proxy.relayTake()
	if run.code != 0 || run.stdout != ghRelayBody || len(requests) != 1 || requests[0].uri != "/rate_limit" {
		t.Fatalf("expected one answered overview request; got exit %d and %d requests", run.code, len(requests))
	}
	if receipts := ghQuotaFixtureLines(t, run); len(receipts) != 0 {
		t.Fatalf("the free endpoint supplied a quota sample: %v", receipts)
	}
}

func TestLegionGhQuotaDoesNotWriteToTheCallerWithoutAShimPipe(t *testing.T) {
	t.Parallel()
	env, proxy := ghRelayRig(t)
	const token = "ghs_quota_fixture_no_sink"
	writeQuotaFixtureHosts(t, env["GH_CONFIG_DIR"], "101", token, token)
	env["LEGION_TEST_SHIM_UNNAMED"] = "1"
	const path = "/repos/acme/widgets/commits/main"
	reset := time.Now().Add(time.Hour).Unix()
	proxy.relayReplies("api.github.com", "GET", path, ghRelayReply{Headers: quotaFixtureHeaders(82, 18, reset), Body: ghRelayBody})
	run := ghRelayRun(t, env, "api", path[1:])
	requests := proxy.relayTake()
	if run.code != 0 || run.stdout != ghRelayBody || len(requests) != 1 || requests[0].headers.Get("Authorization") != "token "+token {
		t.Fatalf("expected the direct request without telemetry; got exit %d and %d requests", run.code, len(requests))
	}
	if run.stderr != "" || run.log.String() != "" {
		t.Fatal("a command without an eligible shim wrote to the caller or to an unrelated shim")
	}
}

func TestLegionGhQuotaReportsAFullPipe(t *testing.T) {
	t.Parallel()
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer read.Close()
	sink := ghOpenPipe("/proc/self/fd/" + strconv.FormatUint(uint64(write.Fd()), 10))
	_ = write.Close()
	if sink == nil {
		t.Fatal("fixture did not open the same kind of pipe as the worker shim")
	}
	defer sink.Close()
	record := newGhCall(nil, io.Discard)
	record.sinkOnce.Do(func() { record.sink = sink })
	chunk := make([]byte, ghLineMax)
	var filled int
	for ; filled < 4<<20 && record.tryQuotaLine(chunk); filled += len(chunk) {
	}
	if filled == 0 || filled == 4<<20 {
		t.Fatalf("fixture did not fill the pipe after accepting a write: %d bytes", filled)
	}
	fd, err := sink.SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	var full error
	if err := fd.Control(func(raw uintptr) { _, full = syscall.Write(int(raw), []byte{0}) }); err != nil || full != syscall.EAGAIN {
		t.Fatalf("fixture pipe still takes a byte: control=%v write=%v", err, full)
	}
	now := time.Now()
	record.writeObservedQuota("legion_gh:api", http.MethodGet, githubrate.QuotaResponse{QuotaSource: githubrate.QuotaSource{Installation: "101", Resource: "core"},
		At: now, Status: 200, Used: 82, Remaining: 18, Limit: 100, Reset: now.Add(time.Hour)}, true)
	if _, err := io.CopyN(io.Discard, read, int64(filled)); err != nil {
		t.Fatal(err)
	}
	record.reportQuotaGap()
	if err := sink.Close(); err != nil {
		t.Fatal(err)
	}
	log, err := io.ReadAll(read)
	if err != nil {
		t.Fatal(err)
	}
	if want := "{\"msg\":\"legion_gh_quota_gap\",\"source\":\"response\",\"unwritten\":1}\n"; string(log) != want {
		t.Fatalf("gap receipt = %q, want %q", log, want)
	}
}

func writeQuotaFixtureHosts(t *testing.T, dir, installation, token, metadataToken string) {
	t.Helper()
	hosts := ghconfig.Hosts(token)
	if metadataToken != "" {
		hosts = fmt.Sprintf("# legion-installation %s %x\n", installation, sha256.Sum256([]byte(metadataToken))) + hosts
	}
	if err := os.WriteFile(filepath.Join(dir, ghconfig.HostsFile), []byte(hosts), 0o600); err != nil {
		t.Fatal(err)
	}
}

func quotaFixtureHeaders(used, remaining int, reset int64) http.Header {
	header := make(http.Header)
	header.Set("X-RateLimit-Resource", "core")
	header.Set("X-RateLimit-Limit", "100")
	header.Set("X-RateLimit-Used", strconv.Itoa(used))
	header.Set("X-RateLimit-Remaining", strconv.Itoa(remaining))
	header.Set("X-RateLimit-Reset", strconv.FormatInt(reset, 10))
	return header
}

func ghQuotaFixtureLines(t *testing.T, run ghShimRun) []map[string]any {
	t.Helper()
	var receipts []map[string]any
	for text := range strings.Lines(run.log.String()) {
		if !strings.Contains(text, `"msg":"github_quota_refusal"`) && !strings.Contains(text, `"msg":"legion_gh_quota_response"`) &&
			!strings.Contains(text, `"msg":"legion_gh_quota_gap"`) {
			continue
		}
		var receipt map[string]any
		if err := json.Unmarshal([]byte(text), &receipt); err != nil {
			t.Fatalf("quota receipt is not one JSON line: %v", err)
		}
		receipts = append(receipts, receipt)
	}
	return receipts
}

func ghQuotaFixtureSample(installation string, status, used, remaining int, reset int64) map[string]any {
	want := map[string]any{"msg": "legion_gh_quota_response", "source": "response", "resource": "core", "status": float64(status),
		"caller": "legion_gh:api", "method": http.MethodGet,
		"used": float64(used), "remaining": float64(remaining), "limit": float64(100), "reset_timestamp_seconds": float64(reset)}
	if installation != "" {
		want["installation"] = installation
	}
	return want
}

func wantQuotaReceipt(t *testing.T, got, want map[string]any) {
	t.Helper()
	at, ok := got["observed_timestamp_seconds"].(float64)
	if now := time.Now().Unix(); !ok || at > float64(now) || at <= float64(now-120) {
		t.Errorf("receipt has no current upstream observation time: %v", got)
	}
	delete(got, "observed_timestamp_seconds")
	if !reflect.DeepEqual(got, want) {
		t.Errorf("quota receipt = %v, want %v", got, want)
	}
}
