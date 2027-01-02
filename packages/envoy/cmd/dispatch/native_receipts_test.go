package main

import (
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchlog"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/githubreceipts"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
)

func TestNativeReceiptServerEmissionAndReaderSmoke(t *testing.T) {
	t.Parallel()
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
	fake := &serverRateGitHub{reset: time.Now().Add(time.Hour)}
	base := githubtest.Server(t, githubtest.Spec{Handle: fake.serve})
	env := githubAppEnv(t, base)
	env["DISPATCH_TEST_SHUTDOWN_PROBE_TIMEOUT"] = quickShutdownProbe.String()
	stepDone("fixtures, GitHub stand-in and App key")
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{
		Binary: cmdtest.BuildStamped(t, "envoy-dispatch-nats-down", natsDownCommit, serverTag), Env: env,
	})
	stepDone("process start: slot, connection ceiling, stamped build, exec")
	process.waitHealthy(t)
	stepDone("boot to healthy")
	process.awaitLoggedLine(t, logLine(rateInstallationsListed, "installations", "1"))
	process.call(t, http.MethodGet, "/api/github/rest/repos/acme/widgets/pulls/1", "", http.StatusOK)
	stepDone("API request")
	process.awaitLoggedLine(t, logLine(githubrate.Msg, "installation_id", "1", "core_used", "250"))
	stepDone("rate reading from the API request's reply")
	process.Terminate(t)
	process.WaitExit(t, "draining native receipts")
	stepDone("terminate and drain")
	raw := process.Output.String()
	opened, closed := receiptLifecycle(raw)
	if opened.Instance == "" || opened.Instance != closed.Instance || !closed.At.After(opened.At) ||
		opened.Revision != natsDownCommit || closed.Revision != natsDownCommit {
		t.Fatalf("production stream has no matching lifecycle: open %+v close %+v\n%s", opened, closed, process.Output.String())
	}
	manifest.Start, manifest.End, manifest.ApprovedAt, manifest.Caller = opened.At, closed.At, opened.At.Add(-time.Minute), "proxy"
	manifest.Revision = natsDownCommit
	// The GitHub stand-in (serverRateGitHub) answers as installation 1, so the population and the
	// budgets are that installation's; the fixture names installation 101.
	manifest.Installations = []string{"1"}
	for i := range manifest.Budgets {
		manifest.Budgets[i].Installation = "1"
	}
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

func nativeReceiptReaderCommand() cmdtest.Command {
	return cmdtest.Command{Name: "github-native-cost", Dir: "../github-native-cost"}
}

func receiptLifecycle(output string) (opened, closed githubrate.Receipt) {
	for _, line := range dispatchlog.ServerLines(output) {
		var receipt githubrate.Receipt
		if line.Message != githubrate.ReceiptMsg || json.Unmarshal([]byte(line.Raw), &receipt) != nil || receipt.Schema != githubrate.ReceiptSchema {
			continue
		}
		switch receipt.Kind {
		case "open":
			opened = receipt
		case "close":
			closed = receipt
		}
	}
	return opened, closed
}
