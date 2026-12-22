package store

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// The producer's initial read cannot see an uncommitted insert. Commit that insert only once
// PostgreSQL shows the producer waiting for its transaction ID. The conflict path must leave
// an unreadable row in place but still coalesce a readable one.
func TestPublicationUpsertRespectsOutboxReadability(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	cfg := st.pool.Config()
	cfg.MaxConns = max(cfg.MaxConns, 3) // inserter, producer and lock observer
	setupCtx, cancelSetup := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancelSetup()
	pool, err := pgxpool.NewWithConfig(setupCtx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	records := record.NewStore()
	for _, pub := range []struct {
		kind        record.OutboxKind
		issueSuffix string
		readable    string
		aliased     string
		aliasPath   string
		replacement string
		expedite    bool
		queueAgain  bool
		enqueue     func(context.Context, pgx.Tx, string, string, time.Time) (bool, error)
	}{
		{
			kind:        record.OutboxKindGatedStepsPublish,
			readable:    `{"project":"LEGION","steps":["criteria"]}`,
			aliased:     `{"project":"LEGION","steps":["criteria"],"Steps":["criteria"]}`,
			aliasPath:   "$.Steps",
			replacement: `{"project":"LEGION","steps":["spec"]}`,
			enqueue: func(ctx context.Context, tx pgx.Tx, _, key string, at time.Time) (bool, error) {
				return false, records.EnqueueGatedSteps(ctx, tx, record.GatedStepsPublish{Project: key, Steps: []record.DesignStep{record.DesignStepSpec}}, at)
			},
		},
		{
			kind:       record.OutboxKindProjectControllerPublish,
			readable:   `{}`,
			aliased:    `{"CRIT":[]}`,
			aliasPath:  "$.CRIT",
			expedite:   true,
			queueAgain: true,
			enqueue: func(ctx context.Context, tx pgx.Tx, _, key string, at time.Time) (bool, error) {
				return false, records.EnqueueProjectController(ctx, tx, key, at)
			},
		},
		{
			kind:        record.OutboxKindDesignGatesPublish,
			issueSuffix: "-208",
			readable:    `{"issue":"LEGION-208","gates":[{"step":"spec","artifactId":"old-spec","holds":null}],"open":null}`,
			aliased:     `{"issue":"LEGION-208","gates":[{"step":"spec","Step":"spec","artifactId":"old-spec","holds":null}],"open":null}`,
			aliasPath:   "$.gates[0].Step",
			replacement: `{"issue":"LEGION-208","gates":[{"step":"spec","artifactId":"new-spec","holds":null}],"open":null}`,
			queueAgain:  true,
			enqueue: func(ctx context.Context, tx pgx.Tx, _, key string, at time.Time) (bool, error) {
				return false, records.EnqueueDesignGates(ctx, tx, record.DesignGatesPublish{Issue: key,
					Gates: []record.DesignGateDocument{{Step: record.DesignStepSpec, ArtifactID: "new-spec"}}}, at)
			},
		},
		{
			kind:        record.OutboxKindRoleHoldersPublish,
			issueSuffix: "-208",
			readable:    `{"issue":"LEGION-208"}`,
			aliased:     `{"issue":"LEGION-208","ISSUE":"LEGION-208"}`,
			aliasPath:   "$.ISSUE",
			expedite:    true,
			queueAgain:  true,
			enqueue: func(ctx context.Context, tx pgx.Tx, project, key string, at time.Time) (bool, error) {
				return EnqueueRoleHolders(ctx, tx, project, key, at)
			},
		},
	} {
		t.Run(string(pub.kind), func(t *testing.T) {
			for _, scenario := range []struct {
				name, project   string
				readable, races bool
			}{
				{name: "alias_racing", project: "ALIAS", races: true},
				{name: "readable_racing", project: "READ", readable: true, races: true},
				{name: "alias_preexisting", project: "BEFORE"},
			} {
				t.Run(scenario.name, func(t *testing.T) {
					now := time.Now().UTC().Truncate(time.Microsecond)
					nextAt, leaseUntil := now.Add(time.Hour), now.Add(2*time.Hour)
					const lease = "running-publication"
					issue := scenario.project + pub.issueSuffix
					seed := pub.aliased
					if scenario.readable {
						seed = pub.readable
					}
					seed = strings.ReplaceAll(seed, "LEGION", scenario.project)
					wantPayload, wantNextAt, wantLease := seed, nextAt, lease
					if scenario.readable {
						if pub.replacement != "" {
							wantPayload = strings.ReplaceAll(pub.replacement, "LEGION", scenario.project)
						}
						if pub.expedite {
							wantNextAt = now
						}
						if pub.queueAgain {
							wantLease += "+queued-again"
						}
					}

					ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
					defer cancel()
					inserter, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
					if err != nil {
						t.Fatal(err)
					}
					var done chan struct{}
					defer func() {
						cancel()
						rollbackOutboxUpsertTx(t, inserter)
						if done != nil {
							select {
							case <-done:
							case <-time.After(5 * time.Second):
								t.Error("producer did not exit after cancellation and release of the inserter")
							}
						}
					}()

					predicate := record.OutboxReadableSQL()
					if pub.kind == record.OutboxKindRoleHoldersPublish {
						predicate = outboxReadable
					}
					var id int64
					var stored string
					var sqlReadable bool
					if err := inserter.QueryRow(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error, lease_token, lease_until, lane)
						values ($1, $2, $3::jsonb, 0, $4, '', $5, $6, 'board')
						returning id, payload::text, coalesce((`+predicate+`), false)`,
						string(pub.kind), issue, seed, nextAt, lease, leaseUntil).Scan(&id, &stored, &sqlReadable); err != nil {
						t.Fatalf("insert the conflicting publication: %v", err)
					}
					if !sqlReadable {
						t.Fatalf("the SQL predicate refused the seeded payload %s", stored)
					}
					_, refused := record.DecodeOutboxPayload(record.OutboxRow{ID: id, Kind: pub.kind, Issue: issue, Payload: []byte(stored)})
					if scenario.readable {
						if refused != nil {
							t.Fatalf("Go refused the readable control: %v", refused)
						}
					} else if refused == nil || refused.Why != record.UnreadableAlias || !strings.Contains(refused.Detail, pub.aliasPath) {
						t.Fatalf("Go verdict = %v, want a case alias at %s in %s", refused, pub.aliasPath, stored)
					}

					commitInsert := func() {
						t.Helper()
						if err := inserter.Commit(ctx); err != nil {
							t.Fatalf("commit the conflicting insert: %v", err)
						}
					}
					inserterPID := int32(inserter.Conn().PgConn().PID())
					if !scenario.races {
						commitInsert()
					}
					writer, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
					if err != nil {
						t.Fatal(err)
					}
					writerPID := int32(writer.Conn().PgConn().PID())
					var queued bool
					var enqueueErr error
					done = make(chan struct{})
					go func() {
						defer close(done)
						defer rollbackOutboxUpsertTx(t, writer)
						queued, enqueueErr = pub.enqueue(ctx, writer, scenario.project, issue, now)
						if enqueueErr == nil {
							enqueueErr = writer.Commit(ctx)
						}
					}()
					if scenario.races {
						waitForOutboxInsertConflict(t, ctx, pool, inserterPID, writerPID, done, &enqueueErr)
						commitInsert()
					}
					select {
					case <-done:
						if enqueueErr != nil {
							t.Fatalf("enqueue the publication: %v", enqueueErr)
						}
					case <-ctx.Done():
						t.Fatalf("wait for the producer to commit: %v", ctx.Err())
					}
					if pub.kind == record.OutboxKindRoleHoldersPublish && queued != scenario.readable {
						t.Errorf("EnqueueRoleHolders reported queued = %t, want %t", queued, scenario.readable)
					}

					var gotID int64
					var count int
					var gotPayload, gotLease string
					var payloadMatches bool
					var gotNextAt time.Time
					var gotLeaseUntil *time.Time
					if err := pool.QueryRow(ctx, `select id, count(*) over (), payload::text, payload = $3::jsonb, next_at, lease_token, lease_until
						from outbox where kind = $1 and issue = $2`, string(pub.kind), issue, wantPayload).
						Scan(&gotID, &count, &gotPayload, &payloadMatches, &gotNextAt, &gotLease, &gotLeaseUntil); err != nil {
						t.Fatalf("read the publication after enqueue: %v", err)
					}
					if count != 1 || gotID != id {
						t.Errorf("found %d publication rows, first ID %d, want only the original row %d", count, gotID, id)
					}
					if !payloadMatches {
						t.Errorf("publication payload = %s, want %s", gotPayload, wantPayload)
					}
					if !gotNextAt.Equal(wantNextAt) {
						t.Errorf("publication next_at = %s, want %s", gotNextAt, wantNextAt)
					}
					if gotLease != wantLease || gotLeaseUntil == nil || !gotLeaseUntil.Equal(leaseUntil) {
						t.Errorf("publication lease = (%q, %v), want (%q, %v)", gotLease, gotLeaseUntil, wantLease, leaseUntil)
					}
				})
			}
		})
	}
}

func waitForOutboxInsertConflict(t *testing.T, ctx context.Context, pool *pgxpool.Pool, inserterPID, writerPID int32, done <-chan struct{}, enqueueErr *error) {
	t.Helper()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		// A transaction-ID lock has no database OID. Match the waiting backend and the
		// inserter's exclusive lock on the same transaction ID instead.
		var waiting bool
		if err := pool.QueryRow(ctx, `select exists (
			select from pg_locks waiter join pg_locks holder using (locktype, transactionid)
			where waiter.locktype = 'transactionid' and waiter.pid = $1 and not waiter.granted
			and holder.pid = $2 and holder.mode = 'ExclusiveLock' and holder.granted
		)`, writerPID, inserterPID).Scan(&waiting); err != nil {
			t.Fatalf("read the producer's transaction-ID wait: %v", err)
		}
		if waiting {
			return
		}
		select {
		case <-done:
			t.Fatalf("producer returned (%v) before waiting on the inserter's transaction ID", *enqueueErr)
		case <-ctx.Done():
			t.Fatalf("producer backend %d never waited on inserter backend %d's transaction ID: %v", writerPID, inserterPID, ctx.Err())
		case <-tick.C:
		}
	}
}

func rollbackOutboxUpsertTx(t *testing.T, tx pgx.Tx) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := tx.Rollback(ctx); err != nil && !errors.Is(err, pgx.ErrTxClosed) {
		t.Errorf("roll back outbox transaction: %v", err)
	}
}
