package textversions

import (
	"context"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

const zSized = `with last as (
  select distinct on (kind, id) kind, id, issue_key, project_key, event_id, event_seq, body, body_from, spec_artifact_id, spec_version, pg_column_size(search) as vector
    from public.search_text_versions order by kind, id, event_seq desc
), sized as (
  select l.*, octet_length(l.body) + case when l.kind = 'issue' then coalesce((select a.size from public.artifact_versions a where a.artifact_id = l.spec_artifact_id and a.number = l.spec_version), 0) else 0 end as bytes from last l
)
select kind, id, issue_key, project_key, event_id, event_seq + 1, clock_timestamp(), body, body_from, spec_artifact_id::text, spec_version, bytes, vector from `

var zBatches = []struct{ name, pick string }{
	{"the 500 items of the newest events", `sized order by event_id desc, kind, id limit 500`},
	{"500 issues, each just within its share of 2 MB", `sized where kind = 'issue' and bytes <= 4194 order by bytes desc, id limit 500`},
	{"the issues of the largest texts within 2 MB", `(select s.*, sum(bytes) over (order by bytes desc, id) as upto from sized s where kind = 'issue') s where upto <= 2097152 order by bytes desc, id limit 500`},
	{"500 posts of the largest texts within 2 MB", `(select s.*, sum(bytes) over (order by bytes desc, id) as upto from sized s where kind <> 'issue' and bytes <= 6000) s where upto <= 2097152 order by bytes desc, id limit 500`},
}

// ZWriteBatch gives the fill's own insert the largest batches of new versions, each of an item that has an older one, with the trigger that writes the older one's end and with it off. Each run is rolled back.
func ZWriteBatch(ctx context.Context, db *store.Store) error {
	for _, batch := range zBatches {
		rows, err := db.Pool.Query(ctx, zSized+batch.pick)
		if err != nil {
			return err
		}
		var picked []version
		var bytes, vectors int64
		for rows.Next() {
			var v version
			var size, vector int64
			if err := rows.Scan(&v.Kind, &v.ID, &v.IssueKey, &v.ProjectKey, &v.EventID, &v.EventSeq, &v.StartedAt, &v.Body, &v.BodyFrom, &v.SpecArtifactID, &v.SpecVersion, &size, &vector); err != nil {
				return err
			}
			picked, bytes, vectors = append(picked, v), bytes+size, vectors+vector
		}
		if err := rows.Err(); err != nil {
			return err
		}
		for run := 1; run <= 4; run++ {
			for _, trigger := range []bool{run%2 == 0, run%2 == 1} {
				if _, err := db.Pool.Exec(ctx, "checkpoint"); err != nil {
					return err
				}
				took, wal, ended, err := zInsert(ctx, db, picked, trigger)
				fmt.Printf("BATCH %s: %d versions, %d bytes of text, %d of stored words, run %d, trigger %t: %.0f ms, %d bytes of log, %d older versions ended, error %v\n", batch.name, len(picked), bytes, vectors, run, trigger, took.Seconds()*1000, wal, ended, err)
				if err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func zInsert(ctx context.Context, db *store.Store, picked []version, trigger bool) (took time.Duration, wal, ended int64, err error) {
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return 0, 0, 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if !trigger {
		if _, err := tx.Exec(ctx, "alter table public.search_text_versions disable trigger search_text_versions_inserted"); err != nil {
			return 0, 0, 0, err
		}
	}
	var place string
	if err := tx.QueryRow(ctx, "select pg_current_wal_insert_lsn()::text").Scan(&place); err != nil {
		return 0, 0, 0, err
	}
	began := time.Now()
	if err := insertVersions(ctx, tx, versionReadsOf(versions.HeadForm), picked, false); err != nil {
		return 0, 0, 0, err
	}
	took = time.Since(began)
	if err := tx.QueryRow(ctx, "select pg_wal_lsn_diff(pg_current_wal_insert_lsn(), $1::pg_lsn)::bigint", place).Scan(&wal); err != nil {
		return 0, 0, 0, err
	}
	kinds, ids, seqs := make([]string, len(picked)), make([]string, len(picked)), make([]int32, len(picked))
	for i, v := range picked {
		kinds[i], ids[i], seqs[i] = v.Kind, v.ID, v.EventSeq
	}
	err = tx.QueryRow(ctx, "select count(*) from public.search_text_versions v join unnest($1::text[], $2::text[], $3::integer[]) p (kind, id, seq) on v.kind = p.kind and v.id = p.id and v.event_seq < p.seq where v.ended_at <> 'infinity' and v.ended_at > now() - interval '1 hour'", kinds, ids, seqs).Scan(&ended)
	return took, wal, ended, err
}
