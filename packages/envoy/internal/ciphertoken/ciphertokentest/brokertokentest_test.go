package ciphertokentest_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
)

// The stub broker answers GET /v1/project-repositories as the broker does an edge listener: the
// repositories the test gave a project, [] for a project given none, 403 PROJECT_NOT_LISTED for a
// project it was given nothing of, and the refusal the test asks for in place of every answer until
// the test lifts it. A read is no introspection, so the introspection count stays where it was.
func TestTheStubBrokerAnswersTheProjectRepositoriesItIsGiven(t *testing.T) {
	t.Parallel()
	broker := ciphertokentest.NewStubBroker(t)
	broker.Repositories("PRIV", "acme/pub", "acme/two")
	broker.Repositories("EMPTY")

	type answer struct {
		status       int
		project      string
		repositories []string
		code         string
	}
	read := func(project string) answer {
		t.Helper()
		response, err := broker.Server.Client().Get(broker.Server.URL + ciphertokentest.ProjectRepositoriesPath + "?project=" + url.QueryEscape(project))
		if err != nil {
			t.Fatalf("read the repositories of %s: %v", project, err)
		}
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		if err != nil {
			t.Fatalf("read the answer for %s: %v", project, err)
		}
		var decoded struct {
			Project      string    `json:"project"`
			Repositories *[]string `json:"repositories"`
			Code         string    `json:"code"`
		}
		if err := json.Unmarshal(body, &decoded); err != nil {
			t.Fatalf("decode the answer for %s %q: %v", project, body, err)
		}
		got := answer{status: response.StatusCode, project: decoded.Project, code: decoded.Code}
		if decoded.Repositories != nil {
			got.repositories = *decoded.Repositories
			if got.repositories == nil {
				t.Fatalf("the answer for %s names repositories null, want a list: %s", project, body)
			}
		}
		return got
	}
	equal := func(a, b answer) bool {
		return a.status == b.status && a.project == b.project && a.code == b.code &&
			(a.repositories == nil) == (b.repositories == nil) && slices.Equal(a.repositories, b.repositories)
	}

	for _, row := range []struct {
		project string
		want    answer
	}{
		{"PRIV", answer{status: http.StatusOK, project: "PRIV", repositories: []string{"acme/pub", "acme/two"}}},
		{"EMPTY", answer{status: http.StatusOK, project: "EMPTY", repositories: []string{}}},
		{"OTHER", answer{status: http.StatusForbidden, code: "PROJECT_NOT_LISTED"}},
	} {
		if got := read(row.project); !equal(got, row.want) {
			t.Errorf("the read of %s answered %+v, want %+v", row.project, got, row.want)
		}
	}

	broker.RefusesRepositories(http.StatusServiceUnavailable, "REPOSITORIES_UNKNOWN")
	for _, project := range []string{"PRIV", "OTHER"} {
		if got, want := read(project), (answer{status: http.StatusServiceUnavailable, code: "REPOSITORIES_UNKNOWN"}); !equal(got, want) {
			t.Errorf("with the refusal asked for, the read of %s answered %+v, want %+v", project, got, want)
		}
	}
	broker.RefusesRepositories(0, "")
	broker.Repositories("PRIV", "acme/pub")
	if got, want := read("PRIV"), (answer{status: http.StatusOK, project: "PRIV", repositories: []string{"acme/pub"}}); !equal(got, want) {
		t.Errorf("with the refusal lifted and PRIV given again, its read answered %+v, want %+v", got, want)
	}
	if count := broker.Count(); count != 0 {
		t.Errorf("the repository reads counted %d introspections, want 0", count)
	}
}
