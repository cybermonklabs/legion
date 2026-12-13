package record

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// errRollback ends a measured write's transaction so every repetition starts from the same table.
var errRollback = errors.New("rollback the measured write")

// outboxWriteSample is one measured write: what EXPLAIN (ANALYZE, BUFFERS, WAL) reports for its
// top node, which counts the heap and every index the write touched.
type outboxWriteSample struct {
	ms                         float64
	hit, read, dirtied, walRec int64
	walBytes                   int64
}

// TestMeasureOutboxWriteCost measures what an insert and a next_at update of a lifecycle row and
// of a non-lifecycle row cost on a production-sized single-project fixture: the median, over
// fifty repetitions each rolled back, of the execution time, the shared blocks hit and read, the
// blocks dirtied and the WAL records and bytes. Run it with LEGION_OUTBOX_WRITE_COST=1 and the
// production profile, once at the head and once with the head's partial index removed, to read
// the index's cost alone. A write that reads no block or writes no WAL fails the test: the
// instrument could not see it.
func TestMeasureOutboxWriteCost(t *testing.T) {
	t.Parallel()
	if os.Getenv("LEGION_OUTBOX_WRITE_COST") != "1" {
		t.Skip("LEGION_OUTBOX_WRITE_COST=1 required")
	}
	profile := readOutboxProductionProfile(t)
	if profile == nil {
		t.Fatal("production profile required")
	}
	ctx := context.Background()
	st := migratedStore(t)
	n := profile.selected().Outbox
	projectKey := strings.ToUpper(profile.Shape)
	_, err := st.Pool().Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		select case when (i % 3) = 0 then 'supervise' when (i % 3) = 1 then 'notice' else 'dispatch_message' end,
		$2 || '-' || (100000 + i),
		case when (i % 3) = 0 then '{"op":"start","role":"architect"}'::jsonb else '{}'::jsonb end,
		0, now() - interval '1 hour', '' from generate_series(1, $1::int) i`, n, projectKey)
	must(t, err)
	_, err = st.Pool().Exec(ctx, `analyze outbox`)
	must(t, err)
	var count int
	must(t, st.Pool().QueryRow(ctx, `select count(*) from outbox`).Scan(&count))
	var indexes []string
	must(t, st.Pool().QueryRow(ctx, `select array_agg(indexname order by indexname) from pg_indexes
		where schemaname = current_schema() and tablename = 'outbox'`).Scan(&indexes))
	t.Logf("fixture: %d outbox rows of project %s; outbox indexes: %s", count, projectKey, strings.Join(indexes, ", "))

	const reps = 50
	for _, kind := range []string{"supervise", "notice", "dispatch_message"} {
		var id int64
		must(t, st.Pool().QueryRow(ctx, `select id from outbox where kind = $1 order by id limit 1`, kind).Scan(&id))
		payload := "{}"
		if kind == "supervise" {
			payload = `{"op":"start","role":"architect"}`
		}
		for _, op := range []struct{ name, sql string }{
			{"insert", `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
				values ('` + kind + `', '` + projectKey + `-999999', '` + payload + `', 0, now(), '')`},
			{"update_next_at", `update outbox set next_at = now() + interval '1 hour' where id = ` + strconv.FormatInt(id, 10)},
		} {
			samples := make([]outboxWriteSample, 0, reps)
			for range reps {
				var raw []byte
				err := store.Transact(ctx, st.Pool(), func(_ context.Context, tx pgx.Tx) error {
					if err := tx.QueryRow(ctx, `explain (analyze, buffers, wal, format json) `+op.sql).Scan(&raw); err != nil {
						return err
					}
					return errRollback
				})
				if !errors.Is(err, errRollback) {
					t.Fatalf("kind=%s %s: %v", kind, op.name, err)
				}
				sample, err := parseOutboxWriteSample(raw)
				must(t, err)
				if sample.hit+sample.read == 0 || sample.walRec == 0 {
					t.Fatalf("kind=%s %s: the instrument saw no block or no WAL: %+v", kind, op.name, sample)
				}
				samples = append(samples, sample)
			}
			m := medianOutboxWrite(samples)
			t.Logf("write-cost kind=%s op=%s reps=%d median: time=%.3fms blocks_hit=%d blocks_read=%d blocks_dirtied=%d wal_records=%d wal_bytes=%d",
				kind, op.name, reps, m.ms, m.hit, m.read, m.dirtied, m.walRec, m.walBytes)
		}
	}
}

func parseOutboxWriteSample(raw []byte) (outboxWriteSample, error) {
	var doc []struct {
		Plan struct {
			Hit     int64 `json:"Shared Hit Blocks"`
			Read    int64 `json:"Shared Read Blocks"`
			Dirtied int64 `json:"Shared Dirtied Blocks"`
			WALRec  int64 `json:"WAL Records"`
			WALByte int64 `json:"WAL Bytes"`
		} `json:"Plan"`
		ExecutionTime float64 `json:"Execution Time"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil || len(doc) != 1 {
		return outboxWriteSample{}, errors.Join(errors.New("parse explain output"), err)
	}
	p := doc[0].Plan
	return outboxWriteSample{ms: doc[0].ExecutionTime, hit: p.Hit, read: p.Read, dirtied: p.Dirtied, walRec: p.WALRec, walBytes: p.WALByte}, nil
}

func medianOutboxWrite(samples []outboxWriteSample) outboxWriteSample {
	pick := func(get func(outboxWriteSample) float64) float64 {
		values := make([]float64, len(samples))
		for i, s := range samples {
			values[i] = get(s)
		}
		slices.Sort(values)
		return values[len(values)/2]
	}
	return outboxWriteSample{
		ms:       pick(func(s outboxWriteSample) float64 { return s.ms }),
		hit:      int64(pick(func(s outboxWriteSample) float64 { return float64(s.hit) })),
		read:     int64(pick(func(s outboxWriteSample) float64 { return float64(s.read) })),
		dirtied:  int64(pick(func(s outboxWriteSample) float64 { return float64(s.dirtied) })),
		walRec:   int64(pick(func(s outboxWriteSample) float64 { return float64(s.walRec) })),
		walBytes: int64(pick(func(s outboxWriteSample) float64 { return float64(s.walBytes) })),
	}
}
