package api

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestTheResolvedOrdersAreIssueResolvedOrders holds issueViewResolvedOrders, the orders the list
// tests read with each index, to issueResolvedOrders, the orders the server walks issue_resolved
// for, and each to texts of its own in groupedIssueListsV2, once for each storedPriority where it
// orders by the priority, and to a walk whose every field is a copy of issue_resolved aliased r and
// never null, so a position past it is one row comparison an index seeks.
func TestTheResolvedOrdersAreIssueResolvedOrders(t *testing.T) {
	t.Parallel()
	want := map[issueListOrdering]string{}
	for _, order := range issueViewResolvedOrders {
		sort := querySort{Field: strings.TrimPrefix(order.sort, "-"), Descending: strings.HasPrefix(order.sort, "-")}
		want[issueListOrdering{sort: sort, group: order.group}] = order.index
	}
	if !maps.Equal(want, issueResolvedOrders) {
		t.Fatalf("issueViewResolvedOrders names %v, and issueResolvedOrders %v", want, issueResolvedOrders)
	}
	for order := range issueResolvedOrders {
		for _, stored := range []bool{false, true} {
			if stored && !order.needsPriority() {
				continue
			}
			order.storedPriority = stored
			texts, held := groupedIssueListsV2[order]
			if !held || !strings.Contains(texts.resolved.paged, "resolved_walk as materialized") {
				t.Errorf("groupedIssueListsV2 holds no walk of issue_resolved for %+v", order)
			}
		}
		for _, field := range order.resolvedWalkFields() {
			if field.nulls != "" || !strings.Contains(field.expression, "r.") {
				t.Errorf("%+v walks %s by %q nulls %q, want a copy of issue_resolved that is never null", order, field.name, field.expression, field.nulls)
			}
		}
	}
}

// TestThePositionSeeksOfARepeatedFieldReadOneSeekEach holds positionSeeks' split of an indexed
// order whose first two fields are one expression, group=priority sort=priority's walk of
// issue_resolved: the seeks of the order without its second field behind x = y, its two values
// being one in every position a row writes, and the two seeks of x past y and y past x, each a
// comparison of the expression alone, so no row comparison holds the expression twice. The
// sort's own seeks (not indexed) keep the comparison of both fields, nulls and all.
func TestThePositionSeeksOfARepeatedFieldReadOneSeekEach(t *testing.T) {
	t.Parallel()
	order := issueListOrdering{sort: querySort{Field: "priority"}, group: "priority"}
	x, y := "coalesce($30::smallint, 4)", "coalesce($31::smallint, 4)"
	want := []string{
		x + " = " + y + " and (coalesce(r.priority, 4), r.rank, r.created_at, r.issue_key) > (" + x + ", $32::text, $33::timestamptz, $34::text)",
		x + " > " + y + " and coalesce(r.priority, 4) >= " + x,
		y + " > " + x + " and coalesce(r.priority, 4) > " + x,
	}
	if got := positionSeeks(order.resolvedWalkFields(), 30, true, false); !slices.Equal(got, want) {
		t.Fatalf("the walk's seeks are\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	sorted := positionSeeks(order.fields("p.priority"), 30, false, false)
	if len(sorted) != 3 || !strings.Contains(sorted[1], "p.priority is not distinct from $30::smallint") {
		t.Fatalf("the sort's seeks are %q, want three, the second holding the group at its value", sorted)
	}
}

// storedSortValueRows reads, for every issue, its copies on issue_resolved and their sources, and
// answers the issues whose copies differ, and each issue with no row of issue_resolved.
func storedSortValuesThatDiffer(t *testing.T, database *store.Store) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select i.key
		from issues i
		left join issue_resolved r on r.issue_key = i.key
		left join issue_last_event l on l.key = i.key
		where r.issue_key is null
		   or (r.rank, r.created_at, r.project_key, r.status, r.last_event_id)
		      is distinct from (i.rank, i.created_at, i.project_key, i.status, l.last_event_id)
		order by i.key`)
	if err != nil {
		t.Fatalf("compare issue_resolved's copies with their sources: %v", err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the issues whose copies differ: %v", err)
	}
	return keys
}

// requireStoredSortValues fails the test unless every issue of database holds copies equal to
// their sources, and each issue of project the list answers resolves the priority its row of
// issue_resolved holds: the list names no `advances` key, so it walks each row's chain
// (listingWalk) and its answer is the walk's.
func requireStoredSortValues(t *testing.T, handler http.Handler, database *store.Store, project, after string) {
	t.Helper()
	if differ := storedSortValuesThatDiffer(t, database); len(differ) > 0 {
		t.Errorf("after %s, the copies of %v differ from their sources", after, differ)
	}
	answer := readIssueView(t, handler, "/api/v2/issues?project="+project+"&limit=200", "alice")
	for _, item := range answer.Items {
		var stored *int
		if err := database.Pool.QueryRow(context.Background(), `select priority from issue_resolved where issue_key = $1`, item.Key).Scan(&stored); err != nil {
			t.Fatalf("after %s, read %s's resolved priority: %v", after, item.Key, err)
		}
		if (stored == nil) != (item.ResolvedPriority == nil) || (stored != nil && *stored != *item.ResolvedPriority) {
			t.Errorf("after %s, %s's row of issue_resolved holds priority %v, and the walk resolves %v", after, item.Key, stored, item.ResolvedPriority)
		}
	}
}

// TestTheStoredSortValuesEqualTheirSourcesAfterEachWrite holds writers 1 and 5 to plan v94's
// first proof, by this build's routes and by SQL beside them: after each kind of write every
// issue's copies on issue_resolved equal their sources, null included, and its stored priority the
// walk's. The writes are a create, a direct priority change (which moves its subtree's priority and
// appends an issue.updated on each issue under it), a parent change, an unlink, a subtree move, a
// status change with its event, `update issues set status = ...` with no event, a new event (a
// comment), a delete of an issue's newest event (the copy moves back to the event before it), a
// board move, a move between equal ranks that rewrites a run of issues (one transaction writing
// several issues' copies, its own rows, which it never refuses), and a cleared priority. The
// base build's writes are TestTwoBuildsKeepTheStoredSortValuesEqualToTheirSources' (cmd/dispatch).
func TestTheStoredSortValuesEqualTheirSourcesAfterEachWrite(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	handler, database, _ := newTestServer(t, testServerOptions{})
	seedPeople(t, database, "alice")
	createTestProject(t, handler, "EQ")
	create := func(title, parent string) string {
		t.Helper()
		body := map[string]any{"project": "EQ", "title": title, "force": true}
		if parent != "" {
			body["parent"] = parent
		}
		return createdIssue(t, title, dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", body, "alice")).Key
	}
	patch := func(key string, body map[string]any) {
		t.Helper()
		if response := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key, body, "alice"); response.Code != http.StatusOK {
			t.Fatalf("PATCH %s %v: %d %s", key, body, response.Code, response.Body.String())
		}
	}
	check := func(after string) {
		t.Helper()
		requireStoredSortValues(t, handler, database, "EQ", after)
	}

	a := create("The chain's root", "")
	b := create("The root's child", a)
	c := create("The root's grandchild", b)
	d := create("Another root", "")
	check("the creates")
	patch(a, map[string]any{"priority": 1})
	check("a priority set on " + a + ", which " + b + " and " + c + " inherit")
	patch(d, map[string]any{"parent": b})
	check("a parent change of " + d)
	patch(d, map[string]any{"parent": nil})
	check("an unlink of " + d)
	patch(b, map[string]any{"parent": d})
	check("a move of " + b + " and its subtree under " + d)
	patch(c, map[string]any{"status": "in_progress"})
	check("a status change of " + c)
	seedExec(t, database, "a status with no event", `update issues set status = 'testing' where key = $1`, c)
	check("a status change of " + c + " with no event")
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+a+"/comments", map[string]string{"body": "A new event"}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("comment on %s: %d %s", a, response.Code, response.Body.String())
	}
	check("a comment on " + a)
	var before int64
	if err := database.Pool.QueryRow(ctx, `select last_event_id from issue_resolved where issue_key = $1`, a).Scan(&before); err != nil {
		t.Fatal(err)
	}
	seedExec(t, database, "a delete of the newest event", `delete from events where id = (select max(id) from events where issue_key = $1)`, a)
	var after int64
	if err := database.Pool.QueryRow(ctx, `select last_event_id from issue_resolved where issue_key = $1`, a).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if after >= before {
		t.Errorf("after the delete of %s's newest event its copy of last_event_id is %d, want below %d", a, after, before)
	}
	check("a delete of " + a + "'s newest event")
	patch(c, map[string]any{"rank": map[string]string{"after": a}})
	check("a board move of " + c)
	x, y, z, m := create("Run neighbour", ""), create("Run first", ""), create("Run second", ""), create("Moved into the run", "")
	seedExec(t, database, "equal ranks", `update issues set rank = 'M', created_at = '2026-01-01'::timestamptz + number * interval '1 second' where key = any($1)`, []string{x, y, z})
	check("the run's equal ranks")
	patch(m, map[string]any{"rank": map[string]string{"after": x, "before": y}})
	check("a move of " + m + " between equal ranks, which rewrites the run")
	patch(a, map[string]any{"priority": nil})
	check("a priority cleared on " + a + ", so its subtree resolves none")
}

// TestAPriorityMoveOfARootWithDescendantsCommitsWithNoRefusal holds issue_resolved_copy_lock to
// never refusing a row its own transaction holds: a priority move of a root whose descendants
// inherit it appends an issue.updated on each of them, whose rows of issue_last_event fire writer 5
// for each at the commit, after the move's recompute has rewritten every one of their rows of
// issue_resolved. Beside no other writer the move commits at once, and every copy equals its
// source and every descendant resolves the new priority.
func TestAPriorityMoveOfARootWithDescendantsCommitsWithNoRefusal(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	seedPeople(t, database, "alice")
	createTestProject(t, handler, "MOVE")
	create := func(title, parent string) string {
		t.Helper()
		body := map[string]any{"project": "MOVE", "title": title, "force": true}
		if parent != "" {
			body["parent"] = parent
		}
		return createdIssue(t, title, dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", body, "alice")).Key
	}
	root := create("The root", "")
	var descendants []string
	for index := range 4 {
		child := create(fmt.Sprintf("Child %d", index), root)
		descendants = append(descendants, child, create(fmt.Sprintf("Grandchild %d", index), child))
	}
	newest := func() map[string]int64 {
		t.Helper()
		rows, err := database.Pool.Query(context.Background(), `select key, last_event_id from issue_last_event where key = any($1)`, descendants)
		if err != nil {
			t.Fatal(err)
		}
		ids := map[string]int64{}
		for rows.Next() {
			var key string
			var id int64
			if err := rows.Scan(&key, &id); err != nil {
				t.Fatal(err)
			}
			ids[key] = id
		}
		return ids
	}
	before := newest()
	if response := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+root, map[string]any{"priority": 2}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("the priority move of %s: %d %s, want 200 with no refusal", root, response.Code, response.Body.String())
	}
	after := newest()
	for _, key := range descendants {
		if after[key] <= before[key] {
			t.Errorf("%s's newest event is %d after the move, want an issue.updated past %d", key, after[key], before[key])
		}
		var priority *int
		if err := database.Pool.QueryRow(context.Background(), `select priority from issue_resolved where issue_key = $1`, key).Scan(&priority); err != nil || priority == nil || *priority != 2 {
			t.Errorf("%s resolves priority %v (%v) after the move, want 2", key, priority, err)
		}
	}
	requireStoredSortValues(t, handler, database, "MOVE", "the priority move of "+root)
}

// TestAnOvertakenUpsertLeavesTheStoredSortValuesAtTheNewestEvent is plan v94's fifth proof, the
// race that removed the copies on issue_last_event: W changes D's priority, takes event id 8 and
// pauses before its upsert of D's row of issue_last_event; a bare insert takes id 9, whose
// statement trigger raises the row to 9 and commits, and writer 5 copies 9; then W inserts its
// event with id 8 and upserts the row, which the guard keeps at 9 (store.IssueLastEventOnConflict),
// so writer 5 does not fire, and W commits, recomputing D's priority. issue_resolved then holds
// last_event_id 9, D's recomputed priority and its status, and both grouped last-update orders
// place D by 9. W is the append's statements as SQL, since the append writes its id and its upsert
// in one statement that no test can pause inside.
func TestAnOvertakenUpsertLeavesTheStoredSortValuesAtTheNewestEvent(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	handler, database, _ := newTestServer(t, testServerOptions{})
	seedPeople(t, database, "alice")
	createTestProject(t, handler, "RACE")
	var keys []string
	for index := range 4 {
		keys = append(keys, viewIssue(t, handler, "RACE", fmt.Sprintf("Race issue %d", index), "alice"))
	}
	d, rival := keys[1], keys[2]
	// rival shares D's status and priority, so each grouped order compares the two by their
	// newest events alone.
	seedExec(t, database, "the rival's group", `update issues set priority = 2, status = 'in_progress' where key = $1`, rival)
	w, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Rollback(context.Background())
	if _, err := w.Exec(ctx, `update issues set priority = 2, status = 'in_progress' where key = $1`, d); err != nil {
		t.Fatalf("W's priority of %s: %v", d, err)
	}
	var eight int64
	if err := w.QueryRow(ctx, `select nextval(pg_get_serial_sequence('events', 'id'))`).Scan(&eight); err != nil {
		t.Fatalf("W's event id: %v", err)
	}
	// The rival's event takes the id after W's, and the bare insert on D the one after that: a copy
	// left at W's id would place the rival first in D's group, and the newest id places D first.
	insertEvent := func(key string, seq int) int64 {
		t.Helper()
		var id int64
		if err := database.Pool.QueryRow(ctx, `
			insert into events (issue_key, seq, type, actor, payload, notify)
			values ($1, $2, 'issue.updated', '{"kind":"user","id":"alice"}', '{}', false)
			returning id`, key, seq).Scan(&id); err != nil {
			t.Fatalf("the bare insert on %s: %v", key, err)
		}
		return id
	}
	rivals := insertEvent(rival, 90)
	nine := insertEvent(d, 90)
	if !(eight < rivals && rivals < nine) {
		t.Fatalf("the ids are W's %d, the rival's %d and the bare insert's %d, want them rising", eight, rivals, nine)
	}
	if _, err := w.Exec(ctx, `
		insert into events (id, issue_key, seq, type, actor, payload, notify)
		values ($1, $2, 91, 'issue.updated', '{"kind":"user","id":"alice"}', '{}', false)`, eight, d); err != nil {
		t.Fatalf("W's event %d: %v", eight, err)
	}
	if _, err := w.Exec(ctx, `
		insert into issue_last_event as l (key, project_key, last_event_id)
		values ($1, 'RACE', $2)
		`+store.IssueLastEventOnConflict("l"), d, eight); err != nil {
		t.Fatalf("W's upsert of %s's row: %v", d, err)
	}
	if err := w.Commit(ctx); err != nil {
		t.Fatalf("W's commit: %v", err)
	}
	var lastEventID int64
	var priority *int
	var status string
	if err := database.Pool.QueryRow(ctx, `select last_event_id, priority, status from issue_resolved where issue_key = $1`, d).Scan(&lastEventID, &priority, &status); err != nil {
		t.Fatal(err)
	}
	if lastEventID != nine || priority == nil || *priority != 2 || status != "in_progress" {
		t.Fatalf("%s's row of issue_resolved holds last_event_id %d, priority %v and status %s, want %d, 2 and in_progress", d, lastEventID, priority, status, nine)
	}
	if differ := storedSortValuesThatDiffer(t, database); len(differ) > 0 {
		t.Fatalf("the copies of %v differ from their sources", differ)
	}
	// The pages of every project walk the copies: D comes before the rival in its group in both
	// grouped orders, and answers its newest event's id.
	for _, group := range []string{"status", "priority"} {
		answer := readIssueView(t, handler, "/api/v2/issues?sort=-updated&group="+group+"&limit=10", "alice")
		at := slices.IndexFunc(answer.Items, func(item issueListItemV2) bool { return item.Key == d })
		rivalAt := slices.IndexFunc(answer.Items, func(item issueListItemV2) bool { return item.Key == rival })
		if at < 0 || rivalAt < 0 || at > rivalAt || answer.Items[at].LastEventID == nil || *answer.Items[at].LastEventID != nine {
			t.Fatalf("group=%s: %s at %d and %s at %d in %v, want %s first answering last_event_id %d", group, d, at, rival, rivalAt, itemKeys(answer.Items), d, nine)
		}
	}
}

// storedSortCutRuleSeed is the fixture of TestTheStoredSortValueListsAnswerThePresentSortInEveryState:
// eighteen issues over AA, BB and CC with every kind of priority (own, inherited from the
// project's root, none), every status, ties on rank and creation time and an event each, and the
// oracle of each, read from the fixture's own values and from events, not from a list.
func storedSortCutRuleSeed(t *testing.T, handler http.Handler, database *store.Store) []viewOrderRow {
	t.Helper()
	ctx := context.Background()
	start := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	roots := map[string]string{}
	var fixture []viewOrderRow
	for index := range 18 {
		project := []string{"AA", "BB", "CC"}[index%3]
		key := viewIssue(t, handler, project, fmt.Sprintf("Stored sort value %d", index), "bob")
		var own *int
		var parent *string
		resolved := index % 5
		switch {
		case index < 3:
			resolved, roots[project] = 0, key
		case index%4 == 0:
			root := roots[project]
			parent, resolved = &root, 0
		}
		if parent == nil && resolved < 4 {
			value := resolved
			own = &value
		}
		row := viewOrderRow{
			key: key, project: project, status: model.IssueStatuses[index%len(model.IssueStatuses)],
			rank: []string{"A", "Z", "a", "z"}[(index/3)%4], created: start.Add(time.Duration(index%3) * time.Second),
			priority: resolved,
		}
		seedExec(t, database, "the fixture's fields", `update issues set status = $2, rank = $3, created_at = $4, priority = $5, parent_key = $6,
			closed_at = case when $2 = 'done' then $4::timestamptz else null end where key = $1`,
			key, row.status, row.rank, row.created, own, parent)
		fixture = append(fixture, row)
	}
	for index := range fixture {
		if err := database.Pool.QueryRow(ctx, `select max(id) from events where issue_key = $1`, fixture[index].key).Scan(&fixture[index].lastEvent); err != nil {
			t.Fatal(err)
		}
	}
	return fixture
}

// TestTheStoredSortValueListsAnswerThePresentSortInEveryState holds the orders that walk
// issue_resolved's copies (issueViewResolvedOrders) to the cut rule and to the present sort, in the
// three states of their readiness, which each page reads in its own statement. The reader, bob,
// may not read CC: each list answers the issues of AA and BB alone in the oracle's order
// (compareViewRows), its total counts none of CC, and pages read by offset and by position, two
// issues a page, join to the list. With the copies' fill done the pages walk the copies; with its
// row owed they sort the filtered rows, and copies made wrong change no answer; with the row done
// again the walk reads the wrong copies, which move their issue in the orders that read them, read
// by offset. Positions whose two priorities differ, which no row writes, answer the same from the
// walk and from the sort.
func TestTheStoredSortValueListsAnswerThePresentSortInEveryState(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	handler, database, deps := newTestServer(t, testServerOptions{})
	seedPeople(t, database, "alice", "bob")
	createTestProject(t, handler, "AA", "BB", "CC")
	fixture := storedSortCutRuleSeed(t, handler, database)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if _, _, err := access.SetVisibility(ctx, tx, deps.Events, "CC", model.ProjectPrivate, model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	visible := slices.DeleteFunc(slices.Clone(fixture), func(row viewOrderRow) bool { return row.project == "CC" })

	read := func(t *testing.T, state string, rows []viewOrderRow, byPosition bool) {
		t.Helper()
		for _, order := range issueViewResolvedOrders {
			want := slices.Clone(rows)
			slices.SortFunc(want, func(a, b viewOrderRow) int { return compareViewRows(a, b, order.sort, order.group) })
			wantKeys := make([]string, len(want))
			for index, row := range want {
				wantKeys[index] = row.key
			}
			list := "/api/v2/issues?sort=" + order.sort + "&group=" + order.group + "&limit=2"
			var joined []string
			for offset := 0; offset <= len(want); offset += 2 {
				answer := readIssueView(t, handler, fmt.Sprintf("%s&offset=%d", list, offset), "bob")
				if answer.Total != len(want) {
					t.Errorf("%s, %s at offset %d: total %d, want %d", state, list, offset, answer.Total, len(want))
				}
				for _, item := range answer.Items {
					joined = append(joined, item.Key)
				}
			}
			if !slices.Equal(joined, wantKeys) {
				t.Errorf("%s, %s by offset: %v, want %v", state, list, joined, wantKeys)
			}
			if !byPosition {
				continue
			}
			joined, after := nil, ""
			for range len(want) + 1 {
				target := list
				if after != "" {
					target += "&after=" + url.QueryEscape(after)
				}
				answer := readIssueView(t, handler, target, "bob")
				for _, item := range answer.Items {
					joined = append(joined, item.Key)
				}
				if len(answer.Items) < 2 {
					break
				}
				after = issueRowPosition(t, answer.Items[len(answer.Items)-1], order.sort, order.group)
			}
			if !slices.Equal(joined, wantKeys) {
				t.Errorf("%s, %s by position: %v, want %v", state, list, joined, wantKeys)
			}
		}
		for _, filter := range []string{"project=CC", "project=CC&sort=priority"} {
			answer := readIssueView(t, handler, "/api/v2/issues?"+filter, "bob")
			if len(answer.Items) != 0 || answer.Total != 0 {
				t.Errorf("%s, the hidden project with %s answers %+v, want nothing", state, filter, answer)
			}
		}
	}
	// Positions of group=priority sort=priority whose two priorities differ, which the walk splits
	// (positionSeeks): each answered from the walk and from the sort.
	first := fixture[0]
	malformed := func() map[string][]string {
		t.Helper()
		answers := map[string][]string{}
		for _, values := range [][2]string{{"0", "2"}, {"2", "0"}, {"none", "1"}} {
			position := strings.Join([]string{values[0], values[1], first.rank, first.created.Format(time.RFC3339Nano), first.key}, ",")
			answer := readIssueView(t, handler, "/api/v2/issues?sort=priority&group=priority&limit=50&after="+url.QueryEscape(position), "bob")
			answers[position] = itemKeys(answer.Items)
		}
		return answers
	}

	read(t, "with the copies' fill done", visible, true)
	walked := malformed()

	if _, err := database.Pool.Exec(ctx, `update issue_resolved_values_fill set done = false`); err != nil {
		t.Fatal(err)
	}
	moved := visible[0].key
	if _, err := database.Pool.Exec(ctx, `update issue_resolved set rank = '~', status = 'done' where issue_key = $1`, moved); err != nil {
		t.Fatal(err)
	}
	read(t, "with the copies' fill owed over wrong copies", visible, true)
	if sorted := malformed(); !maps.EqualFunc(walked, sorted, slices.Equal[[]string]) {
		t.Errorf("positions whose two priorities differ answer %v from the walk and %v from the sort", walked, sorted)
	}

	if _, err := database.Pool.Exec(ctx, `update issue_resolved_values_fill set done = true`); err != nil {
		t.Fatal(err)
	}
	wrong := slices.Clone(visible)
	for index := range wrong {
		if wrong[index].key == moved {
			wrong[index].rank, wrong[index].status = "~", "done"
		}
	}
	read(t, "with the copies' fill done over wrong copies", wrong, false)
}

// seedStoredSortValueCorpus seeds seedIndexWalkCorpus's 30,000 issues with a priority on four of
// every five, the fifth none, and one event each, so every row of issue_resolved holds its copies
// and every copy of last_event_id a value, analyzed.
func seedStoredSortValueCorpus(t *testing.T, handler http.Handler, database *store.Store, issues int) {
	t.Helper()
	seedIndexWalkCorpus(t, handler, database, issues)
	for _, statement := range []string{
		`update issues set priority = case when number % 5 = 4 then null else number % 4 end where project_key like 'WALK%'`,
		`insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		 select key, 1, 'issue.created', '{"kind":"user","id":"alice"}', '{}', false, created_at
		 from issues where project_key like 'WALK%' order by created_at, key`,
		`analyze issues; analyze issue_resolved; analyze issue_last_event; analyze events`,
	} {
		if _, err := database.Pool.Exec(context.Background(), statement); err != nil {
			t.Fatalf("seed the stored sort values' corpus: %v", err)
		}
	}
}

// TestTheStoredSortValuesPagesWalkIssueResolved holds each order of issueViewResolvedOrders to
// walking its index of issue_resolved into its limit, under the plan made for its arguments and
// under the generic plan, with page selection running no Sort (requirePageWalk; the sort of the
// filtered rows, gated off by resolved_walk, never runs): its first page of 7 over 30,000 issues
// reads the index, and the page after a position two thirds into the order runs each scan of the
// index once over at most twice its rows, so it reads from the position rather than from the start
// of the order. The corpus is seedStoredSortValueCorpus's.
func TestTheStoredSortValuesPagesWalkIssueResolved(t *testing.T) {
	t.Parallel()
	trace := &speedTrace{}
	handler, database, _, _ := newRegisteredTestServer(t, testServerOptions{tracer: trace})
	const issues = 30000
	seedStoredSortValueCorpus(t, handler, database, issues)
	const limit = 7
	for _, order := range issueViewResolvedOrders {
		t.Run(order.sort+"/"+order.group, func(t *testing.T) {
			list := "/api/v2/issues?sort=" + order.sort + "&group=" + order.group
			deep := readIssueView(t, handler, fmt.Sprintf("%s&limit=1&offset=%d", list, issues*2/3), "alice")
			if len(deep.Items) != 1 {
				t.Fatalf("the row two thirds into %s: %+v", list, deep)
			}
			for _, page := range []struct {
				target string
				seek   bool
			}{
				{fmt.Sprintf("%s&limit=%d", list, limit), false},
				{fmt.Sprintf("%s&limit=%d&after=%s", list, limit, url.QueryEscape(issueRowPosition(t, deep.Items[0], order.sort, order.group))), true},
			} {
				response := tracedRead(t, handler, trace, page.target)
				if answer := decodeBody[issueViewPage](t, response); len(answer.Items) != limit || answer.Total != issues {
					t.Fatalf("GET %s answered %d issues of %d, want %d of %d", page.target, len(answer.Items), answer.Total, limit, issues)
				}
				sent := tracedListing(t, trace, page.target)
				listing := storetest.TracedStatement{SQL: sent.sql, Args: sent.arguments}
				for _, mode := range []string{"force_custom_plan", "force_generic_plan"} {
					plan, raw := explainCrossRankPage(t, database, listing, mode)
					walked := false
					for _, node := range plan.everyNode() {
						if node.RelationName != "issue_resolved" || node.IndexName != order.index || node.Loops == 0 {
							continue
						}
						walked = true
						if page.seek && (node.Loops > 1 || node.Rows+node.RemovedByFilter > 2*limit) {
							t.Errorf("GET %s under %s: %s ran %.0f times over %.0f rows, throwing %.0f away, want one run of at most %d rows from the position",
								page.target, mode, node.name(), node.Loops, node.Rows, node.RemovedByFilter, 2*limit)
						}
					}
					if !walked {
						t.Errorf("GET %s under %s: no scan of issue_resolved using %s ran", page.target, mode, order.index)
					}
					requirePageWalk(t, plan, order.index)
					if t.Failed() {
						t.Logf("the plan of %s under %s:\n%s", page.target, mode, raw)
					}
				}
			}
		})
	}
}
