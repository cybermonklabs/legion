package contracts

import (
	"bytes"
	"encoding/json"
	"testing"
)

func TestDispatchArtifactEventsProjectVersionAuthors(t *testing.T) {
	t.Parallel()
	const authors = `[{"kind":"session","id":"private-writer","project":"PRIVATE"},{"kind":"session","id":"public-writer","project":"PUBLIC"}]`
	const version = `{"number":2,"authors":` + authors + `}`
	const artifact = `{"id":"document","created_by":{"kind":"session","id":"private-creator","project":"PRIVATE"},"versions":[` + version + `]}`
	for _, example := range []struct {
		kind, payload string
	}{
		{"artifact.version", `{"artifact_id":"document","version":` + version + `}`},
		{"artifact.created", `{"artifact":` + artifact + `}`},
		{"artifact.renamed", `{"artifact":` + artifact + `,"previous_name":"before.md"}`},
		{"artifact.removed", `{"artifact":` + artifact + `}`},
	} {
		t.Run(example.kind, func(t *testing.T) {
			projection := ProjectableDispatchRelationships(example.kind)
			if !DispatchWorkflowActorScoped(example.kind) || !projection.NeedsPayload() {
				t.Fatal("the actor and version authors must use recipient visibility")
			}
			for _, seesPrivate := range []bool{true, false} {
				var fields map[string]json.RawMessage
				if err := json.Unmarshal([]byte(example.payload), &fields); err != nil {
					t.Fatal(err)
				}
				projected, err := projection.Apply(json.RawMessage(example.payload), fields, "PUBLIC", func(project string) bool {
					return seesPrivate && project == "PRIVATE"
				}, func() bool { return seesPrivate })
				if err != nil {
					t.Fatal(err)
				}
				if seesPrivate {
					if projected != nil {
						t.Fatalf("the authorized reader's event was changed: %s", projected)
					}
					continue
				}
				if bytes.Contains(projected, []byte("private-writer")) || bytes.Contains(projected, []byte("private-creator")) ||
					bytes.Contains(projected, []byte("PRIVATE")) || !bytes.Contains(projected, []byte("public-writer")) ||
					!bytes.Contains(projected, []byte(`"number":2`)) {
					t.Fatalf("denied reader got %s; want the version and its visible author only", projected)
				}
			}
		})
	}
}

func TestDispatchFolderEventsProjectTheirMaker(t *testing.T) {
	t.Parallel()
	const folder = `{"id":"folder","issue_key":"PUBLIC-1","name":"Designs","created_by":{"kind":"session","id":"private-creator","project":"PRIVATE"},"documents":["document"]}`
	for _, example := range []struct {
		kind, payload string
	}{
		{"folder.created", `{"folder":` + folder + `}`},
		{"folder.renamed", `{"folder":` + folder + `,"previous_name":"Drafts"}`},
		{"folder.moved", `{"folder":` + folder + `,"previous_parent_id":null}`},
		{"folder.removed", `{"folder":` + folder + `,"parent_id":null,"moved_folders":[],"moved_documents":["document"]}`},
	} {
		t.Run(example.kind, func(t *testing.T) {
			projection := ProjectableDispatchRelationships(example.kind)
			if !DispatchWorkflowActorScoped(example.kind) || !projection.NeedsPayload() {
				t.Fatal("the actor and the folder's maker must use recipient visibility")
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal([]byte(example.payload), &fields); err != nil {
				t.Fatal(err)
			}
			projected, err := projection.Apply(json.RawMessage(example.payload), fields, "PUBLIC", func(string) bool { return false }, func() bool { return false })
			if err != nil {
				t.Fatal(err)
			}
			if bytes.Contains(projected, []byte("private-creator")) || bytes.Contains(projected, []byte("PRIVATE")) ||
				!bytes.Contains(projected, []byte(`"name":"Designs"`)) || !bytes.Contains(projected, []byte(`"document"`)) {
				t.Fatalf("denied reader got %s; want the folder without its private maker", projected)
			}
		})
	}
	if !DispatchWorkflowActorScoped("artifact.placed") {
		t.Fatal("the actor of a filing must use recipient visibility")
	}
}
