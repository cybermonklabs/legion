package main

import (
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestTheServerTimesItsStartupStatements boots a server on a fresh database and reads its /metrics
// once it answers: the statement timer observes the boot from its first statement, so it holds
// exactly one observation of Open's reachability ping under module store and Open, an observation
// of a migration's statement under the migration runner, the display tree build's record
// (texttreefill.RecordBuild), which the boot writes after the migrations, under its own module and
// function, and the read of pg_textsearch's versions under cmd/dispatch, the module the built
// binary's main package is named by.
func TestTheServerTimesItsStartupStatements(t *testing.T) {
	t.Parallel()
	process := startDispatchProcess(t, storetest.Empty(t))
	process.waitHealthy(t)
	scraped := string(process.call(t, http.MethodGet, "/metrics", "", http.StatusOK))

	counts := map[[2]string]int64{}
	for line := range strings.SplitSeq(scraped, "\n") {
		rest, ok := strings.CutPrefix(line, store.StatementDurationMetric+"_count{")
		if !ok {
			continue
		}
		labels, value, ok := strings.Cut(rest, "} ")
		if !ok {
			t.Fatalf("read %q", line)
		}
		var key [2]string
		for pair := range strings.SplitSeq(labels, ",") {
			name, quoted, _ := strings.Cut(pair, "=")
			unquoted, err := strconv.Unquote(quoted)
			if err != nil {
				t.Fatalf("read the labels of %q: %v", line, err)
			}
			switch name {
			case "module":
				key[0] = unquoted
			case "statement":
				key[1] = unquoted
			}
		}
		count, err := strconv.ParseInt(value, 10, 64)
		if err != nil {
			t.Fatalf("read the count of %q: %v", line, err)
		}
		counts[key] = count
	}

	ping := [2]string{"store", "Open/" + store.StatementFingerprint("-- ping")}
	if counts[ping] != 1 {
		t.Errorf("observations of Open's ping = %d, want exactly 1 (all=%v)", counts[ping], counts)
	}
	recordBuild := [2]string{"texttreefill", "RecordBuild/" + store.StatementFingerprint(`insert into text_tree_builds (build_commit, version) values ($1, $2)
		on conflict (build_commit) do update set version = excluded.version, last_started = now()`)}
	if counts[recordBuild] < 1 {
		t.Errorf("no observation of the display tree build's record under texttreefill's RecordBuild (all=%v)", counts)
	}
	extensions := [2]string{"cmd/dispatch", "logExtensionVersions/" + store.StatementFingerprint(`select
		(select default_version from pg_catalog.pg_available_extensions where name = $1),
		(select extversion from pg_catalog.pg_extension where extname = $1)`)}
	if counts[extensions] != 1 {
		t.Errorf("observations of the boot's read of pg_textsearch's versions under cmd/dispatch's logExtensionVersions = %d, want exactly 1 (all=%v)", counts[extensions], counts)
	}
	migrated := false
	for key, count := range counts {
		function, _, _ := strings.Cut(key[1], "/")
		migrated = migrated || key[0] == "internal/pgmigrate" && function == "(Locking).execWatched" && count > 0
	}
	if !migrated {
		t.Errorf("no observation of a migration's statement under the migration runner (all=%v)", counts)
	}
}
