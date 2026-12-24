package daemon

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func TestEngineWaitOrderE3(t *testing.T) {
	for _, tc := range []struct {
		kind, key, condition string
	}{
		{"review.ready_changed", "round_id", `"state":"ready"`},
		{"evidence.standing_changed", "evidence_id", `"standing":"stale"`},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			w, _, _ := newEngineRequestFixture(t)
			w.engineWaitChanged = make(chan struct{}, 1)
			ctx := pg.Worker(t.Context(), pg.ClassFacts)
			at := w.clockNow()
			const issue = "TEST-215"
			const target = "00000000-0000-4000-8000-000000000022"
			const other = "00000000-0000-4000-8000-000000000023"
			const attempt = "00000000-0000-4000-8000-000000000025"
			const claim = "legion-test-test-215-architect"
			wait := record.EngineWait{ID: "evidence", Issue: issue, SessionID: "architect-session",
				WaitingOn: tc.kind, DeclaredAt: at, Deadline: at.Add(time.Hour),
				EndsOn: []record.WaitPredicate{{Type: tc.kind, ID: target}}}
			transact := func(fn func(pgx.Tx) error) {
				t.Helper()
				if err := store.Transact(ctx, w.pool, func(_ context.Context, tx pgx.Tx) error { return fn(tx) }); err != nil {
					t.Fatal(err)
				}
			}
			apply := func(seq, epoch int, subject, id string) {
				t.Helper()
				wire := fmt.Appendf(nil, `{"event_id":"dispatch-%d","event_seq":%d,"type":%q,"issue_key":%q,"project":"TEST","revision":%d,"run_epoch":%d,"mode":"a2","mode_epoch":1,"committed_at":%q,"payload":{%q:%q,%s}}`,
					seq, seq, tc.kind, subject, seq, epoch, at.UTC().Format(time.RFC3339Nano), tc.key, id, tc.condition)
				applyWaitEventAndCheckSignal(t, ctx, w, wire)
			}
			apply(10, 2, issue, target)
			transact(func(tx pgx.Tx) error {
				if _, _, err := record.WantSessionAttempt(ctx, tx, record.SessionAttempt{ID: attempt, Issue: issue, Revision: 10,
					RunEpoch: 2, ModeEpoch: 1, Role: "architect", Claim: claim, IntentAt: at}); err != nil {
					return err
				}
				if _, _, err := record.StartSessionAttempt(ctx, tx, attempt, 1, wait.SessionID); err != nil {
					return err
				}
				if _, _, err := record.RunSessionAttempt(ctx, tx, attempt, 1, wait.SessionID, at); err != nil {
					return err
				}
				registered, ok, err := record.DeclareEngineWait(ctx, tx, claim, wait)
				if err != nil || !ok || registered.State != "open" {
					t.Fatalf("declare evidence wait: %+v, accepted %t, error %v", registered, ok, err)
				}
				return record.MarkEngineWaitFact(ctx, tx, record.EngineWaitKey{AttemptID: attempt, WaitID: wait.ID}, at)
			})
			notReady := func(reason string) {
				t.Helper()
				transact(func(tx pgx.Tx) error {
					ready, err := record.ReadyEngineWaits(ctx, tx, at)
					if err != nil {
						return err
					}
					if len(ready) != 0 {
						t.Errorf("%s made the wait ready: %v", reason, ready)
					}
					woken, err := record.ResolveEngineWait(ctx, tx, attempt, wait.ID, at)
					if err == nil && woken {
						t.Fatalf("%s settled the wait", reason)
					}
					return err
				})
			}
			notReady("the matching event before declaration")

			apply(11, 2, issue, other)
			apply(12, 2, "TEST-216", target)
			apply(13, 1, issue, target)
			notReady("an unrelated or old-run event")

			apply(14, 2, issue, target)
			transact(func(tx pgx.Tx) error {
				ready, err := record.ReadyEngineWaits(ctx, tx, at)
				if err != nil {
					return err
				}
				if want := (record.EngineWaitKey{AttemptID: attempt, WaitID: wait.ID}); len(ready) != 1 || ready[0] != want {
					t.Fatalf("after registration and before the deadline, the matching event gave %v; want %v", ready, want)
				}
				woken, err := record.ResolveEngineWait(ctx, tx, attempt, wait.ID, at)
				if err == nil && !woken {
					t.Fatal("the matching event did not make the waiting attempt wanted")
				}
				return err
			})
		})
	}
}

func applyWaitEventAndCheckSignal(t *testing.T, ctx context.Context, w *workflowRuntime, wire []byte) {
	t.Helper()
	if err := w.applySequencedEngineEvent(ctx, wire); err != nil {
		t.Fatal(err)
	}
	select {
	case <-w.engineWaitChanged:
	default:
		t.Errorf("applying %s did not signal the wait loop", wire)
	}
}
