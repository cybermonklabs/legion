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

func TestEngineWaitOrderE5(t *testing.T) {
	for _, tc := range []struct {
		name, kind, selector, payload, mode string
		between                             bool
	}{
		{"merger-any-entry", "merge_queue.entry_changed", "", `"entry_id":"other","state":"building"`, "a2", true},
		{"merger-exact-entry", "merge_queue.entry_changed", "other", `"entry_id":"other","state":"building"`, "a2", false},
		{"close-basis-a1", "issue.close_basis", "", `"holds":true,"basis_revision":2,"verification_version":null`, "a1", false},
		{"close-basis-a2", "issue.close_basis", "", `"holds":true,"basis_revision":2,"verification_version":null`, "a2", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, _, _ := newEngineRequestFixture(t)
			ctx := pg.Worker(t.Context(), pg.ClassFacts)
			at := w.clockNow()
			const issue = "TEST-215"
			const attempt = "00000000-0000-4000-8000-000000000095"
			const claim = "legion-test-test-215-merger"
			wait := record.EngineWait{ID: "entry-change", AttemptID: attempt, Issue: issue, SessionID: "merger-session",
				RunEpoch: 2, ModeEpoch: 1, WaitingOn: tc.kind, DeclaredAt: at, Deadline: at.Add(time.Hour),
				DeclaredEventSeq: 10, EndsOn: []record.WaitPredicate{{Type: tc.kind, ID: tc.selector}}}
			key := record.EngineWaitKey{AttemptID: attempt, WaitID: wait.ID}
			transact := func(fn func(pgx.Tx) error) {
				t.Helper()
				if err := store.Transact(ctx, w.pool, func(_ context.Context, tx pgx.Tx) error { return fn(tx) }); err != nil {
					t.Fatal(err)
				}
			}
			apply := func(seq, epoch int, subject, payload string) {
				t.Helper()
				wire := fmt.Appendf(nil, `{"event_id":"dispatch-%d","event_seq":%d,"type":%q,"issue_key":%q,"project":"TEST","revision":%d,"run_epoch":%d,"mode":%q,"mode_epoch":1,"committed_at":%q,"payload":{%s}}`,
					seq, seq, tc.kind, subject, seq, epoch, tc.mode, at.Format(time.RFC3339Nano), payload)
				if err := w.applySequencedEngineEvent(ctx, wire); err != nil {
					t.Fatal(err)
				}
			}
			transact(func(tx pgx.Tx) error {
				if _, err := record.PutEngineIssue(ctx, tx, record.EngineIssue{IssueKey: issue, Project: "TEST", Status: "in_progress", Mode: tc.mode, RunEpoch: 2, ModeEpoch: 1, Revision: 10, AppliedEventSeq: 10}); err != nil {
					return err
				}
				if _, _, err := record.WantSessionAttempt(ctx, tx, record.SessionAttempt{ID: attempt, Issue: issue, Revision: 10,
					RunEpoch: 2, ModeEpoch: 1, Role: "merger", Claim: claim, IntentAt: at}); err != nil {
					return err
				}
				if _, _, err := record.StartSessionAttempt(ctx, tx, attempt, 1, wait.SessionID); err != nil {
					return err
				}
				_, _, err := record.RunSessionAttempt(ctx, tx, attempt, 1, wait.SessionID, at)
				return err
			})
			apply(10, 2, issue, tc.payload)
			apply(11, 2, "TEST-216", tc.payload)
			apply(12, 1, issue, tc.payload)
			if tc.selector != "" {
				apply(13, 2, issue, `"entry_id":"wrong","state":"building"`)
			}
			if tc.between {
				apply(14, 2, issue, tc.payload)
			}
			transact(func(tx pgx.Tx) error {
				if _, accepted, err := record.RegisterEngineWait(ctx, tx, wait); err != nil || !accepted {
					t.Fatalf("register wait: %t, %v", accepted, err)
				}
				return record.MarkEngineWaitFact(ctx, tx, key, at)
			})
			if !tc.between {
				transact(func(tx pgx.Tx) error {
					ready, err := record.ReadyEngineWaits(ctx, tx, at)
					if err == nil && len(ready) != 0 {
						t.Fatalf("a wrong issue, stale run, old sequence or wrong entry woke %v", ready)
					}
					return err
				})
				apply(14, 2, issue, tc.payload)
			}
			transact(func(tx pgx.Tx) error {
				ready, err := record.ReadyEngineWaits(ctx, tx, at)
				if err != nil || len(ready) != 1 || ready[0] != key {
					t.Fatalf("before the deadline, matching %s gave %v (%v); want %v", tc.kind, ready, err, key)
				}
				if woke, err := record.ResolveEngineWait(ctx, tx, attempt, wait.ID, at); err != nil || !woke {
					t.Fatalf("resolve %s wait: %t, %v", tc.kind, woke, err)
				}
				return nil
			})
		})
	}
}
