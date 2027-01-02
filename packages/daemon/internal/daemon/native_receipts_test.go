package daemon

import (
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/githubreceipts"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

//nolint:paralleltest // production owns the process-wide GitHub REST transport.
func TestNativeReceiptDaemonLifecycle(t *testing.T) {
	t.Cleanup(func() { githubrest.SetTransport(nil) })
	fixture := filepath.Join("..", "..", "..", "envoy", "githubreceipts", "testdata", "native")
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
	var logs testlog.Buffer
	if !runOrSkip(t, "boot_and_stop", "no daemon ran whose receipts this test reads", func(t *testing.T) {
		github := rateStandInFor(t, map[string][]rateInstallation{
			"1": {{id: "77", owner: "acme", repository: "acme/widgets", coreAhead: time.Hour}},
			"2": {{id: "87", owner: "acme", repository: "acme/widgets", coreAhead: time.Hour}},
		})
		cfg := workflowConfig(t, workflowNATS(t))
		cfg.Revision = manifest.Revision
		cfg.GitHubApps = config.GitHubApps{
			Implement: config.GitHubApp{AppID: "1", PrivateKey: github.key},
			Review:    config.GitHubApp{AppID: "2", PrivateKey: github.key},
		}
		live := runningRoot(cfg.Project+"-1", phase.Held)
		live.Hold = &record.Hold{From: phase.Admitted, Reason: record.HoldTaskStopped}
		putPreviousRun(t, cfg, previousRun{issues: []record.Issue{live}})
		if err := bootsOrExitsOn(t, cfg, nil, github.url, 60*time.Second, slog.New(slog.NewJSONHandler(&logs, nil)), quickAppMints()); err != nil {
			t.Fatal(err)
		}
		testwait.Eventually(t, "the daemon's startup installation listing to finish", func() bool {
			return strings.Contains(logs.String(), rateReadingStarts)
		})
	}) {
		t.Fatalf("the subtest boot_and_stop failed; the daemon's log:\n%s", logs.String())
	}
	raw := logs.String()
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
	if opened.Instance == "" || opened.Instance != closed.Instance || opened.Program != "daemon" ||
		opened.Revision != manifest.Revision || closed.Revision != manifest.Revision ||
		closed.Open == nil || *closed.Open != 0 || !closed.At.After(opened.At) {
		t.Fatalf("daemon lifecycle is incomplete: open %+v close %+v\n%s", opened, closed, logs.String())
	}
	manifest.Start, manifest.End, manifest.ApprovedAt = opened.At, closed.At, opened.At.Add(-time.Minute)
	manifest.Membership, manifest.Receipts = "membership.json", []string{"emitted.jsonl"}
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
	write("manifest.json", manifest)
	write("membership.json", membership)
	if err := os.WriteFile(filepath.Join(dir, "emitted.jsonl"), []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	result := githubreceipts.ReadNativeCost(filepath.Join(dir, "manifest.json"))
	if result.Verdict != "PASS" {
		t.Fatalf("daemon's complete stream failed the shared reader: %+v", result)
	}
	var appLists, otherReadingRequests int64
	for _, total := range result.Totals {
		if total.Caller == callerRateReading {
			if total.API == "rest" && total.Credential == "app" {
				appLists += total.Attempts
			} else {
				otherReadingRequests += total.Attempts
			}
		}
		if total.Caller == manifest.Caller {
			t.Fatalf("quiet judged caller acquired another caller's charges: %+v", total)
		}
	}
	if appLists != 2 || otherReadingRequests != 0 {
		t.Fatalf("rate reading receipts: %d App requests and %d others, want one startup list per App and no installation requests", appLists, otherReadingRequests)
	}
}
