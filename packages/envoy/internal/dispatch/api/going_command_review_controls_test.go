package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestCommandReviewAndReversalAreOwnerScopedAndReplaySafe(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	issue := createTestIssue(t, w.alice, commandWitnessProject, "Unpublished chart")
	path, client := w.propose(t, "Publish the chart title", e4Rename(t, issue, "Published chart"))
	plan := w.readPlan(t, path)
	denyGoingReviewCredentials(t, w)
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
					requireCommandStatus(t, "the unkeyed reversal has no change to show", live, http.StatusConflict)
					checkNoPrivateData(t, live)
					if code, _ := refusalOf(t, live); code != apicode.GoingPlanChanged.Name() {
						t.Fatalf("unkeyed reversal of a hidden change gave the wrong refusal: %s", live.Body)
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
					req.Header.Set(contracts.IdempotencyKeyHeader, key+"-fresh")
					fresh := httptest.NewRecorder()
					w.alice.ServeHTTP(fresh, req)
					requireCommandStatus(t, "a fresh key has no change to show either", fresh, http.StatusConflict)
					checkNoPrivateData(t, fresh)
					if code, _ := refusalOf(t, fresh); code != apicode.GoingPlanChanged.Name() {
						t.Fatalf("keyed reversal of a hidden change gave the wrong refusal: %s", fresh.Body)
					}
					repeat := httptest.NewRecorder()
					w.alice.ServeHTTP(repeat, req.Clone(t.Context()))
					requireCommandStatus(t, "replay the refusal without disclosing the hidden effect", repeat, http.StatusConflict)
					if !replayed(repeat) || !bytes.Equal(repeat.Body.Bytes(), fresh.Body.Bytes()) {
						t.Fatalf("the refusal did not replay unchanged: %s", repeat.Body)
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
			wantRows, wantUnavailable := 1, 0
			if tc.field == "title" && !tc.hideFirst {
				wantRows = 2
			}
			if tc.hideFirst {
				wantUnavailable = 1
			}
			if undone.Run != plan.Run || len(undone.Lines) != wantRows || undone.Unavailable != wantUnavailable {
				t.Fatalf("first reversal did not return %d rows and count %d others: %s", wantRows, wantUnavailable, first.Body)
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

// TestAnUndoNamesTheChangesItsAuthorCannotSee: an undo reverses the changes that its author can see and counts the others,
// and refuses where it can show none. A repeat under the same key gives the same answer.
func TestAnUndoNamesTheChangesItsAuthorCannotSee(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		visible bool
	}{
		{name: "one_visible_and_one_hidden_row", visible: true},
		{name: "only_a_hidden_row"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const project = "VAULT"
			w := newCommandWitness(t)
			private := createTestIssue(t, w.bob, project, "Private target")
			public := createTestIssue(t, w.alice, commandWitnessProject, "Public target")
			seedExec(t, w.db, "make the target private", `update projects set owner=$1, visibility='private' where key=$2`,
				commandWitnessBob, project)
			seedMember(t, w.db, w.server.deps, commandWitnessAlice, "full", project)

			changes := []agentwire.PlanChange{e4Rename(t, private, "New private title")}
			rows, ticks := []int{0}, []commandTick{{Row: 0, Tick: true}}
			if tc.visible {
				changes = append(changes, e4Rename(t, public, "New public title"))
				rows, ticks = append(rows, 1), append(ticks, commandTick{Row: 1, Tick: true})
			}
			path, client := w.propose(t, "Rename the targets", changes...)
			plan := w.readPlan(t, path)
			requireCommandStatus(t, "approve the edits", w.review(t, path, plan, ticks...), http.StatusOK)
			applyCommandRows(t, client, plan.Run, rows)
			tag, err := w.db.Pool.Exec(t.Context(), `delete from project_access
				where project_key=$1 and principal_kind='person' and principal=$2`, project, commandWitnessAlice)
			if err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("revoke the run owner's private project access: %s (%v)", tag, err)
			}

			send := func() *httptest.ResponseRecorder {
				req := httptest.NewRequest(http.MethodPut, path+"/reversal", nil)
				req.Header.Set(contracts.IdempotencyKeyHeader, "reverse-what-is-visible")
				res := httptest.NewRecorder()
				w.alice.ServeHTTP(res, req)
				return res
			}
			first, repeat := send(), send()
			if replayed(first) || !replayed(repeat) || repeat.Code != first.Code || !bytes.Equal(repeat.Body.Bytes(), first.Body.Bytes()) {
				t.Fatalf("first and same-key Undo did not agree: first HTTP %d %s; repeat HTTP %d %s",
					first.Code, first.Body, repeat.Code, repeat.Body)
			}
			for _, marker := range []string{project, "Private target", "New private title"} {
				if bytes.Contains(first.Body.Bytes(), []byte(marker)) {
					t.Errorf("Undo disclosed %q of the hidden change: %s", marker, first.Body)
				}
			}
			e4IssueTitle(t, w.bob, private, "", "New private title")
			if !tc.visible {
				requireCommandStatus(t, "Undo with no change to show", first, http.StatusConflict)
				if code, _ := refusalOf(t, first); code != apicode.GoingPlanChanged.Name() {
					t.Fatalf("Undo of a hidden change gave the wrong refusal: %s", first.Body)
				}
				return
			}
			requireCommandStatus(t, "Undo with one visible change", first, http.StatusOK)
			undo := decodeBody[goingplan.Undo](t, first)
			if undo.Run != plan.Run || undo.Unavailable != 1 || len(undo.Lines) != 1 || undo.Lines[0].Row != 1 ||
				len(undo.Lines[0].Fields) != 1 || undo.Lines[0].Fields[0].Field != "title" || !undo.Lines[0].Fields[0].OK {
				t.Fatalf("Undo did not reverse the visible change and count the hidden one: %s", first.Body)
			}
			e4IssueTitle(t, w.alice, public, "", "Public target")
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
			wantStatus := http.StatusOK
			if tc.revoke && !tc.mixed {
				wantStatus = http.StatusConflict
			}
			if first.Code != wantStatus || repeat.Code != wantStatus ||
				!bytes.Equal(first.Body.Bytes(), repeat.Body.Bytes()) || replayed(first) || !replayed(repeat) ||
				first.Header().Get(contracts.IdempotencyKeyHeader) != key || repeat.Header().Get(contracts.IdempotencyKeyHeader) != key {
				t.Fatalf("first and same-key Undo did not agree: first HTTP %d %s; repeat HTTP %d %s",
					first.Code, first.Body, repeat.Code, repeat.Body)
			}
			if wantStatus == http.StatusConflict {
				if code, _ := refusalOf(t, first); code != apicode.GoingPlanChanged.Name() || bytes.Contains(first.Body.Bytes(), []byte(parent)) {
					t.Fatalf("Undo of a row whose source-only parent is hidden gave the wrong refusal: %s", first.Body)
				}
				w.unchanged(t, before)
				return
			}
			undo := decodeBody[goingplan.Undo](t, first)
			if undo.Run != plan.Run {
				t.Fatalf("Undo returned a receipt for the wrong run: %s", first.Body)
			}
			if tc.mixed {
				if len(undo.Lines) != 1 || undo.Unavailable != 1 || undo.Lines[0].Plan != plan.Number || undo.Lines[0].Row != 1 ||
					len(undo.Lines[0].Fields) != 1 || undo.Lines[0].Fields[0].Field != "title" || !undo.Lines[0].Fields[0].OK {
					t.Fatalf("Undo did not keep only the visible title reversal: %s", first.Body)
				}
				if len(afterFirst) != 2 || afterFirst[0].key != child || afterFirst[0].parent != "" {
					t.Fatalf("Undo did not restore the title without the hidden parent: %+v", afterFirst)
				}
				e4IssueTitle(t, w.alice, sibling, "", "Public sibling")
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

// answerHiddenNotice has bob answer, on a public issue, the notice that a role missed an event about a private
// project's issue. The answer quotes the notice, so only a reader of that project may read it.
func answerHiddenNotice(t *testing.T, database *store.Store, issue, words string) string {
	t.Helper()
	const missed = "A role missed an event."
	bob := commandJSON(t, model.Actor{Kind: "user", ID: commandWitnessBob})
	notice, answer := uuid.NewString(), uuid.NewString()
	seedExec(t, database, "a private project", `insert into projects (key, name, default_assignee, visibility, owner)
		values ('HIDE', 'Hidden', $1, 'private', $1)`, commandWitnessBob)
	seedExec(t, database, "the private project's issue", `insert into issues (key, project_key, number, title, created_by, rank)
		values ('HIDE-1', 'HIDE', 1, 'Hidden work', $1::jsonb, 'U')`, bob)
	seedExec(t, database, "an event about the private issue", `with bumped as (
			update issues set last_seq = last_seq + 1 where key = $1 returning last_seq
		) insert into events (issue_key, seq, type, actor, payload, notify)
		select $1, last_seq, 'child.status', $2::jsonb, '{"child_key":"HIDE-1","from":"todo","to":"done"}', false from bumped`, issue, bob)
	seedExec(t, database, "the note that a role missed the event", `
		insert into outbox_role_undelivered_notes (event_id, issue_key, role, event_type, keeps, reason, window_opened_at)
		select id, issue_key, 'reviewer', type, 1, 'expired', now() from events where issue_key = $1 and type = 'child.status'`, issue)
	seedExec(t, database, "the notice of the note", `insert into messages (id, issue_key, author, body, undelivered_role, undelivered_event_ids)
		select $1::uuid, issue_key, '{"kind":"system","id":"dispatch-outbox"}', $3::text, 'reviewer', array[id]
		from events where issue_key = $2 and type = 'child.status'`, notice, issue, missed)
	seedExec(t, database, "the note's posted notice", `update outbox_role_undelivered_notes set message_id = $1::uuid, posted_at = now()
		where issue_key = $2`, notice, issue)
	seedExec(t, database, "bob's answer to the notice", `insert into messages (id, issue_key, author, body, in_reply_to, replies_to_quote, replies_to_occurrence)
		values ($1::uuid, $2, $3::jsonb, $4, $5::uuid, $6, 0)`, answer, issue, bob, words, notice, missed)
	seedExec(t, database, "the answer's event", `with bumped as (
			update issues set last_seq = last_seq + 1 where key = $1 returning last_seq
		) insert into events (issue_key, seq, type, actor, payload, notify)
		select $1, last_seq, 'message.created', $2::jsonb, jsonb_build_object('id', $3::text, 'body', $4::text), false from bumped`,
		issue, bob, answer, words)
	return answer
}

func TestCommandReversalKeepsCreatedIssueAfterAHiddenLaterWriter(t *testing.T) {
	t.Parallel()
	const visibleWriter, hiddenReport, hiddenAnswer = "visible_later_writer", "hidden_later_writer", "hidden_later_answer"
	for _, name := range []string{visibleWriter, hiddenReport, hiddenAnswer} {
		t.Run(name, func(t *testing.T) {
			hidden := name != visibleWriter
			w := newCommandWitness(t)
			parent := createTestIssue(t, w.alice, commandWitnessProject, "Existing ferry work")
			path, client := w.propose(t, "Create the dock schedule", agentwire.PlanChange{
				Tool: "dispatch_issue", Arguments: commandJSON(t, map[string]string{
					"project": commandWitnessProject, "parent": parent, "title": "New dock schedule",
				}),
			})
			plan := w.readPlan(t, path)
			requireCommandStatus(t, "approve the issue creation", w.review(t, path, plan, commandTick{Row: 0, Tick: true}), http.StatusOK)
			applyCommandRows(t, client, plan.Run, []int{0})
			landings, err := goingplan.Landings(t.Context(), w.db.Pool, plan.Run)
			if err != nil || len(landings) != 1 || landings[0].Effect == nil || landings[0].Effect.Kind != "create" {
				t.Fatalf("created issue effect = %+v, %v", landings, err)
			}
			issue := landings[0].Effect.Item
			const agent = "an-agent-of-the-vault"
			privateProject, words, later := "VAULT", "The vault has no rope left", "comment.created"
			var post string
			var markers []string
			if name == hiddenAnswer {
				privateProject, words, later = "HIDE", "The later author's private dock note", "message.created"
				post = answerHiddenNotice(t, w.db, issue, words)
				markers = []string{commandWitnessBob, post, words}
			} else {
				post = createdID(t, dispatchRequest(t, w.bob, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "A dock note"}, ""))
			}
			if name == hiddenReport {
				// An agent's own words for a failed delivery belong to its project, and with them the delivery's event.
				later = "comment.delivery"
				markers = []string{agent, words}
				createTestIssue(t, w.bob, privateProject, "Private dock work")
				seedExec(t, w.db, "make the agent's project private", `update projects set owner=$1, visibility='private' where key=$2`,
					commandWitnessBob, privateProject)
				seedExec(t, w.db, "the agent", `insert into agent_sessions (id, project_key, placed_by_broker) values ($1, $2, true)`, agent, privateProject)
				seedExec(t, w.db, "the delivery that the agent reports as failed", `insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, error, error_author)
					values ($1::uuid, 'session:' || $2::text, 1, 'steer', $2, 'failed', $3, jsonb_build_object('kind', 'session', 'id', $2::text, 'project', $4::text))`,
					post, agent, words, privateProject)
				seedExec(t, w.db, "the event of its report", `with bumped as (
					update issues set last_seq=last_seq+1 where key=$1 returning last_seq
				) insert into events (issue_key, seq, type, actor, payload, notify)
				select $1, last_seq, 'comment.delivery', jsonb_build_object('kind', 'session', 'id', $3::text, 'project', $4::text),
					jsonb_build_object('comment_id', $2::text, 'target', 'session:' || $3::text, 'attempt', 1, 'state', 'failed'), false from bumped`,
					issue, post, agent, privateProject)
			}
			requests := storetest.Request(t, w.db)
			for _, person := range []string{commandWitnessAlice, commandWitnessBob} {
				sees := []string{commandWitnessProject}
				if hidden && person == commandWitnessBob {
					sees = append(sees, privateProject)
				}
				ctx := store.WithViewer(t.Context(), store.Viewer{Person: person, Sees: sees, Open: true})
				var role string
				var events int
				if err := requests.Pool.QueryRow(ctx, `select current_user::text,
					(select count(*) from events where issue_key=$1 and type=$3 and $2 in (payload->>'id', payload->>'comment_id'))`, issue, post, later).Scan(&role, &events); err != nil {
					t.Fatal(err)
				}
				want := 1
				if hidden && person == commandWitnessAlice {
					want = 0
				}
				if role != store.RequestRole || events != want {
					t.Fatalf("%s reads role %q and %d later events; want dispatch_app and %d", person, role, events, want)
				}
			}
			before := w.issues(t)
			send := func() *httptest.ResponseRecorder {
				req := httptest.NewRequest(http.MethodPut, path+"/reversal", nil)
				req.Header.Set(contracts.IdempotencyKeyHeader, "created-issue-later-writer")
				res := httptest.NewRecorder()
				w.alice.ServeHTTP(res, req)
				return res
			}
			first := send()
			requireCommandStatus(t, "keep the later writer's created issue", first, http.StatusOK)
			undo := decodeBody[goingplan.Undo](t, first)
			if undo.Run != plan.Run || len(undo.Lines) != 1 || len(undo.Lines[0].Fields) != 1 {
				t.Fatalf("created issue reversal receipt = %+v", undo)
			}
			field := undo.Lines[0].Fields[0]
			if field.Field != "status" || field.OK {
				t.Fatalf("created issue was reversed despite its later writer: %+v", field)
			}
			if hidden {
				if field.By != nil {
					t.Fatalf("hidden later writer disclosed in receipt: %+v", field.By)
				}
				for _, marker := range markers {
					if bytes.Contains(first.Body.Bytes(), []byte(marker)) {
						t.Errorf("reversal disclosed hidden event data %q", marker)
					}
				}
			} else if field.By == nil || field.By.Kind != "user" || field.By.ID != commandWitnessBob {
				t.Fatalf("visible later writer absent from receipt: %+v", field.By)
			}
			repeat := send()
			requireCommandStatus(t, "replay the authorized redacted receipt", repeat, http.StatusOK)
			if !replayed(repeat) || !bytes.Equal(first.Body.Bytes(), repeat.Body.Bytes()) {
				t.Fatalf("stored reversal receipt changed: first %s; replay %s", first.Body, repeat.Body)
			}
			unkeyed := reverseCommand(w.alice, path)
			requireCommandStatus(t, "read the saved reversal without a key", unkeyed, http.StatusOK)
			if !bytes.Equal(first.Body.Bytes(), unkeyed.Body.Bytes()) {
				t.Fatalf("saved reversal receipt changed: first %s; unkeyed %s", first.Body, unkeyed.Body)
			}
			w.unchanged(t, before)
		})
	}
}

// TestCommandReversalNamesNoLaterAgentOfAHiddenProject: a receipt names who changed the item after the run. It leaves
// out an agent of a project that the person does not see, also where the receipt was kept while they still saw it.
func TestCommandReversalNamesNoLaterAgentOfAHiddenProject(t *testing.T) {
	t.Parallel()
	const project, writer = "VAULT", "a-later-agent-of-the-vault"
	for name, hiddenFirst := range map[string]bool{"hidden_before_the_reversal": true, "hidden_after_the_reversal": false} {
		t.Run(name, func(t *testing.T) {
			w := newCommandWitness(t)
			parent := createTestIssue(t, w.alice, commandWitnessProject, "Existing ferry work")
			createTestIssue(t, w.bob, project, "Private dock work")
			path, client := w.propose(t, "Create the dock schedule", agentwire.PlanChange{
				Tool: "dispatch_issue", Arguments: commandJSON(t, map[string]string{
					"project": commandWitnessProject, "parent": parent, "title": "New dock schedule",
				}),
			})
			plan := w.readPlan(t, path)
			requireCommandStatus(t, "approve the issue creation", w.review(t, path, plan, commandTick{Row: 0, Tick: true}), http.StatusOK)
			applyCommandRows(t, client, plan.Run, []int{0})
			landings, err := goingplan.Landings(t.Context(), w.db.Pool, plan.Run)
			if err != nil || len(landings) != 1 || landings[0].Effect == nil {
				t.Fatalf("created issue effect = %+v, %v", landings, err)
			}
			issue := landings[0].Effect.Item
			post := createdID(t, dispatchRequest(t, w.bob, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "A later dock note"}, ""))
			seedExec(t, w.db, "the later agent", `insert into agent_sessions (id, project_key, placed_by_broker) values ($1, $2, true)`, writer, project)
			seedExec(t, w.db, "the later agent as the author of the note's event", `update events set
				actor = jsonb_build_object('kind', 'session', 'id', $3::text, 'project', $4::text)
				where issue_key = $1 and type = 'comment.created' and payload->>'id' = $2`, issue, post, writer, project)
			hide := func() {
				t.Helper()
				seedExec(t, w.db, "make the later agent's project private", `update projects set owner=$1, visibility='private' where key=$2`,
					commandWitnessBob, project)
			}
			send := func() *httptest.ResponseRecorder {
				t.Helper()
				request := httptest.NewRequest(http.MethodPut, path+"/reversal", nil)
				request.Header.Set(contracts.IdempotencyKeyHeader, "a-later-agent")
				response := httptest.NewRecorder()
				w.alice.ServeHTTP(response, request)
				return response
			}
			require := func(what string, response *httptest.ResponseRecorder, want *goingplan.UndoWriter) {
				t.Helper()
				requireCommandStatus(t, what, response, http.StatusOK)
				body := response.Body.String()
				undo := decodeBody[goingplan.Undo](t, response)
				if len(undo.Lines) != 1 || len(undo.Lines[0].Fields) != 1 || undo.Lines[0].Fields[0].OK {
					t.Fatalf("%s: %s, want one field that a later write kept", what, body)
				}
				if by := undo.Lines[0].Fields[0].By; (by == nil) != (want == nil) || by != nil && *by != *want ||
					strings.Contains(body, writer) != (want != nil) {
					t.Errorf("%s: %s, want the later writer %+v", what, body, want)
				}
			}
			if hiddenFirst {
				hide()
				require("reverse the run", send(), nil)
				require("repeat the reversal under its key", send(), nil)
			} else {
				require("reverse the run", send(), &goingplan.UndoWriter{Kind: "session", ID: writer})
				hide()
				if repeat := send(); repeat.Code != http.StatusNotFound || strings.Contains(repeat.Body.String(), writer) {
					t.Errorf("the repeat of a receipt whose writer is hidden by now: %d %s, want 404 without the writer", repeat.Code, repeat.Body)
				}
			}
			require("read the saved reversal without a key", reverseCommand(w.alice, path), nil)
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
	denyGoingReviewCredentials(t, w)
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
			denyGoingReviewCredentials(t, w)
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
	testwait.Until(t, "both reversals to queue behind the issue lock", func() (int, bool) {
		select {
		case early := <-responses:
			t.Fatalf("reversal answered before reaching its lock: HTTP %d %s", early.Code, early.Body)
		default:
		}
		waiting, err := storetest.LockWaiters(ctx, holder)
		if err != nil {
			t.Fatal(err)
		}
		return waiting, waiting == 2
	})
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
			wantStatus: http.StatusConflict,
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
			if refusal := decodeBody[struct{ Code string }](t, res); refusal.Code != apicode.GoingPlanChanged.Name() {
				t.Fatalf("Undo after revocation returned the wrong refusal: %s", res.Body)
			}
		})
	}
}
