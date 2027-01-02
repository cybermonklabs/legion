package envoytools_test

import (
	"encoding/json"
	"maps"
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/envoyops/envoyopstest"
)

func broadcastValidCall(t *testing.T, change map[string]any) fixtureCase {
	t.Helper()
	var file struct {
		Source string      `json:"source"`
		Tools  []addedTool `json:"tools"`
	}
	readFixture(t, "added-tools.json", &file)
	for _, tool := range file.Tools {
		if tool.Name != "envoy_broadcast" {
			continue
		}
		c := tool.Valid
		var args map[string]any
		if err := json.Unmarshal(c.Arguments, &args); err != nil || len(args) == 0 {
			t.Fatalf("the valid broadcast's arguments %s: %v", c.Arguments, err)
		}
		maps.Copy(args, change)
		raw, err := json.Marshal(args)
		if err != nil {
			t.Fatal(err)
		}
		c.Arguments = raw
		return c
	}
	t.Fatal("added-tools.json has no envoy_broadcast, so nothing was called: UNKNOWN")
	return fixtureCase{}
}

func sendBodies(t *testing.T, r *envoyopstest.Rig) []map[string]any {
	t.Helper()
	var bodies []map[string]any
	for _, send := range r.Requests("/v1/messages/send") {
		bodies = append(bodies, decoded(t, send.Body))
	}
	if len(bodies) == 0 {
		t.Fatal("the broadcast sent nothing, so no body was read: UNKNOWN")
	}
	return bodies
}

func TestABroadcastSendsABlankMessageAsGiven(t *testing.T) {
	r, _ := runCase(t, broadcastValidCall(t, map[string]any{"message": "  "}))
	for _, body := range sendBodies(t, r) {
		if body["message"] != "  " {
			t.Errorf("a send to %v carried the message %q, want the two spaces the call gave", body["target_session"], body["message"])
		}
	}
}

func TestABroadcastDropsSubagentsAsAnUnknownMember(t *testing.T) {
	plain, _ := runCase(t, broadcastValidCall(t, nil))
	dropped, _ := runCase(t, broadcastValidCall(t, map[string]any{"subagents": true}))
	reads, plainReads := dropped.Requests("/v1/sessions"), plain.Requests("/v1/sessions")
	if len(reads) != 1 || len(plainReads) != 1 {
		t.Fatalf("%d and %d listing reads, want one each", len(reads), len(plainReads))
	}
	sameQuery(t, "the broadcast with subagents", reads[0].Query, plainReads[0].Query)
	if got := reads[0].Query["subagents"]; !slices.Equal(got, []string{"false"}) {
		t.Errorf("the listing read sent subagents=%v, want false", got)
	}
	bodies, plainBodies := sendBodies(t, dropped), sendBodies(t, plain)
	if !reflect.DeepEqual(bodies, plainBodies) {
		t.Errorf("the sends with subagents carried %v; want the bodies of the same call without it, %v", bodies, plainBodies)
	}
	for _, body := range bodies {
		if _, ok := body["subagents"]; ok {
			t.Errorf("a send carried subagents: %v", body)
		}
	}
}
