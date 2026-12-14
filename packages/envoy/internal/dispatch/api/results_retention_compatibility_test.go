package api

import (
	"context"
	"net/http"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestResultArchivePreservesPhysicalRowsAndOldRetractionReturning(t *testing.T) {
	t.Parallel()
	rig := newRetentionRig(t, "COMPAT")
	ctx := context.Background()
	issue := rig.issue("A cold result read and retracted by the old statements", "")
	old, latest := rig.supersede(issue, retentionCommit(9801), retentionCommit(9802))
	if _, err := rig.database.Pool.Exec(ctx, `update check_results set check_subject = 'production', check_program = 'worker',
		observed = 'Literal evidence: 17 passed; screenshots and actor survive.', failed = 2, skipped = 3, excluded = 4,
		verdict = 'fail', screenshots = array['dispatch://COMPAT-2/artifact/screenshot'], commit_repo = 'Acme/Widgets'
		where id = $1`, old); err != nil {
		t.Fatal(err)
	}
	if response := retractAsPerson(t, rig.handler, latest, "An existing retraction must move atomically."); response.Code != http.StatusCreated {
		t.Fatalf("seed existing retraction: status=%d body=%s", response.Code, response.Body.String())
	}
	existing, ok := storedRetraction(t, rig.database, latest)
	if !ok {
		t.Fatal("the initial retraction was not stored")
	}
	physical := func(database *store.Store) map[string]string {
		t.Helper()
		rows, err := database.Pool.Query(ctx, `select id::text, to_jsonb(r)::text from check_results r where id in ($1, $2) order by id`, old, latest)
		if err != nil {
			t.Fatal(err)
		}
		values := map[string]string{}
		for rows.Next() {
			var id, row string
			if err := rows.Scan(&id, &row); err != nil {
				t.Fatal(err)
			}
			values[id] = row
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		rows.Close()
		return values
	}
	before := physical(rig.database)
	for _, rollback := range []bool{true, false} {
		tx, err := rig.database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var moved int
		if err := tx.QueryRow(ctx, `select archive_check_results(array[$1::uuid, $2::uuid])`, old, latest).Scan(&moved); err != nil || moved != 2 {
			t.Fatalf("archive: moved=%d error=%v; want two complete rows", moved, err)
		}
		if rollback {
			if err := tx.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
		} else if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		if got := physical(rig.database); !reflect.DeepEqual(got, before) {
			t.Fatalf("archive rollback=%t changed physical rows: before=%v after=%v", rollback, before, got)
		}
		if got, stands := storedRetraction(t, rig.database, latest); !stands || !reflect.DeepEqual(got, existing) {
			t.Fatalf("archive rollback=%t changed existing retraction: before=%+v after=%+v", rollback, existing, got)
		}
	}
	for _, database := range []*store.Store{rig.database, storetest.Restore(t, rig.database)} {
		handler, _ := rig.serverOn(database)
		var artifact string
		if err := database.Pool.QueryRow(ctx, `select check_artifact_id::text from check_results where id = $1`, old).Scan(&artifact); err != nil {
			t.Fatal(err)
		}
		rule, err := docs.CICheckRuleIn(ctx, database.Pool, artifact, "k1", docs.CheckAttributes{
			When: docs.CheckWhenBeforeMerge, NegativeControl: "Remove the cold result.",
		})
		if err != nil || rule == "" {
			t.Fatalf("a check with only cold results lost its recorded-result rule: %q %v", rule, err)
		}
		if got, stands := storedRetraction(t, database, latest); !stands || !reflect.DeepEqual(got, existing) {
			t.Fatalf("restore changed existing retraction: before=%+v after=%+v", existing, got)
		}
		if response := retractAsSession(t, handler, old, "ses-stranger", "Unauthorized."); response.Code != http.StatusForbidden {
			t.Fatalf("a stranger retracted cold evidence: status=%d body=%s", response.Code, response.Body.String())
		}
		if response := retractAsPerson(t, handler, old, " "); response.Code != http.StatusBadRequest {
			t.Fatalf("a blank retraction was accepted: status=%d body=%s", response.Code, response.Body.String())
		}
		if got := physical(database); !reflect.DeepEqual(got, before) {
			t.Fatalf("restore changed physical rows: before=%v after=%v", before, got)
		}
		if _, err := database.Pool.Exec(ctx, `delete from check_results where id = $1`, old); err != nil {
			t.Fatal(err)
		}
		if got := physical(database); !reflect.DeepEqual(got, before) {
			t.Fatalf("an old destructive parent DELETE removed cold evidence: %v", got)
		}
		var duplicate string
		err = database.Pool.QueryRow(ctx, `insert into check_results select * from check_results where id = $1 returning id::text`, old).Scan(&duplicate)
		if err == nil {
			t.Fatal("a hot insert duplicated a cold logical ID")
		}
		var returned string
		if err := database.Pool.QueryRow(ctx, `insert into check_result_retractions (result_id, reason, session, actor, event_seq)
			values ($1, 'The old INSERT RETURNING still returns a row.', 'old-writer', '{"kind":"session","id":"old-writer"}', 987)
			returning result_id::text`, old).Scan(&returned); err != nil || returned != old {
			t.Fatalf("old retraction INSERT RETURNING: id=%q error=%v", returned, err)
		}
		if got := physical(database); !reflect.DeepEqual(got, before) {
			t.Fatalf("promotion changed physical result evidence: %v", got)
		}
		var hot, cold int
		if err := database.Pool.QueryRow(ctx, `select (select count(*) from only check_results where id = $1),
			(select count(*) from only check_results_cold where id = $1)`, old).Scan(&hot, &cold); err != nil || hot != 1 || cold != 0 {
			t.Fatalf("promotion hot=%d cold=%d error=%v", hot, cold, err)
		}
		if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/results/"+old+"/retract", map[string]any{"reason": "duplicate"}, "alice"); response.Code != http.StatusConflict {
			t.Fatalf("duplicate retraction status=%d body=%s", response.Code, response.Body.String())
		}
		beforeRollback := resultPhysicalRows(t, database)
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `select archive_check_results(array[$1::uuid])`, old); err != nil {
			t.Fatal(err)
		}
		if err := tx.Rollback(ctx); err != nil && err != pgx.ErrTxClosed {
			t.Fatal(err)
		}
		if got := resultPhysicalRows(t, database); !reflect.DeepEqual(got, beforeRollback) {
			t.Fatalf("rollback lost a result or retraction: before=%v after=%v", beforeRollback, got)
		}
	}
}
