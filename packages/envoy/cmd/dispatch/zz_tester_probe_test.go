package main

// Tester's probe for INFRA-7548 (scratch commit, never merged): a built envoy-dispatch over
// AccessTree, read as each reader with the /api/v2 issue list's forms and boundary inputs.
// (1) No answer to the outsider holds the key of any issue of the private project, anywhere in its
// body. (2) No probe answers 5xx. (3) A handful of documented boundaries answer as documented.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/issuelistseed"
)

type probePage struct {
	Items []struct {
		Key         string `json:"key"`
		LastEventID *int64 `json:"last_event_id"`
	} `json:"items"`
	Total           *int   `json:"total"`
	ChangedThrough  *int64 `json:"changed_through"`
	ChangedComplete *bool  `json:"changed_complete"`
}

func TestTesterProbesTheV2IssueList(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	corpus, err := issuelistseed.Seed(ctx, database.Pool, issuelistseed.AccessTree)
	if err != nil {
		t.Fatalf("seed AccessTree: %v", err)
	}
	var private, public []string
	rows, err := database.Pool.Query(ctx, `select key, project_key from issues order by key`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var key, project string
		if err := rows.Scan(&key, &project); err != nil {
			t.Fatal(err)
		}
		if project == corpus.PrivateProject {
			private = append(private, key)
		} else if project == corpus.PublicProject {
			public = append(public, key)
		}
	}
	rows.Close()
	t.Logf("private project %s: %d issues; public %s: %d issues; outsider %s member %s owner %s",
		corpus.PrivateProject, len(private), corpus.PublicProject, len(public), corpus.Outsider, corpus.Member, corpus.Owner)
	if len(private) == 0 {
		t.Fatal("no private issues")
	}

	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{})
	process.waitHealthy(t)
	get := func(who, path string) httpAnswer {
		return process.send(t, http.MethodGet, path, "", asUser(who))
	}
	leaks := 0
	server5xx := 0
	answered := 0
	check := func(who, path string, a httpAnswer) {
		answered++
		if a.status >= 500 {
			server5xx++
			t.Errorf("5xx: %s %s -> %d %.300s", who, path, a.status, a.body)
		}
		if who == corpus.Outsider {
			body := string(a.body)
			for _, k := range private {
				if strings.Contains(body, `"`+k+`"`) {
					leaks++
					t.Errorf("LEAK: outsider %s answered %d naming private issue %s: %.400s", path, a.status, k, body)
					break
				}
			}
		}
	}
	// pageAll reads every page of an offset form (or a changed_after chain) and answers the keys.
	pageAll := func(who, path string) []string {
		var keys []string
		sep := "?"
		if strings.Contains(path, "?") {
			sep = "&"
		}
		if strings.Contains(path, "changed_after=") {
			next := path
			for range 200 {
				a := get(who, next)
				check(who, next, a)
				if a.status != 200 {
					t.Logf("%s %s -> %d %.200s", who, next, a.status, a.body)
					return keys
				}
				var p probePage
				if err := json.Unmarshal(a.body, &p); err != nil {
					t.Errorf("decode %s: %v", next, err)
					return keys
				}
				for _, it := range p.Items {
					keys = append(keys, it.Key)
				}
				if p.ChangedComplete == nil || *p.ChangedComplete || p.ChangedThrough == nil {
					return keys
				}
				u, _ := url.Parse(next)
				q := u.Query()
				q.Set("changed_after", fmt.Sprint(*p.ChangedThrough))
				next = u.Path + "?" + q.Encode()
			}
			t.Errorf("%s: changed_after chain did not complete in 200 reads", path)
			return keys
		}
		for offset := 0; offset < 100000; offset += 250 {
			p2 := fmt.Sprintf("%s%slimit=250&offset=%d", path, sep, offset)
			a := get(who, p2)
			check(who, p2, a)
			if a.status != 200 {
				t.Logf("%s %s -> %d %.200s", who, p2, a.status, a.body)
				return keys
			}
			var p probePage
			_ = json.Unmarshal(a.body, &p)
			for _, it := range p.Items {
				keys = append(keys, it.Key)
			}
			if len(p.Items) < 250 {
				// also read the first page past the end
				past := fmt.Sprintf("%s%slimit=250&offset=%d", path, sep, offset+250)
				check(who, past, get(who, past))
				return keys
			}
		}
		return keys
	}

	project := "/api/v2/projects/" + corpus.PublicProject + "/issues"
	forms := []string{
		"", "status=todo", "status=done", "open=true", "sort=rank", "sort=-status",
		"ancestor=" + corpus.Root, "ancestor=" + corpus.AboveHidden, "ancestor=" + corpus.PriorityTop,
		"ancestor=" + corpus.HiddenMiddle, "ancestor=" + corpus.HiddenLink, "ancestor=" + corpus.ChainTop,
		"parent=" + corpus.AboveHidden, "parent=" + corpus.PriorityTop, "parent=" + corpus.HiddenMiddle,
		"priority=0", "priority=1", "priority=2", "priority=3", "priority=none",
		"advances=access-01", "advances=access-02", "advances=access-03", "advances=none", "advances=access-01&own=true",
		"changed_after=0", "changed_after=0&ancestor=" + corpus.Root, "changed_after=0&priority=none",
		"changed_after=0&advances=access-01", "changed_after=0&project=" + corpus.PrivateProject,
		"project=" + corpus.PrivateProject, "moved=true", "route_status=no_holder",
	}
	keyForm := url.Values{}
	for _, k := range private {
		keyForm.Add("key", k)
	}
	for i := 0; i < len(public) && len(keyForm["key"]) < 250; i++ {
		keyForm.Add("key", public[i])
	}
	forms = append(forms, keyForm.Encode(), "changed_after=0&"+keyForm.Encode())
	for _, who := range []string{corpus.Outsider, corpus.Member} {
		total := 0
		for _, f := range forms {
			for _, route := range []string{"/api/v2/issues", project} {
				if route == project && strings.Contains(f, "project=") {
					continue
				}
				path := route
				if f != "" {
					path += "?" + f
				}
				keys := pageAll(who, path)
				total += len(keys)
				seen := map[string]bool{}
				for _, k := range keys {
					if seen[k] {
						t.Errorf("%s %s: key %s answered twice across pages", who, path, k)
					}
					seen[k] = true
				}
			}
		}
		t.Logf("%s: %d items over %d forms on two routes", who, total, len(forms))
	}
	// The private project's own route as the outsider.
	{
		path := "/api/v2/projects/" + corpus.PrivateProject + "/issues?ancestor=" + corpus.Root
		a := get(corpus.Outsider, path)
		check(corpus.Outsider, path, a)
		t.Logf("outsider %s -> %d %s", path, a.status, a.code())
		if a.status != http.StatusNotFound {
			t.Errorf("outsider %s -> %d, want 404 PROJECT_NOT_FOUND", path, a.status)
		}
	}

	// Boundaries, as the owner.
	many := func(n int, k string) string {
		v := url.Values{}
		for range n {
			v.Add("key", k)
		}
		return v.Encode()
	}
	for _, row := range []struct {
		query  string
		status int
		code   string
	}{
		{"changed_after=9223372036854775807", 200, ""},
		{"changed_after=9223372036854775808", 400, ""},
		{"changed_after=", 400, ""},
		{"changed_after=1.5", 400, ""},
		{"changed_after=0&sort=rank", 400, "INVALID_QUERY"},
		{"changed_after=0&sort=-status", 400, "INVALID_QUERY"},
		{"changed_after=0&offset=250", 400, "INVALID_QUERY"},
		{"changed_after=0&limit=251", 400, ""},
		{"ancestor=" + corpus.Root + "&limit=251", 400, ""},
		{"ancestor=" + corpus.Root + "&limit=0", 0, ""},
		{"ancestor=", 0, ""},
		{"ancestor=" + strings.ToLower(corpus.Root), 0, ""},
		{"ancestor=%20" + corpus.Root + "%20", 0, ""},
		{"key=", 0, ""},
		{many(250, corpus.Root), 200, ""},
		{many(251, corpus.Root), 400, "INVALID_QUERY"},
		{"key=" + corpus.Root + "&ancestor=" + corpus.Root, 200, ""},
		{"ancestor=" + corpus.Root + "&as_of=2026-01-01T00:00:00Z", 400, "QUERY_KEY_UNKNOWN"},
		{"key=" + corpus.Root + "&as_of=2026-01-01T00:00:00Z", 400, "QUERY_KEY_UNKNOWN"},
		{"changed_after=0&as_of=2026-01-01T00:00:00Z", 400, "QUERY_KEY_UNKNOWN"},
		{"ancestor=" + corpus.Root + "&offset=100000", 200, ""},
		{"ancestor=" + corpus.ChainEnd, 200, ""},
	} {
		for _, route := range []string{"/api/v2/issues", project} {
			path := route + "?" + row.query
			a := get(corpus.Owner, path)
			check(corpus.Owner, path, a)
			var p probePage
			_ = json.Unmarshal(a.body, &p)
			tot := "nil"
			if p.Total != nil {
				tot = fmt.Sprint(*p.Total)
			}
			t.Logf("owner %.120s -> %d code=%q items=%d total=%s", path, a.status, a.code(), len(p.Items), tot)
			if row.status != 0 && (a.status != row.status || (row.code != "" && a.code() != row.code)) {
				t.Errorf("owner %.120s -> %d %q, want %d %q: %.200s", path, a.status, a.code(), row.status, row.code, a.body)
			}
			if strings.HasPrefix(row.query, "key="+corpus.Root+"&ancestor=") && (p.Total == nil || *p.Total != 0) {
				t.Errorf("key=root&ancestor=root answered total %s, want 0 (the anchor is not below itself)", tot)
			}
		}
	}
	var chain int
	if err := database.Pool.QueryRow(ctx, `
		with recursive walk as (select key, 0 as depth from issues where key = $1
		union all select c.key, w.depth + 1 from issues c join walk w on c.parent_key = w.key where w.depth < 64)
		select count(*) - 1 from walk`, corpus.ChainTop).Scan(&chain); err != nil {
		t.Fatal(err)
	}
	a := get(corpus.Owner, "/api/v2/issues?limit=250&ancestor="+corpus.ChainTop)
	var p probePage
	_ = json.Unmarshal(a.body, &p)
	t.Logf("ancestor=ChainTop: %d items, total %v; the stored subtree below it holds %d", len(p.Items), p.Total, chain)
	t.Logf("SUMMARY answered=%d 5xx=%d leaks=%d", answered, server5xx, leaks)
}
