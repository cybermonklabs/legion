package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// Boot the real production emitter, make an installation request, drain it, then
// run the documented direct-binary reader on those receipts and the shared inputs.
func TestNativeReceiptServerEmissionAndReaderSmoke(t *testing.T) {
	database := storetest.Open(t)
	fixture := filepath.Join("..", "..", "githubrate", "testdata", "native")
	var manifest githubrate.NativeManifest
	var membership githubrate.NativeMembership
	read := func(name string, into any) {
		t.Helper()
		body, err := os.ReadFile(filepath.Join(fixture, name))
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(body, into); err != nil {
			t.Fatal(err)
		}
	}
	read("pass.json", &manifest)
	read("membership.json", &membership)
	reset := time.Now().Add(time.Hour)
	_, base := newRateReadingGitHub(t, reset, reset, rateInstallation{id: 101, owner: "acme", repository: "acme/widgets",
		coreUsed: 1, coreLimit: 5000, graphQLUsed: 1, graphQLLimit: 5000,
		permissions: map[string]string{"metadata": "read", "contents": "read", "pull_requests": "read"}})
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{
		Binary: cmdtest.BuildStamped(t, "envoy-dispatch-native", manifest.Revision), Env: githubAppEnv(t, base),
	})
	process.waitHealthy(t)
	process.call(t, http.MethodGet, "/api/github/rest/repos/acme/widgets/pulls/1", "", http.StatusOK)
	serverReading(t, process, "the initial sampled pass to finish before shutdown", func(map[string]any) bool { return true })
	process.Terminate(t)
	process.WaitExit(t, "draining native receipts")
	var output bytes.Buffer
	var opened, closed githubrate.Receipt
	for _, line := range strings.Split(process.Output.String(), "\n") {
		var receipt githubrate.Receipt
		if json.Unmarshal([]byte(line), &receipt) != nil || receipt.Schema != githubrate.ReceiptSchema {
			continue
		}
		if receipt.Kind == "open" {
			opened = receipt
		}
		if receipt.Kind == "close" {
			closed = receipt
		}
		if err := json.NewEncoder(&output).Encode(receipt); err != nil {
			t.Fatal(err)
		}
	}
	if opened.Instance == "" || opened.Instance != closed.Instance || !closed.At.After(opened.At) {
		t.Fatalf("production stream has no matching lifecycle: open %+v close %+v\n%s", opened, closed, process.Output.String())
	}
	manifest.Start, manifest.End, manifest.ApprovedAt, manifest.Caller = opened.At, closed.At, opened.At.Add(-time.Minute), "api"
	membership.Start, membership.End = opened.At, closed.At
	membership.Participants = []githubrate.NativeParticipant{{ProcessIdentity: opened.ProcessIdentity, Joined: opened.At}}
	dir := t.TempDir()
	write := func(name string, value any) {
		t.Helper()
		body, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), body, 0600); err != nil {
			t.Fatal(err)
		}
	}
	manifest.Membership, manifest.Receipts = "membership.json", []string{"emitted.jsonl"}
	write("manifest.json", manifest)
	write("membership.json", membership)
	if err := os.WriteFile(filepath.Join(dir, "emitted.jsonl"), output.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	binary := cmdtest.BuildCommand(t, cmdtest.Command{Name: "github-native-cost", Dir: "../github-native-cost"})
	path := filepath.Join(dir, "manifest.json")
	body, err := exec.Command(binary, "--manifest", path).Output()
	if err != nil {
		t.Fatalf("reader on real production receipts: %v\n%s", err, body)
	}
	var got githubrate.NativeCostResult
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	want := githubrate.ReadNativeCost(path)
	if got.Verdict != "PASS" || !reflect.DeepEqual(got, want) {
		t.Fatalf("direct-binary result differs or is incomplete: %s; shared %+v", body, want)
	}
	found := false
	for _, total := range got.Totals {
		if total.Caller == "api" && total.Credential == "installation" && total.API == "rest" {
			found = total.Attempts == 1 && total.Lower == 1 && total.Upper != nil && *total.Upper == 1
		}
	}
	if !found {
		t.Fatalf("real API request missing or mixed with another caller: %s", body)
	}
}
