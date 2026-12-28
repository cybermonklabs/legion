package contracts

import (
	"encoding/json"
	"testing"
)

func TestHideDispatchCheckResultsKeepsTheStateAndTheResultsThatTheReaderSees(t *testing.T) {
	t.Parallel()
	yes, no := func() bool { return true }, func() bool { return false }
	const unsourced = `{"state": "yes", "roles": ["tester", "reviewer"], "results": ["r1", "r2"], "serial": 4}`
	for name, row := range map[string]struct {
		stored, want string
		unknown      func() bool
	}{
		"a hidden result and its role": {
			stored: `{"state": "yes", "roles": ["tester", "reviewer"], "results": ["r1", "r2", "r3"], ` +
				`"result_sources": [{"project": "PUB", "role": "tester"}, {"project": "PRIV", "role": "reviewer"}, {"project": "PRIV", "role": ""}], "serial": 4}`,
			want: `{"state":"yes","roles":["tester"],"results":["r1"],"serial":4}`,
		},
		"a role that a seen result counts for too": {
			stored: `{"roles": ["tester"], "results": ["r1", "r2"], "result_sources": [{"project": "PRIV", "role": "tester"}, {"project": "PUB", "role": "tester"}]}`,
			want:   `{"roles":["tester"],"results":["r2"]}`,
		},
		"hidden results alone": {
			stored: `{"state": "no", "reason": "fail", "roles": [], "results": ["r1"], "result_sources": [{"project": "PRIV", "role": "tester"}]}`,
			want:   `{"state":"no","reason":"fail","roles":[],"results":[]}`,
		},
		"a result past the last source": {
			stored: `{"roles": ["tester"], "results": ["r1", "r2"], "result_sources": [{"project": "PUB", "role": "tester"}]}`,
			want:   `{"roles":["tester"],"results":["r1"]}`,
		},
		"seen results alone": {
			stored: `{"roles": ["tester"], "results": ["r1"], "result_sources": [{"project": "PUB", "role": "tester"}]}`,
			want:   `{"roles":["tester"],"results":["r1"]}`,
		},
		"no sources, for a reader who misses a project":  {stored: unsourced, unknown: no, want: `{"state":"yes","roles":[],"results":[],"serial":4}`},
		"no sources, for a reader who misses no project": {stored: unsourced, unknown: yes, want: unsourced},
		"no sources, where nobody can tell":              {stored: unsourced, want: unsourced},
		"no sources and no result": {
			stored: `{"state": null, "roles": null, "results": null}`, want: `{"state": null, "roles": null, "results": null}`, unknown: no,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var payload map[string]json.RawMessage
			if err := json.Unmarshal([]byte(row.stored), &payload); err != nil {
				t.Fatal(err)
			}
			changed, err := HideDispatchCheckResults(payload, func(project string) bool { return project == "PUB" }, row.unknown)
			if err != nil {
				t.Fatal(err)
			}
			got := json.RawMessage(row.stored)
			if changed {
				if got, err = EncodeInStoredOrder(got, payload); err != nil {
					t.Fatal(err)
				}
			}
			if string(got) != row.want {
				t.Errorf("the payload is %s, want %s", got, row.want)
			}
		})
	}
}
