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

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestNativeReceiptDaemonLifecycle(t *testing.T) {
	// Not parallel: production owns the process-wide GitHub REST transport.
	t.Cleanup(func() { githubrest.SetTransport(nil) })
	fixture := filepath.Join("..", "..", "..", "envoy", "githubrate", "testdata", "native")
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
	var logs testlog.Buffer
	var skipped bool
	if !t.Run("boot_and_stop", func(t *testing.T) {
		defer func() { skipped = t.Skipped() }()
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
		// The project's live record names acme/widgets, which the sampled reader's read lease on
		// acme names; held, its task stopped, so no role works it.
		live := runningRoot(cfg.Project+"-1", phase.Held)
		live.Hold = &record.Hold{From: phase.Admitted, Reason: record.HoldTaskStopped}
		putPreviousRun(t, cfg, previousRun{issues: []record.Issue{live}})
		if err := bootsOrExitsOn(t, cfg, nil, github.url, 60*time.Second, slog.New(slog.NewJSONHandler(&logs, nil)), quickAppMints()); err != nil {
			t.Fatal(err)
		}
		testwait.Eventually(t, "the daemon's initial sampled pass to finish", func() bool { return len(rateLines(t, logs.String())) >= 2 })
	}) {
		t.Fatalf("the subtest boot_and_stop failed; the daemon's log:\n%s", logs.String())
	}
	if skipped {
		t.Skip("the subtest boot_and_stop skipped, its reason on its own line, so no daemon ran whose receipts this test reads")
	}
	// The subtest's boot helper has drained and stopped the actual workflow.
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
	write("manifest.json", manifest)
	write("membership.json", membership)
	if err := os.WriteFile(filepath.Join(dir, "emitted.jsonl"), []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	result := githubrate.ReadNativeCost(filepath.Join(dir, "manifest.json"))
	if result.Verdict != "PASS" {
		t.Fatalf("daemon's complete stream failed the shared reader: %+v", result)
	}
	readingRequests := int64(0)
	for _, total := range result.Totals {
		if total.Caller == callerRateReading && total.API == "rest" && total.Credential == "installation" {
			readingRequests += total.Attempts
		}
		if total.Caller == manifest.Caller {
			t.Fatalf("quiet judged caller acquired another caller's charges: %+v", total)
		}
	}
	if readingRequests == 0 {
		t.Fatal("production daemon emitted no receipts for its sampled reader")
	}
}
