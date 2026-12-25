package intake

import (
	"fmt"
	"reflect"
	"testing"
)

func TestAnEligibilityChangeDecodesToDispatchsEligibleAlone(t *testing.T) {
	t.Parallel()
	const subject = "notifications.dispatch.issue.LEGION.LEGION-7.issue.eligibility_changed"
	dispatchActor := map[string]any{"kind": "system", "id": "dispatch"}
	for _, tc := range []struct {
		name    string
		payload map[string]any
		want    Fact
	}{
		{name: "not eligible", payload: map[string]any{"key": "LEGION-7", "eligible": false, "unmet_blockers": []string{"LEGION-9", "LEGION-2"}},
			want: DispatchEligibility{Key: "LEGION-7", Seq: 12, Eligible: false}},
		{name: "eligible", payload: map[string]any{"key": "LEGION-7", "eligible": true, "unmet_blockers": []string{}},
			want: DispatchEligibility{Key: "LEGION-7", Seq: 12, Eligible: true}},
		{name: "eligible whatever unmet_blockers says", payload: map[string]any{"key": "LEGION-7", "eligible": true, "unmet_blockers": []string{"LEGION-9"}},
			want: DispatchEligibility{Key: "LEGION-7", Seq: 12, Eligible: true}},
		{name: "another issue's key", payload: map[string]any{"key": "LEGION-8", "eligible": true}},
		{name: "no key", payload: map[string]any{"eligible": true}},
		{name: "null eligible", payload: map[string]any{"key": "LEGION-7", "eligible": nil, "unmet_blockers": []string{}}},
		{name: "no eligible", payload: map[string]any{"key": "LEGION-7", "unmet_blockers": []string{}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			event := dispatchEventJSON(t, eligibilityChanged, dispatchActor, tc.payload)
			live, liveErr := decodeMessage(subject, "LEGION", nil, nil, envelopeJSON(t, "dispatch-40", "dispatch", string(event)))
			stored, storedErr := decodeDispatchIssueEvent("LEGION-7", "LEGION", event)
			if tc.want == nil {
				if liveErr == nil || live.Fact != nil || storedErr == nil || stored.fact != nil {
					t.Fatalf("%s decoded live to %#v, %v and read back to %#v, %v; want both refused", tc.payload, live.Fact, liveErr, stored.fact, storedErr)
				}
				return
			}
			if liveErr != nil || !reflect.DeepEqual(live.Fact, tc.want) || live.IssueKey != "LEGION-7" || live.ClaimedSeq != 12 {
				t.Fatalf("decoded live = %#v (issue %s at %d), %v; want %#v of LEGION-7 at 12", live.Fact, live.IssueKey, live.ClaimedSeq, liveErr, tc.want)
			}
			if storedErr != nil || !reflect.DeepEqual(stored.fact, tc.want) {
				t.Fatalf("read back = %#v, %v; want %#v", stored.fact, storedErr, tc.want)
			}
		})
	}
}

func TestAProjectUpdateDecodesDispatchsCommittedOrder(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		typ     string
		payload string
		want    Fact
		refused bool
	}{
		{name: "rank order", typ: "project.updated",
			payload: `{"key":"CAPTURE","changed":["rank_order"],"rank_order":{"revision":3,"keys":["CAPTURE-9","CAPTURE-1"]}}`,
			want:    RankOrder{Project: "CAPTURE", Seq: 6, Revision: 3, Keys: []string{"CAPTURE-9", "CAPTURE-1"}}},
		{name: "no key placed", typ: "project.updated", payload: `{"key":"CAPTURE","rank_order":{"revision":4,"keys":[]}}`,
			want: RankOrder{Project: "CAPTURE", Seq: 6, Revision: 4, Keys: []string{}}},
		{name: "no rank order", typ: "project.updated", payload: `{"key":"CAPTURE","gated_steps":["spec"]}`},
		{name: "null rank order", typ: "project.updated", payload: `{"key":"CAPTURE","rank_order":null}`},
		{name: "access change", typ: "project.access_changed", payload: `{"project":"CAPTURE","change":"visibility"}`},
		{name: "other type", typ: "project.created", payload: `{"key":"CAPTURE","rank_order":{"revision":3,"keys":["CAPTURE-1"]}}`},
		{name: "revision 0", typ: "project.updated", payload: `{"key":"CAPTURE","rank_order":{"revision":0,"keys":["CAPTURE-1"]}}`, refused: true},
		{name: "negative revision", typ: "project.updated", payload: `{"key":"CAPTURE","rank_order":{"revision":-1,"keys":["CAPTURE-1"]}}`, refused: true},
		{name: "null keys", typ: "project.updated", payload: `{"key":"CAPTURE","rank_order":{"revision":3,"keys":null}}`, refused: true},
		{name: "no keys", typ: "project.updated", payload: `{"key":"CAPTURE","rank_order":{"revision":3}}`, refused: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			event := fmt.Sprintf(`{"id":206,"project":"CAPTURE","seq":6,"type":%q,"payload":%s}`, tc.typ, tc.payload)
			live, liveErr := decodeMessage("notifications.dispatch.project.CAPTURE."+tc.typ, "CAPTURE", nil, nil, envelopeJSON(t, "dispatch-206", "dispatch", event))
			stored, storedErr := decodeProjectReadBack("CAPTURE", []byte(event))
			if tc.refused {
				if liveErr == nil || live.Fact != nil || storedErr == nil || stored.fact != nil {
					t.Fatalf("%s decoded live to %#v, %v and read back to %#v, %v; want both refused", tc.payload, live.Fact, liveErr, stored.fact, storedErr)
				}
				return
			}
			if liveErr != nil || !reflect.DeepEqual(live.Fact, tc.want) {
				t.Fatalf("decoded live = %#v, %v; want %#v", live.Fact, liveErr, tc.want)
			}
			if storedErr != nil || !reflect.DeepEqual(stored.fact, tc.want) {
				t.Fatalf("read back = %#v, %v; want %#v", stored.fact, storedErr, tc.want)
			}
			if tc.want != nil && (live.Source != "dispatch" || live.EventID != "dispatch-206" || live.ProjectKey != "CAPTURE" || live.ClaimedSeq != 6) {
				t.Errorf("decoded delivery = %+v, want dispatch's event dispatch-206 of project CAPTURE at sequence 6", live)
			}
		})
	}
}
