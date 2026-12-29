package main

import (
	"log/slog"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
)

func TestExtensionDiagnosticsReportInstalledAndOfferedVersions(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	var offered, installed string
	if err := database.Pool.QueryRow(t.Context(), `
		select default_version from pg_catalog.pg_available_extensions where name = 'pg_textsearch'
	`).Scan(&offered); err != nil {
		t.Fatalf("read version offered by PostgreSQL: %v", err)
	}
	if err := database.Pool.QueryRow(t.Context(), `
		select extversion from pg_catalog.pg_extension where extname = 'pg_textsearch'
	`).Scan(&installed); err != nil {
		t.Fatalf("read installed pg_textsearch version: %v", err)
	}
	for _, row := range []struct{ name, offered, installed string }{
		{"pg_textsearch", offered, installed},
		{"dispatch-test/unavailable", "none", "none"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var records logtest.Recorder
			logExtensionVersions(t.Context(), database.Pool, slog.New(&records), row.name)
			got := records.Records()
			if len(got) != 1 || got[0].Level != slog.LevelInfo {
				t.Fatalf("expected one INFO diagnostic: %v", got)
			}
			fields := map[string]string{}
			got[0].Attrs(func(a slog.Attr) bool {
				fields[a.Key] = a.Value.String()
				return true
			})
			if fields["offered"] != row.offered || fields["installed"] != row.installed {
				t.Errorf("diagnostic fields = %v, want offered=%q, installed=%q", fields, row.offered, row.installed)
			}
		})
	}
}
