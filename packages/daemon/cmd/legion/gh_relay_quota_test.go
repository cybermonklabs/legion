package main

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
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
		status, used, remaining                    int
	}{
		{name: "actual 82 percent", path: acme, auth: acmeToken, fixture: "101", status: 200, used: 82, remaining: 18},
		{name: "304 served as cached 200", path: acme, auth: acmeToken, isCacheHit: true, status: 200, used: 82, remaining: 18},
		{name: "primary on other installation", path: other, auth: otherToken, fixture: "202", status: 403, used: 100, class: "primary", requestID: refusalID},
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
			wantQuotaReceipt(t, receipts[0], want)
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
		outsideBundle                     bool
		replacedBundle                    bool
	}{
		{name: "caller environment wins even for matching bytes", metadataToken: token, callerToken: true},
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
				// This exact guard read accepts the caller's token; regular gh calls refuse it.
				env["GH_TOKEN"], env["GH_HOST"] = token, "github.com"
				env[leakguard.VisibilityReadVar] = "acme/widgets"
				args = leakguard.VisibilityReadWithHeadersArgs("acme/widgets")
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
			receipts := ghQuotaFixtureLines(t, run)
			if row.host != "" {
				if len(receipts) != 0 {
					t.Fatal("another host produced a GitHub quota receipt")
				}
				return
			}
			if len(receipts) != 1 {
				t.Fatalf("got %d quota receipts, want one unattributed sample", len(receipts))
			}
			wantQuotaReceipt(t, receipts[0], ghQuotaFixtureSample("", 200, 82, 18, reset))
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
	// A failed full-size write alone does not prove a small receipt cannot fit.
	fd, err := sink.SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	var full error
	if err := fd.Control(func(raw uintptr) { _, full = syscall.Write(int(raw), []byte{0}) }); err != nil || full != syscall.EAGAIN {
		t.Fatalf("fixture pipe still takes a byte: control=%v write=%v", err, full)
	}
	now := time.Now()
	record.writeQuota(githubrate.QuotaResponse{QuotaSource: githubrate.QuotaSource{Installation: "101", Resource: "core"},
		At: now, Status: 200, Used: 82, Remaining: 18, Limit: 100, Reset: now.Add(time.Hour)})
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
		if !strings.Contains(text, `"msg":"github_quota_refusal"`) && !strings.Contains(text, `"msg":"legion_gh_quota_response"`) {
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
