package daemon

import (
	"encoding/json"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/fleetalert"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// Loading the writer suppresses only the open lines of its own project.
func TestLoadFleetAlertsReadsTheOpenLinesOfItsOwnProject(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := testpg.CloneStore(t, "legion_daemon_fleet_alerts")
	own := store.FleetAlertLine{Project: "ACME", Case: fleetalert.ControllerUnreachable.Word, Claim: "claim-1"}
	other := store.FleetAlertLine{Project: "OTHER", Case: fleetalert.NoLiveSession.Word}
	for _, line := range []store.FleetAlertLine{own, other} {
		if err := st.PutFleetAlertLine(ctx, line); err != nil {
			t.Fatalf("put open line %+v: %v", line, err)
		}
	}

	var logged testlog.Buffer
	log := slog.New(slog.NewJSONHandler(&logged, redact.HandlerOptions(nil)))
	alerts, err := loadFleetAlerts(ctx, log, st, "ACME")
	if err != nil {
		t.Fatal(err)
	}
	if alerts.Open(fleetalert.ControllerUnreachable, "claim-1") {
		t.Error("opening ACME's stored case wrote a second line")
	}
	boot, count := fleetAlertLog(t, logged.String())
	if count != 0 {
		t.Errorf("alert lines after opening ACME's stored case = %d, want 0", count)
	}
	wantFleetAlertBootLog(t, boot, "ACME")
	if !alerts.Open(fleetalert.NoLiveSession, "") {
		t.Fatal("opening a case stored only for OTHER wrote no line for ACME")
	}
	alerts.Wait()
	lines, err := st.FleetAlertLines(ctx, "ACME")
	if err != nil {
		t.Fatal(err)
	}
	want := []store.FleetAlertLine{own, {Project: "ACME", Case: fleetalert.NoLiveSession.Word}}
	if !slices.Equal(lines, want) {
		t.Fatalf("ACME's open lines = %+v, want %+v", lines, want)
	}
}

// A case that stays open through a daemon restart writes no second line.
func TestADaemonThatBootsAgainWritesNoSecondLineOfACaseStillOpen(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	o := fakeRuntime(fake.NewRuntime(), &built{})
	var writers []*fleetalert.Writer
	o.fleetAlerts = func(w *fleetalert.Writer) { writers = append(writers, w) }

	var firstLog testlog.Buffer
	d := startDaemonLogging(t, cfg, o, slog.New(slog.NewJSONHandler(&firstLog, redact.HandlerOptions(nil))))
	if len(writers) != 1 || writers[0] == nil {
		t.Fatalf("writers after the first boot = %v, want one non-nil writer", writers)
	}
	const token = "claim-1"
	if !writers[0].Open(fleetalert.ClaimRelaunchRefused, token) {
		t.Fatal("opening a new case on the first boot wrote no line")
	}
	_, count := fleetAlertLog(t, firstLog.String())
	if count != 1 {
		t.Errorf("alert lines on the first boot = %d, want 1", count)
	}
	d.stop()
	rebindHeldPorts(t, &cfg)

	// The restart boots over a fresh runtime, as a restarted daemon's process starts with none.
	restarted := fakeRuntime(fake.NewRuntime(), &built{})
	restarted.fleetAlerts = o.fleetAlerts
	var secondLog testlog.Buffer
	startDaemonLogging(t, cfg, restarted, slog.New(slog.NewJSONHandler(&secondLog, redact.HandlerOptions(nil))))
	if len(writers) != 2 || writers[1] == nil {
		t.Fatalf("writers after both boots = %v, want one non-nil writer per boot", writers)
	}
	if writers[1].Open(fleetalert.ClaimRelaunchRefused, token) {
		t.Error("opening the same case and claim after a restart wrote a second line")
	}
	boot, count := fleetAlertLog(t, secondLog.String())
	if count != 0 {
		t.Errorf("alert lines on the second boot = %d, want 0", count)
	}
	wantFleetAlertBootLog(t, boot, cfg.Project)
}

// fleetAlertBootEntry is the writer's boot entry, `fleet alert: lines open at boot`.
type fleetAlertBootEntry struct {
	Project string `json:"project"`
	Open    int    `json:"open"`
}

// fleetAlertLog reads the boot summaries and counts the alert lines in the JSON log.
func fleetAlertLog(t *testing.T, log string) ([]fleetAlertBootEntry, int) {
	t.Helper()
	var boot []fleetAlertBootEntry
	count := 0
	for line := range strings.Lines(log) {
		var entry struct {
			Msg string `json:"msg"`
			fleetAlertBootEntry
		}
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("decode log line %q: %v", line, err)
		}
		switch {
		case entry.Msg == "fleet alert: lines open at boot":
			boot = append(boot, entry.fleetAlertBootEntry)
		case strings.HasPrefix(entry.Msg, fleetalert.Prefix):
			count++
		}
	}
	return boot, count
}

// wantFleetAlertBootLog fails the test unless boot is the one boot entry of project with one open
// line.
func wantFleetAlertBootLog(t *testing.T, boot []fleetAlertBootEntry, project string) {
	t.Helper()
	want := fleetAlertBootEntry{Project: project, Open: 1}
	if len(boot) != 1 || boot[0] != want {
		t.Fatalf("fleet alert boot log entries = %+v, want one entry %+v", boot, want)
	}
}
