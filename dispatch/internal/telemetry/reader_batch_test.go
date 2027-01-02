package telemetry_test

import (
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/telemetry/telemetrytest"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
)

// The shipped reader stores a backlog in few inserts when each insert takes longer than the reader
// takes to fill a batch, and it closes a batch of large messages long before the 500th of them.
func TestTheReaderStoresABacklogInFullBatches(t *testing.T) {
	const (
		backlog     = 2250
		mostInserts = 10
		mostAlone   = 2
		batchCount  = 500
		large       = 24
		largeBytes  = 1<<20 - 1
		closesAt    = 7 << 20
		mostBytes   = 8 << 20
	)
	store := migratedStoreNoReader(t)
	admin := store.Client(telemetrytest.Admin)
	store.CreateControlDatabase(t)
	for _, statement := range []string{
		"CREATE TABLE control.slow_inserts (slept UInt8) ENGINE = Null",
		"CREATE MATERIALIZED VIEW control.slow_inserts_mv TO control.slow_inserts DEFINER = CURRENT_USER SQL SECURITY DEFINER AS SELECT sleep(1.5) AS slept FROM events.bus",
	} {
		if err := admin.Exec(t.Context(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	publish := func(name string, n, bytes int) {
		t.Helper()
		for i := range n {
			head := fmt.Sprintf(`{"batch":%q,"n":%d,"filler":"`, name, i)
			body := []byte(head + strings.Repeat("x", max(0, bytes-len(head)-len(`"}`))) + `"}`)
			if _, err := store.JS.PublishAsync(noLossSubject, body); err != nil {
				t.Fatal(err)
			}
		}
		select {
		case <-store.JS.PublishAsyncComplete():
		case <-testwait.Context(t).Done():
			t.Fatalf("the stream did not store the %d messages of %q", n, name)
		}
	}
	stored := func(name string) (inserts, rows int) {
		t.Helper()
		answer := store.Query(t, telemetrytest.Admin, "SELECT uniqExact(written_at), count() FROM events.bus WHERE JSONExtractString(body, 'batch') = '"+name+"'")
		if _, err := fmt.Sscan(answer, &inserts, &rows); err != nil {
			t.Fatalf("the inserts and rows of %q: %q: %v", name, answer, err)
		}
		return inserts, rows
	}

	publish("backlog", backlog, 0)
	began := time.Now()
	store.StartShippedReader(t)
	testwait.Until(t, "the reader to store the backlog", func() (string, bool) {
		inserts, rows := stored("backlog")
		if inserts > mostInserts {
			t.Fatalf("the reader stored %d of %d waiting messages in %d inserts of 1.5 s or more, want at most %d inserts for all of them", rows, backlog, inserts, mostInserts)
		}
		return strconv.Itoa(rows), rows == backlog
	})
	inserts, _ := stored("backlog")
	t.Logf("%d messages in %d inserts and %s", backlog, inserts, time.Since(began).Round(time.Millisecond))
	if most := count(t, store, "SELECT max(stored) FROM (SELECT count() AS stored FROM events.bus WHERE JSONExtractString(body, 'batch') = 'backlog' GROUP BY written_at)"); most != batchCount {
		t.Errorf("the largest insert of the backlog holds %d messages, want %d", most, batchCount)
	}

	if alone := count(t, store, "SELECT count() FROM (SELECT count() AS stored FROM events.bus WHERE JSONExtractString(body, 'batch') = 'backlog' GROUP BY written_at HAVING stored = 1)"); alone > mostAlone {
		t.Errorf("%d of the backlog's %d inserts hold one message, want at most %d", alone, inserts, mostAlone)
	}

	if err := admin.Exec(t.Context(), "DROP VIEW control.slow_inserts_mv SYNC"); err != nil {
		t.Fatalf("end the slow inserts: %v", err)
	}
	publish("large", large, largeBytes)
	store.Settle(t)
	if got := store.Query(t, telemetrytest.Admin, "SELECT count(), uniqExact(JSONExtractUInt(body, 'n')) FROM events.bus WHERE JSONExtractString(body, 'batch') = 'large'"); got != fmt.Sprintf("%d\t%d", large, large) {
		t.Errorf("the rows and the messages of the %d large messages are %q, want each message once", large, got)
	}
	most := count(t, store, "SELECT max(bytes) FROM (SELECT sum(length(body)) AS bytes FROM events.bus WHERE JSONExtractString(body, 'batch') = 'large' GROUP BY written_at)")
	t.Logf("the largest insert of messages of %d bytes holds %d bytes of them", largeBytes, most)
	if most < closesAt || most > mostBytes {
		t.Errorf("the largest insert of messages of %d bytes holds %d bytes of them, want %d to %d", largeBytes, most, closesAt, mostBytes)
	}
}
