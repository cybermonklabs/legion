package store

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/store/migrations"
)

func TestFleetAlertLinesAreKeptOpenAcrossARestartUntilDeleted(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	want := []FleetAlertLine{
		{Project: "legion", Case: "controller_unreachable", Claim: "legion-legion-controller"},
		{Project: "legion", Case: "envoy_no_live_session"},
	}
	other := want[0]
	other.Project = "other"
	for _, line := range []FleetAlertLine{want[0], want[1], want[1], other} {
		if err := st.PutFleetAlertLine(ctx, line); err != nil {
			t.Fatalf("put the line %+v: %v", line, err)
		}
	}

	st = reopenStore(t, st)
	if got, err := st.FleetAlertLines(ctx, "legion"); err != nil || !slices.Equal(got, want) {
		t.Fatalf("the open lines of legion after a restart = %+v, %v; want %+v", got, err, want)
	}
	if err := st.DeleteFleetAlertLine(ctx, want[0]); err != nil {
		t.Fatalf("delete the line %+v: %v", want[0], err)
	}
	if err := st.DeleteFleetAlertLine(ctx, want[0]); err != nil {
		t.Fatalf("delete a line no longer open: %v", err)
	}

	st = reopenStore(t, st)
	if got, err := st.FleetAlertLines(ctx, "legion"); err != nil || !slices.Equal(got, want[1:]) {
		t.Fatalf("the open lines of legion after a delete = %+v, %v; want %+v", got, err, want[1:])
	}
	if got, err := st.FleetAlertLines(ctx, "other"); err != nil || !slices.Equal(got, []FleetAlertLine{other}) {
		t.Fatalf("the open lines of other after a delete = %+v, %v; want only %+v", got, err, other)
	}
}

func TestTheFleetAlertLinesMigrationAddsItsTableToADatabaseMainsMigrationsMade(t *testing.T) {
	t.Parallel()
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	const suffix = "_fleet_alert_lines.up.sql"
	var version int
	for _, migration := range all {
		if strings.HasSuffix(migration.Name, suffix) {
			version = migration.Version
			break
		}
	}
	if version == 0 {
		t.Fatalf("no embedded migration ends with %q", suffix)
	}

	ctx := context.Background()
	st := emptyStore(t)
	migrateThrough(t, st, version-1)
	if tableExists(t, st, "public.fleet_alert_lines") {
		t.Fatalf("fleet_alert_lines already exists before migration %d applies", version)
	}

	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("finish migrating the database: %v", err)
	}
	if got, err := st.SchemaVersion(ctx); err != nil || got < version {
		t.Fatalf("schema version after migrating = %d, %v; want at least %d", got, err, version)
	}
	line := FleetAlertLine{Project: "legion", Case: "envoy_no_live_session"}
	if err := st.PutFleetAlertLine(ctx, line); err != nil {
		t.Fatalf("put the line %+v on the migrated database: %v", line, err)
	}
	if got, err := st.FleetAlertLines(ctx, line.Project); err != nil || !slices.Equal(got, []FleetAlertLine{line}) {
		t.Fatalf("the open lines after migrating = %+v, %v; want only %+v", got, err, line)
	}
}
