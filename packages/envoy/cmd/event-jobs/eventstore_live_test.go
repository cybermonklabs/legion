package main

import (
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/eventstoreaccess"
)

var eventStoreAdmin = eventstoreaccess.Login{User: "admin", Password: "admin"}

type liveEventStore struct {
	url   string
	admin *eventstoreaccess.Client
}

func startedEventStore(t *testing.T) liveEventStore {
	t.Helper()
	url := os.Getenv("TELEMETRY_CLICKHOUSE_URL")
	if url == "" {
		t.Fatal("TELEMETRY_CLICKHOUSE_URL is unset: run bazel test <the test's target>, whose clickhouse_migrated service starts an event store that holds its schema")
	}
	store := liveEventStore{url: url, admin: eventstoreaccess.NewClient(url, eventStoreAdmin)}
	testwait.Until(t, "the event store to take statements", func() (string, bool) {
		for _, statement := range []string{
			"SYSTEM SYNC DATABASE REPLICA events",
			"CREATE TABLE IF NOT EXISTS events.legion_schema_versions (version UInt64) ENGINE = ReplicatedReplacingMergeTree ORDER BY version",
		} {
			err := store.admin.Exec(t.Context(), statement)
			if eventstoreaccess.IsCode(err, 159) || eventstoreaccess.IsCode(err, 529) {
				return fmt.Sprint(err), false
			}
			if err != nil {
				t.Fatalf("wait for the event store: %v", err)
			}
		}
		return "ready", true
	})
	return store
}

func (s liveEventStore) query(t *testing.T, login eventstoreaccess.Login, statement string) string {
	t.Helper()
	answer, err := eventstoreaccess.NewClient(s.url, login).Query(t.Context(), statement+" FORMAT TabSeparated")
	if err != nil {
		t.Fatalf("%s as %s: %v", statement, login.User, err)
	}
	return strings.TrimSuffix(answer, "\n")
}
