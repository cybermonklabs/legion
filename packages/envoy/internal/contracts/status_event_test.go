package contracts

import (
	"encoding/json"
	"testing"
)

const statusEventSHA = "6113728f27ae82c7b1a177c8d03f9e96e0adf246"

// A status delivery's JSON maps to these observations: a member that is missing, null or of another
// type is empty, a number is read as the float64 it decodes to, so 9007199254740993 is
// 9007199254740992, a key matches only in its own case, and a repeated key's last value stands.
func TestAStatusEventsJSONMapsToItsObservation(t *testing.T) {
	t.Parallel()
	const named = `"sha":"` + statusEventSHA + `","context":"ci/a"`
	observed := StatusObservation{Owner: "unknown", Repo: "unknown", SHA: statusEventSHA, Context: "ci/a", Webhook: true}
	with := func(change func(*StatusObservation)) StatusObservation {
		want := observed
		change(&want)
		return want
	}
	for _, row := range []struct {
		name, payload string
		want          StatusObservation
		ok            bool
	}{
		{"every member", `{` + named + `,"id":41,"state":"FAILURE","created_at":"2026-12-20T00:00:00Z","target_url":"https://ci.example/1",` +
			`"description":"2 failed","branches":[{"name":"main","commit":{"sha":"other"}}],"sender":{"login":"octocat","id":7},` +
			`"repository":{"id":517,"node_id":"R_1","full_name":"acme/widgets"}}`,
			StatusObservation{Owner: "acme", Repo: "widgets", SHA: statusEventSHA, ID: "41", Context: "ci/a", State: "failure",
				CreatedAt: "2026-12-20T00:00:00Z", URL: "https://ci.example/1", Description: "2 failed", Webhook: true,
				Repository: RepositoryIDs{ID: "517", NodeID: "R_1"}, NoBranchHead: true, CreatorLogin: "octocat", CreatorID: "7"}, true},
		{"missing members", `{` + named + `}`, observed, true},
		{"null members", `{` + named + `,"id":null,"state":null,"created_at":null,"target_url":null,"description":null,"branches":null,` +
			`"sender":null,"repository":null}`, observed, true},
		{"members of another type", `{` + named + `,"state":1,"created_at":[],"target_url":{},"description":false,"branches":{},` +
			`"sender":"octocat","repository":[]}`, observed, true},
		{"rounded numbers", `{` + named + `,"id":9007199254740993,"sender":{"login":"octocat","id":9007199254740993},` +
			`"repository":{"id":9007199254740993,"name":"widgets","owner":{"login":"acme"}}}`,
			with(func(o *StatusObservation) {
				o.Owner, o.Repo, o.ID = "acme", "widgets", "9007199254740992"
				o.CreatorLogin, o.CreatorID, o.Repository.ID = "octocat", "9007199254740992", "9007199254740992"
			}), true},
		{"fractional and textual numbers", `{` + named + `,"id":1.5,"sender":{"login":"octocat","id":"7"},"repository":{"id":17.75}}`,
			with(func(o *StatusObservation) { o.ID, o.CreatorLogin, o.CreatorID = "1.5", "octocat", "7" }), true},
		{"keys in another case", `{` + named + `,"ID":41,"State":"failure","Repository":{"full_name":"acme/widgets"}}`, observed, true},
		{"a repeated key", `{` + named + `,"repository":{"id":517,"full_name":"acme/widgets"},"repository":{"full_name":"acme/gadgets"}}`,
			with(func(o *StatusObservation) { o.Owner, o.Repo = "acme", "gadgets" }), true},
		{"no context", `{"sha":"` + statusEventSHA + `"}`, StatusObservation{}, false},
		{"a null sha", `{"sha":null,"context":"ci/a"}`, StatusObservation{}, false},
		{"null", `null`, StatusObservation{}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var body map[string]any
			if err := json.Unmarshal([]byte(row.payload), &body); err != nil {
				t.Fatal(err)
			}
			if got, ok := GithubStatusEventObservation(body); ok != row.ok || got != row.want {
				t.Errorf("observation = %+v, %t; want %+v, %t", got, ok, row.want, row.ok)
			}
			event, err := DecodeGithubStatusEvent([]byte(row.payload))
			if !row.ok {
				if err == nil || err.Error() != "the delivery names no context or no commit" {
					t.Errorf("raw observation error = %v, want no context or commit", err)
				}
			} else if err != nil || event.Observation != row.want || event.Marker != nil {
				t.Errorf("raw observation = %+v, %v; want %+v", event, err, row.want)
			}
		})
	}
}
