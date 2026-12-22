package record

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

func TestQueuedOutboxIdentitiesLeaveUnconvertibleRowsInPlace(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-208"
	ctx := t.Context()
	records := NewStore()
	step := NoticeStep{Task: "b", Kind: "testing", Place: 1, Starts: 2}
	branch := TaskBranch{Task: "b", Generation: 2, Attempt: 1}
	attestation := TaskBranch{Task: "b", Generation: 2, Attempt: 1, ReadAttestations: true,
		AttestationPosition: 1, AttestationEntry: 2}
	for _, tc := range []struct {
		name    string
		payload OutboxPayload
		paths   [][]string
		read    func(pgx.Tx) (bool, error)
	}{
		{"branch", branch, [][]string{{"generation"}, {"attempt"}}, func(tx pgx.Tx) (bool, error) {
			return records.TaskBranchQueued(ctx, tx, issue, branch.Generation, branch.Task, branch.Attempt)
		}},
		{"attestation read", attestation, [][]string{{"generation"}, {"attempt"}, {"attestationPosition"}, {"attestationEntry"}}, func(tx pgx.Tx) (bool, error) {
			return records.TaskAttestationReadQueued(ctx, tx, issue, attestation)
		}},
		{"owner step notice", Notice{Kind: OwnerStepNotice, OwnerStep: &step}, [][]string{{"ownerStep", "place"}, {"ownerStep", "starts"}}, func(tx pgx.Tx) (bool, error) {
			return records.OwnerStepPending(ctx, tx, issue, step)
		}},
	} {
		for _, path := range tc.paths {
			for _, bad := range []struct{ name, raw string }{{"wrong type", `"future"`}, {"out of range number", `9223372036854775808`}} {
				t.Run(tc.name+"/"+path[len(path)-1]+"/"+bad.name, func(t *testing.T) {
					t.Parallel()
					st := migratedStore(t)
					row, err := NewOutboxRow(issue, tc.payload, time.Now())
					must(t, err)
					inTx(t, st, func(tx pgx.Tx) {
						var id int64
						var before string
						must(t, tx.QueryRow(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
							values ($1, $2, jsonb_set($3::jsonb, $4, $5), 0, now(), '') returning id, payload::text`,
							string(row.Kind), issue, string(row.Payload), path, bad.raw).Scan(&id, &before))
						check := func(want bool) {
							t.Helper()
							got, err := tc.read(tx)
							if err != nil || got != want {
								t.Fatalf("queued = %t, error = %v; want %t without a cast error", got, err, want)
							}
						}
						check(false)
						must(t, records.Enqueue(ctx, tx, row))
						check(true)
						var after string
						must(t, tx.QueryRow(ctx, `select payload::text from outbox where id = $1`, id).Scan(&after))
						if after != before {
							t.Errorf("unreadable row changed from %s to %s", before, after)
						}
					})
				})
			}
		}
	}
}

func TestOwedAndSlotWaitReadersLeaveUnconvertibleStartsInPlace(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	const tester claim.Token = "legion-legion-legion-208-tester"
	for _, tc := range []struct {
		field, raw string
		slotWait   bool
	}{
		{"generation", `"future"`, true},
		{"generation", `9223372036854775808`, false},
		{"owedEffect", `"future"`, false},
		{"owedEffect", `9223372036854775808`, false},
	} {
		t.Run(tc.field+"/"+tc.raw, func(t *testing.T) {
			t.Parallel()
			ctx, st, records := t.Context(), migratedStore(t), NewStore()
			inTx(t, st, func(tx pgx.Tx) {
				issue := seedAt(t, tx, issueFixture(key), phase.Testing)
				row, err := NewOutboxRow(key, SuperviseRequest{Op: "start", Tree: key, Role: claim.RoleTester, Claim: tester,
					Generation: issue.Generation, Phase: phase.Testing, PlanTask: "default", Task: "test the change", NeedsSlot: true}, time.Now())
				must(t, err)
				var badID int64
				var before string
				must(t, tx.QueryRow(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
					values ('supervise', $1, jsonb_set($2::jsonb, $3, $4), 0, now(), '') returning id, payload::text`,
					key, string(row.Payload), []string{tc.field}, tc.raw).Scan(&badID, &before))
				if tc.slotWait {
					waits, err := records.WaitsForItsSlot(ctx, tx, key)
					if err != nil || waits {
						t.Fatalf("unreadable start alone: slot wait = %t, error = %v; want false without a cast error", waits, err)
					}
				}
				goodID, err := records.EnqueueID(ctx, tx, row)
				must(t, err)
				owed, err := records.OwedStarts(ctx, tx, "LEGION")
				must(t, err)
				if len(owed) != 1 || owed[0].ID != goodID || !owed[0].Stands || owed[0].Generation != issue.Generation {
					t.Fatalf("owed starts = %+v, want the current readable start %d", owed, goodID)
				}
				waits, err := records.WaitsForItsSlot(ctx, tx, key)
				if err != nil || !waits {
					t.Fatalf("beside a readable start: slot wait = %t, error = %v; want true", waits, err)
				}
				var after string
				must(t, tx.QueryRow(ctx, `select payload::text from outbox where id = $1`, badID).Scan(&after))
				if after != before {
					t.Errorf("unreadable start changed from %s to %s", before, after)
				}
			})
		})
	}
}
