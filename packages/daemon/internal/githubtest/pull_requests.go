package githubtest

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

// OpenPullRequestsQuery names the repository and head ref in a branch lookup.
type OpenPullRequestsQuery struct {
	Repository string
	Head       string
}

// ReadOpenPullRequests recognizes the branch lookup without consuming other GraphQL requests.
func ReadOpenPullRequests(r *http.Request) (OpenPullRequestsQuery, bool) {
	if r.Method != http.MethodPost || r.URL.Path != "/graphql" {
		return OpenPullRequestsQuery{}, false
	}
	body, err := io.ReadAll(r.Body)
	r.Body = io.NopCloser(bytes.NewReader(body))
	var request struct {
		Query     string `json:"query"`
		Variables struct {
			Owner, Name, Head string
		} `json:"variables"`
	}
	if err != nil || json.Unmarshal(body, &request) != nil || !strings.HasPrefix(strings.TrimSpace(request.Query), "query OpenPullRequestsByHead(") {
		return OpenPullRequestsQuery{}, false
	}
	return OpenPullRequestsQuery{Repository: request.Variables.Owner + "/" + request.Variables.Name, Head: request.Variables.Head}, true
}

// WriteOpenPullRequests answers one page of the branch lookup using pull requests in the REST
// wire shape. The caller selects and orders the nodes, including any intentionally wrong refs.
func WriteOpenPullRequests(t testing.TB, w http.ResponseWriter, pulls ...string) {
	t.Helper()
	type repo struct {
		NameWithOwner string `json:"full_name"`
	}
	type ref struct {
		Ref  string `json:"ref"`
		SHA  string `json:"sha"`
		Repo *repo  `json:"repo"`
	}
	nameWithOwner := func(repository *repo) map[string]string {
		if repository == nil {
			return nil
		}
		return map[string]string{"nameWithOwner": repository.NameWithOwner}
	}
	nodes := make([]map[string]any, 0, len(pulls))
	for _, body := range pulls {
		var pull struct {
			Number    int             `json:"number"`
			State     string          `json:"state"`
			URL       string          `json:"html_url"`
			Body      string          `json:"body"`
			Base      ref             `json:"base"`
			Head      ref             `json:"head"`
			UpdatedAt json.RawMessage `json:"updated_at"`
		}
		if err := json.Unmarshal([]byte(body), &pull); err != nil {
			t.Errorf("decode the GitHub pull request fixture: %v", err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		nodes = append(nodes, map[string]any{
			"number": pull.Number, "state": strings.ToUpper(pull.State), "url": pull.URL, "body": pull.Body,
			"baseRefName": pull.Base.Ref, "baseRepository": nameWithOwner(pull.Base.Repo),
			"headRefName": pull.Head.Ref, "headRefOid": pull.Head.SHA, "headRepository": nameWithOwner(pull.Head.Repo),
			"updatedAt": pull.UpdatedAt,
		})
	}
	data := map[string]any{"repository": map[string]any{"pullRequests": map[string]any{
		"nodes": nodes, "pageInfo": map[string]any{"hasNextPage": false, "endCursor": nil},
	}}}
	if err := json.NewEncoder(w).Encode(map[string]any{"data": data}); err != nil {
		t.Errorf("write the GitHub pull request fixture: %v", err)
	}
}
