package main

import (
	"log/slog"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
)

func TestDispatchLogsPgTextsearchAtBoot(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)

	var offered, installed string
	if err := database.Pool.QueryRow(t.Context(), `select
		coalesce((select default_version from pg_catalog.pg_available_extensions where name = 'pg_textsearch'), 'none'),
		coalesce((select extversion from pg_catalog.pg_extension where extname = 'pg_textsearch'), 'none')`).Scan(&offered, &installed); err != nil {
		t.Fatalf("read pg_textsearch versions from the test database: %v", err)
	}
	if offered == "none" || installed == "none" {
		t.Fatalf("the migrated test database must offer and install pg_textsearch, got offered=%s installed=%s", offered, installed)
	}
	want := logLine("dispatch: pg_textsearch", "offered", offered, "installed", installed).at("INFO")
	t.Logf("catalogs expect: %s", want)
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{})
	// The listening line marks the end of boot, so a missing extension line fails without waiting for it.
	process.awaitLog(t, process.listeningLine())
	process.waitHealthy(t)
	var lines []logtest.Line
	for _, line := range process.serverLines() {
		if strings.Contains(line.Raw, "pg_textsearch") {
			lines = append(lines, line)
		}
	}
	if len(lines) != 1 || !want.holds(lines[0]) {
		t.Fatalf("want exactly one line naming pg_textsearch, the boot line of %s, got %d:\n%s", want, len(lines), rawLines(lines))
	}
	t.Log(lines[0].Raw)
}

func TestLogExtensionVersionsWhenNotOffered(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)

	// A database clone cannot change the server's extension files. PostgreSQL rejects extension
	// names with a slash, so this name is absent even on a server that offers pg_textsearch.
	var logs logtest.Buffer
	logExtensionVersions(t.Context(), database.Pool, slog.New(slog.NewTextHandler(&logs, nil)), "dispatch-test/unavailable")
	const want = " level=INFO msg=\"dispatch: dispatch-test/unavailable\" offered=none installed=none\n"
	if got := logs.String(); strings.Count(got, "\n") != 1 || !strings.HasSuffix(got, want) {
		t.Fatalf("want one line ending in %q for an extension the server cannot offer, got %q", want, got)
	}
}
