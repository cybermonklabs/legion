//go:build testhooks

package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/goingplan"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

func TestSignedCookieCommandUndoRechecksAfterTheIssueLock(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, change string
		args         []any
		wantStatus   int
		wantReversal bool
	}{
		{name: "unchanged", wantStatus: http.StatusOK, wantReversal: true},
		{
			name:       "generation_revoked",
			change:     `update user_sessions set generation = generation + 1 where login = $1`,
			args:       []any{commandWitnessAlice},
			wantStatus: http.StatusConflict,
		},
		{
			name:       "issue_hidden",
			change:     `update projects set visibility = 'private', owner = $1 where key = $2`,
			args:       []any{commandWitnessBob, commandWitnessProject},
			wantStatus: http.StatusOK,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newCookieCommandWitness(t, storetest.Open(t), true)
			issue := createTestIssue(t, w.alice, commandWitnessProject, "Unpublished chart")
			path, client := w.propose(t, "Publish the chart title", e4Rename(t, issue, "Published chart"))
			plan := w.readPlan(t, path)
			requireCommandStatus(t, "approve the setup row", w.review(t, path, plan, commandTick{Row: 0, Tick: true}), http.StatusOK)
			applyCommandRows(t, client, plan.Run, []int{0})
			e4IssueTitle(t, w.alice, issue, "", "Published chart")
			before := w.issues(t)

			ctx := t.Context()
			holder, err := w.db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer holder.Rollback(ctx)
			if err := store.LockOwner(ctx, holder, store.IssueOwner(issue)); err != nil {
				t.Fatal(err)
			}
			responses := make(chan *httptest.ResponseRecorder, 1)
			go func() { responses <- reverseCommand(w.alice, path) }()
			storetest.WaitForSessionBehind(t, w.db, holder, IssuePatchApplicationName, store.OwnerLockStatement)
			if tc.change != "" {
				if tag, err := holder.Exec(ctx, tc.change, tc.args...); err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("change the waiting caller's authority: %s (%v)", tag, err)
				}
			}
			if err := holder.Commit(ctx); err != nil {
				t.Fatal(err)
			}

			res := awaitResponse(t, responses)
			requireCommandStatus(t, "Undo after the issue lock", res, tc.wantStatus)
			var saved bool
			if err := w.db.Pool.QueryRow(ctx, `select reversal is not null from going_plan_landings
				where run_id = $1::uuid and plan = $2 and row = 0`, plan.Run, plan.Number).Scan(&saved); err != nil || saved != tc.wantReversal {
				t.Errorf("Undo receipt saved=%t, want %t (%v)", saved, tc.wantReversal, err)
			}
			if tc.wantReversal {
				undo := decodeBody[goingplan.Undo](t, res)
				if undo.Run != plan.Run || len(undo.Lines) != 1 || undo.Lines[0].Plan != plan.Number || undo.Lines[0].Row != 0 ||
					len(undo.Lines[0].Fields) != 1 || undo.Lines[0].Fields[0].Field != "title" || !undo.Lines[0].Fields[0].OK {
					t.Fatalf("Undo did not reverse the landed title: %s", res.Body)
				}
				e4IssueTitle(t, w.alice, issue, "", "Unpublished chart")
				return
			}

			w.unchanged(t, before)
			if tc.wantStatus == http.StatusOK {
				undo := decodeBody[goingplan.Undo](t, res)
				if undo.Run != plan.Run || len(undo.Lines) != 0 {
					t.Fatalf("Undo exposed a now-hidden issue's row: %s", res.Body)
				}
			} else if refusal := decodeBody[struct{ Code string }](t, res); refusal.Code != apicode.GoingPlanChanged.Name() {
				t.Fatalf("Undo after revocation returned the wrong refusal: %s", res.Body)
			}
		})
	}
}
