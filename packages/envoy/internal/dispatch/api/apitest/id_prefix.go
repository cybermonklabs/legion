//go:build testhooks

package apitest

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func ChosenID(prefix string, nth int) string {
	return fmt.Sprintf("%s-0000-4000-8000-%012d", prefix, nth)
}

type RefusedAnswer struct {
	Error string `json:"error"`
	Code  string `json:"code"`
}

func SeedExec(t testing.TB, database *store.Store, what, query string, args ...any) {
	t.Helper()
	if err := storetest.WithoutStatementTimeout(context.Background(), database.Pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(context.Background(), query, args...)
		return err
	}); err != nil {
		t.Fatalf("seed %s: %v", what, err)
	}
}

func SeedFilledSessionPairs(t testing.TB, database *store.Store) {
	t.Helper()
	SeedExec(t, database, "mark the session pairs filled", `insert into session_projects_filled default values`)
}

func StoreRankOrder(t *testing.T, database *store.Store, project, setting string) {
	t.Helper()
	SeedExec(t, database, project+"'s delivery-rank setting", `insert into project_rank_orders (project_key, rank_order) values ($1, $2)
		on conflict (project_key) do update set rank_order = excluded.rank_order`, project, setting)
}

const IdPrefixAuthor = `{"kind":"user","id":"alice"}`

func SeedAskOpenedEvent(t *testing.T, database *store.Store, issueKey, id string) {
	t.Helper()
	SeedExec(t, database, "an ask's opened event", `
		with bumped as (
			update issues set last_seq = last_seq + 1 where key = $1 returning key, last_seq
		)
		insert into events (issue_key, seq, type, actor, payload, notify)
		select key, last_seq, 'ask.opened', $2::jsonb, jsonb_build_object('id', $3::text), false
		from bumped
	`, issueKey, IdPrefixAuthor, id)
}

func SeedAsk(t *testing.T, database *store.Store, issueKey, id, question string) {
	t.Helper()
	SeedExec(t, database, "an ask", `
		insert into asks (id, issue_key, author, question) values ($1::uuid, $2, $3::jsonb, $4)
	`, id, issueKey, IdPrefixAuthor, question)
	SeedAskOpenedEvent(t, database, issueKey, id)
}
