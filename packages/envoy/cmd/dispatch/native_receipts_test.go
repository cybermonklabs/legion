package main

import (
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/githubreceipts"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
)

// Boot the actual linker-stamped Dispatch on a real database so its production emitter must
// write an open receipt with that revision. One installation REST request supplies an exact
// caller/credential/API total. Wait for the sampled pass, then terminate and drain the process:
// its production shutdown must write the matching close receipt, not a test-made substitute.
// Run the built github-native-cost command on that stream and the shared manifest/membership
// inputs to require PASS and exactly one attempt, including both bounds.
func TestNativeReceiptServerEmissionAndReaderSmoke(t *testing.T) {
	t.Parallel()
	// stepDone logs how long the step it names took: from the previous call, or from here for the
	// first. The steps run back to back, so their times add up to the test's own, and its events
	// (go test -json, as CI records them) show where that time goes.
	stepStart := time.Now()
	stepDone := func(name string) {
		now := time.Now()
		t.Logf("step %q took %v", name, now.Sub(stepStart).Round(time.Millisecond))
		stepStart = now
	}
	database := storetest.Open(t)
	stepDone("database clone")
	fixture := filepath.Join("..", "..", "githubreceipts", "testdata", "native")
	var manifest githubreceipts.NativeManifest
	var membership githubreceipts.NativeMembership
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
	env := githubAppEnv(t, base)
	// The shutdown tests' probe setting shortens the shutdown's pause between two checks that no
	// pool connection is in use (shutdownProbes), and changes no receipt: main's deferred
	// ReceiptStream().Close() still writes the close receipt.
	env["DISPATCH_TEST_SHUTDOWN_PROBE_TIMEOUT"] = quickShutdownProbe.String()
	stepDone("fixtures, GitHub stand-in and App key")
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{
		Binary: cmdtest.BuildStamped(t, "envoy-dispatch-nats-down", natsDownCommit, serverTag), Env: env,
	})
	stepDone("process start: slot, connection ceiling, stamped build, exec")
	process.waitHealthy(t)
	stepDone("boot to healthy")
	process.call(t, http.MethodGet, "/api/github/rest/repos/acme/widgets/pulls/1", "", http.StatusOK)
	stepDone("API request")
	serverReading(t, process, "the initial sampled pass to finish before shutdown", func(logtest.Line) bool { return true })
	stepDone("sampled pass")
	process.Terminate(t)
	process.WaitExit(t, "draining native receipts")
	stepDone("terminate and drain")
	raw := process.Output.String()
	var opened, closed githubrate.Receipt
	for _, line := range logtest.ServerLines(raw) {
		if line.Message != githubrate.ReceiptMsg {
			continue
		}
		var receipt githubrate.Receipt
		if json.Unmarshal([]byte(line.Raw), &receipt) != nil || receipt.Schema != githubrate.ReceiptSchema {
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
	// The request went through the GitHub proxy, whose calls count under the caller kind proxy
	// (api.GitHubProxyCaller), so the manifest reads that caller's totals.
	manifest.Start, manifest.End, manifest.ApprovedAt, manifest.Caller = opened.At, closed.At, opened.At.Add(-time.Minute), "proxy"
	manifest.Revision = natsDownCommit
	membership.Start, membership.End = opened.At, closed.At
	membership.Participants = []githubreceipts.NativeParticipant{{ProcessIdentity: opened.ProcessIdentity, Joined: opened.At}}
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
	stepDone("parse receipts, write reader inputs")
	binary := cmdtest.BuildCommand(t, nativeReceiptReaderCommand())
	stepDone("reader build wait")
	path := filepath.Join(dir, "manifest.json")
	body, err := exec.Command(binary, "--manifest", path).Output()
	if err != nil {
		t.Fatalf("reader on real production receipts: %v\n%s", err, body)
	}
	var got githubreceipts.NativeCostResult
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	if got.Verdict != "PASS" {
		t.Fatalf("direct-binary result is incomplete: %s", body)
	}
	found := false
	for _, total := range got.Totals {
		if total.Caller == "proxy" && total.Credential == "installation" && total.API == "rest" {
			found = total.Attempts == 1 && total.Lower == 1 && total.Upper != nil && *total.Upper == 1
		}
	}
	if !found {
		t.Fatalf("real API request missing or mixed with another caller: %s", body)
	}
	stepDone("reader run")
}

// nativeReceiptReaderCommand is shared with the selected smoke's early build so both requests
// join the same cmdtest memo entry.
func nativeReceiptReaderCommand() cmdtest.Command {
	return cmdtest.Command{Name: "github-native-cost", Dir: "../github-native-cost"}
}
