package requests

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/explaintest"
)

const accountingHistoryRangeBlocks int64 = 128

const accountingHistoryRequestsInsert = `insert into requests(id,enrollment_id,record_id,reason,state,rules_version,lifetime_seconds,created_at)
	select request_id,enrollment_id,record_id,'hot-history','granted','v1',
		case when i%4=0 then 43200 else 900 end,
		case when i%4=0 then (select applied_at from broker_schema_migrations where version=13)-interval '1 hour' else now()-interval '1 day' end from accounting_grants`

type accountingHistoryRequestBatch struct {
	LowerBlock int64
	UpperBlock int64 // Zero marks the open final range.
	Tag        pgconn.CommandTag
}

type accountingHistoryRequestLoad struct {
	HeapBlocks   int64
	SourceRows   int64
	RowsAffected int64
	Batches      []accountingHistoryRequestBatch
}

// loadAccountingHistoryRequests reads the already-generated immutable heap in adjacent
// physical ranges. The caller owns the transaction, context, stage clock and checkpoints.
// The staging population is counted once, independently of the range predicates.
func loadAccountingHistoryRequests(t testing.TB, tx pgx.Tx) (accountingHistoryRequestLoad, error) {
	t.Helper()
	ctx := t.Context()
	var loaded accountingHistoryRequestLoad
	if err := tx.QueryRow(ctx, `select count(*) from accounting_grants`).Scan(&loaded.SourceRows); err != nil {
		return loaded, err
	}
	if err := tx.QueryRow(ctx, `select pg_relation_size('pg_temp.accounting_grants'::regclass, 'main') / current_setting('block_size')::bigint`).Scan(&loaded.HeapBlocks); err != nil {
		return loaded, err
	}
	multiple := loaded.HeapBlocks > accountingHistoryRangeBlocks
	for lower := int64(0); ; lower += accountingHistoryRangeBlocks {
		upper := lower + accountingHistoryRangeBlocks
		predicate := ` where ctid >= $1::tid`
		args := []any{pgx.QueryExecModeSimpleProtocol, fmt.Sprintf("(%d,0)", lower)}
		final := upper >= loaded.HeapBlocks
		if !final {
			predicate += ` and ctid < $2::tid`
			args = append(args, fmt.Sprintf("(%d,0)", upper))
		} else {
			upper = 0
		}
		t.Logf("history_request_batch event=start lower_block=%d upper_block=%d final=%t", lower, upper, final)
		insertSQL := accountingHistoryRequestsInsert + predicate
		insertScan, err := accountingHistoryRequestAccess(t, tx, insertSQL, args, multiple)
		if err != nil {
			return loaded, err
		}
		batch := accountingHistoryRequestBatch{LowerBlock: lower, UpperBlock: upper}
		batch.Tag, err = tx.Exec(ctx, insertSQL, args...)
		if err != nil {
			sqlstate := "none"
			var postgres *pgconn.PgError
			if errors.As(err, &postgres) && postgres.Code != "" {
				sqlstate = postgres.Code
			}
			t.Logf("history_request_batch event=failed lower_block=%d upper_block=%d final=%t sqlstate=%s",
				lower, upper, final, sqlstate)
			return loaded, err
		}
		loaded.Batches = append(loaded.Batches, batch)
		loaded.RowsAffected += batch.Tag.RowsAffected()
		t.Logf("history_request_batch event=done lower_block=%d upper_block=%d final=%t native_rows_affected=%d native_tag=%q insert_scan=%q",
			lower, upper, final, batch.Tag.RowsAffected(), batch.Tag.String(), insertScan)
		if final {
			break
		}
	}
	t.Logf("history_request_batches heap_blocks=%d range_blocks=%d batches=%d staging_population=%d native_rows_affected_sum=%d",
		loaded.HeapBlocks, accountingHistoryRangeBlocks, len(loaded.Batches), loaded.SourceRows, loaded.RowsAffected)
	if loaded.RowsAffected != loaded.SourceRows {
		return loaded, fmt.Errorf("history request native rows affected sum %d differs from staging population %d", loaded.RowsAffected, loaded.SourceRows)
	}
	return loaded, nil
}

// Ordinary EXPLAIN validates each INSERT without executing it.
// A lone range may read a small whole heap once; multiple ranges must all use TID access.
func accountingHistoryRequestAccess(t testing.TB, tx pgx.Tx, sql string, args []any, multiple bool) (string, error) {
	t.Helper()
	var raw []byte
	if err := tx.QueryRow(t.Context(), "explain (format json) "+sql, args...).Scan(&raw); err != nil {
		return "", err
	}
	var access string
	reads := 0
	for _, node := range explaintest.Nodes(t, explaintest.OnePlan(t, raw)) {
		if node.Relation != "accounting_grants" {
			continue
		}
		reads++
		access = node.Type
		if node.Type != "Tid Range Scan" && (multiple || node.Type != "Seq Scan") {
			return "", fmt.Errorf("history request staging access is %s; multiple ranges=%t require bounded TID-range reads", node.Type, multiple)
		}
	}
	if reads != 1 {
		return "", fmt.Errorf("history request plan reads staging %d times; want one range read", reads)
	}
	return access, nil
}

func TestAccountingHistoryRequestBatches(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name string
		rows int64
		fail bool
	}{
		{name: "empty"},
		{name: "small_heap", rows: 3},
		{name: "exact_boundary", rows: 256},
		{name: "partial_final_range", rows: 259},
		{name: "late_foreign_key_failure", rows: 259, fail: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			m, enrollment, _, approver := newFixture(t)
			ctx := t.Context()
			conn, err := m.Store.Pool.Acquire(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Release()
			// PLAIN padding is unused by the loader and puts one validation row per
			// block. It is not part of accountingObstructions' history corpus.
			if _, err := conn.Exec(ctx, `create temporary table accounting_grants (
				request_id uuid not null, grant_id uuid not null, enrollment_id uuid not null,
				i integer not null, record_id text not null, padding text not null
			);
				alter table accounting_grants alter column padding set storage plain`); err != nil {
				t.Fatal(err)
			}
			if _, err := conn.Exec(ctx, `insert into accounting_grants
				select gen_random_uuid(),gen_random_uuid(),$1::uuid,i,'history-request-batch-'||i,
					repeat('x',current_setting('block_size')::integer/2)
				from generate_series(1,$2::integer) i`, enrollment, test.rows); err != nil {
				t.Fatal(err)
			}
			var sourceRows, requestIDs, recordIDs, blocks int64
			var placed bool
			if err := conn.QueryRow(ctx, `select count(*),count(distinct request_id),count(distinct record_id),
				pg_relation_size('pg_temp.accounting_grants'::regclass,'main')/current_setting('block_size')::bigint,
				coalesce(bool_and(split_part(ltrim(ctid::text,'('),',',1)::bigint=i-1),true)
				from accounting_grants`).Scan(&sourceRows, &requestIDs, &recordIDs, &blocks, &placed); err != nil {
				t.Fatal(err)
			}
			if sourceRows != test.rows || requestIDs != test.rows || recordIDs != test.rows || blocks != test.rows || !placed {
				t.Fatalf("validation heap: rows=%d request_ids=%d record_ids=%d blocks=%d physical_placement=%t; want %d unique rows, one per block", sourceRows, requestIDs, recordIDs, blocks, placed, test.rows)
			}
			// Leave only the final physical row's record missing in the refusal case.
			// The source remains immutable, and all target constraints and triggers stay active.
			if _, err := conn.Exec(ctx, `insert into credential_requests(id,body,kind,approver,enrollment_id,created_at,expires_at)
				select record_id,'historical','agent_secret',$1,enrollment_id,now()-interval '2 days',now()-interval '1 day'
				from accounting_grants where not $2::boolean or i<>$3::integer`, approver, test.fail, test.rows); err != nil {
				t.Fatal(err)
			}
			var loaded accountingHistoryRequestLoad
			var stampedAt time.Time
			err = pgx.BeginTxFunc(ctx, conn, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
				if err := tx.QueryRow(ctx, `select now()`).Scan(&stampedAt); err != nil {
					return err
				}
				var err error
				loaded, err = loadAccountingHistoryRequests(t, tx)
				return err
			})
			if test.fail {
				var postgres *pgconn.PgError
				if !errors.As(err, &postgres) || postgres.Code != "23503" || postgres.ConstraintName != "requests_record_id_fkey" {
					t.Fatalf("late missing record: %v; want the record foreign-key refusal", err)
				}
				if loaded.RowsAffected == 0 {
					t.Fatal("foreign-key failure did not follow any successfully inserted physical range")
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if loaded.HeapBlocks != blocks || loaded.SourceRows != sourceRows {
				t.Fatalf("loader heap_blocks=%d staging_population=%d; actual blocks=%d rows=%d", loaded.HeapBlocks, loaded.SourceRows, blocks, sourceRows)
			}
			var nativeSum, nextBlock int64
			for _, batch := range loaded.Batches {
				var upper any
				if batch.UpperBlock != 0 {
					upper = fmt.Sprintf("(%d,0)", batch.UpperBlock)
				}
				var actual int64
				if err := conn.QueryRow(ctx, `select count(*) from accounting_grants where ctid >= $1::tid and ($2::tid is null or ctid < $2::tid)`,
					fmt.Sprintf("(%d,0)", batch.LowerBlock), upper).Scan(&actual); err != nil {
					t.Fatal(err)
				}
				if batch.LowerBlock != nextBlock || !batch.Tag.Insert() || batch.Tag.RowsAffected() != actual {
					t.Fatalf("range [%d,%d): next block=%d native_tag=%q actual source=%d", batch.LowerBlock, batch.UpperBlock, nextBlock, batch.Tag.String(), actual)
				}
				wantUpper := batch.LowerBlock + accountingHistoryRangeBlocks
				if wantUpper >= blocks {
					wantUpper = 0
				}
				if batch.UpperBlock != wantUpper {
					t.Fatalf("range [%d,%d): want upper block %d (zero means open final range)", batch.LowerBlock, batch.UpperBlock, wantUpper)
				}
				nextBlock = batch.UpperBlock
				nativeSum += batch.Tag.RowsAffected()
			}
			if nativeSum != loaded.RowsAffected {
				t.Fatalf("native batch sum=%d aggregate=%d", nativeSum, loaded.RowsAffected)
			}
			if test.fail {
				var committed int64
				if err := conn.QueryRow(ctx, `select count(*) from requests where reason='hot-history'`).Scan(&committed); err != nil || committed != 0 {
					t.Fatalf("late failure committed %d partial rows: %v; want zero", committed, err)
				}
				return
			}
			if nextBlock != 0 || nativeSum != sourceRows {
				t.Fatalf("ranges did not end open with complete native coverage: next_block=%d native_sum=%d source=%d", nextBlock, nativeSum, sourceRows)
			}
			var joined, uniqueRequests, uniqueRecords, mismatches int64
			if err := conn.QueryRow(ctx, `with target as (select * from requests where reason='hot-history')
				select count(*),count(distinct r.id),count(distinct r.record_id),count(*) filter(where
					s.request_id is null or r.id is null or r.record_id is distinct from s.record_id
					or r.enrollment_id is distinct from s.enrollment_id or r.state is distinct from 'granted'
					or r.rules_version is distinct from 'v1'
					or r.lifetime_seconds is distinct from case when s.i%4=0 then 43200 else 900 end
					or r.created_at is distinct from case when s.i%4=0 then
						(select applied_at from broker_schema_migrations where version=13)-interval '1 hour'
						else $1::timestamptz-interval '1 day' end)
				from accounting_grants s full join target r on r.id=s.request_id`, stampedAt).Scan(&joined, &uniqueRequests, &uniqueRecords, &mismatches); err != nil {
				t.Fatal(err)
			}
			if joined != sourceRows || uniqueRequests != sourceRows || uniqueRecords != sourceRows || mismatches != 0 {
				t.Fatalf("committed identity coverage: joined=%d unique_requests=%d unique_records=%d mismatches=%d; want %d exact source identities and values", joined, uniqueRequests, uniqueRecords, mismatches, sourceRows)
			}
		})
	}
}
