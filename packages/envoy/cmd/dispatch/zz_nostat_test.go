package main

import (
	"compress/gzip"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/sjawhar/envoy/internal/dispatch/horizontest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/issuelistseed"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestZZTesterNoStatisticsByPriority(t *testing.T) {
	database, corpus := seedV1Lists(t, issuelistseed.Tenfold)
	for _, statement := range []string{
		`do $$ declare r record; begin
			for r in select oid::regclass as name from pg_class where relkind = 'r' and relnamespace = 'public'::regnamespace loop
				execute format('alter table %s set (autovacuum_enabled = false)', r.name);
			end loop;
		end $$`,
		`delete from pg_statistic where starelid in (select oid from pg_class where relnamespace = 'public'::regnamespace)`,
		`update pg_class set reltuples = -1, relpages = 0, relallvisible = 0, relallfrozen = 0
			where relnamespace = 'public'::regnamespace and relkind in ('r', 'i')`,
	} {
		if _, err := database.Pool.Exec(t.Context(), statement); err != nil {
			t.Fatalf("clear the statistics: %v", err)
		}
	}
	statistics := func() (rows int, known int) {
		if err := database.Pool.QueryRow(t.Context(), `select (select count(*) from pg_statistic s join pg_class c on c.oid = s.starelid where c.relnamespace = 'public'::regnamespace),
			(select count(*) from pg_class where relnamespace = 'public'::regnamespace and relkind = 'r' and reltuples >= 0)`).Scan(&rows, &known); err != nil {
			t.Fatal(err)
		}
		return rows, known
	}
	rows, known := statistics()
	fmt.Printf("ZL before the reads: %d rows of pg_statistic, %d tables with a row count\n", rows, known)
	roster := startV1Roster(t, v1SessionRoutes(t, database))
	server := startV1ListServer(t, database.Pool.Config().ConnString(), os.Getenv(v1CompareHeadServerEnv), roster)
	largest := corpus.Priorities[0].ID
	live := `m.priority_id in (select id from priority_nodes where kind = 'priority' and state = 'live')`
	for _, form := range []struct{ query, count string }{
		{"advances=" + largest, `select count(*) from priority_members m where m.priority_id = '` + largest + `'`},
		{"advances=any", `select count(distinct m.issue_key) from priority_members m where ` + live},
		{"advances=none", `select count(*) from issues i where not exists (select 1 from priority_members m where m.issue_key = i.key and ` + live + `)`},
		{"priority=3", `select count(*) from issue_resolved where priority = 3`},
		{"priority=none", `select count(*) from issue_resolved where priority is null`},
		{"advances=" + largest + "&open=true", `select count(*) from priority_members m join issues i on i.key = m.issue_key where m.priority_id = '` + largest + `' and i.closed_at is null`},
		{"priority=3&order=rank", `select count(*) from issue_resolved where priority = 3`},
		{"advances=any&own=true", ""},
		{"advances=" + largest + "&priority=3", `select count(*) from priority_members m join issue_resolved r using (issue_key) where m.priority_id = '` + largest + `' and r.priority = 3`},
		{"priority=3&project=" + corpus.LargestProject, `select count(*) from issue_resolved r join issues i on i.key = r.issue_key where r.priority = 3 and i.project_key = '` + corpus.LargestProject + `'`},
	} {
		want := -1
		if form.count != "" {
			if err := database.Pool.QueryRow(t.Context(), form.count).Scan(&want); err != nil || want == 0 {
				t.Fatalf("count %s: %d %v", form.query, want, err)
			}
		}
		whole, got := 0, 0
		var first, full, db []float64
		for try := range 5 {
			read := readV1List(t, server, form.query, fmt.Sprintf("zz-nostat/%s/%d", form.query, try))
			got = read.keys
			if read.status == http.StatusOK && read.cut == "" && (want < 0 || read.keys == want) && read.keys > 0 {
				whole++
			} else {
				t.Errorf("%s: read %d answered %d with %d issues of %d, cut %q: %.300s", form.query, try, read.status, read.keys, want, read.cut, read.access)
			}
			first, full, db = append(first, read.firstMS), append(full, read.wholeMS), append(db, read.databaseMS)
		}
		fmt.Printf("ZL no statistics, %s: %d issues by SQL, %d read, whole %d of 5, slowest first byte %.0f ms, full %.0f ms, db_ms %.0f; first reads %.0f %.0f %.0f\n",
			form.query, want, got, whole, slices.Max(first), slices.Max(full), slices.Max(db), first[0], full[0], db[0])
	}
	rows, known = statistics()
	fmt.Printf("ZL after the reads: %d rows of pg_statistic, %d tables with a row count\n", rows, known)

	execV1(t, database, "analyze", `analyze`)
	client := &http.Client{Transport: &http.Transport{DisableCompression: true}}
	for _, form := range []struct {
		name, encoding, trees string
	}{{"gzip and Dispatch-Trees: 1", "gzip", "1"}, {"identity", "identity", ""}} {
		var first, full, elapsed []float64
		bad, wire := 0, int64(0)
		for try := range 101 {
			agent := fmt.Sprintf("zz-page/%s/%d", form.encoding, try)
			request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.url("/api/v1/issues?advances="+largest+"&open=true"), nil)
			if err != nil {
				t.Fatal(err)
			}
			request.Header.Set("X-Dispatch-User", issuelistseed.Login(0))
			request.Header.Set("Accept-Encoding", form.encoding)
			request.Header.Set("User-Agent", agent)
			if form.trees != "" {
				request.Header.Set("Dispatch-Trees", form.trees)
			}
			began := time.Now()
			response, err := client.Do(request)
			if err != nil {
				t.Fatal(err)
			}
			var opened float64
			body := &firstByteReader{Reader: response.Body, at: func() { opened = float64(time.Since(began).Microseconds()) / 1000 }}
			raw, err := io.ReadAll(body)
			took := float64(time.Since(began).Microseconds()) / 1000
			_ = response.Body.Close()
			wire = int64(len(raw))
			var plain io.Reader = strings.NewReader(string(raw))
			if response.Header.Get("Content-Encoding") == "gzip" {
				if plain, err = gzip.NewReader(plain); err != nil {
					t.Fatal(err)
				}
			} else if form.encoding == "gzip" {
				bad++
			}
			if keys, err2 := countKeysOnce(plain); err != nil || err2 != nil || response.StatusCode != 200 || keys < 5000 {
				bad++
			}
			var line string
			testwait.Until(t, "the access line of "+agent, func() (string, bool) {
				for _, l := range accesslogtest.Lines(server.Output.String()) {
					if named, _ := horizontest.Field(l, "user_agent"); named == agent {
						line = l
						return "", true
					}
				}
				return "no line yet", false
			})
			field, _ := horizontest.Field(line, "elapsed_ms")
			var ms float64
			_, _ = fmt.Sscan(field, &ms)
			if try > 0 {
				first, full, elapsed = append(first, opened), append(full, took), append(elapsed, ms)
			}
		}
		zzTimes("the priorities page's list, "+form.name+", first byte at the client", bad, first, "")
		zzTimes("the priorities page's list, "+form.name+", last byte at the client", bad, full, fmt.Sprintf("%d bytes on the wire", wire))
		zzTimes("the priorities page's list, "+form.name+", elapsed_ms of the server", bad, elapsed, "")
	}
}
