package main

import (
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheServerTimesItsStartupStatements(t *testing.T) {
	t.Parallel()
	process := startDispatchProcess(t, storetest.Empty(t))
	process.waitHealthy(t)
	scraped := string(process.call(t, http.MethodGet, "/metrics", "", http.StatusOK))

	counts := readBootStatementCounts(t, scraped)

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

func readBootStatementCounts(t *testing.T, scraped string) map[[2]string]int64 {
	t.Helper()
	for _, prefix := range []string{"# HELP ", "# TYPE "} {
		if got := strings.Count(scraped, prefix+store.StatementDurationMetric+" "); got != 1 {
			t.Fatalf("%s%s appears %d times, want one family:\n%s", prefix, store.StatementDurationMetric, got, scraped)
		}
	}
	counts := map[[2]string]int64{}
	samples := map[string]bool{}
	for line := range strings.SplitSeq(scraped, "\n") {
		if !strings.HasPrefix(line, store.StatementDurationMetric+"_") {
			continue
		}
		sample, _, ok := strings.Cut(line, " ")
		if !ok {
			t.Fatalf("read statement sample %q", line)
		}
		if samples[sample] {
			t.Fatalf("duplicate statement sample %q", sample)
		}
		samples[sample] = true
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
	return counts
}

func TestTheServerKeepsStatementObservationsAcrossFailedOpens(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, sql string }{
		{"setup", store.RecordDefaultStatementTimeoutQuery},
		{"ping", "-- ping"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			base := storetest.Open(t)
			var failing atomic.Bool
			failing.Store(true)
			dsn, completed := dropStartupStatementResponse(t, base.Pool.Config().ConnString(), row.sql, &failing)
			registry := metrics.New()
			observing := store.ObservingStatements(registry)
			boot := bootConfig{DatabaseURL: dsn}
			setup := [2]string{"store", "recordDefaultStatementTimeout/" + store.StatementFingerprint(store.RecordDefaultStatementTimeoutQuery)}
			ping := [2]string{"store", "Open/" + store.StatementFingerprint("-- ping")}
			for attempt := int64(1); attempt <= 2; attempt++ {
				opened, err := openServerStore(t.Context(), boot, observing)
				if err == nil {
					opened.Pool.Close()
					t.Fatal("Open succeeded after its statement response was dropped")
				}
				if sql := testwait.Receive(t, "Postgres to complete the statement whose response was dropped", completed); sql != row.sql {
					t.Fatalf("dropped response for %q, want %q", sql, row.sql)
				}
				counts := readBootStatementCounts(t, string(registry.Text(store.StatementDurationMetric)))
				if counts[setup] != attempt {
					t.Fatalf("after failed open %d, setup observations = %d, want %d", attempt, counts[setup], attempt)
				}
				wantPings := int64(0)
				if row.sql == "-- ping" {
					wantPings = attempt
				}
				if counts[ping] != wantPings {
					t.Fatalf("after failed open %d, ping observations = %d, want %d", attempt, counts[ping], wantPings)
				}
			}
			failing.Store(false)
			opened, err := openServerStore(t.Context(), boot, observing)
			if err != nil {
				t.Fatalf("open after restoring statement responses: %v", err)
			}
			defer opened.Pool.Close()
			var answer int
			if err := opened.Pool.QueryRow(t.Context(), "select 42").Scan(&answer); err != nil || answer != 42 {
				t.Fatalf("query after recovery = %d, %v; want 42", answer, err)
			}
			counts := readBootStatementCounts(t, string(registry.Text(store.StatementDurationMetric)))
			if counts[setup] != 3 {
				t.Errorf("setup observations after recovery = %d, want all 3 attempts", counts[setup])
			}
			wantPings := int64(1)
			if row.sql == "-- ping" {
				wantPings = 3
			}
			if counts[ping] != wantPings {
				t.Errorf("ping observations after recovery = %d, want %d", counts[ping], wantPings)
			}
		})
	}
}

func dropStartupStatementResponse(t *testing.T, dsn, sql string, failing *atomic.Bool) (string, <-chan string) {
	t.Helper()
	config, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	network, upstream := pgconn.NetworkAddress(config.Host, config.Port)
	ctx := t.Context()
	completed := make(chan string, 8)
	address := listenPostgresProxy(t, func(client net.Conn) {
		defer client.Close()
		first, cancelRequest, err := restoreStartup(client)
		if err != nil {
			return
		}
		server, err := (&net.Dialer{}).DialContext(ctx, network, upstream)
		if err != nil {
			return
		}
		defer server.Close()
		if _, err := server.Write(first); err != nil || cancelRequest {
			return
		}
		var drop atomic.Bool
		clientDone := make(chan struct{})
		go func() {
			defer close(clientDone)
			defer server.Close()
			for {
				frame, err := restoreFrame(client)
				if err != nil {
					return
				}
				if frame[0] == 'Q' && string(frame[5:]) == sql+"\x00" && failing.Load() {
					drop.Store(true)
				}
				if _, err := server.Write(frame); err != nil {
					return
				}
			}
		}()
		defer func() {
			client.Close()
			server.Close()
			<-clientDone
		}()
		for {
			frame, err := restoreFrame(server)
			if err != nil {
				return
			}
			if drop.Load() && frame[0] == 'Z' {
				select {
				case completed <- sql:
				case <-ctx.Done():
				}
				return
			}
			if _, err := client.Write(frame); err != nil {
				return
			}
		}
	})
	proxied, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	proxied.Host = address
	query := proxied.Query()
	query.Set("sslmode", "disable")
	proxied.RawQuery = query.Encode()
	return proxied.String(), completed
}
