package main

import (
	"bytes"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestCIFileCommandReusesCompleteDownload(t *testing.T) {
	env, proxy := ghRelayRig(t)
	dir := t.TempDir()
	env["TMPDIR"] = t.TempDir()
	env["LEGION_ISSUE"], env["POD_UID"] = "EXAMPLE-1", "fixture-pod"
	const host = "api.github.com"
	const endpoint = "/repos/acme/widgets/actions/artifacts/123/zip"
	const binaryBody = "PK\x03\x04\x00\xffartifact data\x00"
	ghRelaySetRequests(t, env, ghRelayRequest{Method: "GET", Host: host, URI: endpoint})
	proxy.relayReplies(host, "GET", endpoint, ghRelayReply{Headers: http.Header{"Content-Type": {"application/zip"}}, Body: binaryBody})
	baseline := legionCommand(t, dir, env, "gh", "api", endpoint[1:])
	var stderr bytes.Buffer
	baseline.Stderr = &stderr
	body, err := baseline.Output()
	if err != nil || string(body) != binaryBody {
		t.Fatalf("direct download: %v, %q, %s", err, body, &stderr)
	}
	counts := func() map[[3]string]int {
		totals := make(map[[3]string]int)
		for _, request := range proxy.relayTake() {
			totals[[3]string{request.method, request.host, request.uri}]++
		}
		return totals
	}
	main := counts()
	if main[[3]string{"GET", host, endpoint}] != 1 {
		t.Fatalf("control observed %v, want a ZIP download", main)
	}
	copyFile := func(repo string) ([]byte, error) {
		stderr.Reset()
		cmd := legionCommand(t, dir, env, "ci-file", "artifact-zip", repo, "123")
		cmd.Stderr = &stderr
		return cmd.Output()
	}
	holdPath := filepath.Join(env["TMPDIR"], "gh-"+strconv.Itoa(os.Getuid()), "wait-until.d", "acme", "fixture")
	holdBudget := func() {
		if err := os.MkdirAll(filepath.Dir(holdPath), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(holdPath, []byte(fmt.Sprint(time.Now().Add(time.Hour).Unix())), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	holdBudget()
	if got, err := copyFile("acme/widgets"); err == nil || len(got) != 0 || !strings.Contains(stderr.String(), "budget for acme is held") {
		t.Fatalf("held cold download: %v, %q, %s", err, got, &stderr)
	}
	if calls := counts(); len(calls) != 0 {
		t.Fatalf("a held cold download sent requests: %v", calls)
	}
	if err := os.Remove(holdPath); err != nil {
		t.Fatal(err)
	}
	if got, err := copyFile("acme/widgets"); err != nil || !bytes.Equal(got, body) {
		t.Fatalf("ci-file download: %v, %q, %s", err, got, &stderr)
	}
	if calls := counts(); !maps.Equal(calls, main) {
		t.Fatalf("first ci-file download sent %v, direct download sent %v", calls, main)
	}
	holdBudget()
	if got, err := copyFile("acme/widgets"); err != nil || !bytes.Equal(got, body) {
		t.Fatalf("held cached download: %v, %q, %s", err, got, &stderr)
	}
	if calls := counts(); len(calls) != 0 {
		t.Fatalf("a cached download sent requests: %v", calls)
	}
}

func ciFileRealGhFixture(t *testing.T) (map[string]string, *captureProxy) {
	t.Helper()
	candidates, _ := realGHCandidates()
	if len(candidates) == 0 {
		t.Fatal("no stock gh: set LEGION_GH_PATH or put gh on PATH (the Bazel target's gh tool does)")
	}
	env, proxy := ghRelayRig(t)
	env["LEGION_GH_PATH"] = candidates[0]
	env["TMPDIR"], env["POD_UID"] = t.TempDir(), "fixture-pod"
	t.Logf("stock gh: %s", candidates[0])
	return env, proxy
}

func TestCIFileCommandStockGhRetainsAGitHubFailure(t *testing.T) {
	env, proxy := ciFileRealGhFixture(t)
	dir := t.TempDir()
	const endpoint = "/repos/example-org/downloads/actions/jobs/323/logs"
	proxy.relayReplies("api.github.com", "GET", endpoint,
		ghRelayReply{Status: http.StatusNotFound, Body: `{"message":"missing job log"}`},
		ghRelayReply{Body: "a second download would succeed"},
	)
	args := []string{"ci-file", "job-log", "example-org/downloads", "323"}
	if code, body, stderr := legionIn(t, dir, env, "", args...); code != 1 || body != "" || !strings.Contains(stderr, "HTTP 404") {
		t.Fatalf("GitHub failure: exit %d, body %q, diagnostic %q", code, body, stderr)
	}
	if calls := proxy.relayTake(); len(calls) != 1 || calls[0].uri != endpoint {
		t.Fatalf("failed download sent %v, want one GET %s", calls, endpoint)
	}
	if code, body, stderr := legionIn(t, dir, env, "", args...); code != 1 || body != "" || !strings.Contains(stderr, "previous download") || !strings.Contains(stderr, "HTTP 404") {
		t.Errorf("cached failure: exit %d, body %q, diagnostic %q", code, body, stderr)
	}
	if calls := proxy.relayTake(); len(calls) != 0 {
		t.Fatalf("cached failure sent requests: %v", calls)
	}
}
