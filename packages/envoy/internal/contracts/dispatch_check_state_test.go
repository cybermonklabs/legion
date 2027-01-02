package contracts

import (
	"cmp"
	"encoding/json"
	"slices"
	"testing"
)

func TestHideDispatchCheckResultsKeepsTheStateAndTheResultsThatTheReaderSees(t *testing.T) {
	t.Parallel()
	const unsourced = `{"state": "yes", "roles": ["tester", "reviewer"], "results": ["r1", "r2"], "serial": 4}`
	for name, row := range map[string]struct {
		stored, want string
		keeps        bool
	}{
		"a hidden result and its role": {
			stored: `{"state": "yes", "roles": ["tester", "reviewer"], "results": ["r1", "r2", "r3"], ` +
				`"result_sources": [{"project": "PUB", "role": "tester"}, {"project": "PRIV", "role": "reviewer"}, {"project": "PRIV", "role": ""}], "serial": 4}`,
			want: `{"state":"yes","roles":["tester"],"results":["r1"],"result_sources":[{"project":"PUB","role":"tester"}],"serial":4}`,
		},
		"a role that a seen result counts for too": {
			stored: `{"roles": ["tester"], "results": ["r1", "r2"], "result_sources": [{"project": "PRIV", "role": "tester"}, {"project": "PUB", "role": "tester"}]}`,
			want:   `{"roles":["tester"],"results":["r2"],"result_sources":[{"project":"PUB","role":"tester"}]}`,
		},
		"hidden results alone": {
			stored: `{"state": "no", "reason": "fail", "roles": [], "results": ["r1"], "result_sources": [{"project": "PRIV", "role": "tester"}]}`,
			want:   `{"state":"no","reason":"fail","roles":[],"results":[],"result_sources":[]}`,
		},
		"a result past the last source": {
			stored: `{"roles": ["tester"], "results": ["r1", "r2"], "result_sources": [{"project": "PUB", "role": "tester"}]}`,
			want:   `{"roles":["tester"],"results":["r1"],"result_sources":[{"project":"PUB","role":"tester"}]}`,
		},
		"seen results alone": {
			stored: `{"roles": ["tester"], "results": ["r1"], "result_sources": [{"project": "PUB", "role": "tester"}]}`,
			want:   `{"roles": ["tester"], "results": ["r1"], "result_sources": [{"project": "PUB", "role": "tester"}]}`,
		},
		"results that cannot be read, where nothing is hidden": {
			stored: `{"roles": ["tester"], "results": {"r1": true}}`, keeps: true, want: `{"roles": ["tester"], "results": {"r1": true}}`,
		},
		"no sources, where that hides them": {stored: unsourced, want: `{"state":"yes","roles":[],"results":[],"serial":4}`},
		"no sources, where that keeps them": {stored: unsourced, keeps: true, want: unsourced},
		"no sources and no result": {
			stored: `{"state": null, "roles": null, "results": null}`, want: `{"state": null, "roles": null, "results": null}`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var payload map[string]json.RawMessage
			if err := json.Unmarshal([]byte(row.stored), &payload); err != nil {
				t.Fatal(err)
			}
			changed, err := HideDispatchCheckResults(payload, func(project string) bool { return project == "PUB" }, row.keeps)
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

func TestKeepDispatchCheckResultsKeepsWhereEachKeptResultWasRecorded(t *testing.T) {
	t.Parallel()
	const stored = `{"roles": ["tester", "reviewer"], "results": ["r1", "r2", "r3"], ` +
		`"result_sources": [{"project": "PRIV", "role": "tester"}, {"project": "PUB", "role": "reviewer"}]}`
	const unreadable = `{"roles": ["tester"], "results": ["r1","r2"], "result_sources": {"project": "PRIV"}}`
	for name, row := range map[string]struct {
		stored string
		keeps  []string
		want   string
	}{
		"each result": {keeps: []string{"r1", "r2", "r3"}, want: stored},
		"each result, with sources that are no list": {stored: unreadable, keeps: []string{"r1", "r2"}, want: `{"roles":["tester"],"results":["r1","r2"]}`},
		"one result, with sources that are no list":  {stored: unreadable, keeps: []string{"r1"}, want: `{"roles":[],"results":["r1"]}`},
		"one with a source and one without": {
			keeps: []string{"r2", "r3"}, want: `{"roles":["reviewer"],"results":["r2","r3"],"result_sources":[{"project":"PUB","role":"reviewer"}]}`,
		},
		"none": {want: `{"roles":[],"results":[],"result_sources":[]}`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var payload map[string]json.RawMessage
			before := cmp.Or(row.stored, stored)
			if err := json.Unmarshal([]byte(before), &payload); err != nil {
				t.Fatal(err)
			}
			changed, err := KeepDispatchCheckResults(payload, func(_ int, result string) (string, bool) { return "reviewer", slices.Contains(row.keeps, result) })
			if err != nil {
				t.Fatal(err)
			}
			got := json.RawMessage(before)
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
