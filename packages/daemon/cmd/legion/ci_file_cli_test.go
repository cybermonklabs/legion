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
	if got, err := copyFile("Acme/Widgets"); err != nil || !bytes.Equal(got, body) {
		t.Fatalf("held cached download: %v, %q, %s", err, got, &stderr)
	}
	if calls := counts(); len(calls) != 0 {
		t.Fatalf("a cached download sent requests: %v", calls)
	}
}
