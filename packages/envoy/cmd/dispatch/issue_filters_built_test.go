package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/issuelistseed"
	"github.com/sjawhar/envoy/internal/testwait"
)

// issueListCaptureDirEnv names a directory TestTheV2IssueFiltersAnswerOnABuiltServer writes each
// changed_after page body it reads to, under the names of changedAfterCaptures, and, beside a base
// build, the base's refusal as base-refused.json: the load client's fixtures, kept in
// packages/envoy/loadtest/testdata/changedafter. Unset, the test writes nothing.
const issueListCaptureDirEnv = "ISSUE_LIST_CAPTURE_DIR"

// filtersBaseServerEnv names an envoy-dispatch built at the base commit, which the test asks for
// each filter of the /api/v2 issue list and which refuses each as an unknown query key. Unset, the
// test reads no base.
const filtersBaseServerEnv = "DISPATCH_BASE_SERVER"

// changedAfterPadding is how many issues of P01 the test changes between and after its two
// matches, none of which a status=todo read keeps: 999 beside the first match make the first read's
// 1,000 examined, 1,000 more the second's, and 99 follow the second match up to the horizon.
const changedAfterPadding = 999 + 1000 + 99

// builtChangedAfterRows is what arrangeChangedAfterPages wrote: the two AccessTree issues that
// stand in todo and change after the seed's own events (first and second), the cursor before them,
// and each change's event id by issue.
type builtChangedAfterRows struct {
	cursor        int64
	first, second string
	padding       []string
	ids           map[string]int64
}

// arrangeChangedAfterPages writes, beside database's AccessTree, the changes each kind of
// changed_after page needs (the plan's "four kinds"): changedAfterPadding open issues of P01 in
// icebox, and after the seed's events one change of an AccessTree issue of PA in todo, 999 padding
// changes, 1,000 more, the change of a second such issue, and the last 99. A status=todo read from
// the cursor then answers the first issue among 1,000 examined (incomplete-with-item), the next
// read nothing among 1,000 (examined-none), the next the second issue and nothing after it up to
// the horizon (final-with-item), and a read from the second issue's change nothing up to the
// horizon (complete-empty). Every change is one event a transaction appends after it takes its
// transaction id, as events.Broker.Append's does, so the server's horizon proof holds.
func arrangeChangedAfterPages(t *testing.T, database *store.Store) builtChangedAfterRows {
	t.Helper()
	ctx := context.Background()
	var rows builtChangedAfterRows
	if _, err := database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee, next_number) values ('P01', 'Changed-after padding', 'person-0', $1)`, changedAfterPadding+1); err != nil {
		t.Fatalf("write the padding project: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, status, created_by, rank)
		select 'P01-' || n, 'P01', n, 'Changed-after padding issue ' || n, 'icebox', '{"kind":"user","id":"person-0"}'::jsonb, lpad(n::text, 8, '0')
		from generate_series(1, $1::int) as n
	`, changedAfterPadding); err != nil {
		t.Fatalf("write the padding issues: %v", err)
	}
	for n := 1; n <= changedAfterPadding; n++ {
		rows.padding = append(rows.padding, "P01-"+strconv.Itoa(n))
	}
	if err := database.Pool.QueryRow(ctx, `
		select (array_agg(key order by number))[1], (array_agg(key order by number))[2]
		from issues where project_key = 'PA' and status = 'todo'
	`).Scan(&rows.first, &rows.second); err != nil || rows.first == "" || rows.second == "" {
		t.Fatalf("read two issues of PA in todo: %v (%q, %q)", err, rows.first, rows.second)
	}
	if err := database.Pool.QueryRow(ctx, `select coalesce(max(id), 0) from events`).Scan(&rows.cursor); err != nil {
		t.Fatalf("read the newest event id: %v", err)
	}
	order := append([]string{rows.first}, rows.padding[:1999]...)
	order = append(append(order, rows.second), rows.padding[1999:]...)

	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the changes: %v", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(ctx, `select pg_current_xact_id()`); err != nil {
		t.Fatalf("take the changes' transaction id: %v", err)
	}
	appended, err := tx.Query(ctx, `
		insert into events (issue_key, seq, type, actor, payload, notify)
		select k.key, i.last_seq + 1, 'issue.updated', '{"kind":"user","id":"person-0"}'::jsonb, '{}'::jsonb, false
		from unnest($1::text[]) with ordinality as k(key, ord)
		join issues i on i.key = k.key
		order by k.ord
		returning issue_key, id
	`, order)
	if err != nil {
		t.Fatalf("append the changes: %v", err)
	}
	rows.ids = make(map[string]int64, len(order))
	for appended.Next() {
		var key string
		var id int64
		if err := appended.Scan(&key, &id); err != nil {
			t.Fatalf("scan a change: %v", err)
		}
		rows.ids[key] = id
	}
	if err := appended.Err(); err != nil || len(rows.ids) != len(order) {
		t.Fatalf("append the changes: %v (%d of %d)", err, len(rows.ids), len(order))
	}
	if _, err := tx.Exec(ctx, `update issues set last_seq = last_seq + 1 where key = any($1::text[])`, order); err != nil {
		t.Fatalf("move the changed issues' last_seq: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the changes: %v", err)
	}
	for i := 1; i < len(order); i++ {
		if rows.ids[order[i]] <= rows.ids[order[i-1]] {
			t.Fatalf("the change of %s drew id %d after %s's %d: the ids do not rise in the order written", order[i], rows.ids[order[i]], order[i-1], rows.ids[order[i-1]])
		}
	}
	if _, err := database.Pool.Exec(ctx, `analyze`); err != nil {
		t.Fatalf("analyze: %v", err)
	}
	return rows
}

// builtIssueItem is one item of the built server's /api/v2 issue list, as the filter and
// continuation tests read it: its key, status, parent, route and route_status, last_event_id, and
// the fields that name or count another issue.
type builtIssueItem struct {
	Key              string   `json:"key"`
	Status           string   `json:"status"`
	Parent           *string  `json:"parent"`
	Route            *string  `json:"route"`
	RouteStatus      *string  `json:"route_status"`
	LastEventID      *int64   `json:"last_event_id"`
	ResolvedPriority *int     `json:"resolved_priority"`
	PriorityFrom     *string  `json:"priority_from"`
	BlockedBy        []string `json:"blocked_by"`
	Needs            []string `json:"needs"`
	Advances         []struct {
		ID        string `json:"id"`
		Inherited bool   `json:"inherited"`
	} `json:"advances"`
	Progress struct {
		Children *struct {
			Total int `json:"total"`
		} `json:"children"`
	} `json:"progress"`
}

// builtIssuePage is one page of the built server's /api/v2 issue list: its items, total, limit and
// offset, with the cursor members a changed_after page carries.
type builtIssuePage struct {
	Items           []builtIssueItem `json:"items"`
	Total           *int             `json:"total"`
	Limit           int              `json:"limit"`
	Offset          int              `json:"offset"`
	ChangedThrough  *int64           `json:"changed_through"`
	ChangedComplete *bool            `json:"changed_complete"`
}

// keys are the page's item keys in its order.
func (p builtIssuePage) keys() []string {
	keys := make([]string, len(p.Items))
	for i, item := range p.Items {
		keys[i] = item.Key
	}
	return keys
}

// builtPage decodes answer as a page, failing on any answer but a 200 page.
func builtPage(t *testing.T, what string, answer httpAnswer) builtIssuePage {
	t.Helper()
	if answer.status != http.StatusOK {
		t.Fatalf("%s: %s, want 200", what, answer)
	}
	var page builtIssuePage
	if err := json.Unmarshal(answer.body, &page); err != nil {
		t.Fatalf("%s: decode %s: %v", what, answer.body, err)
	}
	return page
}

// TestTheV2IssueFiltersAnswerOnABuiltServer is c-filters on the built program: an envoy-dispatch
// built from this tree (dispatchProcess, cmdtest.Build) over AccessTree (issuelistseed) and the
// changes arrangeChangedAfterPages writes answers ancestor=, key= and changed_after= on both /api/v2
// issue-list routes, each changed_after page with its cursor members, and refuses a cursor that is
// no integer of 0 or more, an offset beside the cursor and more than 250 keys with 400
// INVALID_QUERY, and as_of 400 QUERY_KEY_UNKNOWN. For g2 of PA under c3 of PB under p of PA, the
// reader PB does not list gets no g2 under ancestor=p, parent=c3 and ancestor=c3 as a key of no
// issue answers them, and no row naming or counting c3 (g2's parent and priority, p's children,
// the blockers of an issue blocked by c3), and priority= reads g2 as that reader reads it; PB's
// member gets each as stored. Where ISSUE_LIST_CAPTURE_DIR names a directory it writes each
// changed_after page it reads there, the load client's fixtures. Beside a base build, which
// DISPATCH_BASE_SERVER names, it reads the base's refusal of each filter as an unknown query key
// and writes the one of changed_after as base-refused.json.
//
// Base verdict: fails at the base commit (each filter is 400 QUERY_KEY_UNKNOWN).
func TestTheV2IssueFiltersAnswerOnABuiltServer(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	captureDir := os.Getenv(issueListCaptureDirEnv)
	baseServer := os.Getenv(filtersBaseServerEnv)
	if baseServer != "" {
		// The base's process starts while this tree's still serves.
		dispatchSlots.reserve(t, 2)
	}
	capture := func(t *testing.T, name string, body []byte) {
		t.Helper()
		if captureDir == "" {
			return
		}
		if err := os.WriteFile(filepath.Join(captureDir, name), body, 0o644); err != nil {
			t.Fatalf("write %s to %s: %v", name, captureDir, err)
		}
	}

	database := storetest.Open(t)
	corpus, err := issuelistseed.Seed(ctx, database.Pool, issuelistseed.AccessTree)
	if err != nil {
		t.Fatalf("seed AccessTree: %v", err)
	}
	rows := arrangeChangedAfterPages(t, database)
	horizon := rows.ids[rows.padding[len(rows.padding)-1]]
	var subtree, subtreeInPA int
	if err := database.Pool.QueryRow(ctx, `
		with recursive walk as (
			select key, project_key, 0 as depth from issues where key = $1
			union all
			select c.key, c.project_key, w.depth + 1 from issues c join walk w on c.parent_key = w.key where w.depth < 32
		)
		select count(*) filter (where depth > 0), count(*) filter (where depth > 0 and project_key = $2) from walk
	`, corpus.Root, corpus.PublicProject).Scan(&subtree, &subtreeInPA); err != nil {
		t.Fatalf("count the subtree of %s: %v", corpus.Root, err)
	}

	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{})
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("%s\n%s", dispatchOutputHeading, process.Output.String())
		}
	})
	process.waitHealthy(t)
	get := func(t *testing.T, path string) httpAnswer {
		t.Helper()
		return process.send(t, http.MethodGet, path, "", asUser(corpus.Owner))
	}
	project := "/api/v2/projects/" + corpus.PublicProject + "/issues"

	t.Run("ancestor= on both routes", func(t *testing.T) {
		for _, row := range []struct {
			path string
			want int
		}{
			{"/api/v2/issues?limit=250&ancestor=" + corpus.Root, subtree},
			{project + "?limit=250&ancestor=" + corpus.Root, subtreeInPA},
		} {
			page := builtPage(t, row.path, get(t, row.path))
			if page.Total == nil || *page.Total != row.want || slices.Contains(page.keys(), corpus.Root) || page.ChangedThrough != nil || page.ChangedComplete != nil {
				t.Fatalf("%s: total=%v, %d items, cursor members %v/%v, want total %d without the anchor and no cursor member",
					row.path, page.Total, len(page.Items), page.ChangedThrough, page.ChangedComplete, row.want)
			}
		}
	})

	t.Run("key= on both routes", func(t *testing.T) {
		keys := url.Values{"key": {corpus.Root, corpus.ChainTop, "NOPE-1"}}.Encode()
		for _, path := range []string{"/api/v2/issues?" + keys, project + "?" + keys} {
			page := builtPage(t, path, get(t, path))
			got := page.keys()
			slices.Sort(got)
			want := []string{corpus.ChainTop, corpus.Root}
			slices.Sort(want)
			if page.Total == nil || *page.Total != 2 || !slices.Equal(got, want) {
				t.Fatalf("%s: total=%v items %v, want %v", path, page.Total, page.keys(), want)
			}
		}
	})

	t.Run("a visible issue under a hidden one on both routes", func(t *testing.T) {
		var level, children int
		if err := database.Pool.QueryRow(ctx, `
			select (select priority from issues where key = $1), (select count(*) from issues where parent_key = $2)`,
			corpus.HiddenMiddle, corpus.AboveHidden).Scan(&level, &children); err != nil {
			t.Fatalf("read %s's priority and %s's children: %v", corpus.HiddenMiddle, corpus.AboveHidden, err)
		}
		for _, reader := range []struct {
			login  string
			member bool
		}{{corpus.Member, true}, {corpus.Outsider, false}} {
			read := func(path string) builtIssuePage {
				t.Helper()
				return builtPage(t, path+" as "+reader.login, process.send(t, http.MethodGet, path, "", asUser(reader.login)))
			}
			for _, route := range []string{"/api/v2/issues", project} {
				g2 := slices.Contains(read(route+"?limit=250&ancestor="+corpus.AboveHidden).keys(), corpus.VisibleChild)
				if g2 != reader.member {
					t.Errorf("%s?ancestor=%s as %s answered %s: %v, want %v", route, corpus.AboveHidden, reader.login, corpus.VisibleChild, g2, reader.member)
				}
				for _, filter := range []string{"parent", "ancestor"} {
					hidden := process.send(t, http.MethodGet, route+"?"+filter+"="+corpus.HiddenMiddle, "", asUser(reader.login))
					missing := process.send(t, http.MethodGet, route+"?"+filter+"=NOPE-1", "", asUser(reader.login))
					page := builtPage(t, filter+"="+corpus.HiddenMiddle, hidden)
					found := slices.Contains(page.keys(), corpus.VisibleChild)
					if found != reader.member || (!reader.member && (page.Total == nil || *page.Total != 0 || string(hidden.body) != string(missing.body))) {
						t.Errorf("%s?%s=%s as %s answered %s, want %s as the member and %s=NOPE-1's answer %s to the outsider",
							route, filter, corpus.HiddenMiddle, reader.login, hidden.body, corpus.VisibleChild, filter, missing.body)
					}
				}
				keys := url.Values{"key": {corpus.AboveHidden, corpus.VisibleChild, corpus.BlockedByHidden, corpus.BlockedThrice}}.Encode()
				page := read(route + "?" + keys)
				if len(page.Items) != 4 {
					t.Fatalf("%s?%s as %s answered %v, want the 4 keys", route, keys, reader.login, page.keys())
				}
				wantChildren, wantBlocked, wantThrice := children-1, []string{}, []string{corpus.AboveHidden, corpus.PriorityTop}
				wantParent, wantPriority, wantFrom := "", "", ""
				if reader.member {
					wantChildren, wantBlocked = children, []string{corpus.HiddenMiddle}
					wantThrice = append(wantThrice, corpus.HiddenMiddle)
					wantParent, wantPriority, wantFrom = corpus.HiddenMiddle, strconv.Itoa(level), corpus.HiddenMiddle
				}
				slices.Sort(wantThrice)
				for _, item := range page.Items {
					blocked := slices.Sorted(slices.Values(item.BlockedBy))
					needs := slices.Sorted(slices.Values(item.Needs))
					switch item.Key {
					case corpus.AboveHidden:
						if item.Progress.Children == nil || item.Progress.Children.Total != wantChildren {
							t.Errorf("%s as %s: %s counts children %+v, want %d", route, reader.login, item.Key, item.Progress.Children, wantChildren)
						}
					case corpus.BlockedByHidden:
						if !slices.Equal(blocked, wantBlocked) || !slices.Equal(needs, wantBlocked) {
							t.Errorf("%s as %s: %s answers blocked_by %v and needs %v, want %v", route, reader.login, item.Key, item.BlockedBy, item.Needs, wantBlocked)
						}
					case corpus.BlockedThrice:
						if !slices.Equal(blocked, wantThrice) || !slices.Equal(needs, wantThrice) {
							t.Errorf("%s as %s: %s answers blocked_by %v and needs %v, want %v", route, reader.login, item.Key, item.BlockedBy, item.Needs, wantThrice)
						}
					case corpus.VisibleChild:
						parent, priority, from := "", "", ""
						if item.Parent != nil {
							parent = *item.Parent
						}
						if item.ResolvedPriority != nil {
							priority = strconv.Itoa(*item.ResolvedPriority)
						}
						if item.PriorityFrom != nil {
							from = *item.PriorityFrom
						}
						if parent != wantParent || priority != wantPriority || from != wantFrom {
							t.Errorf("%s as %s: %s answers parent %q, resolved_priority %q from %q, want %q, %q from %q",
								route, reader.login, item.Key, parent, priority, from, wantParent, wantPriority, wantFrom)
						}
					}
				}
				for _, filter := range []string{strconv.Itoa(level), "none"} {
					found := slices.Contains(read(route+"?key="+corpus.VisibleChild+"&priority="+filter).keys(), corpus.VisibleChild)
					if want := reader.member == (filter != "none"); found != want {
						t.Errorf("%s?key=%s&priority=%s as %s answered %s: %v, want %v", route, corpus.VisibleChild, filter, reader.login, corpus.VisibleChild, found, want)
					}
				}
			}
		}
	})

	// The advances through the hidden middle and the hidden link, access-03, which the hidden link
	// states itself, what the outsider still takes from the stating child below the hidden middle,
	// and the restating child under the hidden link, which originates access-01 to the outsider
	// alone (own=true): entries are written id:inherited.
	t.Run("advances and priorities through a hidden issue on both routes", func(t *testing.T) {
		var statingLevel int
		if err := database.Pool.QueryRow(ctx, `select priority from issues where key = $1`, corpus.StatingChild).Scan(&statingLevel); err != nil {
			t.Fatalf("read %s's priority: %v", corpus.StatingChild, err)
		}
		level := strconv.Itoa(statingLevel)
		for _, reader := range []struct {
			login  string
			member bool
		}{{corpus.Member, true}, {corpus.Outsider, false}} {
			// read answers every item of path's pages of 250, in their order.
			read := func(path string) builtIssuePage {
				t.Helper()
				var all builtIssuePage
				for offset := 0; ; offset += 250 {
					paged := path + "&limit=250&offset=" + strconv.Itoa(offset)
					page := builtPage(t, paged+" as "+reader.login, process.send(t, http.MethodGet, paged, "", asUser(reader.login)))
					all.Items = append(all.Items, page.Items...)
					if len(page.Items) < 250 {
						return all
					}
				}
			}
			throughHidden, pastLink, restating, belowStating := "", "", "access-01:false", "access-02:true"
			if reader.member {
				throughHidden, pastLink = "access-01:true", "access-01:true,access-03:true"
				restating, belowStating = "access-01:false,access-03:true", "access-01:true,access-02:true"
			}
			for _, route := range []string{"/api/v2/issues?", project + "?"} {
				// texts are the plain list, key= of the issue and, where the reader reaches the issue
				// under the anchor, ancestor= of that anchor.
				texts := func(key, anchor string, reaches bool) []string {
					paths := []string{route, route + "key=" + key}
					if reaches {
						paths = append(paths, route+"ancestor="+anchor)
					}
					return paths
				}
				for _, row := range []struct {
					key, anchor, entries, level, from string
					reaches                           bool
					filters                           map[string]bool
				}{
					{corpus.VisibleChild, corpus.AboveHidden, throughHidden, "", "", reader.member,
						map[string]bool{"advances=access-01": reader.member, "advances=none": !reader.member}},
					{corpus.BelowHiddenLink, corpus.PriorityTop, pastLink, "", "", reader.member,
						map[string]bool{"advances=access-01": reader.member, "advances=access-03": reader.member, "advances=none": !reader.member}},
					{corpus.RestatingChild, corpus.PriorityTop, restating, "", "", reader.member,
						map[string]bool{"advances=access-01&own=true": !reader.member, "advances=access-03": reader.member, "advances=access-01": true}},
					{corpus.BelowStatingChild, corpus.StatingChild, belowStating, level, corpus.StatingChild, true,
						map[string]bool{"advances=access-02": true, "priority=" + level: true, "advances=access-01": reader.member, "advances=none": false}},
				} {
					for _, path := range texts(row.key, row.anchor, row.reaches) {
						var found bool
						for _, item := range read(path).Items {
							if item.Key != row.key {
								continue
							}
							found = true
							entries := make([]string, len(item.Advances))
							for i, entry := range item.Advances {
								entries[i] = entry.ID + ":" + strconv.FormatBool(entry.Inherited)
							}
							if got := strings.Join(entries, ","); got != row.entries {
								t.Errorf("%s as %s: %s answers advances %q, want %q", path, reader.login, row.key, got, row.entries)
							}
							if row.level == "" {
								continue
							}
							if item.ResolvedPriority == nil || strconv.Itoa(*item.ResolvedPriority) != row.level || item.PriorityFrom == nil || *item.PriorityFrom != row.from {
								t.Errorf("%s as %s: %s answers resolved_priority %v from %v, want %s from %s",
									path, reader.login, row.key, item.ResolvedPriority, item.PriorityFrom, row.level, row.from)
							}
						}
						if !found {
							t.Errorf("%s as %s did not answer %s", path, reader.login, row.key)
						}
						for filter, want := range row.filters {
							if found := slices.Contains(read(path+"&"+filter).keys(), row.key); found != want {
								t.Errorf("%s&%s as %s answered %s: %v, want %v", path, filter, reader.login, row.key, found, want)
							}
						}
					}
				}
			}
		}
	})

	t.Run("changed_after= on both routes", func(t *testing.T) {
		// readUntil reads path until want holds of its page: the server's horizon, on the real
		// clock, answers only what stands at or below it, which an event write it waits on past
		// referencesSinceWait can hold back (docs/testing.md, the since read's horizon).
		readUntil := func(t *testing.T, path string, want func(builtIssuePage) bool) (builtIssuePage, []byte) {
			t.Helper()
			var body []byte
			page := testwait.Until(t, "the whole page of "+path, func() (string, bool) {
				answer := get(t, path)
				body = answer.body
				if answer.status != http.StatusOK {
					return answer.String(), false
				}
				return string(answer.body), want(builtPage(t, path, answer))
			})
			return builtPage(t, path, httpAnswer{status: http.StatusOK, body: []byte(page)}), body
		}
		isPage := func(keys []string, through int64, complete bool) func(builtIssuePage) bool {
			return func(page builtIssuePage) bool {
				return page.Total == nil && page.ChangedThrough != nil && page.ChangedComplete != nil &&
					slices.Equal(page.keys(), keys) && *page.ChangedThrough == through && *page.ChangedComplete == complete
			}
		}
		todo := func(base string, cursor int64) string {
			return base + "?status=todo&limit=50&changed_after=" + strconv.FormatInt(cursor, 10)
		}
		rowsOf := []struct {
			name, path string
			keys       []string
			through    int64
			complete   bool
		}{
			{"incomplete-with-item.json", todo("/api/v2/issues", rows.cursor), []string{rows.first}, rows.ids[rows.padding[998]], false},
			{"examined-none.json", todo("/api/v2/issues", rows.ids[rows.padding[998]]), []string{}, rows.ids[rows.padding[1998]], false},
			{"final-with-item.json", todo("/api/v2/issues", rows.ids[rows.padding[1998]]), []string{rows.second}, horizon, true},
			{"complete-empty.json", todo(project, rows.ids[rows.second]), []string{}, horizon, true},
		}
		for _, row := range rowsOf {
			_, body := readUntil(t, row.path, isPage(row.keys, row.through, row.complete))
			capture(t, row.name, body)
		}

		const full = 50
		path := project + "?limit=50&changed_after=0"
		page, body := readUntil(t, path, func(page builtIssuePage) bool {
			return len(page.Items) == full && page.ChangedThrough != nil && page.ChangedComplete != nil && !*page.ChangedComplete &&
				page.Items[full-1].LastEventID != nil && *page.ChangedThrough == *page.Items[full-1].LastEventID
		})
		for _, item := range page.Items {
			if !strings.HasPrefix(item.Key, corpus.PublicProject+"-") {
				t.Fatalf("%s answered %s, outside %s", path, item.Key, corpus.PublicProject)
			}
		}
		capture(t, "full.json", body)
	})

	t.Run("the refusals on both routes", func(t *testing.T) {
		many := url.Values{}
		for range 251 {
			many.Add("key", corpus.Root)
		}
		for _, route := range []string{"/api/v2/issues", project} {
			for _, row := range []struct{ query, code, key string }{
				{"changed_after=-1", "INVALID_QUERY", ""},
				{"changed_after=x", "INVALID_QUERY", ""},
				{"changed_after=0&offset=1", "INVALID_QUERY", ""},
				{many.Encode(), "INVALID_QUERY", ""},
				{"changed_after=0&as_of=2026-01-01T00:00:00Z", "QUERY_KEY_UNKNOWN", "as_of"},
			} {
				answer := get(t, route+"?"+row.query)
				var refusal struct {
					Code string `json:"code"`
					Key  string `json:"key"`
				}
				_ = json.Unmarshal(answer.body, &refusal)
				if answer.status != http.StatusBadRequest || refusal.Code != row.code || refusal.Key != row.key {
					t.Errorf("%s?%.80s: %s, want 400 %s %s", route, row.query, answer, row.code, row.key)
				}
			}
		}
	})

	t.Run("the base refuses each filter as an unknown query key", func(t *testing.T) {
		if baseServer == "" {
			t.Logf("%s is unset: build envoy-dispatch at the base commit and name it there to read the base's refusals", filtersBaseServerEnv)
			return
		}
		base := startDispatchProcessWith(t, storetest.Empty(t), dispatchOptions{Binary: baseServer})
		base.waitHealthy(t)
		for _, row := range []struct{ key, query string }{
			{"changed_after", "changed_after=0"},
			{"ancestor", "ancestor=" + corpus.Root},
			{"key", "key=" + corpus.Root},
		} {
			answer := base.send(t, http.MethodGet, "/api/v2/issues?"+row.query, "", asUser(corpus.Owner))
			var refusal struct {
				Code string `json:"code"`
				Key  string `json:"key"`
			}
			_ = json.Unmarshal(answer.body, &refusal)
			if answer.status != http.StatusBadRequest || refusal.Code != "QUERY_KEY_UNKNOWN" || refusal.Key != row.key {
				t.Fatalf("the base build answered %s with %s, want 400 QUERY_KEY_UNKNOWN naming %s", row.query, answer, row.key)
			}
			if row.key == "changed_after" {
				capture(t, "base-refused.json", answer.body)
			}
		}
		t.Logf("the base build at %s refuses changed_after, ancestor and key as unknown query keys", baseServer)
	})
}
