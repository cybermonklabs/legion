package api

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestCommandReviewAndReversalAreOwnerScopedAndReplaySafe(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	issue := createTestIssue(t, w.alice, commandWitnessProject, "Unpublished chart")
	path, client := w.propose(t, "Publish the chart title", e4Rename(t, issue, "Published chart"))
	plan := w.readPlan(t, path)
	before := w.issues(t)
	review := map[string]any{
		"decision": "approve", "plan": plan.Number, "version": plan.Version,
		"rows": []commandTick{{Row: 0, Tick: true}},
	}
	requireCommandStatus(t, "another signed-in person cannot approve", dispatchRequest(t, w.bob, http.MethodPut, path+"/plan-review", review, ""), http.StatusNotFound)
	review["version"] = "not-the-presented-version"
	requireCommandStatus(t, "wrong plan version", dispatchRequest(t, w.alice, http.MethodPut, path+"/plan-review", review, ""), http.StatusConflict)
	w.unchanged(t, before)

	tick := commandTick{Row: 0, Tick: true}
	requireCommandStatus(t, "approve the presented version", w.review(t, path, plan, tick), http.StatusOK)
	requireCommandStatus(t, "the old approval cannot release the rows twice", w.review(t, path, plan, tick), http.StatusConflict)
	run, step := claimCommandRows(t, client, plan.Run, []int{0})
	row := run.Rows[0]
	req := agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken, Step: step, Call: 1,
		Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments}
	first, err := client.Call(t.Context(), req)
	if err != nil || first.Status != http.StatusOK {
		t.Fatalf("approved call: %d %s (%v)", first.Status, first.Body, err)
	}
	e4IssueTitle(t, w.alice, issue, "", "Published chart")
	after := w.issues(t)
	replay, err := client.Call(t.Context(), req)
	if err != nil || replay.Status != first.Status || !bytes.Equal(replay.Body, first.Body) {
		t.Fatalf("same worker call did not replay its answer: %+v (%v)", replay, err)
	}
	req.Call++
	_, err = client.Call(t.Context(), req)
	requireAgentCode(t, err, agentwire.CodeWriteNotApproved)
	w.unchanged(t, after)
	if err := client.End(t.Context(), agentwire.EndRequest{Run: run.ID, LeaseToken: run.LeaseToken, State: agentwire.StateDone}); err != nil {
		t.Fatal(err)
	}
	undoable := func(want bool) {
		t.Helper()
		res := dispatchRequest(t, w.alice, http.MethodGet, path, nil, "")
		requireCommandStatus(t, "read run", res, http.StatusOK)
		var got struct{ Undoable bool }
		if err := json.Unmarshal(res.Body.Bytes(), &got); err != nil || got.Undoable != want {
			t.Fatalf("run undoable = %t, want %t: %s (%v)", got.Undoable, want, res.Body, err)
		}
	}
	undoable(true)
	requireCommandStatus(t, "another signed-in person cannot undo", reverseCommand(w.bob, path), http.StatusNotFound)
	w.unchanged(t, after)
	undo := reverseCommand(w.alice, path)
	requireCommandStatus(t, "undo one's own command", undo, http.StatusOK)
	e4IssueTitle(t, w.alice, issue, "", "Unpublished chart")
	reversed := w.issues(t)
	undoable(false)
	again := reverseCommand(w.alice, path)
	requireCommandStatus(t, "repeat reversal", again, http.StatusOK)
	if !bytes.Equal(undo.Body.Bytes(), again.Body.Bytes()) {
		t.Fatalf("repeated Undo changed its receipt: first %s; again %s", undo.Body, again.Body)
	}
	w.unchanged(t, reversed)
}

func TestKeyedCommandReplayChecksProjectVisibility(t *testing.T) {
	t.Parallel()
	for _, route := range []string{"plan-review", "reversal"} {
		t.Run(route, func(t *testing.T) {
			const (
				project = "VAULT"
				prior   = "Private chart marker before review"
				changed = "Private chart marker after review"
				key     = "private-command-replay"
			)
			w := newCommandWitness(t)
			issue := createTestIssue(t, w.bob, project, prior)
			seedExec(t, w.db, "make the target private", `update projects set owner=$1, visibility='private' where key=$2`,
				commandWitnessBob, project)
			seedMember(t, w.db, w.server.deps, commandWitnessAlice, "full", project)

			path, client := w.propose(t, "Rename the chart", e4Rename(t, issue, changed))
			plan := w.readPlan(t, path)
			var body any = map[string]any{
				"decision": "approve", "plan": plan.Number, "version": plan.Version, "rows": []commandTick{{Row: 0, Tick: true}},
			}
			if route == "reversal" {
				requireCommandStatus(t, "approve the real edit", w.review(t, path, plan, commandTick{Row: 0, Tick: true}), http.StatusOK)
				applyCommandRows(t, client, plan.Run, []int{0})
				e4IssueTitle(t, w.bob, issue, "", changed)
				requireCommandStatus(t, "edit the applied title", dispatchRequest(t, w.bob, http.MethodPatch,
					"/api/v2/issues/"+issue, map[string]string{"title": "Private chart marker from later edit"}, ""), http.StatusOK)
				body = nil
			}
			send := func(t *testing.T, caller http.Handler) *httptest.ResponseRecorder {
				t.Helper()
				if body == nil {
					req := httptest.NewRequest(http.MethodPut, path+"/"+route, nil)
					req.Header.Set(contracts.IdempotencyKeyHeader, key)
					res := httptest.NewRecorder()
					caller.ServeHTTP(res, req)
					return res
				}
				return keyedRequest(t, caller, http.MethodPut, path+"/"+route, body, "", key)
			}
			first := send(t, w.alice)
			requireCommandStatus(t, "first keyed write with live project access", first, http.StatusOK)
			if first.Header().Get(contracts.IdempotencyKeyHeader) != key || replayed(first) {
				t.Fatal("first write must use the request key without replaying")
			}
			if route == "plan-review" {
				approved := decodeBody[goingplan.Plan](t, first)
				if approved.State != "approved" || len(approved.Rows) != 1 || approved.Rows[0].Item != issue ||
					!bytes.Contains(approved.Rows[0].Before, []byte(prior)) || !bytes.Contains(approved.Rows[0].After, []byte(changed)) {
					t.Fatalf("approval did not return the private target and both title markers: %s", first.Body)
				}
			} else {
				undo := decodeBody[goingplan.Undo](t, first)
				if len(undo.Lines) != 1 || undo.Lines[0].Row != 0 || len(undo.Lines[0].Fields) != 1 {
					t.Fatalf("first reversal did not return a receipt for the landed row: %s", first.Body)
				}
				field := undo.Lines[0].Fields[0]
				if field.Field != "title" || field.OK || field.By == nil || field.By.ID != commandWitnessBob {
					t.Fatalf("receipt did not name the later writer of the private title: %s", first.Body)
				}
			}

			snapshot := func(t *testing.T) string {
				t.Helper()
				var state string
				err := w.db.Pool.QueryRow(t.Context(), `select jsonb_build_array(
					(select to_jsonb(i) from issues i where key=$2),
					(select count(*) from events where issue_key=$2),
					(select state from going_runs where id=$1::uuid),
					(select jsonb_agg(p order by p.plan) from going_plans p where run_id=$1::uuid),
					(select jsonb_agg(r order by r.plan, r.row) from going_plan_rows r where run_id=$1::uuid),
					(select count(*) from going_run_events where run_id=$1::uuid),
					(select jsonb_agg(l order by l.plan, l.row) from going_plan_landings l where run_id=$1::uuid)
				)::text`, plan.Run, issue).Scan(&state)
				if err != nil {
					t.Fatalf("read the issue, plan, effects and events: %v", err)
				}
				return state
			}
			before := snapshot(t)
			checkNoPrivateData := func(t *testing.T, res *httptest.ResponseRecorder) {
				t.Helper()
				for _, marker := range []string{issue, prior, changed, commandWitnessBob} {
					if bytes.Contains(res.Body.Bytes(), []byte(marker)) {
						t.Errorf("response disclosed private data %q: HTTP %d (replayed=%t)", marker, res.Code, replayed(res))
					}
				}
			}
			t.Run("forged_cookie", func(t *testing.T) {
				forged := *w.aliceCookie
				at := strings.LastIndexByte(forged.Value, '.') + 1
				digit := "0"
				if forged.Value[at] == '0' {
					digit = "1"
				}
				forged.Value = forged.Value[:at] + digit + forged.Value[at+1:]
				caller := http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
					req.AddCookie(&forged)
					w.handler.ServeHTTP(rw, req.WithContext(t.Context()))
				})
				res := send(t, caller)
				requireCommandStatus(t, "forged cookie with unchanged project access", res, http.StatusUnauthorized)
				checkNoPrivateData(t, res)
				if replayed(res) {
					t.Fatal("the forged cookie reached the kept answer")
				}
			})
			t.Run("unchanged_project_access", func(t *testing.T) {
				again := send(t, w.alice)
				requireCommandStatus(t, "same owner and key before revocation", again, http.StatusOK)
				if !replayed(again) || !bytes.Equal(again.Body.Bytes(), first.Body.Bytes()) {
					t.Fatalf("the unrevoked owner did not replay the saved answer: %s", again.Body)
				}
			})
			t.Run("project_access_revoked", func(t *testing.T) {
				tag, err := w.db.Pool.Exec(t.Context(), `delete from project_access
					where project_key=$1 and principal_kind='person' and principal=$2`, project, commandWitnessAlice)
				if err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("remove only the run owner's project access: %s (%v)", tag, err)
				}
				hidden := dispatchRequest(t, w.alice, http.MethodGet, path+"/plan", nil, "")
				requireCommandStatus(t, "the canonical plan read hides the private target", hidden, http.StatusNotFound)
				checkNoPrivateData(t, hidden)
				if code, _ := refusalOf(t, hidden); code != apicode.GoingPlanNotFound.Name() {
					t.Fatalf("the canonical plan read returned the wrong refusal: %s", hidden.Body)
				}
				run := dispatchRequest(t, w.alice, http.MethodGet, path, nil, "")
				requireCommandStatus(t, "the same cookie still reads its own run", run, http.StatusOK)
				checkNoPrivateData(t, run)
				owned := decodeBody[goingRunWithPlan](t, run)
				if owned.Run.ID != plan.Run || owned.Plan != nil {
					t.Fatalf("the signed-in owner must still see the run without its private plan: %s", run.Body)
				}
				if route == "reversal" {
					live := reverseCommand(w.alice, path)
					requireCommandStatus(t, "the unkeyed reversal hides the saved receipt", live, http.StatusOK)
					if undo := decodeBody[goingplan.Undo](t, live); undo.Run != plan.Run || len(undo.Lines) != 0 {
						t.Fatalf("unkeyed reversal did not hide the private receipt: %s", live.Body)
					}
				}

				again := send(t, w.alice)
				checkNoPrivateData(t, again)
				if replayed(again) {
					t.Error("the refusal sent a stored replay header")
				}
				if route == "reversal" {
					requireCommandStatus(t, "the keyed reversal refuses the private receipt", again, http.StatusNotFound)
					if code, _ := refusalOf(t, again); code != apicode.GoingRunNotFound.Name() {
						t.Fatalf("reversal did not give the opaque run refusal: %s", again.Body)
					}
					req := httptest.NewRequest(http.MethodPut, path+"/reversal", nil)
					req.Header.Set(contracts.IdempotencyKeyHeader, key+"-empty")
					empty := httptest.NewRecorder()
					w.alice.ServeHTTP(empty, req)
					requireCommandStatus(t, "fresh key keeps only an empty receipt", empty, http.StatusOK)
					if undo := decodeBody[goingplan.Undo](t, empty); undo.Run != plan.Run || len(undo.Lines) != 0 {
						t.Fatalf("fresh key returned the hidden receipt: %s", empty.Body)
					}
					repeat := httptest.NewRecorder()
					w.alice.ServeHTTP(repeat, req.Clone(t.Context()))
					requireCommandStatus(t, "replay an empty receipt without disclosing the hidden effect", repeat, http.StatusOK)
					if !replayed(repeat) || !bytes.Equal(repeat.Body.Bytes(), empty.Body.Bytes()) {
						t.Fatalf("empty receipt did not replay unchanged: %s", repeat.Body)
					}
					return
				}
				switch again.Code {
				case http.StatusForbidden, http.StatusNotFound:
				case http.StatusOK:
					t.Errorf("revoked plan review replay succeeded: HTTP %d (replayed=%t)", again.Code, replayed(again))
				default:
					t.Errorf("revoked replay did not give an access refusal: HTTP %d %s", again.Code, again.Body)
				}
			})
			if after := snapshot(t); after != before {
				t.Errorf("replays changed the issue, plan, effects or events:\nbefore %s\nafter  %s", before, after)
			}
		})
	}
}

func TestKeyedReversalChecksTheRelationshipsOfItsHeldRows(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, field string
		hideFirst   bool
		want        int
	}{
		{name: "unrelated_hidden_row", field: "title", hideFirst: true, want: http.StatusOK},
		{name: "visible_row_does_not_mask_hidden_row", field: "title", want: http.StatusNotFound},
		{name: "hidden_parent_on_visible_row", field: "parent", want: http.StatusNotFound},
		{name: "hidden_blocker_on_visible_row", field: "blocked_by", want: http.StatusNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const project = "VAULT"
			w := newCommandWitness(t)
			private := createTestIssue(t, w.bob, project, "Private target")
			public := createTestIssue(t, w.alice, commandWitnessProject, "Public target")
			seedExec(t, w.db, "make the target private", `update projects set owner=$1, visibility='private' where key=$2`,
				commandWitnessBob, project)
			seedMember(t, w.db, w.server.deps, commandWitnessAlice, "full", project)

			changes := []agentwire.PlanChange{e4Rename(t, public, "New public title"), e4Rename(t, private, "New private title")}
			rows := []int{0, 1}
			ticks := []commandTick{{Row: 0, Tick: true}, {Row: 1, Tick: true}}
			switch tc.field {
			case "parent":
				changes = []agentwire.PlanChange{{Tool: "dispatch_issue_update",
					Arguments: commandJSON(t, map[string]string{"issue": public, "parent": private})}}
				rows, ticks = rows[:1], ticks[:1]
			case "blocked_by":
				changes = []agentwire.PlanChange{{Tool: "dispatch_issue_blocker_add",
					Arguments: commandJSON(t, map[string]any{"issue": public, "blocked_by": []string{private}})}}
				rows, ticks = rows[:1], ticks[:1]
			}
			path, client := w.propose(t, "Change the targets", changes...)
			plan := w.readPlan(t, path)
			requireCommandStatus(t, "approve the real edits", w.review(t, path, plan, ticks...), http.StatusOK)
			applyCommandRows(t, client, plan.Run, rows)

			revoke := func() {
				t.Helper()
				tag, err := w.db.Pool.Exec(t.Context(), `delete from project_access
					where project_key=$1 and principal_kind='person' and principal=$2`, project, commandWitnessAlice)
				if err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("revoke the run owner's private project access: %s (%v)", tag, err)
				}
			}
			if tc.hideFirst {
				revoke()
			}
			send := func() *httptest.ResponseRecorder {
				req := httptest.NewRequest(http.MethodPut, path+"/reversal", nil)
				req.Header.Set(contracts.IdempotencyKeyHeader, "reverse-visible-row")
				res := httptest.NewRecorder()
				w.alice.ServeHTTP(res, req)
				return res
			}
			first := send()
			requireCommandStatus(t, "first reversal", first, http.StatusOK)
			undone := decodeBody[goingplan.Undo](t, first)
			wantRows := 1
			if tc.field == "title" && !tc.hideFirst {
				wantRows = 2
			}
			if undone.Run != plan.Run || len(undone.Lines) != wantRows {
				t.Fatalf("first reversal did not return %d rows: %s", wantRows, first.Body)
			}
			for i, line := range undone.Lines {
				if line.Row != wantRows-1-i || len(line.Fields) != 1 || line.Fields[0].Field != tc.field || !line.Fields[0].OK {
					t.Fatalf("first reversal did not return the succeeded rows newest first: %s", first.Body)
				}
			}
			if !tc.hideFirst {
				revoke()
			}
			requireCommandStatus(t, "the source issue is still visible", dispatchRequest(
				t, w.alice, http.MethodGet, "/api/v2/issues/"+public, nil, ""), http.StatusOK)
			hidden := dispatchRequest(t, w.alice, http.MethodGet, path+"/plan", nil, "")
			requireCommandStatus(t, "the live plan refuses its hidden target", hidden, http.StatusNotFound)
			if code, _ := refusalOf(t, hidden); code != apicode.GoingPlanNotFound.Name() ||
				bytes.Contains(hidden.Body.Bytes(), []byte(private)) {
				t.Fatalf("the live plan did not hide the private target: %s", hidden.Body)
			}
			repeat := send()
			requireCommandStatus(t, "replay after the private target became hidden", repeat, tc.want)
			if tc.want == http.StatusNotFound {
				if replayed(repeat) || bytes.Contains(repeat.Body.Bytes(), []byte(private)) {
					t.Fatalf("refusal exposed the stored receipt: %s", repeat.Body)
				}
			} else {
				if !replayed(repeat) || !bytes.Equal(repeat.Body.Bytes(), first.Body.Bytes()) {
					t.Fatalf("the already-reversed public row did not replay unchanged: %s", repeat.Body)
				}
			}
		})
	}
}

func TestKeyedReversalAgreesWithFirstReceiptVisibility(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		revoke, mixed bool
	}{
		{name: "hidden_source_parent", revoke: true},
		{name: "visible_source_parent"},
		{name: "hidden_source_parent_with_visible_row", revoke: true, mixed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const project = "VAULT"
			const key = "reverse-cleared-parent"
			w := newCommandWitness(t)
			parent := createTestIssue(t, w.bob, project, "Private parent")
			child := createTestIssue(t, w.alice, commandWitnessProject, "Public child")
			requireCommandStatus(t, "seed the parent edge before restricting its project", dispatchRequest(
				t, w.alice, http.MethodPatch, "/api/v2/issues/"+child, map[string]string{"parent": parent}, ""), http.StatusOK)
			seedExec(t, w.db, "make the parent private", `update projects set owner=$1, visibility='private' where key=$2`,
				commandWitnessBob, project)
			seedMember(t, w.db, w.server.deps, commandWitnessAlice, "full", project)

			changes := []agentwire.PlanChange{{
				Tool:      "dispatch_issue_update",
				Arguments: commandJSON(t, map[string]any{"issue": child, "parent": nil}),
			}}
			ticks := []commandTick{{Row: 0, Tick: true}}
			rows := []int{0}
			var sibling string
			if tc.mixed {
				sibling = w.newChild(t, "Public sibling", "")
				changes = append(changes, e4Rename(t, sibling, "Renamed sibling"))
				ticks = append(ticks, commandTick{Row: 1, Tick: true})
				rows = append(rows, 1)
			}
			path, client := w.propose(t, "Update the public child", changes...)
			plan := w.readPlan(t, path)
			if len(plan.Rows) != len(changes) || !bytes.Contains(plan.Rows[0].Observation.Before, []byte(parent)) {
				t.Fatalf("the approved row must start with the visible parent: %+v", plan.Rows)
			}
			requireCommandStatus(t, "approve the edits", w.review(t, path, plan, ticks...), http.StatusOK)
			applyCommandRows(t, client, plan.Run, rows)
			var original, applied *string
			if err := w.db.Pool.QueryRow(t.Context(), `select effect->'before'->>'parent', effect->'after'->>'parent'
				from going_plan_landings where run_id=$1::uuid and plan=$2 and row=0`, plan.Run, plan.Number).
				Scan(&original, &applied); err != nil || original == nil || *original != parent || applied != nil {
				t.Fatalf("the landed row did not record clearing parent %s: before=%v, after=%v (%v)", parent, original, applied, err)
			}
			before := w.issues(t)
			if len(before) != len(changes) || before[0].key != child || before[0].parent != "" {
				t.Fatalf("the landed edit did not clear the child's parent: %+v", before)
			}
			if tc.revoke {
				tag, err := w.db.Pool.Exec(t.Context(), `delete from project_access
					where project_key=$1 and principal_kind='person' and principal=$2`, project, commandWitnessAlice)
				if err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("revoke only the run owner's private project access: %s (%v)", tag, err)
				}
				res := dispatchRequest(t, w.alice, http.MethodGet, path+"/plan", nil, "")
				requireCommandStatus(t, "the live plan still shows the public issue", res, http.StatusOK)
				shown := decodeBody[goingplan.Plan](t, res)
				if len(shown.Rows) != len(changes) || shown.Rows[0].Observation.Issue != child ||
					!bytes.Contains(shown.Rows[0].Observation.Before, []byte(`"parent":null`)) ||
					bytes.Contains(res.Body.Bytes(), []byte(parent)) {
					t.Fatalf("the live plan did not redact the source-only parent: %s", res.Body)
				}
			}
			requireCommandStatus(t, "the same signed-in owner can still read the run",
				dispatchRequest(t, w.alice, http.MethodGet, path, nil, ""), http.StatusOK)

			send := func() *httptest.ResponseRecorder {
				req := httptest.NewRequest(http.MethodPut, path+"/reversal", nil)
				req.Header.Set(contracts.IdempotencyKeyHeader, key)
				res := httptest.NewRecorder()
				w.alice.ServeHTTP(res, req)
				return res
			}
			first := send()
			afterFirst := w.issues(t)
			repeat := send()
			if first.Code != http.StatusOK || repeat.Code != http.StatusOK ||
				!bytes.Equal(first.Body.Bytes(), repeat.Body.Bytes()) || replayed(first) || !replayed(repeat) ||
				first.Header().Get(contracts.IdempotencyKeyHeader) != key || repeat.Header().Get(contracts.IdempotencyKeyHeader) != key {
				t.Fatalf("first and same-key Undo did not agree: first HTTP %d %s; repeat HTTP %d %s",
					first.Code, first.Body, repeat.Code, repeat.Body)
			}
			undo := decodeBody[goingplan.Undo](t, first)
			if undo.Run != plan.Run {
				t.Fatalf("Undo returned a receipt for the wrong run: %s", first.Body)
			}
			if tc.mixed {
				if len(undo.Lines) != 1 || undo.Lines[0].Plan != plan.Number || undo.Lines[0].Row != 1 ||
					len(undo.Lines[0].Fields) != 1 || undo.Lines[0].Fields[0].Field != "title" || !undo.Lines[0].Fields[0].OK {
					t.Fatalf("Undo did not keep only the visible title reversal: %s", first.Body)
				}
				if len(afterFirst) != 2 || afterFirst[0].key != child || afterFirst[0].parent != "" {
					t.Fatalf("Undo did not restore the title without the hidden parent: %+v", afterFirst)
				}
				e4IssueTitle(t, w.alice, sibling, "", "Public sibling")
			} else if tc.revoke {
				if len(undo.Lines) != 0 {
					t.Fatalf("Undo returned a row whose source-only parent is hidden: %s", first.Body)
				}
				w.unchanged(t, before)
			} else {
				if len(undo.Lines) != 1 || undo.Lines[0].Plan != plan.Number || undo.Lines[0].Row != 0 ||
					len(undo.Lines[0].Fields) != 1 || undo.Lines[0].Fields[0].Field != "parent" || !undo.Lines[0].Fields[0].OK {
					t.Fatalf("Undo did not report restoring the visible parent: %s", first.Body)
				}
				if len(afterFirst) != 1 || afterFirst[0].key != child || afterFirst[0].parent != parent {
					t.Fatalf("Undo did not restore the visible parent: %+v", afterFirst)
				}
			}
			w.unchanged(t, afterFirst)
		})
	}
}

func TestCommandRejectionDoesNotReleaseRows(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	issue := createTestIssue(t, w.alice, commandWitnessProject, "Unpublished chart")
	path, _ := w.propose(t, "Publish the chart title", e4Rename(t, issue, "Published chart"))
	plan := w.readPlan(t, path)
	before := w.issues(t)
	res := dispatchRequest(t, w.alice, http.MethodPut, path+"/plan-review", map[string]any{
		"decision": "reject", "plan": plan.Number, "version": plan.Version,
	}, "")
	requireCommandStatus(t, "reject review", res, http.StatusOK)
	if got := w.readPlan(t, path); got.State != "rejected" || got.Rows[0].State != "skipped" {
		t.Fatalf("rejected review did not settle the plan: %+v", got)
	}
	requireCommandStatus(t, "rejected plan cannot later be approved", w.review(t, path, plan, commandTick{Row: 0, Tick: true}), http.StatusConflict)
	w.unchanged(t, before)
}

func TestApprovedCommandResumesAfterLeaseLossBeforeSavingTheStep(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	first := createTestIssue(t, w.alice, commandWitnessProject, "First chart")
	second := w.newChild(t, "Second chart", first)
	path, client := w.propose(t, "Publish both charts",
		e4Rename(t, first, "First public chart"), e4Rename(t, second, "Second public chart"))
	plan := w.readPlan(t, path)
	requireCommandStatus(t, "approve both rows", w.review(t, path, plan, commandTick{Row: 0, Tick: true}, commandTick{Row: 1, Tick: true}), http.StatusOK)
	run, step := claimCommandRows(t, client, plan.Run, []int{0, 1})
	initial := run.Rows[0]
	req := agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken, Step: step, Call: 1,
		Kind: agentwire.KindRoute, Row: &initial.PlanRow, Tool: initial.Tool, Arguments: initial.Arguments}
	answer, err := client.Call(t.Context(), req)
	if err != nil || answer.Status != http.StatusOK {
		t.Fatalf("apply first row: %d %s (%v)", answer.Status, answer.Body, err)
	}
	after := w.issues(t)
	if err := goingrun.ReleaseClaim(t.Context(), w.db.Pool, run.ID, run.LeaseToken); err != nil {
		t.Fatal(err)
	}
	resumed, nextStep := claimCommandRows(t, client, plan.Run, []int{1})
	if resumed.LeaseToken == run.LeaseToken || nextStep <= step {
		t.Fatalf("takeover did not advance the lease and call key: old step %d, next %d", step, nextStep)
	}
	req.LeaseToken = resumed.LeaseToken
	if replay, err := client.Call(t.Context(), req); err != nil || replay.Status != http.StatusOK {
		t.Fatalf("replay after takeover: %d %s (%v)", replay.Status, replay.Body, err)
	}
	w.unchanged(t, after)
	row := resumed.Rows[0]
	res, err := client.Call(t.Context(), agentwire.CallRequest{Run: run.ID, LeaseToken: resumed.LeaseToken,
		Step: nextStep, Call: 1, Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments})
	if err != nil || res.Status != http.StatusOK {
		t.Fatalf("apply remaining row: %d %s (%v)", res.Status, res.Body, err)
	}
	e4IssueTitle(t, w.alice, first, "", "First public chart")
	e4IssueTitle(t, w.alice, second, "", "Second public chart")
	var writes, effects int
	err = w.db.Pool.QueryRow(t.Context(), `select
		(select count(*) from events where issue_key in ($2, $3) and type = 'issue.updated'
		  and actor->>'id' = 'alice@d.example' and actor->'act'->>'run' = $1::text),
		(select count(*) from going_plan_landings where run_id = $1::uuid and effect is not null)`,
		plan.Run, first, second).Scan(&writes, &effects)
	if err != nil || writes != 2 || effects != 2 {
		t.Fatalf("expected two canonical actor-marked writes and two committed effects: %d and %d (%v)", writes, effects, err)
	}
}

func TestApprovedCommandChecksTheIssueAgainAfterReview(t *testing.T) {
	t.Parallel()
	w := newHeaderCommandWitness(t)
	issue := createTestIssue(t, w.alice, commandWitnessProject, "Unpublished chart")
	path, client := w.propose(t, "Publish the chart title", e4Rename(t, issue, "Published chart"))
	plan := w.readPlan(t, path)
	requireCommandStatus(t, "approve plan", w.review(t, path, plan, commandTick{Row: 0, Tick: true}), http.StatusOK)
	run, step := claimCommandRows(t, client, plan.Run, []int{0})
	requireCommandStatus(t, "Bob edits after approval", dispatchRequest(t, w.bob, http.MethodPatch,
		"/api/v2/issues/"+issue, map[string]string{"title": "Bob's corrected chart"}, ""), http.StatusOK)
	before := w.issues(t)
	row := run.Rows[0]
	_, err := client.Call(t.Context(), agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken,
		Step: step, Call: 1, Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments})
	requireAgentCode(t, err, agentwire.CodeRowWaits)
	w.unchanged(t, before)
	fresh := w.readPlan(t, path)
	if fresh.Run != run.ID || fresh.Number != plan.Number || fresh.State != "waiting" ||
		fresh.Version == plan.Version || len(fresh.Rows) != 1 || fresh.Rows[0].State != "waiting" ||
		!bytes.Contains(fresh.Rows[0].Before, []byte("Bob's corrected chart")) {
		t.Fatalf("the row must show the intervening edit without applying: %+v", fresh)
	}
	var state string
	var leaseCleared bool
	if err := w.db.Pool.QueryRow(t.Context(), `select state,
		lease_owner is null and lease_token is null and lease_ends_at is null
		from going_runs where id = $1::uuid`, run.ID).Scan(&state, &leaseCleared); err != nil {
		t.Fatal(err)
	}
	if state != "waiting" || !leaseCleared {
		t.Errorf("refreshed run state = %q, lease cleared = %t; want waiting with no lease", state, leaseCleared)
	}
	claim, err := goingrun.Claim(t.Context(), w.db.Pool, "command-refresh-before-review", 1)
	if err != nil || claim != nil {
		t.Fatalf("worker claimed the run before its fresh review: %+v (%v)", claim, err)
	}
	err = client.End(t.Context(), agentwire.EndRequest{Run: run.ID, LeaseToken: run.LeaseToken, State: agentwire.StateDone})
	requireAgentCode(t, err, agentwire.CodeStaleLease)
	w.unchanged(t, before)

	tick := commandTick{Row: 0, Tick: true}
	requireCommandStatus(t, "owner cannot approve the superseded version", w.review(t, path, plan, tick), http.StatusConflict)
	requireCommandStatus(t, "owner approves the refreshed version", w.review(t, path, fresh, tick), http.StatusOK)
	resumed, resumedStep := claimCommandRows(t, client, run.ID, []int{0})
	if resumed.LeaseToken == run.LeaseToken {
		t.Fatal("the reviewed run resumed under the superseded lease")
	}
	reviewed := resumed.Rows[0]
	answer, err := client.Call(t.Context(), agentwire.CallRequest{Run: resumed.ID, LeaseToken: resumed.LeaseToken,
		Step: resumedStep, Call: 1, Kind: agentwire.KindRoute, Row: &reviewed.PlanRow, Tool: reviewed.Tool, Arguments: reviewed.Arguments})
	if err != nil || answer.Status != http.StatusOK || answer.Cut {
		t.Fatalf("apply the refreshed row: HTTP %d %s (%v)", answer.Status, answer.Body, err)
	}
	e4IssueTitle(t, w.alice, issue, "", "Published chart")
	if err := client.End(t.Context(), agentwire.EndRequest{Run: resumed.ID, LeaseToken: resumed.LeaseToken, State: agentwire.StateDone}); err != nil {
		t.Fatal(err)
	}
}

func TestCommandReviewReleasesOnlyExplicitlyTickedRows(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		ticks []commandTick
	}{
		{name: "only_first_row_released", ticks: []commandTick{{Row: 0, Tick: true}, {Row: 2, Tick: true}}},
		{name: "no_rows_sent"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newHeaderCommandWitness(t)
			first := createTestIssue(t, w.alice, commandWitnessProject, "First chart")
			second := w.newChild(t, "Second chart", first)
			change0 := e4Rename(t, first, "First public chart")
			change1 := e4Rename(t, second, "Second public chart")
			third := w.newChild(t, "Third chart", first)
			change2 := e4Rename(t, third, "Third public chart", 1)
			path, client := w.propose(t, "Publish the three charts", change0, change1, change2)
			plan := w.readPlan(t, path)
			before := w.issues(t)
			res := w.review(t, path, plan, tc.ticks...)
			w.unchanged(t, before)

			if len(tc.ticks) == 0 {
				if res.Code == http.StatusBadRequest {
					if got := decodeBody[struct{ Code string }](t, res).Code; got != apicode.GoingPlanReviewInput.Name() {
						t.Fatalf("empty review refused for the wrong reason: %s", res.Body)
					}
				} else {
					requireCommandStatus(t, "review with no rows", res, http.StatusOK)
				}
				kept := w.readPlan(t, path)
				for _, row := range kept.Rows {
					if row.State == "approved" || row.State == "done" {
						t.Errorf("empty review released row %d: %+v", row.Number, row)
					}
				}
				claim, err := goingrun.Claim(t.Context(), w.db.Pool, "command-empty-review", 1)
				if err != nil || claim != nil {
					t.Fatalf("empty review released a claimable run: %+v (%v)", claim, err)
				}
				w.unchanged(t, before)
				return
			}

			requireCommandStatus(t, "review with an explicitly ticked dependent of an omitted row", res, http.StatusOK)
			run, step := claimCommandRows(t, client, plan.Run, []int{0})
			row := run.Rows[0]
			answer, err := client.Call(t.Context(), agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken,
				Step: step, Call: 1, Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments})
			if err != nil || answer.Status != http.StatusOK || answer.Cut {
				t.Fatalf("apply the selected row: HTTP %d %s (%v)", answer.Status, answer.Body, err)
			}
			e4IssueTitle(t, w.alice, first, "", "First public chart")
			afterFirst := w.issues(t)
			_, err = client.Call(t.Context(), agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken,
				Step: step + 1, Call: 1, Kind: agentwire.KindRoute,
				Row: &agentwire.PlanRow{Plan: plan.Number, Row: 1}, Tool: change1.Tool, Arguments: change1.Arguments})
			requireAgentCode(t, err, agentwire.CodeWriteNotApproved)
			e4IssueTitle(t, w.alice, second, "", "Second chart")
			e4IssueTitle(t, w.alice, third, "", "Third chart")
			w.unchanged(t, afterFirst)
		})
	}
}

func TestSignedCookieCommandApproval(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	issue := createTestIssue(t, w.alice, commandWitnessProject, "Unpublished chart")
	path, client := w.propose(t, "Publish the chart title", e4Rename(t, issue, "Published chart"))
	plan := w.readPlan(t, path)
	before := w.issues(t)
	res := w.review(t, path, plan, commandTick{Row: 0, Tick: true})
	requireCommandStatus(t, "approve with a current signed cookie", res, http.StatusOK)
	w.unchanged(t, before)
	var sessionRecorded bool
	if err := w.db.Pool.QueryRow(t.Context(), `select coalesce(p.approver_kind = 'sign_in'
		and p.approver_generation = s.generation and p.approver_expires_at > statement_timestamp(), false)
		from going_plans p cross join user_sessions s
		where p.run_id = $1::uuid and p.plan = $2 and s.login = $3`,
		plan.Run, plan.Number, commandWitnessAlice).Scan(&sessionRecorded); err != nil || !sessionRecorded {
		t.Fatalf("approval did not record the owner's live signed session: %t (%v)", sessionRecorded, err)
	}
	applyCommandRows(t, client, plan.Run, []int{0})
	e4IssueTitle(t, w.alice, issue, "", "Published chart")
}

func TestSignedCookieCommandApprovalRechecksAfterThePlanFrame(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, revoke string
	}{
		{name: "unchanged"},
		{name: "generation_revoked", revoke: `update user_sessions set generation = generation + 1 where login = $1`},
		{name: "membership_ended", revoke: `update people set refresh_token = null, confirmed_at = null where email = $1`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newCommandWitness(t)
			issue := createTestIssue(t, w.alice, commandWitnessProject, "Unpublished chart")
			path, client := w.propose(t, "Publish the chart title", e4Rename(t, issue, "Published chart"))
			plan := w.readPlan(t, path)
			before := w.issues(t)
			ctx := t.Context()
			holder, err := w.db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer holder.Rollback(ctx)
			if _, err := holder.Exec(ctx, `lock table going_run_events in share mode`); err != nil {
				t.Fatal(err)
			}
			req := newDispatchRequest(t, http.MethodPut, path+"/plan-review", map[string]any{
				"decision": "approve", "plan": plan.Number, "version": plan.Version, "rows": []commandTick{{Row: 0, Tick: true}},
			}, "")
			responses := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				res := httptest.NewRecorder()
				w.alice.ServeHTTP(res, req)
				responses <- res
			}()
			testwait.Until(t, "the signed-in review to reach its plan frame", func() (int, bool) {
				select {
				case early := <-responses:
					t.Fatalf("review answered before reaching its frame: HTTP %d %s", early.Code, early.Body)
				default:
				}
				waiting, err := storetest.LockWaiters(ctx, holder)
				if err != nil {
					t.Fatal(err)
				}
				return waiting, waiting == 1
			})
			if tc.revoke != "" {
				if tag, err := holder.Exec(ctx, tc.revoke, commandWitnessAlice); err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("change the reviewer's sign-in: %s (%v)", tag, err)
				}
			}
			if err := holder.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			res := awaitResponse(t, responses)
			w.unchanged(t, before)
			if tc.revoke == "" {
				requireCommandStatus(t, "review with unchanged sign-in", res, http.StatusOK)
				applyCommandRows(t, client, plan.Run, []int{0})
				e4IssueTitle(t, w.alice, issue, "", "Published chart")
				return
			}
			requireCommandStatus(t, "review after its sign-in ended", res, http.StatusConflict)
			var state, version string
			var keptApproval bool
			if err := w.db.Pool.QueryRow(ctx, `select state, version, approver_kind is not null
				from going_plans where run_id = $1::uuid and plan = $2`, plan.Run, plan.Number).
				Scan(&state, &version, &keptApproval); err != nil {
				t.Fatal(err)
			}
			if state != "waiting" || version != plan.Version || keptApproval {
				t.Fatalf("refused review left a plan change: %s %s approval=%t", state, version, keptApproval)
			}
		})
	}
}

func TestSignedCookieCommandUndo(t *testing.T) {
	t.Parallel()
	w := newHeaderCommandWitness(t)
	issue := createTestIssue(t, w.alice, commandWitnessProject, "Unpublished chart")
	path, client := w.propose(t, "Publish the chart title", e4Rename(t, issue, "Published chart"))
	plan := w.readPlan(t, path)
	requireCommandStatus(t, "approve the setup row", w.review(t, path, plan, commandTick{Row: 0, Tick: true}), http.StatusOK)
	applyCommandRows(t, client, plan.Run, []int{0})
	e4IssueTitle(t, w.alice, issue, "", "Published chart")

	browser := newCookieCommandWitness(t, w.db, false)
	res := reverseCommand(browser.alice, path)
	requireCommandStatus(t, "reverse a landed issue edit with a current signed cookie", res, http.StatusOK)
	undo := decodeBody[goingplan.Undo](t, res)
	if undo.Run != plan.Run || len(undo.Lines) != 1 || undo.Lines[0].Row != 0 ||
		len(undo.Lines[0].Fields) != 1 || undo.Lines[0].Fields[0].Field != "title" || !undo.Lines[0].Fields[0].OK {
		t.Fatalf("Undo did not reverse the landed title: %s", res.Body)
	}
	e4IssueTitle(t, browser.alice, issue, "", "Unpublished chart")
}

func TestConcurrentSignedCookieCommandUndoRecordsOneEffect(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	issue := createTestIssue(t, w.alice, commandWitnessProject, "Unpublished chart")
	path, client := w.propose(t, "Publish the chart title", e4Rename(t, issue, "Published chart"))
	plan := w.readPlan(t, path)
	requireCommandStatus(t, "approve the setup row", w.review(t, path, plan, commandTick{Row: 0, Tick: true}), http.StatusOK)
	applyCommandRows(t, client, plan.Run, []int{0})
	e4IssueTitle(t, w.alice, issue, "", "Published chart")
	before := w.issues(t)
	requireCommandStatus(t, "JSON null is not a bodyless reversal", dispatchRequest(t, w.alice,
		http.MethodPut, path+"/reversal", json.RawMessage("null"), ""), http.StatusBadRequest)
	w.unchanged(t, before)

	ctx := t.Context()
	holder, err := w.db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(ctx)
	if err := store.LockOwner(ctx, holder, store.IssueOwner(issue)); err != nil {
		t.Fatal(err)
	}
	responses := make(chan *httptest.ResponseRecorder, 2)
	for range 2 {
		go func() { responses <- reverseCommand(w.alice, path) }()
	}
	testwait.Until(t, "one reversal to queue behind the issue lock while its duplicate waits for the run gate", func() (int, bool) {
		select {
		case early := <-responses:
			t.Fatalf("reversal answered before reaching its lock: HTTP %d %s", early.Code, early.Body)
		default:
		}
		waiting, err := storetest.LockWaiters(ctx, holder)
		if err != nil {
			t.Fatal(err)
		}
		return waiting, waiting == 1
	})
	if total, acquired := goingGateConnections(w.db); total != 1 || acquired != 1 {
		t.Fatalf("concurrent reversals use %d gate connections (%d acquired), want only their owner's one", total, acquired)
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	first, second := awaitResponse(t, responses), awaitResponse(t, responses)
	requireCommandStatus(t, "first concurrent reversal", first, http.StatusOK)
	requireCommandStatus(t, "second concurrent reversal", second, http.StatusOK)
	if !bytes.Equal(first.Body.Bytes(), second.Body.Bytes()) {
		t.Fatalf("concurrent reversals returned different receipts: %s vs %s", first.Body, second.Body)
	}
	e4IssueTitle(t, w.alice, issue, "", "Unpublished chart")
	var edits int
	if err := w.db.Pool.QueryRow(ctx, `select count(*) from events
		where issue_key = $1 and type = 'issue.updated' and actor->'act'->>'run' = $2`, issue, plan.Run).
		Scan(&edits); err != nil || edits != 2 {
		t.Fatalf("want one original edit and one reversal, got %d command edits (%v)", edits, err)
	}
}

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
			storetest.WaitForSessionBehind(t, w.db, holder, IssuePatchApplicationName, storetest.OwnerLockStatement)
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

func TestReversalRefusesASuppliedBodyBeforeAnyKeyRead(t *testing.T) {
	t.Parallel()
	reads := &accessCaseReads{}
	database := storetest.TracedStore(t, storetest.Open(t), reads)
	f := seedCommandDocument(t, newCookieCommandWitness(t, database, false))
	plan := f.approveDocument(t, commandDocumentWords, f.suggestChange(t), 0)
	path := commandBarRuns + "/" + plan.Run + "/reversal"
	expired, err := f.server.recordGoingRequest(t.Context(), model.Actor{Kind: "user", ID: commandWitnessAlice}, "", "An expired header run.")
	if err != nil {
		t.Fatal(err)
	}
	seedExec(t, f.db, "expire the header run", `update going_requests set ends_at = now() - interval '1 second' where id = $1::uuid`, expired.ID)
	other, err := f.server.recordGoingRequest(t.Context(), model.Actor{Kind: "user", ID: commandWitnessBob}, "", "Another person's header run.")
	if err != nil {
		t.Fatal(err)
	}
	runWindowAhead(t, f.db, other.ID)
	sendAs := func(signIn func(*http.Request), key, run string, body io.ReadCloser) (*httptest.ResponseRecorder, []sentStatement) {
		t.Helper()
		request := httptest.NewRequest(http.MethodPut, path, nil)
		request.Body = body
		signIn(request)
		if key != "" {
			request.Header.Set(contracts.IdempotencyKeyHeader, key)
		}
		if run != "" {
			request.Header.Set(contracts.GoingRunHeader, run)
		}
		request = request.WithContext(context.WithValue(t.Context(), accessCaseHandlerStatements{}, true))
		reads.take()
		answer := httptest.NewRecorder()
		f.handler.ServeHTTP(answer, request)
		return answer, reads.take()
	}
	send := func(key, run string, body io.ReadCloser) (*httptest.ResponseRecorder, []sentStatement) {
		t.Helper()
		return sendAs(func(request *http.Request) { request.AddCookie(f.aliceCookie) }, key, run, body)
	}
	keyStatements := func(sent []sentStatement) []string {
		var found []string
		for _, statement := range sent {
			if strings.Contains(statement.sql, "request_keys") || strings.Contains(statement.sql, "request_key_steps") {
				found = append(found, statement.sql)
			}
		}
		return found
	}
	const retained = "reversal-body-retained"
	first, sent := send(retained, "", http.NoBody)
	requireCommandStatus(t, "reverse the stored suggestion", first, http.StatusOK)
	if len(keyStatements(sent)) == 0 {
		t.Fatal("the admitted reversal did not reach the request-key SQL observer")
	}
	inFlightRequest := httptest.NewRequest(http.MethodPut, path, nil)
	inFlightRequest.SetPathValue("id", plan.Run)
	holdRequestKey(t, f.db, heldKey{
		login: commandWitnessAlice, key: "reversal-body-inflight",
		request: inFlightRequest, pattern: "/api/v2/going-runs/{id}/reversal",
	})
	baseline := databaseFingerprint(t, f.db)
	headers := []struct{ name, run string }{
		{"none", ""}, {"malformed", "not-a-run"}, {"missing", uuid.NewString()},
		{"expired", expired.ID}, {"wrong-author", other.ID},
	}
	keys := []string{"reversal-body-unused", "reversal-body-inflight", retained}
	for _, header := range headers {
		t.Run(header.name, func(t *testing.T) {
			for _, key := range keys {
				for _, body := range []string{"null", ""} {
					answer, sent := send(key, header.run, io.NopCloser(strings.NewReader(body)))
					if code, _ := refusalOf(t, answer); answer.Code != http.StatusBadRequest ||
						code != apicode.GoingPlanReviewInput.Name() || replayed(answer) ||
						answer.Header().Get(contracts.IdempotencyKeyHeader) != "" {
						t.Errorf("supplied reversal body under key %s: HTTP %d %s replayed=%t, want fresh 400 %s without key echo",
							key, answer.Code, answer.Body.String(), replayed(answer), apicode.GoingPlanReviewInput.Name())
					}
					if queries := keyStatements(sent); len(queries) != 0 {
						t.Errorf("supplied reversal body read request-key state before refusal: %v", queries)
					}
				}
			}
		})
	}
	unkeyed, sent := send("", expired.ID, io.NopCloser(strings.NewReader("null")))
	if code, _ := refusalOf(t, unkeyed); unkeyed.Code != http.StatusNotFound || code != apicode.GoingRequestNotFound.Name() {
		t.Fatalf("unkeyed reversal with an expired run: HTTP %d %s, want the existing run refusal", unkeyed.Code, unkeyed.Body.String())
	}
	if queries := keyStatements(sent); len(queries) != 0 {
		t.Errorf("unkeyed refused-run reversal read request-key state: %v", queries)
	}
	createProofUnchanged(t, "supplied reversal bodies", baseline, databaseFingerprint(t, f.db))
	inFlight, sent := send("reversal-body-inflight", "", http.NoBody)
	if code, _ := refusalOf(t, inFlight); inFlight.Code != http.StatusConflict || code != contracts.IdempotencyKeyInFlight {
		t.Fatalf("absent-body in-flight reversal: HTTP %d %s, want 409 KEY_IN_FLIGHT", inFlight.Code, inFlight.Body.String())
	}
	if len(keyStatements(sent)) == 0 {
		t.Fatal("the absent-body in-flight reversal did not reach the request-key SQL observer")
	}
	replay, sent := send(retained, "", http.NoBody)
	if replay.Code != first.Code || !replayed(replay) || !bytes.Equal(replay.Body.Bytes(), first.Body.Bytes()) {
		t.Fatalf("authorized absent-body reversal did not replay the first receipt: HTTP %d %s", replay.Code, replay.Body.String())
	}
	if len(keyStatements(sent)) == 0 {
		t.Fatal("the authorized replay did not reach the request-key SQL observer")
	}
	createProofUnchanged(t, "absent-body in-flight visibility and replay", baseline, databaseFingerprint(t, f.db))

	token := mintPersonalToken(t, f.alice, "", "reversal by token", []string{model.ScopePerson})
	withToken := func(request *http.Request) { request.Header.Set("Authorization", "Bearer "+token.Token) }
	for _, header := range headers {
		t.Run("personal token, "+header.name, func(t *testing.T) {
			for _, key := range keys {
				for name, body := range map[string]io.ReadCloser{
					"null": io.NopCloser(strings.NewReader("null")), "empty": io.NopCloser(strings.NewReader("")), "absent": http.NoBody,
				} {
					answer, sent := sendAs(withToken, key, header.run, body)
					if code, _ := refusalOf(t, answer); answer.Code != http.StatusForbidden || code != apicode.OAuthScopeRequired.Name() ||
						replayed(answer) || answer.Header().Get(contracts.IdempotencyKeyHeader) != "" {
						t.Errorf("a personal token's reversal with %s body under key %s: HTTP %d %s replayed=%t, want fresh 403 %s without key echo",
							name, key, answer.Code, answer.Body.String(), replayed(answer), apicode.OAuthScopeRequired.Name())
					}
					if queries := keyStatements(sent); len(queries) != 0 {
						t.Errorf("a personal token's reversal with %s body under key %s read request-key state before its refusal: %v", name, key, queries)
					}
				}
			}
		})
	}
}

func TestReversalRechecksSignInAfterTheRunHeaderRead(t *testing.T) {
	t.Parallel()
	gate, reads := storetest.NewStatementGate(), &accessCaseReads{}
	database := storetest.TracedStore(t, storetest.Open(t), multitracer.New(gate, reads))
	f := seedCommandDocument(t, newCookieCommandWitness(t, database, false))
	plan := f.approveDocument(t, commandDocumentWords, f.suggestChange(t), 0)
	header, err := f.server.recordGoingRequest(t.Context(), model.Actor{Kind: "user", ID: commandWitnessAlice}, "", "A live header run.")
	if err != nil {
		t.Fatal(err)
	}
	runWindowAhead(t, f.db, header.ID)
	createProofQuiet(t, &routeTour{database: f.db})
	baseline := databaseFingerprint(t, f.db)
	parts := strings.Split(f.aliceCookie.Value, ".")
	if len(parts) != 5 {
		t.Fatal("the fixture cookie has no current session shape")
	}
	expiry := time.Now().Add(2 * time.Second).Truncate(time.Millisecond)
	parts[3] = strconv.FormatInt(expiry.UnixMilli(), 10)
	payload := strings.Join(parts[:4], ".")
	signature := hmac.New(sha256.New, []byte("signing-key"))
	_, _ = signature.Write([]byte(payload))
	cookie := *f.aliceCookie
	cookie.Value = payload + "." + hex.EncodeToString(signature.Sum(nil))
	if _, valid := auth.VerifySession(cookie.Value, testSigningKey); !valid {
		t.Fatal("the fixture cookie must initially verify")
	}
	paused := false
	gate.Arm(func(data pgx.TraceQueryStartData) bool {
		return strings.Contains(data.SQL, "select author, now() < ends_at from going_requests")
	}, func(ctx context.Context, _ *pgx.Conn) {
		paused = true
		if _, valid := auth.VerifySession(cookie.Value, testSigningKey); !valid {
			t.Fatal("the cookie expired before the live-header read was reached")
		}
		timer := time.NewTimer(time.Until(expiry))
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-ctx.Done():
			t.Fatal("the request ended before its cookie expired")
		}
		if _, valid := auth.VerifySession(cookie.Value, testSigningKey); valid {
			t.Fatal("the cookie still verifies at its expiry")
		}
	})
	const key = "reversal-sign-in-expires-during-header"
	send := func(cookie *http.Cookie) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodPut, commandBarRuns+"/"+plan.Run+"/reversal", nil)
		request.AddCookie(cookie)
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
		request.Header.Set(contracts.GoingRunHeader, header.ID)
		answer := httptest.NewRecorder()
		f.handler.ServeHTTP(answer, request.WithContext(context.WithValue(t.Context(), accessCaseHandlerStatements{}, true)))
		return answer
	}
	reads.take()
	answer := send(&cookie)
	if !paused {
		t.Fatal("the reversal did not reach its admitted live-header read")
	}
	if code, _ := refusalOf(t, answer); answer.Code != http.StatusForbidden || code != apicode.OAuthScopeRequired.Name() {
		t.Fatalf("expired sign-in after the header read: HTTP %d %s", answer.Code, answer.Body.String())
	}
	if echoed := answer.Header().Get(contracts.IdempotencyKeyHeader); echoed != "" {
		t.Errorf("expired sign-in claimed or echoed its key: %q", echoed)
	}
	for _, statement := range reads.take() {
		if strings.Contains(statement.sql, "request_keys") || strings.Contains(statement.sql, "request_key_steps") {
			t.Errorf("expired sign-in reached request-key SQL after the header read: %s", statement.sql)
		}
	}
	var heldKeys int
	if err := f.db.Pool.QueryRow(t.Context(), `select count(*) from request_keys where login = $1 and idempotency_key = $2`, commandWitnessAlice, key).Scan(&heldKeys); err != nil {
		t.Fatal(err)
	}
	if heldKeys != 0 {
		t.Errorf("expired sign-in left %d stored request-key rows, want none", heldKeys)
	}
	createProofUnchanged(t, "expired sign-in after the live-header read", baseline, databaseFingerprint(t, f.db))
	people := peoplestore.NewPgPeopleStore(f.db.Pool, testSigningKey, nil)
	if err := people.SignIn(t.Context(), commandWitnessAlice, "fixture-refresh-token", commandWitnessAlice); err != nil {
		t.Fatal(err)
	}
	generation, err := peoplestore.NewPgSessionStore(f.db.Pool).EnsureSession(t.Context(), commandWitnessAlice)
	if err != nil {
		t.Fatal(err)
	}
	fresh, err := http.ParseSetCookie(auth.IssueSessionCookie(commandWitnessAlice, generation, testSigningKey, false))
	if err != nil {
		t.Fatal(err)
	}
	again := send(fresh)
	requireCommandStatus(t, "the same key after a new sign-in", again, http.StatusOK)
	if replayed(again) {
		t.Errorf("the reversal after a new sign-in replayed an answer: %s", again.Body.String())
	}
}

func TestAReversalWhoseWriteConflictsRunsAgainUnderItsKey(t *testing.T) {
	t.Parallel()
	w := newCookieCommandWitness(t, storetest.Open(t), true)
	issue := createTestIssue(t, w.alice, commandWitnessProject, "Unpublished chart")
	path, client := w.propose(t, "Publish the chart title", e4Rename(t, issue, "Published chart"))
	plan := w.readPlan(t, path)
	requireCommandStatus(t, "approve the setup row", w.review(t, path, plan, commandTick{Row: 0, Tick: true}), http.StatusOK)
	applyCommandRows(t, client, plan.Run, []int{0})
	e4IssueTitle(t, w.alice, issue, "", "Published chart")
	patch := "/api/v2/issues/" + issue
	fault := armTestConflict(t, w.alice, http.MethodPatch, patch, "40001", "every", store.CommitConflict, 1, "")

	const key = "one-row-reversal"
	before := tableDigests(t, w.db)
	requireWriteConflict(t, reverseCommandUnder(w.alice, path, key), key)
	if after := tableDigests(t, w.db); !maps.Equal(after, before) {
		for table, digest := range after {
			if before[table] != digest {
				t.Errorf("the reversal that conflicted changed %s", table)
			}
		}
	}
	conflicted := 0
	for _, attempt := range readTestAttempts(t, w.alice, http.MethodPatch, patch) {
		if attempt.CaseID == fault {
			conflicted++
		}
	}
	if conflicted != maxWriteAttempts {
		t.Errorf("the write of the reversal conflicted %d times, want %d", conflicted, maxWriteAttempts)
	}

	clearTestConflict(t, w.alice, fault)
	requireCommandStatus(t, "the reversal sent again", reverseCommandUnder(w.alice, path, key), http.StatusOK)
	e4IssueTitle(t, w.alice, issue, "", "Unpublished chart")
}

func TestAReversalWhoseSecondRowConflictsFinishesUnderItsKey(t *testing.T) {
	t.Parallel()
	w := newCookieCommandWitness(t, storetest.Open(t), true)
	last := createTestIssue(t, w.alice, commandWitnessProject, "Unpublished chart")
	first := w.newChild(t, "Unpublished log", last)
	path, client := w.propose(t, "Publish both titles", e4Rename(t, last, "Published chart"), e4Rename(t, first, "Published log"))
	plan := w.readPlan(t, path)
	requireCommandStatus(t, "approve the setup rows",
		w.review(t, path, plan, commandTick{Row: 0, Tick: true}, commandTick{Row: 1, Tick: true}), http.StatusOK)
	applyCommandRows(t, client, plan.Run, []int{0, 1})
	fault := armTestConflict(t, w.alice, http.MethodPatch, "/api/v2/issues/"+last, "40001", "every", store.CommitConflict, 1, "")

	const key = "two-row-reversal"
	requireWriteConflict(t, reverseCommandUnder(w.alice, path, key), key)
	e4IssueTitle(t, w.alice, first, "", "Unpublished log")
	e4IssueTitle(t, w.alice, last, "", "Published chart")

	clearTestConflict(t, w.alice, fault)
	done := reverseCommandUnder(w.alice, path, key)
	requireCommandStatus(t, "the reversal sent again", done, http.StatusOK)
	if undo := decodeBody[goingplan.Undo](t, done); len(undo.Lines) != 2 {
		t.Fatalf("the reversal sent again answers %d rows, want both: %s", len(undo.Lines), done.Body)
	}
	e4IssueTitle(t, w.alice, last, "", "Unpublished chart")
	for _, issue := range []string{first, last} {
		var edits int
		if err := w.db.Pool.QueryRow(t.Context(), `select count(*) from events
			where issue_key = $1 and type = 'issue.updated' and actor->'act'->>'run' = $2`, issue, plan.Run).
			Scan(&edits); err != nil || edits != 2 {
			t.Errorf("%s has %d edits of the command, want its change and one reversal (%v)", issue, edits, err)
		}
	}
}

func reverseCommandUnder(handler http.Handler, path, key string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodPut, path+"/reversal", nil)
	request.Header.Set(contracts.IdempotencyKeyHeader, key)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func clearTestConflict(t *testing.T, handler http.Handler, id string) {
	t.Helper()
	if clear := dispatchRequest(t, handler, http.MethodDelete, "/api/v1/writes/_test/conflicts/"+id, nil, "alice"); clear.Code != http.StatusNoContent {
		t.Fatalf("clear the conflict: %d %s", clear.Code, clear.Body)
	}
}

func tableDigests(t *testing.T, database *store.Store) map[string]string {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `select tablename, query_to_xml(format(
		'select md5(string_agg(r::text, chr(10) order by r::text)) from public.%I r', tablename), true, false, '')::text
		from pg_tables where schemaname = 'public'`)
	if err != nil {
		t.Fatalf("read the tables: %v", err)
	}
	digests := make(map[string]string)
	var table, digest string
	if _, err := pgx.ForEachRow(rows, []any{&table, &digest}, func() error { digests[table] = digest; return nil }); err != nil {
		t.Fatalf("read the tables: %v", err)
	}
	return digests
}
