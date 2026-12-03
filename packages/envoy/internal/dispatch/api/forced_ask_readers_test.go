package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// TestAnApprovalRequestIsNotCheckedAndOpensWithNoForced: opening an approval request whose summary
// repeats an answered question ask is not checked by the ask repeat gate (201 Created, no ask row
// in near_copy_checks) and emits ask.opened with no forced field.
func TestAnApprovalRequestIsNotCheckedAndOpensWithNoForced(t *testing.T) {
	t.Parallel()
	rig := newAskRepeatRig(t)
	issue := seedAskProjectAndIssue(t, rig.handler, "APR", "Approval request unchecked", "Initial spec text.")
	seedAnsweredAskOn(t, rig.handler, "/api/v1/issues/"+issue.Key+"/asks", askRepeatQ1, "Yes, persist the offset.", nil)

	resp := askSessionRequest(t, rig.handler, http.MethodPost,
		"/api/v1/artifacts/"+issue.PrimaryArtifactID+"/approval-requests",
		map[string]any{
			"actor":   map[string]any{"kind": "session", "id": askRepeatSession},
			"summary": askRepeatQ1,
		}, "", "")
	if resp.Code != http.StatusCreated {
		t.Fatalf("open approval request repeating answered ask: status=%d body=%s, want 201", resp.Code, resp.Body.String())
	}
	approvalAskID := decodeBody[struct {
		Ask model.Ask `json:"ask"`
	}](t, resp).Ask.ID
	if approvalAskID == "" {
		t.Fatalf("approval request response lacked ask id: %s", resp.Body.String())
	}

	var askChecks int
	if err := rig.database.Pool.QueryRow(context.Background(),
		`select count(*) from near_copy_checks where kind = 'ask'`).Scan(&askChecks); err != nil {
		t.Fatalf("count ask near_copy_checks: %v", err)
	}
	if askChecks != 0 {
		t.Fatalf("approval request wrote %d ask near_copy_checks row(s), want 0", askChecks)
	}

	raw, forced := askOpenedPayloadFor(t, rig.handler, issue.Key, approvalAskID)
	if _, hasForced := raw["forced"]; hasForced || forced != nil {
		t.Fatalf("approval request ask.opened carried forced (%+v, raw=%v), want none", forced, raw)
	}
}

// TestTheForcedRecordSurvivesTheIssuesReopening: closing an issue withdraws an open forced ask and
// reopening it appends a second ask.opened without forced, while GET /api/v1/asks/{id} and GET
// /api/v2/asks/{id} still read forced from the ask's identity opening event.
func TestTheForcedRecordSurvivesTheIssuesReopening(t *testing.T) {
	t.Parallel()
	rig := newAskRepeatRig(t)
	issue := seedAskProjectAndIssue(t, rig.handler, "REO", "Reopen forced ask", "Spec text.")
	_, firstRef, _ := seedAnsweredAskOn(t, rig.handler, "/api/v1/issues/"+issue.Key+"/asks", askRepeatQ1, "Persist it.", nil)

	created := requireCreatedAsk(t, askSessionRequest(t, rig.handler, http.MethodPost,
		"/api/v1/issues/"+issue.Key+"/asks", askBody(askRepeatQ1, map[string]any{"force": true}), "", ""))
	wantForced := &forcedAskWire{Past: []forcedAskMatchWire{{Kind: "ask", Ref: firstRef}}}

	checkAskReads := func(stage string) {
		t.Helper()
		v1Present, v1Forced := readAskForcedV1(t, dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/asks/"+created.ID, nil, "alice"))
		if !v1Present || !reflect.DeepEqual(v1Forced, wantForced) {
			t.Fatalf("%s: GET /api/v1/asks/%s forced = (%v, %+v), want (true, %+v)", stage, created.ID, v1Present, v1Forced, wantForced)
		}
		v2Present, v2Forced := readAskForcedV2(t, dispatchRequest(t, rig.handler, http.MethodGet, "/api/v2/asks/"+created.ID, nil, "alice"))
		if !v2Present || !reflect.DeepEqual(v2Forced, wantForced) {
			t.Fatalf("%s: GET /api/v2/asks/%s forced = (%v, %+v), want (true, %+v)", stage, created.ID, v2Present, v2Forced, wantForced)
		}
	}
	checkAskReads("before close")

	if closed := dispatchRequest(t, rig.handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{"status": "done"}, "alice"); closed.Code != http.StatusOK {
		t.Fatalf("close issue: status=%d body=%s", closed.Code, closed.Body.String())
	}
	if reopened := dispatchRequest(t, rig.handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{"status": "in_progress"}, "alice"); reopened.Code != http.StatusOK {
		t.Fatalf("reopen issue: status=%d body=%s", reopened.Code, reopened.Body.String())
	}

	var openings []map[string]json.RawMessage
	for _, ev := range readIssueEventsRaw(t, rig.handler, issue.Key, "alice") {
		if ev.Type != "ask.opened" {
			continue
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(ev.Payload, &fields); err != nil {
			t.Fatalf("decode ask.opened payload: %v", err)
		}
		var id string
		_ = json.Unmarshal(fields["id"], &id)
		if id == created.ID {
			openings = append(openings, fields)
		}
	}
	if len(openings) != 2 {
		t.Fatalf("ask %s has %d ask.opened events after reopen, want 2 (initial + reopen)", created.ID, len(openings))
	}
	if _, hasForced := openings[0]["forced"]; !hasForced {
		t.Fatalf("initial ask.opened lost forced: %v", openings[0])
	}
	if rawForced, hasForced := openings[1]["forced"]; hasForced {
		t.Fatalf("reopen's ask.opened carried forced=%s, want none", rawForced)
	}

	checkAskReads("after reopen")
}

// TestAServedAskOpenedKeepsItsForced: GET /api/v1/issues/{key}/events and GET /api/v2/issues/{key}/events
// decode ask.opened to stamp part ids and revision, forwarding forced whole as stored on a forced
// ask and omitting forced on an ordinary opening.
func TestAServedAskOpenedKeepsItsForced(t *testing.T) {
	t.Parallel()
	rig := newAskRepeatRig(t)
	issue := seedAskProjectAndIssue(t, rig.handler, "SRV", "Served ask.opened forced", "Spec text.")
	opts := []map[string]any{
		{"label": "Persist", "description": "Keep across reseats."},
		{"label": "Reset", "description": "Zero on reseat."},
	}
	ordinaryID, firstRef, _ := seedAnsweredAskOn(t, rig.handler, "/api/v1/issues/"+issue.Key+"/asks",
		askRepeatQ1, "Persist it.", map[string]any{"options": opts})
	forcedCreated := requireCreatedAsk(t, askSessionRequest(t, rig.handler, http.MethodPost,
		"/api/v1/issues/"+issue.Key+"/asks", askBody(askRepeatQ1, map[string]any{"options": opts, "force": true}), "", ""))
	wantForced := &forcedAskWire{Past: []forcedAskMatchWire{{Kind: "ask", Ref: firstRef}}}

	var storedRaw []byte
	if err := rig.database.Pool.QueryRow(context.Background(), `
		select payload from events where type = 'ask.opened' and payload->>'id' = $1 order by id limit 1
	`, forcedCreated.ID).Scan(&storedRaw); err != nil {
		t.Fatalf("read stored forced ask.opened payload: %v", err)
	}
	var stored struct {
		Forced *forcedAskWire `json:"forced"`
	}
	if err := json.Unmarshal(storedRaw, &stored); err != nil {
		t.Fatalf("decode stored payload: %v", err)
	}
	if !reflect.DeepEqual(stored.Forced, wantForced) {
		t.Fatalf("stored forced = %+v, want %+v", stored.Forced, wantForced)
	}

	v1Events := readIssueEventsRaw(t, rig.handler, issue.Key, "alice")
	v2Resp := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v2/issues/"+issue.Key+"/events", nil, "alice")
	if v2Resp.Code != http.StatusOK {
		t.Fatalf("GET v2 issue events: status=%d body=%s", v2Resp.Code, v2Resp.Body.String())
	}
	v2Events := decodeBody[struct {
		Items []rawEventWire `json:"items"`
	}](t, v2Resp).Items

	type servedAskPayload struct {
		ID       string `json:"id"`
		Revision int    `json:"revision"`
		Options  []struct {
			ID    string `json:"id"`
			Label string `json:"label"`
		} `json:"options"`
		Forced *forcedAskWire `json:"forced"`
	}

	for name, list := range map[string][]rawEventWire{"v1": v1Events, "v2": v2Events} {
		t.Run(name, func(t *testing.T) {
			found := map[string]json.RawMessage{}
			for _, ev := range list {
				if ev.Type != "ask.opened" {
					continue
				}
				var p servedAskPayload
				if err := json.Unmarshal(ev.Payload, &p); err != nil {
					t.Fatalf("decode %s ask.opened: %v", name, err)
				}
				found[p.ID] = ev.Payload
			}
			for _, askID := range []string{ordinaryID, forcedCreated.ID} {
				raw, ok := found[askID]
				if !ok {
					t.Fatalf("%s events missed ask.opened for %s", name, askID)
				}
				var p servedAskPayload
				if err := json.Unmarshal(raw, &p); err != nil {
					t.Fatalf("decode %s payload for %s: %v", name, askID, err)
				}
				if p.Revision <= 0 {
					t.Fatalf("%s ask %s revision = %d, want > 0", name, askID, p.Revision)
				}
				if len(p.Options) != 2 || p.Options[0].ID == "" || p.Options[1].ID == "" {
					t.Fatalf("%s ask %s options = %+v, want 2 options with stamped part ids", name, askID, p.Options)
				}
				var keys map[string]json.RawMessage
				if err := json.Unmarshal(raw, &keys); err != nil {
					t.Fatalf("decode %s keys for %s: %v", name, askID, err)
				}
				if askID == ordinaryID {
					if _, hasForced := keys["forced"]; hasForced {
						t.Fatalf("%s ordinary ask.opened unexpectedly carried forced: %s", name, raw)
					}
					continue
				}
				if !reflect.DeepEqual(p.Forced, stored.Forced) {
					t.Fatalf("%s forced ask.opened forced = %+v, want stored %+v", name, p.Forced, stored.Forced)
				}
			}
		})
	}
}

// TestAForcedAsksOpeningHasTheTreesOfAnOrdinaryOne: eventPayloadTexts (askEventPayloadTexts) and
// eventDisplayTrees extract the exact same text paths and display trees from an ask.opened
// carrying forced as from the same opening without forced, for both typed and raw JSON payloads.
func TestAForcedAsksOpeningHasTheTreesOfAnOrdinaryOne(t *testing.T) {
	t.Parallel()
	askID := uuid.NewString()
	ordinary := model.NewAskEventPayload(model.Ask{
		ID:       askID,
		IssueKey: new("TR-1"),
		Kind:     "question",
		Question: "Should the **worker** drain before rolling?",
		Options: []model.AskOption{
			{Label: "Drain *first*", Description: "Finish `in-flight` jobs."},
			{Label: "Stop now", Description: "Abort immediately."},
		},
		State: "open",
	}, model.ReferenceChanges{})

	forcedPast := ordinary
	forcedPast.Forced = &model.ForcedAsk{Past: []model.ForcedMatch{
		{Kind: "ask", Ref: "dispatch://TR-1/ask/11111111-1111-1111-1111-111111111111"},
		{Kind: "decision", Ref: "dispatch://TR-1/artifact/decisions-md@v2", Heading: "Drain policy", Occurrence: 0},
	}}
	forcedNotMade := ordinary
	forcedNotMade.Forced = &model.ForcedAsk{Past: []model.ForcedMatch{}, NotMade: true}

	collectTexts := func(ev model.Event) map[string]string {
		out := map[string]string{}
		// Each text with the display mode it is read in, so a forced opening matches an ordinary
		// one in both.
		eventPayloadTexts(ev, func(path, text string, mode pmdoc.DisplayMode) { out[path] = fmt.Sprintf("%d:%s", mode, text) })
		return out
	}
	collectTrees := func(ev model.Event) map[string]string {
		raw := eventDisplayTrees(ev)
		out := make(map[string]string, len(raw))
		for k, v := range raw {
			out[k] = string(v)
		}
		return out
	}
	asRaw := func(p model.AskEventPayload) json.RawMessage {
		data, err := json.Marshal(p)
		if err != nil {
			t.Fatalf("encode payload: %v", err)
		}
		return json.RawMessage(data)
	}

	for _, form := range []struct {
		name string
		wrap func(model.AskEventPayload) any
	}{
		{"typed payload", func(p model.AskEventPayload) any { return p }},
		{"raw json payload", func(p model.AskEventPayload) any { return asRaw(p) }},
	} {
		t.Run(form.name, func(t *testing.T) {
			plainEv := model.Event{Type: "ask.opened", Payload: form.wrap(ordinary)}
			plainTexts := collectTexts(plainEv)
			plainTrees := collectTrees(plainEv)
			if len(plainTexts) == 0 || len(plainTrees) == 0 {
				t.Fatalf("ordinary ask.opened produced empty texts (%v) or trees (%v)", plainTexts, plainTrees)
			}
			for _, tc := range []struct {
				name    string
				payload model.AskEventPayload
			}{
				{"forced past", forcedPast},
				{"forced not made", forcedNotMade},
			} {
				ev := model.Event{Type: "ask.opened", Payload: form.wrap(tc.payload)}
				if gotTexts := collectTexts(ev); !reflect.DeepEqual(gotTexts, plainTexts) {
					t.Fatalf("%s texts = %v, want ordinary %v", tc.name, gotTexts, plainTexts)
				}
				if gotTrees := collectTrees(ev); !reflect.DeepEqual(gotTrees, plainTrees) {
					t.Fatalf("%s trees differ from ordinary trees", tc.name)
				}
			}
		})
	}
}
