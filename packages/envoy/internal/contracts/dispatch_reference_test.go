package contracts

import (
	"encoding/json"
	"testing"
)

func TestWithoutReferenceProjectsLeavesOutTheProjectAlone(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct{ stored, want string }{
		"the order of a stored payload": {
			`{"id": "a", "body": "\"project\": \"CORE\"", "project": "OPS", "references_changed": [{"id": "CORE-1", "kind": "issue", "project": "CORE"}, {"id": "b", "ref": "dispatch://CORE/artifact/b", "kind": "artifact", "project": "", "artifact_id": "c"}], "references_changed_truncated": true}`,
			`{"id":"a","body":"\"project\": \"CORE\"","project":"OPS","references_changed":[{"id":"CORE-1","kind":"issue"},{"id":"b","ref":"dispatch://CORE/artifact/b","kind":"artifact","artifact_id":"c"}],"references_changed_truncated":true}`,
		},
		"a project before the other members": {
			`{"references_changed": [{"project": "CORE", "id": "CORE-1"}, {"project" : null}]}`,
			`{"references_changed":[{"id":"CORE-1"},{}]}`,
		},
		"an entry that an earlier server wrote": {
			`{"references_changed": [{"id": "CORE-1", "kind": "issue"}]}`,
			`{"references_changed": [{"id": "CORE-1", "kind": "issue"}]}`,
		},
		"a list of the same name below the payload": {
			`{"ask": {"references_changed": [{"id": "CORE-1", "project": "CORE"}]}, "references_changed": null}`,
			`{"ask": {"references_changed": [{"id": "CORE-1", "project": "CORE"}]}, "references_changed": null}`,
		},
		"the counts of a kind past the cap": {
			`{"id": "a", "references_changed_truncated": true, "references_changed_truncated_kinds": ["issue"], "references_changed_truncated_projects": {"issue": {"CORE": 101}}, "body": "b"}`,
			`{"id":"a","references_changed_truncated":true,"references_changed_truncated_kinds":["issue"],"body":"b"}`,
		},
		"the counts first, beside a list": {
			`{"references_changed_truncated_projects": {"ask": {"CORE": 101}}, "references_changed": [{"id": "CORE-1", "project": "CORE"}]}`,
			`{"references_changed":[{"id":"CORE-1"}]}`,
		},
		"where the results of a check's state were recorded": {
			`{"roles": ["tester"], "results": ["r1"], "result_sources": [{"role": "tester", "project": "CORE"}], "serial": 4}`,
			`{"roles":["tester"],"results":["r1"],"serial":4}`,
		},
		"the projects of an event that reached no session": {
			`{"event_id": 7, "event_type": "child.status", "event_projects": ["CORE", "OPS"]}`,
			`{"event_id":7,"event_type":"child.status"}`,
		},
		"an entry that is null": {
			`{"references_changed": [null, {"id": "CORE-1", "project": "CORE"}]}`,
			`{"references_changed":[null,{"id":"CORE-1"}]}`,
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
	for _, unreadable := range []string{
		`{"references_changed": [{"project": "CORE"`,
		`{"references_changed": ["CORE-1"]}`,
		`{"references_changed": [[{"project": "CORE"}]]}`,
		`{"references_changed": {"project": "CORE"}, "result_sources": [{"project": "CORE"}]}`,
	} {
		if got, err := WithoutReferenceProjects(json.RawMessage(unreadable)); err == nil {
			t.Errorf("%s gives %s, want an error", unreadable, got)
		}
	}
}
