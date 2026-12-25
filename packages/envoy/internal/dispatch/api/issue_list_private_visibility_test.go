// The tests need DISPATCH_TEST_DATABASE_URL, as every test of this package that opens a store.
package api

import (
	"encoding/json"
	"net/http"
	"strconv"
	"testing"
)

type visibilityProbePage struct {
	Items []struct {
		Key     string `json:"key"`
		Project string `json:"project"`
	} `json:"items"`
	Total  int `json:"total"`
	Limit  int `json:"limit"`
	Offset int `json:"offset"`
}

// TestGlobalIssueListAnswersEachFullMemberOnlyTheProjectsTheySee reads GET /api/v2/issues as a full
// member outside a private project, whom GET /api/v2/issues/{key} answers 404 for that project's
// issues, and as a member of it. The rows, the total and the offsets must hold to what each caller
// sees. A restricted member is refused, as the route's sight says.
func TestGlobalIssueListAnswersEachFullMemberOnlyTheProjectsTheySee(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{})
	seedPeople(t, database, "alice", "bob", "carol")
	createTestProject(t, handler, "OPEN", "VAULT")
	seedExec(t, database, "VAULT made private", `update projects set owner = 'alice', visibility = 'private' where key = 'VAULT'`)
	seedExec(t, database, "the issues", `insert into issues (key, project_key, number, title, status, created_by, rank) values
		('OPEN-1', 'OPEN', 1, 'open one', 'todo', '{"kind":"user","id":"alice"}', 'U1'),
		('OPEN-2', 'OPEN', 2, 'open two', 'todo', '{"kind":"user","id":"alice"}', 'U3'),
		('VAULT-1', 'VAULT', 1, 'hidden one', 'todo', '{"kind":"user","id":"alice"}', 'U2'),
		('VAULT-2', 'VAULT', 2, 'hidden two', 'todo', '{"kind":"user","id":"alice"}', 'U4')`)
	seedMember(t, database, deps, "bob", "full", "")
	seedMember(t, database, deps, "carol", "restricted", "")

	read := func(t *testing.T, login, query string) visibilityProbePage {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v2/issues?"+query, nil, login)
		if response.Code != http.StatusOK {
			t.Fatalf("%s's read of %s = %d %s", login, query, response.Code, response.Body.String())
		}
		var page visibilityProbePage
		if err := json.Unmarshal(response.Body.Bytes(), &page); err != nil {
			t.Fatalf("read %s's page: %v", login, err)
		}
		return page
	}
	keys := func(page visibilityProbePage) []string {
		read := make([]string, 0, len(page.Items))
		for _, item := range page.Items {
			read = append(read, item.Key)
		}
		return read
	}

	t.Run("one_issue_of_the_private_project", func(t *testing.T) {
		for _, caller := range []struct {
			login  string
			status int
		}{{"alice", http.StatusOK}, {"bob", http.StatusNotFound}} {
			response := dispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/VAULT-1", nil, caller.login)
			if response.Code != caller.status {
				t.Errorf("%s's read of VAULT-1 = %d %s, want %d", caller.login, response.Code,
					response.Body.String(), caller.status)
			}
		}
	})

	t.Run("the_whole_list", func(t *testing.T) {
		member := read(t, "alice", "open=true&sort=rank&limit=100&offset=0")
		if got, want := keys(member), []string{"OPEN-1", "VAULT-1", "OPEN-2", "VAULT-2"}; !equalKeys(got, want) {
			t.Fatalf("the project member read %v, want %v", got, want)
		}
		if member.Total != 4 {
			t.Fatalf("the project member read total %d, want 4", member.Total)
		}
		outside := read(t, "bob", "open=true&sort=rank&limit=100&offset=0")
		if got, want := keys(outside), []string{"OPEN-1", "OPEN-2"}; !equalKeys(got, want) {
			t.Errorf("the full member outside VAULT read %v, want %v", got, want)
		}
		if outside.Total != 2 {
			t.Errorf("the full member outside VAULT read total %d, want 2", outside.Total)
		}
	})

	t.Run("the_pages_of_the_list", func(t *testing.T) {
		var walked []string
		for offset := range 4 {
			page := read(t, "bob", "open=true&sort=rank&limit=1&offset="+strconv.Itoa(offset))
			if page.Offset != offset {
				t.Fatalf("page at offset %d answered offset %d", offset, page.Offset)
			}
			walked = append(walked, keys(page)...)
			if len(page.Items) == 0 {
				break
			}
		}
		if want := []string{"OPEN-1", "OPEN-2"}; !equalKeys(walked, want) {
			t.Errorf("walking the full member's pages read %v, want %v", walked, want)
		}
	})

	t.Run("the_restricted_member", func(t *testing.T) {
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v2/issues?open=true&sort=rank", nil, "carol")
		if response.Code != http.StatusForbidden {
			t.Errorf("the restricted member's read = %d %s, want 403", response.Code, response.Body.String())
		}
	})
}

func equalKeys(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	for index, key := range got {
		if key != want[index] {
			return false
		}
	}
	return true
}

