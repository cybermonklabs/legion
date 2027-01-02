package processestest

import (
	"context"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/store"
)

const MainProcessSigningKey = "K0"

// AgeHeartbeat sets the heartbeat of process instance to age before the database's now(), the clock
// the registry measures by.
func AgeHeartbeat(t testing.TB, database *store.Store, instance string, age time.Duration) {
	t.Helper()
	tag, err := database.Pool.Exec(context.Background(),
		`update server_processes set heartbeat_at = now() - make_interval(secs => $2) where instance = $1`, instance, age.Seconds())
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("age process %s's heartbeat by %v: %v (%d rows)", instance, age, err, tag.RowsAffected())
	}
}

func ExcerptRegistrationExists(t testing.TB, database *store.Store, instance string) bool {
	t.Helper()
	var exists bool
	if err := database.Pool.QueryRow(context.Background(),
		`select exists (select 1 from server_process_excerpts_owed_by_document where instance = $1)`, instance).Scan(&exists); err != nil {
		t.Fatalf("check server_process_excerpts_owed_by_document row for %s: %v", instance, err)
	}
	return exists
}

func KeywordRegistration(t testing.TB, database *store.Store, instance string) (exists bool, vectors int) {
	t.Helper()
	if err := database.Pool.QueryRow(context.Background(), `
		select exists (select from server_process_keyword_spec_vectors where instance = $1),
			coalesce((select keyword_spec_vectors from server_process_keyword_spec_vectors where instance = $1), 0)`,
		instance).Scan(&exists, &vectors); err != nil {
		t.Fatalf("read server_process_keyword_spec_vectors row for %s: %v", instance, err)
	}
	return exists, vectors
}
