package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func TestEngineWaitOrderSessionFact(t *testing.T) {
	for _, when := range []string{"after_declaration_before_registration", "after_registration_before_check"} {
		t.Run(when, func(t *testing.T) {
			w, _, _ := newEngineRequestFixture(t)
			ctx := pg.Worker(t.Context(), pg.ClassFacts)
			at := w.clockNow()
			const issue = "TEST-215"
			const attemptID = "00000000-0000-4000-8000-000000000030"
			const request = "00000000-0000-4000-8000-000000000031"
			const other = "00000000-0000-4000-8000-000000000032"
			const ownerClaim = "legion-test-test-215-architect"
			wait := record.EngineWait{ID: "merger-running", Issue: issue, SessionID: "architect-session",
				WaitingOn: "the merger to take its work", DeclaredAt: at, Deadline: at.Add(time.Hour)}
			if err := json.Unmarshal([]byte(`[{"type":"session.fact_recorded","request_id":"`+request+`","state":"running"}]`), &wait.EndsOn); err != nil {
				t.Fatal(err)
			}
			key := record.EngineWaitKey{AttemptID: attemptID, WaitID: wait.ID}
			transact := func(fn func(context.Context, pgx.Tx) error) {
				t.Helper()
				if err := store.Transact(ctx, w.pool, fn); err != nil {
					t.Fatal(err)
				}
			}
			transact(func(ctx context.Context, tx pgx.Tx) error {
				attempt := record.SessionAttempt{ID: attemptID, Issue: issue, Revision: 10, RunEpoch: 2,
					ModeEpoch: 1, Role: "architect", Claim: ownerClaim, IntentAt: at}
				if _, _, err := record.WantSessionAttempt(ctx, tx, attempt); err != nil {
					return err
				}
				if _, _, err := record.StartSessionAttempt(ctx, tx, attemptID, 1, wait.SessionID); err != nil {
					return err
				}
				_, _, err := record.RunSessionAttempt(ctx, tx, attemptID, 1, wait.SessionID, at)
				return err
			})
			register := func() {
				t.Helper()
				transact(func(ctx context.Context, tx pgx.Tx) error {
					registered, ok, err := record.DeclareEngineWait(ctx, tx, ownerClaim, wait)
					if err != nil || !ok || registered.State != "open" {
						t.Fatalf("register merger wait: %+v, accepted %t, error %v", registered, ok, err)
					}
					return record.MarkEngineWaitFact(ctx, tx, key, at)
				})
			}
			apply := func(seq, epoch int, factIssue, id, state string) {
				t.Helper()
				wire := fmt.Appendf(nil, `{"event_id":"dispatch-%d","event_seq":%d,"type":"session.fact_recorded","issue_key":%q,"project":"TEST","revision":%d,"run_epoch":%d,"mode":"a2","mode_epoch":1,"committed_at":%q,"payload":{"request_id":%q,"state":%q}}`,
					seq, seq, factIssue, seq, epoch, at.Add(time.Second).UTC().Format(time.RFC3339Nano), id, state)
				if _, err := applyEngineFeedEvent(ctx, w.pool, "TEST", wire); err != nil {
					t.Fatal(err)
				}
			}

			apply(11, 2, issue, request, "starting")
			apply(12, 2, issue, other, "running")
			apply(13, 1, issue, request, "running")
			apply(14, 2, "TEST-216", request, "running")
			if when == "after_declaration_before_registration" {
				apply(15, 2, issue, request, "running")
				register()
			} else {
				register()
				transact(func(ctx context.Context, tx pgx.Tx) error {
					ready, err := record.ReadyEngineWaits(ctx, tx, at.Add(time.Second))
					if err == nil && len(ready) != 0 {
						t.Fatalf("unrelated session facts woke the architect: %v", ready)
					}
					return err
				})
				apply(15, 2, issue, request, "running")
			}
			transact(func(ctx context.Context, tx pgx.Tx) error {
				ready, err := record.ReadyEngineWaits(ctx, tx, at.Add(time.Second))
				if err != nil {
					return err
				}
				if len(ready) != 1 || ready[0] != key {
					t.Fatalf("the matching running fact gave %v; want %v", ready, key)
				}
				woke, err := record.ResolveEngineWait(ctx, tx, attemptID, key.WaitID, at.Add(time.Second))
				if err == nil && !woke {
					t.Fatal("the matching running fact did not wake the declared wait")
				}
				return err
			})
		})
	}
}
