package roleservice_test

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/rolelease"
)

// Every event that Dispatch is known to write goes to a role. A push goes where a read goes, and the lines can be
// compared between two commits: what a holder reads.
func TestZZEveryKnownEventIsPushedWhereItIsRead(t *testing.T) {
	data, err := os.ReadFile("../../cmd/listener/testdata/dispatch-frames.json")
	if err != nil {
		t.Fatal(err)
	}
	var known struct {
		Frames       map[string]string          `json:"frames"`
		PayloadTypes map[string]string          `json:"payload_types"`
		Payloads     map[string]json.RawMessage `json:"payloads"`
	}
	if err := json.Unmarshal(data, &known); err != nil {
		t.Fatal(err)
	}
	events := map[string]string{}
	for name, frame := range known.Frames {
		var item contracts.Envelope
		if err := json.Unmarshal([]byte(frame), &item); err != nil {
			t.Fatal(err)
		}
		events["frame: "+name] = item.Payload
	}
	for kind, model := range known.PayloadTypes {
		if payload, ok := known.Payloads[model]; ok {
			var text string
			if json.Unmarshal(payload, &text) != nil {
				text = string(payload)
			}
			for _, issue := range []string{"ACME-4", "PRIV-4"} {
				events["type: "+kind+" on "+issue] = eventOn(issue, kind, text)
			}
		}
	}
	every := []string{"ACME", "ALPHA", "INFRA", "OTHER", "PRIV", "PUB", "ROOM"}
	differ, read, kinds, unread := 0, 0, 0, []string{}
	for _, name := range slices.Sorted(maps.Keys(events)) {
		for _, row := range []struct {
			who      string
			projects []string
			private  []string
		}{
			{"all, nothing private", every, nil},
			{"all, two private", every, []string{"PRIV", "INFRA"}},
			{"one, two private", []string{"ACME"}, []string{"PRIV", "INFRA"}},
			{"one, nothing private", []string{"ACME"}, nil},
		} {
			s := newScene(t, name+" | "+row.who)
			for _, project := range row.private {
				s.world.Private(project, rolelease.No)
			}
			by := agent(sessionA)
			by.Projects = row.projects
			s.holds(by)
			before := len(s.world.Pushes())
			ask := roleservice.SendRequest{
				Role: "reviewer", Project: "ACME", ID: "m-1", Origin: "envoy.roles.v1.send.dispatch.x", Mode: rolelease.ModeOrdinary,
				Envelope: envelopeOf(t, func(item *contracts.Envelope) { item.Source, item.Payload = "dispatch", events[name] }),
			}
			answer, err := s.engine.Send(t.Context(), dispatch, ask)
			if err != nil {
				t.Logf("LINE %s | %s | the send is refused: %v", name, row.who, err)
				continue
			}
			pushes := len(s.world.Pushes()) - before
			s.read(by)
			shown := ""
			for _, c := range s.copies {
				shown += fmt.Sprintf(" %x", sha256.Sum256([]byte(c.Body)))[:13]
			}
			read += len(s.copies)
			if row.who == "all, nothing private" && strings.HasPrefix(name, "type: ") {
				kinds++
				if len(s.copies) == 0 {
					unread = append(unread, name)
				}
			}
			t.Logf("LINE %s | %s | %s | reads %d%s", name, row.who, answer.Result, len(s.copies), shown)
			if (pushes > 0) != (len(s.copies) > 0) {
				differ++
				t.Errorf("DIFFER %s | %s: %d pushes and %d copies read", name, row.who, pushes, len(s.copies))
			}
		}
	}
	t.Logf("FACT of %d events made from the known types, the holder who sees everything reads all but %d: %q", kinds, len(unread), unread)
	if len(unread)*10 > kinds {
		t.Errorf("most made events have to be read by a holder who sees everything, or nothing is compared")
	}
	t.Logf("FACT %d events for four holders, %d reads, %d where push and read differ", len(events), read, differ)
}
