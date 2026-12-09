package main

import (
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// Boot the actual linker-stamped Dispatch on a real database so its production emitter must
// write an open receipt with that revision. One installation REST request supplies an exact
// caller/credential/API total. Wait for the sampled pass, then terminate and drain the process:
// its production shutdown must write the matching close receipt, not a test-made substitute.
// Run the built github-native-cost command on that stream and the shared manifest/membership
// inputs to require PASS and exactly one attempt, including both bounds. cmdtest reuses Go's
// cached linked executables; TestMain also starts these builds in its ordered early-build chain.
func TestNativeReceiptServerEmissionAndReaderSmoke(t *testing.T) {
	t.Parallel()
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
		Binary: cmdtest.BuildStamped(t, "envoy-dispatch-nats-down", natsDownCommit), Env: githubAppEnv(t, base),
	})
	process.waitHealthy(t)
	process.call(t, http.MethodGet, "/api/github/rest/repos/acme/widgets/pulls/1", "", http.StatusOK)
	serverReading(t, process, "the initial sampled pass to finish before shutdown", func(map[string]any) bool { return true })
	process.Terminate(t)
	process.WaitExit(t, "draining native receipts")
	raw := process.Output.String()
	var opened, closed githubrate.Receipt
	for _, line := range strings.Split(raw, "\n") {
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
	}
	if opened.Instance == "" || opened.Instance != closed.Instance || !closed.At.After(opened.At) ||
		opened.Revision != natsDownCommit || closed.Revision != natsDownCommit {
		t.Fatalf("production stream has no matching lifecycle: open %+v close %+v\n%s", opened, closed, process.Output.String())
	}
	manifest.Start, manifest.End, manifest.ApprovedAt, manifest.Caller = opened.At, closed.At, opened.At.Add(-time.Minute), "api"
	manifest.Revision = natsDownCommit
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
	if err := os.WriteFile(filepath.Join(dir, "emitted.jsonl"), []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	binary := cmdtest.BuildCommand(t, nativeReceiptReaderCommand())
	path := filepath.Join(dir, "manifest.json")
	body, err := exec.Command(binary, "--manifest", path).Output()
	if err != nil {
		t.Fatalf("reader on real production receipts: %v\n%s", err, body)
	}
	var got githubrate.NativeCostResult
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	if got.Verdict != "PASS" {
		t.Fatalf("direct-binary result is incomplete: %s", body)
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

// nativeReceiptReaderCommand is shared with the selected smoke's early build so both requests
// join the same cmdtest memo entry.
func nativeReceiptReaderCommand() cmdtest.Command {
	return cmdtest.Command{Name: "github-native-cost", Dir: "../github-native-cost"}
}
