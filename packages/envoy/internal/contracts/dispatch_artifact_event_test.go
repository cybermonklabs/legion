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

func TestDispatchArtifactEventsLeaveOutAHiddenReference(t *testing.T) {
	t.Parallel()
	const hidden = `{"kind":"issue","id":"PRIVATE-1"},{"kind":"block","id":"PRIVATE-1/artifact/plan-md#b-first","ref":"dispatch://PRIVATE-1/artifact/plan-md#b-first"}`
	const seen = `{"kind":"issue","id":"PUBLIC-2"}`
	for kind, members := range map[string]string{
		"artifact.version": `"artifact_id":"document","version":{"number":2}`,
		"artifact.created": `"artifact":{"id":"document","created_by":{"kind":"user","id":"alice"},"versions":[{"number":1}]}`,
		"artifact.removed": `"artifact":{"id":"document"}`,
	} {
		for references, want := range map[string]string{
			`[` + hidden + `,` + seen + `]`: `{` + members + `,"references_changed":[` + seen + `]}`,
			`[` + hidden + `]`:              `{` + members + `}`,
			`[` + seen + `]`:                "",
		} {
			stored := `{` + members + `,"references_changed":` + references + `}`
			for _, seesPrivate := range []bool{true, false} {
				var fields map[string]json.RawMessage
				if err := json.Unmarshal([]byte(stored), &fields); err != nil {
					t.Fatal(err)
				}
				projected, err := ProjectableDispatchRelationships(kind).Apply(json.RawMessage(stored), fields, "PUBLIC", func(project string) bool {
					return seesPrivate || project == "PUBLIC"
				}, func() bool { return seesPrivate })
				if err != nil {
					t.Fatal(err)
				}
				if seesPrivate {
					if projected != nil {
						t.Errorf("a reader who sees every project got %s with %s replaced by %s", kind, stored, projected)
					}
				} else if string(projected) != want {
					t.Errorf("a reader without PRIVATE got %s of %s as %q, want %q", kind, stored, projected, want)
				}
			}
		}
	}
}
