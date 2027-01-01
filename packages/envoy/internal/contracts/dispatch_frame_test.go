package contracts

import (
	"encoding/json"
	"os"
	"reflect"
	"slices"
	"testing"
)

func TestDispatchPayloadIsEventAgreesWithTheHostsReading(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile("../../../contracts/fixtures/dispatch-frame-verdicts.json")
	if err != nil {
		t.Fatalf("read the verdicts fixture: %v", err)
	}
	var cases []struct {
		Name    string `json:"name"`
		Payload string `json:"payload"`
		Kind    string `json:"kind"`
	}
	if err := json.Unmarshal(data, &cases); err != nil {
		t.Fatalf("decode the verdicts fixture: %v", err)
	}
	events := 0
	for _, c := range cases {
		if c.Kind == "event" {
			events++
		}
		if got := DispatchPayloadIsEvent([]byte(c.Payload)); got != (c.Kind == "event") {
			t.Errorf("DispatchPayloadIsEvent(%s) = %t; the host reads it as %s (%s)", c.Payload, got, c.Kind, c.Name)
		}
	}
	if len(cases) < 500 || events < 100 || events == len(cases) {
		t.Fatalf("the fixture holds %d payloads, %d of them events: it tests too little to tell the readers apart", len(cases), events)
	}
}

func TestDispatchPayloadIsEventIsOneJSONValue(t *testing.T) {
	t.Parallel()
	event := `{"issue_key":"CORE-1","type":"comment.created","actor":{"kind":"user","id":"alice"},"payload":{"id":"c-1"}}`
	if !DispatchPayloadIsEvent([]byte(event + " \n")) {
		t.Errorf("DispatchPayloadIsEvent of an event and blanks = false, want true")
	}
	for _, tail := range []string{"]", "}", "} garbage", "] " + event, " \n]", "{}", "x"} {
		if DispatchPayloadIsEvent([]byte(event + tail)) {
			t.Errorf("DispatchPayloadIsEvent of an event and the tail %q = true, want false", tail)
		}
	}
}

func TestDispatchPayloadIsEventRefusesAPrototypeKey(t *testing.T) {
	t.Parallel()
	event := `{"issue_key":"CORE-1","type":"comment.created","actor":{"kind":"user","id":"alice"},"payload":{"id":"c-1"}}`
	if !DispatchPayloadIsEvent([]byte(event)) {
		t.Fatalf("control: DispatchPayloadIsEvent(%s) = false, want true", event)
	}
	proto := `{"issue_key":"CORE-1","type":"comment.created","actor":{"kind":"user","id":"alice"},"payload":{"id":"c-1","__proto__":{"body":"PUB"}}}`
	if DispatchPayloadIsEvent([]byte(proto)) {
		t.Fatalf("DispatchPayloadIsEvent(%s) = true, want false", proto)
	}
}

func TestDispatchWorkflowActorUsesStoredAttribution(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		actor  DispatchWorkflowActor
		source string
		hidden bool
	}{
		{"foreign writer", DispatchWorkflowActor{Kind: "session", ID: "writer", Project: "PRIV"}, "PUB", true},
		{"source writer", DispatchWorkflowActor{Kind: "session", ID: "writer", Project: "PUB"}, "PUB", false},
		{"source writer without listed grant", DispatchWorkflowActor{Kind: "session", Project: "PRIV"}, "PRIV", false},
		{"legacy daemon", DispatchWorkflowActor{Kind: "session", ID: "legion-daemon:PRIV"}, "PUB", true},
		{"delegated daemon", DispatchWorkflowActor{Kind: "session", ID: "writer", Project: "PUB", ActingSession: "legion-daemon:PRIV"}, "PUB", true},
		{"person", DispatchWorkflowActor{Kind: "user", ID: "alice"}, "PUB", false},
		{"unplaced", DispatchWorkflowActor{Kind: "session", ID: "writer"}, "PUB", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := row.actor.HiddenFrom(row.source, func(project string) bool { return project == "PUB" }); got != row.hidden {
				t.Fatalf("hidden=%t, want %t", got, row.hidden)
			}
			if row.actor.HiddenFrom(row.source, func(string) bool { return true }) {
				t.Fatal("authorized reader lost attribution")
			}
		})
	}
}

func TestDispatchPlanProjectionKeepsVisibleTaskInputs(t *testing.T) {
	t.Parallel()
	raw := `{"issue":"PUB-1","tasks":[{"id":"work","child_issue":"PRIV-2","steps":["implementer"],"needs":["local","private","dispatch://PRIV-2/artifact/plan#b-work","PUB-2/artifact/plan#b-work"],"qualified_needs":[{"issue":"PRIV-2","reference":"private"},{"issue":"PUB-2","reference":"local"}],"dependency_inputs":[{"issue":"PRIV-2","value":"hidden"},{"issue":"PUB-2","value":"visible"}],"extra":"kept"}]}`
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &fields); err != nil {
		t.Fatal(err)
	}
	projected, err := ProjectableDispatchEvent("plan.recorded").Apply(json.RawMessage(raw), fields, func(project string) bool { return project == "PUB" }, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(projected, &got); err != nil {
		t.Fatal(err)
	}
	var want map[string]any
	if err := json.Unmarshal([]byte(`{"issue":"PUB-1","tasks":[{"id":"work","steps":["implementer"],"needs":["local","PUB-2/artifact/plan#b-work"],"qualified_needs":[{"issue":"PUB-2","reference":"local"}],"dependency_inputs":[{"issue":"PUB-2","value":"visible"}],"extra":"kept"}]}`), &want); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("plan projection=%s", projected)
	}
	for _, invalid := range []string{`{"tasks":"not-a-list"}`, `{"tasks":[{"qualified_needs":[{"issue":"invalid","reference":"x"}]}]}`} {
		if err := json.Unmarshal([]byte(invalid), &fields); err != nil {
			t.Fatal(err)
		}
		if _, err := ProjectableDispatchEvent("plan.recorded").Apply(json.RawMessage(invalid), fields, func(string) bool { return true }, nil, nil, nil); err == nil {
			t.Fatalf("invalid plan target was accepted: %s", invalid)
		}
	}
}

func TestEveryReferenceEventProjectsItsNamedItems(t *testing.T) {
	t.Parallel()
	for _, event := range []struct{ kind, payload string }{
		{"issue.created", `{"key":"PUB-1","title":"Guess PRIV-1"}`},
		{"issue.updated", `{"key":"PUB-1","title":"Guess PRIV-1"}`},
		{"issue.closed", `{"key":"PUB-1","title":"Guess PRIV-1"}`},
		{"artifact.created", `{"artifact":{"id":"doc","name":"Guess PRIV-1"}}`},
		{"artifact.version", `{"artifact_id":"doc","version":{"number":1,"summary":"Guess PRIV-1"}}`},
		{"ask.opened", `{"id":"question","kind":"question","question":"Guess PRIV-1"}`},
		{"ask.answered", `{"id":"question","kind":"question","question":"Guess PRIV-1"}`},
		{"ask.edited", `{"id":"question","kind":"question","question":"Guess PRIV-1"}`},
		{"ask.resolved", `{"id":"question","kind":"question","question":"Guess PRIV-1"}`},
		{"ask.handed_back", `{"id":"question","kind":"question","question":"Guess PRIV-1"}`},
		{"ask.asked_of", `{"id":"question","kind":"question","question":"Guess PRIV-1"}`},
		{"ask.anchor_refreshed", `{"id":"question","kind":"question","question":"Guess PRIV-1"}`},
		{"comment.created", `{"id":"comment","body":"Guess PRIV-1"}`},
		{"comment.edited", `{"id":"comment","body":"Guess PRIV-1"}`},
		{"comment.deleted", `{"id":"comment","body":"Guess PRIV-1"}`},
		{"comment.answered", `{"id":"comment","body":"Guess PRIV-1"}`},
		{"comment.resolved", `{"id":"comment","body":"Guess PRIV-1"}`},
		{"comment.reopened", `{"id":"comment","body":"Guess PRIV-1"}`},
		{"comment.anchor_refreshed", `{"id":"comment","body":"Guess PRIV-1"}`},
		{"suggestion.accepted", `{"id":"comment","body":"Guess PRIV-1"}`},
		{"suggestion.rejected", `{"id":"comment","body":"Guess PRIV-1"}`},
		{"message.created", `{"id":"message","body":"Guess PRIV-1"}`},
		{"message.edited", `{"id":"message","body":"Guess PRIV-1"}`},
		{"message.deleted", `{"id":"message","body":"Guess PRIV-1"}`},
		{"message.answered", `{"id":"message","body":"Guess PRIV-1"}`},
		{"references.published", `{"artifact_id":"doc","version":1,"version_event_id":7}`},
		{"handoff.recorded", `{"handoff_id":"handoff","phase":"test","version":1}`},
		{"step.recorded", `{"issue":"PUB-1","body":"Guess PRIV-1"}`},
		{"plan.recorded", `{"issue":"PUB-1","body":"Guess PRIV-1"}`},
		{"workflow.task.changed", `{"task":"work","body":"Guess PRIV-1"}`},
		{"workflow.report.accepted", `{"task":"work","body":"Guess PRIV-1"}`},
		{"block.repaired", `{"block_id":"b1","body":"Guess PRIV-1"}`},
	} {
		t.Run(event.kind, func(t *testing.T) {
			const references = `[{"kind":"issue","id":"PRIV-1","project":"PRIV"},{"kind":"ask","id":"private-ask","artifact_id":"private-doc","project":"PRIV"},{"kind":"artifact","id":"private-file","project":"PRIV"},{"kind":"block","id":"PRIV/artifact/plan#b1","artifact_id":"private-doc","project":"PRIV"},{"kind":"issue","id":"PUB-2","project":"PUB"},{"kind":"ask","id":"visible-ask","artifact_id":"visible-doc","project":"PUB"},{"kind":"artifact","id":"projectless-file","project":""}]`
			for _, authorized := range []bool{false, true} {
				var fields map[string]json.RawMessage
				if err := json.Unmarshal([]byte(event.payload), &fields); err != nil {
					t.Fatal(err)
				}
				fields["references_changed"] = json.RawMessage(references)
				original, err := json.Marshal(fields)
				if err != nil {
					t.Fatal(err)
				}
				projected, err := ProjectableDispatchEvent(event.kind).Apply(original, fields,
					func(project string) bool { return project != "PRIV" || authorized }, func() bool { return authorized },
					func() bool { return authorized }, func(DispatchReference) bool { return authorized })
				if err != nil {
					t.Fatal(err)
				}
				if authorized {
					if projected != nil {
						t.Fatalf("authorized event changed: %s", projected)
					}
					continue
				}
				if projected == nil {
					t.Fatalf("%s did not filter its named items: %s", event.kind, original)
				}
				var got map[string]json.RawMessage
				if err := json.Unmarshal(projected, &got); err != nil {
					t.Fatal(err)
				}
				var named []struct{ ID string }
				if err := json.Unmarshal(got["references_changed"], &named); err != nil {
					t.Fatal(err)
				}
				var ids []string
				for _, item := range named {
					ids = append(ids, item.ID)
				}
				if !reflect.DeepEqual(ids, []string{"PUB-2", "visible-ask"}) {
					t.Fatalf("%s references = %v: %s", event.kind, ids, projected)
				}
				delete(got, "references_changed")
				var want map[string]json.RawMessage
				if err := json.Unmarshal([]byte(event.payload), &want); err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(got, want) {
					t.Fatalf("visible payload changed: got %s, want %s", projected, event.payload)
				}
			}
		})
	}
}

func TestAnItemWithoutAProjectIsNamedOnlyToAReaderWhoSeesIt(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name string
		sees []string
		want []string
	}{
		{"a reader who sees none of them", nil, []string{"PUB-1"}},
		{"a reader who sees one of them", []string{"old-ask"}, []string{"old-ask", "PUB-1"}},
		{"a reader who sees each", []string{"known-projectless", "old-file", "old-ask"}, []string{"known-projectless", "old-file", "old-ask", "PUB-1"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			var fields map[string]json.RawMessage
			stored := json.RawMessage(`{"body":"Guess PRIV-1","references_changed":[{"kind":"artifact","id":"known-projectless","project":""},{"kind":"artifact","id":"old-file"},{"kind":"ask","id":"old-ask","artifact_id":"old-document","project":null},{"kind":"issue","id":"PUB-1"}]}`)
			if err := json.Unmarshal(stored, &fields); err != nil {
				t.Fatal(err)
			}
			projected, err := ProjectableDispatchEvent("message.created").Apply(stored, fields,
				func(project string) bool { return project == "PUB" }, nil, nil, func(item DispatchReference) bool { return slices.Contains(test.sees, item.ID) })
			if err != nil {
				t.Fatal(err)
			}
			if projected == nil {
				projected, err = json.Marshal(fields)
				if err != nil {
					t.Fatal(err)
				}
			}
			var got struct {
				Body       string
				References []struct{ ID string } `json:"references_changed"`
			}
			if err := json.Unmarshal(projected, &got); err != nil {
				t.Fatal(err)
			}
			var ids []string
			for _, item := range got.References {
				ids = append(ids, item.ID)
			}
			if got.Body != "Guess PRIV-1" || !reflect.DeepEqual(ids, test.want) {
				t.Fatalf("placement projection = %s, want %v", projected, test.want)
			}
		})
	}
}

func TestReferenceProjectionRejectsMalformedMetadata(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{`{}`, `["not-an-item"]`, `[{"kind":"artifact","id":"file","project":[]}]`} {
		fields := map[string]json.RawMessage{"references_changed": json.RawMessage(raw)}
		if _, err := ProjectableDispatchEvent("message.created").Apply(nil, fields, func(string) bool { return true }, nil, nil, nil); err == nil {
			t.Fatalf("malformed references were accepted: %s", raw)
		}
	}
}

func TestAReferenceGoesWhenAnyOfItsFieldsNamesAHiddenProject(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, entry string
		stays       bool
	}{
		{"the recorded project alone is hidden", `{"kind":"issue","id":"PUB-2","project":"PRIV"}`, false},
		{"the id of an issue", `{"kind":"issue","id":"PRIV-2","project":"PUB"}`, false},
		{"the issue of an ask", `{"kind":"ask","id":"a","issue_key":"PRIV-2","project":"PUB"}`, false},
		{"the address of a file", `{"kind":"artifact","id":"f","ref":"dispatch://PRIV/artifact/plan","project":"PUB"}`, false},
		{"the id of a block", `{"kind":"block","id":"PRIV-2/artifact/plan#b1","ref":"dispatch://PUB/artifact/plan#b1","project":"PUB"}`, false},
		{"an agent's file, which names no project", `{"kind":"artifact","id":"f","ref":"dispatch://agent/ses_other/artifact/notes"}`, false},
		{"every field names a visible project", `{"kind":"block","id":"PUB-2/artifact/plan#b1","issue_key":"PUB-2","ref":"dispatch://PUB/artifact/plan#b1","project":"PUB"}`, true},
	} {
		fields := map[string]json.RawMessage{"references_changed": json.RawMessage(`[` + row.entry + `]`)}
		if _, err := ProjectableDispatchEvent("message.created").Apply(json.RawMessage(`{}`), fields, func(project string) bool { return project == "PUB" }, nil, nil, nil); err != nil {
			t.Fatalf("%s: %v", row.name, err)
		}
		if _, stays := fields["references_changed"]; stays != row.stays {
			t.Errorf("%s: the entry stays: %t, want %t", row.name, stays, row.stays)
		}
	}
}

func TestAReviewOfAVisibleDocumentLosesOnlyItsHiddenParentIssue(t *testing.T) {
	t.Parallel()
	const stored = `{"artifact_id":"doc","version":2,"parent_issue_key":"PRIV-1","reason":"Readable review"}`
	for _, kind := range []string{"artifact.approved", "artifact.changes_requested"} {
		for project, want := range map[string]string{"PUB": `{"artifact_id":"doc","version":2,"reason":"Readable review"}`, "PRIV": ""} {
			var fields map[string]json.RawMessage
			if err := json.Unmarshal([]byte(stored), &fields); err != nil {
				t.Fatal(err)
			}
			got, err := ProjectableDispatchEvent(kind).Apply(json.RawMessage(stored), fields, func(asked string) bool { return asked == project }, nil, nil, nil)
			if err != nil || string(got) != want {
				t.Errorf("%s for a reader of %s: %q, %v, want %q", kind, project, got, err, want)
			}
		}
	}
}
