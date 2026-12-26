// The tests need DISPATCH_TEST_DATABASE_URL, as every test of this package that opens a store.
package api

import (
	"encoding/json"
	"net/http"
	"slices"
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

func visibilityProbeKeys(page visibilityProbePage) []string {
	keys := make([]string, 0, len(page.Items))
	for _, item := range page.Items {
		keys = append(keys, item.Key)
	}
	return keys
}

// TestGlobalIssueListAnswersEachMemberOnlyTheProjectsTheySee reads GET /api/v2/issues as the
// people a private project divides: its member, a full member outside it, a restricted member
// listed on the public project alone, and a restricted member listed nowhere. The rows, the total
// and the offsets must hold to what each caller sees. A restricted member's answer follows the
// contract of the release under test: a release that answers restricted members no issue refuses
// the read, and one that answers them their own rows answers those rows alone.
func TestGlobalIssueListAnswersEachMemberOnlyTheProjectsTheySee(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{})
	seedPeople(t, database, "alice", "bob", "carol", "dave@example.com")
	createTestProject(t, handler, "OPEN", "VAULT")
	seedExec(t, database, "VAULT made private", `update projects set owner = 'alice', visibility = 'private' where key = 'VAULT'`)
	seedExec(t, database, "the issues", `insert into issues (key, project_key, number, title, status, created_by, rank) values
		('OPEN-1', 'OPEN', 1, 'open one', 'todo', '{"kind":"user","id":"alice"}', 'U1'),
		('VAULT-1', 'VAULT', 1, 'hidden one', 'todo', '{"kind":"user","id":"alice"}', 'U2'),
		('OPEN-2', 'OPEN', 2, 'open two', 'todo', '{"kind":"user","id":"alice"}', 'U3'),
		('VAULT-2', 'VAULT', 2, 'hidden two', 'todo', '{"kind":"user","id":"alice"}', 'U4')`)
	seedMember(t, database, deps, "bob", "full", "")
	seedMember(t, database, deps, "carol", "restricted", "")
	seedMember(t, database, deps, "dave@example.com", "restricted", "OPEN")

	list := func(t *testing.T, login, query string) (int, visibilityProbePage, string) {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v2/issues?"+query, nil, login)
		var page visibilityProbePage
		if response.Code == http.StatusOK {
			if err := json.Unmarshal(response.Body.Bytes(), &page); err != nil {
				t.Fatalf("read %s's page: %v", login, err)
			}
		}
		return response.Code, page, response.Body.String()
	}
	readAll := func(t *testing.T, login string) visibilityProbePage {
		t.Helper()
		status, page, body := list(t, login, "open=true&sort=rank&limit=100&offset=0")
		if status != http.StatusOK {
			t.Fatalf("%s's read of the list = %d %s", login, status, body)
		}
		return page
	}
	// A caller the release refuses is refused; a caller it answers reads the rows it may see and
	// no other, with a total of those rows alone.
	holdsToItsOwnRows := func(t *testing.T, login string, want []string) {
		t.Helper()
		status, page, body := list(t, login, "open=true&sort=rank&limit=100&offset=0")
		switch status {
		case http.StatusForbidden:
			t.Logf("%s is refused the list: %s", login, body)
		case http.StatusOK:
			if got := visibilityProbeKeys(page); !slices.Equal(got, want) {
				t.Errorf("%s read %v, want %v", login, got, want)
			}
			if page.Total != len(want) {
				t.Errorf("%s read total %d, want %d", login, page.Total, len(want))
			}
		default:
			t.Fatalf("%s's read of the list = %d %s", login, status, body)
		}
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

	t.Run("the_project_member", func(t *testing.T) {
		member := readAll(t, "alice")
		if got, want := visibilityProbeKeys(member), []string{"OPEN-1", "VAULT-1", "OPEN-2", "VAULT-2"}; !slices.Equal(got, want) {
			t.Fatalf("the project member read %v, want %v", got, want)
		}
		if member.Total != 4 {
			t.Fatalf("the project member read total %d, want 4", member.Total)
		}
	})

	t.Run("the_full_member_outside_the_private_project", func(t *testing.T) {
		outside := readAll(t, "bob")
		if got, want := visibilityProbeKeys(outside), []string{"OPEN-1", "OPEN-2"}; !slices.Equal(got, want) {
			t.Errorf("the full member outside VAULT read %v, want %v", got, want)
		}
		if outside.Total != 2 {
			t.Errorf("the full member outside VAULT read total %d, want 2", outside.Total)
		}
	})

	t.Run("the_pages_of_the_full_member_outside_the_private_project", func(t *testing.T) {
		var walked []string
		for offset := range 4 {
			status, page, body := list(t, "bob", "open=true&sort=rank&limit=1&offset="+strconv.Itoa(offset))
			if status != http.StatusOK {
				t.Fatalf("bob's page at offset %d = %d %s", offset, status, body)
			}
			if page.Offset != offset {
				t.Fatalf("the page at offset %d answered offset %d", offset, page.Offset)
			}
			walked = append(walked, visibilityProbeKeys(page)...)
			if len(page.Items) == 0 {
				break
			}
		}
		if want := []string{"OPEN-1", "OPEN-2"}; !slices.Equal(walked, want) {
			t.Errorf("walking the full member's pages read %v, want %v", walked, want)
		}
	})

	t.Run("the_restricted_member_listed_on_the_public_project", func(t *testing.T) {
		holdsToItsOwnRows(t, "dave@example.com", []string{"OPEN-1", "OPEN-2"})
	})

	t.Run("the_restricted_member_listed_on_no_project", func(t *testing.T) {
		holdsToItsOwnRows(t, "carol", nil)
	})
}
