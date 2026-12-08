package daemon

import (
	"log/slog"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/fleetalert"
	"github.com/cybermonklabs/legion/packages/daemon/internal/redact"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testlog"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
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
	logs := logged.String()
	if count := len(loggedMessages(t, logs, fleetalert.Prefix)); count != 0 {
		t.Errorf("alert lines after opening ACME's stored case = %d, want 0", count)
	}
	wantFleetAlertBootLog(t, logs, "ACME")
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
	if count := len(loggedMessages(t, firstLog.String(), fleetalert.Prefix)); count != 1 {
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
	logs := secondLog.String()
	if count := len(loggedMessages(t, logs, fleetalert.Prefix)); count != 0 {
		t.Errorf("alert lines on the second boot = %d, want 0", count)
	}
	wantFleetAlertBootLog(t, logs, cfg.Project)
}

// wantFleetAlertBootLog requires one boot entry for project with one open line.
func wantFleetAlertBootLog(t *testing.T, logs, project string) {
	t.Helper()
	boot := loggedMessages(t, logs, "fleet alert: lines open at boot")
	if len(boot) != 1 || boot[0]["project"] != project || boot[0]["open"] != float64(1) {
		t.Fatalf("fleet alert boot log entries = %+v, want one entry with project %q and open 1", boot, project)
	}
}
