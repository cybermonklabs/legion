//go:build testhooks

package apitest

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func Sha256Hex(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

type nearCopyInsert struct {
	pid   int
	start time.Time
}

func AwaitNearCopyInsert(t *testing.T, database *store.Store) nearCopyInsert {
	t.Helper()
	ctx := testwait.Context(t)
	return testwait.Until(t, "the first near-copy insert waiting for the table lock", func() (nearCopyInsert, bool) {
		var first nearCopyInsert
		err := database.Pool.QueryRow(ctx, `
			select a.pid, a.query_start
			  from pg_locks l join pg_stat_activity a on a.pid = l.pid
			 where l.database = (select oid from pg_database where datname = current_database())
			   and l.relation = 'near_copy_checks'::regclass and not l.granted
			   and a.query like '%insert into near_copy_checks%'
			 order by a.query_start limit 1
		`).Scan(&first.pid, &first.start)
		if errors.Is(err, pgx.ErrNoRows) {
			return first, false
		}
		if err != nil {
			t.Fatalf("read the waiting inserts: %v", err)
		}
		return first, true
	})
}

func AwaitNearCopyInsertCancelled(t *testing.T, database *store.Store, first nearCopyInsert) {
	t.Helper()
	ctx := testwait.Context(t)
	testwait.Until(t, "the first near-copy insert to stop after cancellation", func() (bool, bool) {
		var waiting bool
		if err := database.Pool.QueryRow(ctx, `
			select exists (select from pg_stat_activity
			 where pid = $1 and query_start = $2 and state = 'active')
		`, first.pid, first.start).Scan(&waiting); err != nil {
			t.Fatalf("read the first attempt: %v", err)
		}
		return waiting, !waiting
	})
}
