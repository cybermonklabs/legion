package contracts

import (
	"encoding/json"
	"testing"
)

func TestWithoutReferenceProjectsLeavesOutTheProjectAlone(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct{ stored, want string }{
		"the order and the spaces of a stored payload": {
			`{"id": "a", "body": "\"project\": \"CORE\"", "project": "OPS", "references_changed": [{"id": "CORE-1", "kind": "issue", "project": "CORE"}, {"id": "b", "ref": "dispatch://CORE/artifact/b", "kind": "artifact", "project": "", "artifact_id": "c"}], "references_changed_truncated": true}`,
			`{"id": "a", "body": "\"project\": \"CORE\"", "project": "OPS", "references_changed": [{"id": "CORE-1", "kind": "issue"}, {"id": "b", "ref": "dispatch://CORE/artifact/b", "kind": "artifact", "artifact_id": "c"}], "references_changed_truncated": true}`,
		},
		"a project before the other members": {
			`{"references_changed": [{"project": "CORE", "id": "CORE-1"}, {"project" : null}]}`,
			`{"references_changed": [{"id": "CORE-1"}, {}]}`,
		},
		"an entry that an earlier server wrote": {
			`{"references_changed": [{"id": "CORE-1", "kind": "issue"}]}`,
			`{"references_changed": [{"id": "CORE-1", "kind": "issue"}]}`,
		},
		"a list of the same name below the payload": {
			`{"ask": {"references_changed": [{"id": "CORE-1", "project": "CORE"}]}, "references_changed": null}`,
			`{"ask": {"references_changed": [{"id": "CORE-1", "project": "CORE"}]}, "references_changed": null}`,
		},
		"a payload without references": {`{"project": "CORE"}`, `{"project": "CORE"}`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, err := WithoutReferenceProjects(json.RawMessage(row.stored))
			if err != nil || string(got) != row.want {
				t.Fatalf("WithoutReferenceProjects = %s, %v; want %s", got, err, row.want)
			}
		})
	}
	if got, err := WithoutReferenceProjects(json.RawMessage(`{"references_changed": [{"project": "CORE"`)); err == nil {
		t.Fatalf("a payload that ends early gives %s, want an error", got)
	}
}
