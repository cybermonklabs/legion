package api

import (
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"testing"
)

// Exercise the HTTP decoder and the selection against Postgres, including the boundary
// where a row not visible to the caller sits between two visible rows.
func TestListCursorPagesHoldEachIssueOnce(t *testing.T) {
	t.Parallel()
	handler, db, _ := newTestServer(t, testServerOptions{})
	seedPeople(t, db, "alice", "bob")
	createTestProject(t, handler, "AA", "BB", "CC")
	seedExec(t, db, "private bridge", `update projects set owner='alice', visibility='private' where key='CC'`)
	seedExec(t, db, "ranked tasks", `insert into issues
		(key,project_key,number,title,status,created_by,rank,labels,priority,parent_key,assignee) values
		('AA-1','AA',1,'Launch 5%_','todo','{"kind":"user","id":"alice"}','U1','{other}',1,null,'bob'),
		('BB-1','BB',1,'Launch 50','todo','{"kind":"user","id":"alice"}','U2','{Infra}',0,'AA-1',null),
		('CC-1','CC',1,'Hidden','todo','{"kind":"user","id":"alice"}','U3','{}',2,'AA-1',null),
		('AA-2','AA',2,'Separated','todo','{"kind":"user","id":"alice"}','U4','{}',null,'CC-1',null),
		('BB-2','BB',2,'Child','todo','{"kind":"user","id":"alice"}','U5','{}',null,'BB-1',null)`)
	type item struct {
		Key  string   `json:"key"`
		Path []string `json:"ancestor_path"`
	}
	type result struct {
		Items []item  `json:"items"`
		Total int     `json:"total"`
		Next  *string `json:"next_cursor"`
	}
	read := func(t *testing.T, login, path string) result {
		t.Helper()
		r := dispatchRequest(t, handler, http.MethodGet, path, nil, login)
		var page result
		if r.Code != http.StatusOK || json.Unmarshal(r.Body.Bytes(), &page) != nil {
			t.Fatalf("%s %s: %d %s", login, path, r.Code, r.Body)
		}
		return page
	}
	const list = "/api/v2/issues?"
	for _, tc := range []struct {
		name, login, query string
		keys               []string
	}{
		{"mine", "bob", "assignee=me", []string{"AA-1"}},
		{"negative label", "bob", "without_label=infra", []string{"AA-1", "AA-2", "BB-2"}},
		{"literal", "bob", "q=5%25_", []string{"AA-1"}},
		{"roots under hidden parent", "bob", "roots=true", []string{"AA-1", "AA-2"}},
		{"hidden parent filter", "bob", "parent=CC-1", nil},
		{"ancestor stops at hidden issue", "bob", "ancestor=AA-1", []string{"BB-1", "BB-2"}},
		{"owner subtree", "alice", "ancestor=AA-1", []string{"BB-1", "CC-1", "AA-2", "BB-2"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			page := read(t, tc.login, list+"sort=rank&"+tc.query)
			var got []string
			for _, row := range page.Items {
				got = append(got, row.Key)
				if tc.query == "ancestor=AA-1" && row.Key == "BB-2" && !slices.Equal(row.Path, []string{"BB-1"}) {
					t.Errorf("ancestor path = %v", row.Path)
				}
			}
			if !slices.Equal(got, tc.keys) || page.Total != len(tc.keys) {
				t.Errorf("got %v total %d, want %v", got, page.Total, tc.keys)
			}
		})
	}
	for _, order := range []string{"rank", "priority", "-updated", "-created", "-rank", "status"} {
		for _, group := range []string{"none", "project", "priority", "status"} {
			path := list + "sort=" + order + "&group=" + group
			whole := read(t, "bob", path)
			if whole.Total != 4 || len(whole.Items) != 4 {
				t.Fatalf("%s: %+v", path, whole)
			}
			if order == "priority" && group == "none" && whole.Items[0].Key != "BB-1" {
				t.Fatal("expected P0 first")
			}
			after := ""
			for index, row := range whole.Items {
				page := read(t, "bob", path+"&limit=1"+after)
				if page.Total != whole.Total || len(page.Items) != 1 || page.Items[0].Key != row.Key || (page.Next != nil) != (index < whole.Total-1) {
					t.Fatalf("%s page %d: %+v, expected %s", path, index, page, row.Key)
				}
				if page.Next != nil {
					after = "&cursor=" + url.QueryEscape(*page.Next)
				}
			}
		}
	}
	if p := read(t, "bob", "/api/v2/projects/BB/issues?sort=created&limit=1"); p.Next == nil || p.Total != 2 {
		t.Fatalf("project page: %+v", p)
	}
	for _, query := range []string{"cursor=x", "sort=rank&cursor=x", "sort=rank&cursor=x&offset=1", "roots=true&parent=AA-1", "ancestor=BB-1&roots=true", "ancestor=AA-1&parent=BB-1", "assignee=absent@example.com"} {
		response := dispatchRequest(t, handler, http.MethodGet, list+query, nil, "bob")
		if response.Code != http.StatusBadRequest {
			t.Errorf("%s: %d %s", query, response.Code, response.Body)
		}
	}
}
