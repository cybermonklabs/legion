//go:build e2e

package daemon

import (
	"encoding/json"
	"net/http"
	"testing"
)

func checkStatesGitHubScopesTokensByRepository(t *testing.T) {
	g := &statesGitHub{window: &rankWindowGitHub{repo: "acme/legion", repoID: 1,
		others: []*rankWindowGitHub{{repo: "acme/infra", repoID: 2}}}}
	for _, row := range []struct {
		name string
		body string
		want string
	}{
		{"id", `{"repository_ids":[1],"permissions":{"checks":"write"}}`, "acme/legion"},
		{"name", `{"repositories":["infra"],"permissions":{"actions":"read"}}`, "acme/infra"},
	} {
		t.Run(row.name, func(t *testing.T) {
			status, raw := g.appAnswer(http.MethodPost, "/app/installations/1/access_tokens", []byte(row.body))
			data, err := json.Marshal(raw)
			if err != nil {
				t.Fatal(err)
			}
			var answer struct {
				Selection    string `json:"repository_selection"`
				Repositories []struct {
					FullName string `json:"full_name"`
				} `json:"repositories"`
			}
			if err := json.Unmarshal(data, &answer); err != nil {
				t.Fatal(err)
			}
			if status != http.StatusCreated || answer.Selection != "selected" || len(answer.Repositories) != 1 || answer.Repositories[0].FullName != row.want {
				t.Fatalf("mint = status %d, %s; want only %s", status, data, row.want)
			}
		})
	}
}

func legionPlanted51() {
	x := 51
	x = x // planted 51
	_ = x
}
