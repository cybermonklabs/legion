package main

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/issuelistseed"
	"github.com/sjawhar/envoy/internal/dispatch/textversions/textversionstest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const issueListCaptureDirEnv = "ISSUE_LIST_CAPTURE_DIR"

const changedAfterPadding = 999 + 1000 + 99

type builtChangedAfterRows struct {
	cursor        int64
	first, second string
	padding       []string
	ids           map[string]int64
}

func arrangeChangedAfterPages(t textversionstest.Failer, database *store.Store) builtChangedAfterRows {
	t.Helper()
	ctx := t.Context()
	var rows builtChangedAfterRows
	if _, err := database.Pool.Exec(ctx, `analyze public.embeddings`); err != nil {
		t.Fatalf("analyze the embeddings that each padding issue's trigger looks through: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee, next_number) values ('P01', 'Changed-after padding', 'person-0', $1)`, changedAfterPadding+1); err != nil {
		t.Fatalf("write the padding project: %v", err)
	}
	paddingTx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the padding issues: %v", err)
	}
	defer func() { _ = paddingTx.Rollback(context.Background()) }()
	if _, err := paddingTx.Exec(ctx, `alter table issues disable trigger issues_issue_resolved_insert, disable trigger issues_priority_members_insert`); err != nil {
		t.Fatalf("pause the padding issues' derived insert triggers: %v", err)
	}
	if _, err := paddingTx.Exec(ctx, `
		insert into issues (key, project_key, number, title, status, created_by, rank)
		select 'P01-' || n, 'P01', n, 'Changed-after padding issue ' || n, 'icebox', '{"kind":"user","id":"person-0"}'::jsonb, lpad(n::text, 8, '0')
		from generate_series(1, $1::int) as n
	`, changedAfterPadding); err != nil {
		t.Fatalf("write the padding issues: %v", err)
	}
	for n := 1; n <= changedAfterPadding; n++ {
		rows.padding = append(rows.padding, "P01-"+strconv.Itoa(n))
	}
	if _, err := paddingTx.Exec(ctx, `set constraints all immediate`); err != nil {
		t.Fatalf("run the padding issues' other deferred triggers: %v", err)
	}
	if _, err := paddingTx.Exec(ctx, `alter table issues enable trigger issues_issue_resolved_insert, enable trigger issues_priority_members_insert`); err != nil {
		t.Fatalf("resume the padding issues' derived insert triggers: %v", err)
	}
	for batch := range slices.Chunk(rows.padding, 500) {
		if _, err := paddingTx.Exec(ctx, `select public.issue_resolved_recompute($1::text[], false)`, batch); err != nil {
			t.Fatalf("resolve the padding issues from %s: %v", batch[0], err)
		}
		if _, err := paddingTx.Exec(ctx, `select public.priority_members_recompute($1::text[], null, false)`, batch); err != nil {
			t.Fatalf("write the padding issues' priority members from %s: %v", batch[0], err)
		}
	}
	if err := paddingTx.Commit(ctx); err != nil {
		t.Fatalf("commit the padding issues: %v", err)
	}
	var resolved, members, enabled int
	if err := database.Pool.QueryRow(ctx, `
		select
		  (select count(*) from issue_resolved where issue_key = any($1::text[]) and repo is null
		     and not repo_too_deep and priority is null and priority_source is null and component_owner is null),
		  (select count(*) from priority_members where issue_key = any($1::text[])),
		  (select count(*) from pg_trigger where tgrelid = 'issues'::regclass
		     and tgname in ('issues_issue_resolved_insert', 'issues_priority_members_insert') and tgenabled = 'O')
	`, rows.padding).Scan(&resolved, &members, &enabled); err != nil {
		t.Fatalf("read the padding's derived rows and trigger states: %v", err)
	}
	if resolved != changedAfterPadding || members != 0 || enabled != 2 {
		t.Fatalf("padding holds %d resolved rows, %d priority members and %d enabled insert triggers, want %d, 0 and 2",
			resolved, members, enabled, changedAfterPadding)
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

type builtIssuePage struct {
	Items           []builtIssueItem `json:"items"`
	Total           *int             `json:"total"`
	Limit           int              `json:"limit"`
	Offset          int              `json:"offset"`
	ChangedThrough  *int64           `json:"changed_through"`
	ChangedComplete *bool            `json:"changed_complete"`
}

func (p builtIssuePage) keys() []string {
	keys := make([]string, len(p.Items))
	for i, item := range p.Items {
		keys[i] = item.Key
	}
	return keys
}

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
// INVALID_QUERY, and a cursor beside as_of 400 AS_OF_NOT_SERVED. For g2 of PA under c3 of PB under p of PA, the
// reader PB does not list gets no g2 under ancestor=p, parent=c3 and ancestor=c3 as a key of no
// issue answers them, and no row naming or counting c3 (g2's parent and priority_from, p's
// children, the blockers of an issue blocked by c3), while g2 answers c3's priority as its
// resolved_priority and priority= reads g2 by it, and e5 under d4 of PB answers q's priority from
// q; PB's member gets each as stored. With the board's asks and read marks
// (issuelistseed.WriteBoard), the member's marks at last_seq, a root of PB holding an open ask and
// a listener that lists one claiming session live, each of q=, roots=, open_asks=, unread=,
// claim=takeable and
// claim=unclaimed answers each person reader exactly the issues an SQL reading of its filter keeps
// in the projects that reader may read, its pages joined with none repeated and its total that
// count, on GET /api/v2/issues, PA's route and PB's, which answers the outsider 404; PB's root
// answers the member under each; g2 and e5, whose parents PB holds, answer the outsider as roots
// and not the member; and an issue of PA that the member's mark reads and the outsider's does not
// answers the outsider alone under unread=true. Where ISSUE_LIST_CAPTURE_DIR names a directory it
// writes each changed_after page it reads there, the load client's fixtures.
func TestTheV2IssueFiltersAnswerOnABuiltServer(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	captureDir := os.Getenv(issueListCaptureDirEnv)
	capture := func(t *testing.T, name string, body []byte) {
		t.Helper()
		if captureDir == "" {
			return
		}
		if err := os.WriteFile(filepath.Join(captureDir, name), body, 0o644); err != nil {
			t.Fatalf("write %s to %s: %v", name, captureDir, err)
		}
	}

	database, corpus, rows := openIssueListCorpus(t)
	horizon := rows.ids[rows.padding[len(rows.padding)-1]]
	t.Cleanup(func() {
		extra, err := database.Pool.Query(context.Background(), `select id, created_at::text, left(row_to_json(e)::text, 700) from events e where id > $1 order by id limit 20`, horizon)
		if err != nil {
			t.Logf("EXTRA events: %v", err)
			return
		}
		defer extra.Close()
		n := 0
		for extra.Next() {
			var id int64
			var at, row string
			if err := extra.Scan(&id, &at, &row); err != nil {
				t.Logf("EXTRA scan: %v", err)
				return
			}
			n++
			t.Logf("EXTRA %s %d %s %s", t.Name(), id, at, row)
		}
		t.Logf("EXTRA %s: %d events after %d", t.Name(), n, horizon)
	})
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

	var claimant string
	if err := database.Pool.QueryRow(ctx, `select claimed_by->>'id' from issues where claimed_by->>'kind' = 'session' order by key limit 1`).Scan(&claimant); err != nil {
		t.Fatalf("read a session that claims an issue of AccessTree: %v", err)
	}
	roster := startV1Roster(t, []string{claimant, "unclaiming-a", "unclaiming-b"})
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{Env: map[string]string{"ENVOY_URL": roster.server.URL}})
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
				wantParent, wantPriority, wantFrom := "", strconv.Itoa(level), ""
				if reader.member {
					wantChildren, wantBlocked = children, []string{corpus.HiddenMiddle}
					wantThrice = append(wantThrice, corpus.HiddenMiddle)
					wantParent, wantFrom = corpus.HiddenMiddle, corpus.HiddenMiddle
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
					if want := filter != "none"; found != want {
						t.Errorf("%s?key=%s&priority=%s as %s answered %s: %v, want %v", route, corpus.VisibleChild, filter, reader.login, corpus.VisibleChild, found, want)
					}
				}
			}
		}
	})

	t.Run("advances and priorities through a hidden issue on both routes", func(t *testing.T) {
		var statingLevel, middleLevel, topLevel int
		if err := database.Pool.QueryRow(ctx, `
			select (select priority from issues where key = $1), (select priority from issues where key = $2), (select priority from issues where key = $3)`,
			corpus.StatingChild, corpus.HiddenMiddle, corpus.PriorityTop).Scan(&statingLevel, &middleLevel, &topLevel); err != nil {
			t.Fatalf("read the priorities of %s, %s and %s: %v", corpus.StatingChild, corpus.HiddenMiddle, corpus.PriorityTop, err)
		}
		level, middle, top := strconv.Itoa(statingLevel), strconv.Itoa(middleLevel), strconv.Itoa(topLevel)
		var running sync.WaitGroup
		defer running.Wait()
		for _, reader := range []struct {
			login  string
			member bool
		}{{corpus.Member, true}, {corpus.Outsider, false}} {
			for _, route := range []string{"/api/v2/issues?", project + "?"} {
				running.Go(func() {
					t.Run(reader.login+" "+route, func(t *testing.T) {
						answers := map[string]builtIssuePage{}
						read := func(path string) builtIssuePage {
							t.Helper()
							if all, sent := answers[path]; sent {
								return all
							}
							var all builtIssuePage
							for offset := 0; ; offset += 250 {
								paged := path + "&limit=250&offset=" + strconv.Itoa(offset)
								page := builtPage(t, paged+" as "+reader.login, process.send(t, http.MethodGet, paged, "", asUser(reader.login)))
								all.Items = append(all.Items, page.Items...)
								if len(page.Items) < 250 {
									answers[path] = all
									return all
								}
							}
						}
						throughHidden, pastLink, restating, belowStating := "", "", "access-01:false", "access-02:true"
						throughFrom := ""
						if reader.member {
							throughHidden, pastLink = "access-01:true", "access-01:true,access-03:true"
							restating, belowStating = "access-01:false,access-03:true", "access-01:true,access-02:true"
							throughFrom = corpus.HiddenMiddle
						}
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
							{corpus.VisibleChild, corpus.AboveHidden, throughHidden, middle, throughFrom, reader.member,
								map[string]bool{"advances=access-01": reader.member, "advances=none": !reader.member, "priority=" + middle: true, "priority=none": false}},
							{corpus.BelowHiddenLink, corpus.PriorityTop, pastLink, top, corpus.PriorityTop, reader.member,
								map[string]bool{"advances=access-01": reader.member, "advances=access-03": reader.member, "advances=none": !reader.member, "priority=" + top: true, "priority=none": false}},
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
									priority, from := "none", ""
									if item.ResolvedPriority != nil {
										priority = strconv.Itoa(*item.ResolvedPriority)
									}
									if item.PriorityFrom != nil {
										from = *item.PriorityFrom
									}
									if priority != row.level || from != row.from {
										t.Errorf("%s as %s: %s answers resolved_priority %s from %q, want %s from %q",
											path, reader.login, row.key, priority, from, row.level, row.from)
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
					})
				})
			}
		}
	})

	t.Run("changed_after= on both routes", func(t *testing.T) {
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
				{"changed_after=0&as_of=2026-01-01T00:00:00Z", "AS_OF_NOT_SERVED", ""},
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

	t.Run("the Board's filters as person readers on all three routes", func(t *testing.T) {
		if _, err := issuelistseed.WriteBoard(ctx, database.Pool, corpus); err != nil {
			t.Fatalf("write the board's asks, read marks and check-ins: %v", err)
		}
		if _, err := database.Pool.Exec(ctx, `
			update user_issue_state m set last_read_seq = i.last_seq
			from issues i where i.key = m.issue_key and m.login = $1 and m.last_read_seq < i.last_seq`, corpus.Member); err != nil {
			t.Fatalf("read every issue %s marks: %v", corpus.Member, err)
		}
		created := process.send(t, http.MethodPost, "/api/v1/issues",
			`{"project":"`+corpus.PrivateProject+`","title":"Cursor of the private project's own board","force":true}`, asUser(corpus.Owner))
		var privateRoot struct {
			Key string `json:"key"`
		}
		if err := json.Unmarshal(created.body, &privateRoot); created.status != http.StatusCreated || err != nil {
			t.Fatalf("create a root of %s: %s (%v)", corpus.PrivateProject, created, err)
		}
		if _, err := database.Pool.Exec(ctx, `
			insert into asks (issue_key, author, question, state)
			values ($1, '{"kind":"session","id":"built-asker"}'::jsonb, 'Which way does the board go?', 'open')`, privateRoot.Key); err != nil {
			t.Fatalf("ask on %s: %v", privateRoot.Key, err)
		}
		var markedApart string
		if err := database.Pool.QueryRow(ctx, `
			select i.key from issues i
			join user_issue_state m on m.issue_key = i.key and m.login = $2
			join user_issue_state o on o.issue_key = i.key and o.login = $3
			where i.project_key = $1 and m.last_read_seq >= i.last_seq and o.last_read_seq < i.last_seq
			order by i.key limit 1`, corpus.PublicProject, corpus.Member, corpus.Outsider).Scan(&markedApart); err != nil {
			t.Fatalf("find an issue of %s that %s's mark reads and %s's does not: %v", corpus.PublicProject, corpus.Member, corpus.Outsider, err)
		}
		filters := []struct{ name, query, keeps string }{
			{"q", "q=CuRsOr", `(strpos(lower(i.key collate "und-x-icu"), 'cursor') > 0 or strpos(lower(i.title collate "und-x-icu"), 'cursor') > 0)`},
			{"roots", "roots=true", `(i.parent_key is null or not exists (select 1 from issues p where p.key = i.parent_key and p.project_key = any($1::text[])))`},
			{"open_asks", "open_asks=true", `(i.closed_at is null and exists (select 1 from asks a where a.issue_key = i.key and a.state = 'open'))`},
			{"unread", "unread=true", `i.last_seq > coalesce((select m.last_read_seq from user_issue_state m where m.issue_key = i.key and m.login = $2), 0)`},
			{"claim=takeable", "claim=takeable", `(i.claimed_by is null or (i.claimed_by->>'kind' = 'session' and not (i.claimed_by->>'id' = any($3::text[]))))`},
			{"claim=unclaimed", "claim=unclaimed", `i.claimed_by is null`},
		}
		keysOf := func(t *testing.T, text string, args ...any) map[string]bool {
			t.Helper()
			rows, err := database.Pool.Query(ctx, text, args...)
			if err != nil {
				t.Fatalf("%s: %v", text, err)
			}
			keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				t.Fatalf("%s: %v", text, err)
			}
			set := make(map[string]bool, len(keys))
			for _, key := range keys {
				set[key] = true
			}
			return set
		}
		var running sync.WaitGroup
		defer running.Wait()
		slots := make(chan struct{}, 4)
		for _, reader := range []struct {
			login  string
			member bool
		}{{corpus.Member, true}, {corpus.Outsider, false}} {
			readable := slices.Sorted(maps.Keys(keysOf(t, `select p.key from projects p where p.visibility <> 'private' or p.owner = $1
				or exists (select 1 from project_access a where a.project_key = p.key and a.principal_kind = 'person' and a.principal = $1)`, reader.login)))
			if !slices.Contains(readable, corpus.PublicProject) || slices.Contains(readable, corpus.PrivateProject) != reader.member {
				t.Fatalf("%s reads the projects %v, want %s and %s for the member alone", reader.login, readable, corpus.PublicProject, corpus.PrivateProject)
			}
			for _, f := range filters {
				slots <- struct{}{}
				running.Go(func() {
					defer func() { <-slots }()
					t.Run(f.name+" as "+reader.login, func(t *testing.T) {
						for _, route := range []struct{ path, project string }{
							{"/api/v2/issues", ""}, {project, corpus.PublicProject}, {"/api/v2/projects/" + corpus.PrivateProject + "/issues", corpus.PrivateProject},
						} {
							what := route.path + "?" + f.query + " as " + reader.login
							if route.project == corpus.PrivateProject && !reader.member {
								if answer := process.send(t, http.MethodGet, route.path+"?"+f.query, "", asUser(reader.login)); answer.status != http.StatusNotFound {
									t.Errorf("%s: %s, want 404", what, answer)
								}
								continue
							}
							scope := readable
							if route.project != "" {
								scope = []string{route.project}
							}
							want := keysOf(t, `with typed as (select $1::text[], $2::text, $3::text[])
							select i.key from issues i where i.project_key = any($4::text[]) and `+f.keeps,
								readable, reader.login, []string{claimant}, scope)
							got, total := map[string]bool{}, -1
							for offset := 0; total < 0 || offset < total; offset += 50 {
								page := builtPage(t, what, process.send(t, http.MethodGet, route.path+"?"+f.query+"&limit=50&offset="+strconv.Itoa(offset), "", asUser(reader.login)))
								if page.Total == nil {
									t.Fatalf("%s at offset %d answered no total", what, offset)
								}
								total = *page.Total
								for _, key := range page.keys() {
									if got[key] {
										t.Errorf("%s answered %s twice", what, key)
									}
									got[key] = true
								}
								if len(page.Items) == 0 {
									break
								}
							}
							if total != len(want) || !maps.Equal(got, want) {
								only := func(a, b map[string]bool) []string {
									var keys []string
									for key := range a {
										if !b[key] {
											keys = append(keys, key)
										}
									}
									slices.Sort(keys)
									return keys[:min(len(keys), 10)]
								}
								t.Errorf("%s: %d items, total %d, want SQL's %d; extra %v, missing %v", what, len(got), total, len(want), only(got, want), only(want, got))
							}
							if reader.member && route.project != corpus.PublicProject && !got[privateRoot.Key] {
								t.Errorf("%s did not answer %s, the root of %s that the filter keeps", what, privateRoot.Key, corpus.PrivateProject)
							}
						}
					})
				})
			}
			roots := builtPage(t, "roots", process.send(t, http.MethodGet, "/api/v2/issues?roots=true&limit=250&key="+corpus.VisibleChild+"&key="+corpus.BelowHiddenLink, "", asUser(reader.login))).keys()
			if outsider := !reader.member; slices.Contains(roots, corpus.VisibleChild) != outsider || slices.Contains(roots, corpus.BelowHiddenLink) != outsider {
				t.Errorf("roots=true answers %v of %s and %s to %s, want both to the outsider alone", roots, corpus.VisibleChild, corpus.BelowHiddenLink, reader.login)
			}
			unread := builtPage(t, "unread", process.send(t, http.MethodGet, "/api/v2/issues?unread=true&key="+markedApart, "", asUser(reader.login))).keys()
			if slices.Contains(unread, markedApart) == reader.member {
				t.Errorf("unread=true answers %v of %s to %s, whose mark reads it %t", unread, markedApart, reader.login, reader.member)
			}
		}
	})
}
