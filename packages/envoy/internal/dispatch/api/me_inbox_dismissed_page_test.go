package api

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// The two piles TestTheDismissedPageReadsOnePageUnderTheGenericPlan reads a page of, each seeded by
// the scale test's own helpers (inbox_dismissed_scale_seed_test.go) on a database of its own: 250
// dismissed threads and then 1,000, 40 of them Agent roots and the rest Reply threads. The Reply
// threads are dismissed a minute apart and the Agent roots ten minutes apart, so a page holds both
// kinds, and the newest 200 entries are the same mix at either size. Each arm then takes as many
// rows at 1,000 as at 250 - the Reply arm the page and the one past it (201), since it holds more
// than that after the cursor too, and the Agent arm its 40 - so a statement that reads the page and
// no more reads the same page's rows at either size, and one that reads the pile reads at least
// the 750 more Reply threads the larger pile holds.
const (
	dismissedPageAgents = 40
	dismissedPageFewer  = 250
	dismissedPageMore   = 1_000
	// dismissedPageCursorDepth is the depth the cursor case resumes from: the next_cursor of a
	// page of five, whose entries are all Reply threads (dismissed one to five minutes ago, before
	// the first Agent root at ten), so 205 Reply threads follow it at 250 and its arm still takes
	// 201.
	dismissedPageCursorDepth = 5
	// dismissedPageMargin is how many more rows the larger pile's statement may read than the
	// smaller's. Both read the same page out of arms that take the same rows, so the rows they
	// read differ only where the planner reads a table that is larger at 1,000 - comments,
	// user_threads - otherwise than at 250. It is a quarter of the page's bound, so it lets that
	// planner noise through and no read of the pile: the larger pile holds 750 more dismissed
	// Reply threads, and a cut that reads them reads every one at least once.
	dismissedPageMargin = (dismissedScalePage + 1) / 4
)

// The cuts of the Dismissed view's two arms read one page under the generic plan, the plan every
// execution of the one read runs (meInboxGenericPlan): the statement GET
// /api/v1/me/inbox?state=dismissed&limit=200 runs - built as the handler builds it (meInboxStatement),
// prepared, and its execute explained with ANALYZE under the read's own settings (meInboxSettings:
// JIT off and the generic plan) - takes no more of either arm's index
// (user_threads_dismissed, user_agent_thread_dismissed_login_dismissed_at) than the page
// and the one row past it, and its scan nodes read no more rows with 1,000 dismissed threads than
// with 250, but for dismissedPageMargin. That holds for the first page, for the first page of one
// issue, which reads the Reply arm alone, and for the page after a cursor. Where an owner's test
// the request does not name was bound to an argument on every shape, the generic plan took the
// Reply arm to keep one row, read the whole arm through a bitmap and sorted it (meInboxPageRows).
func TestTheDismissedPageReadsOnePageUnderTheGenericPlan(t *testing.T) {
	t.Parallel()
	piles := []*dismissedScaleShape{
		seedDismissedPagePile(t, dismissedPageFewer, dismissedPageAnalyzed),
		seedDismissedPagePile(t, dismissedPageMore, dismissedPageAnalyzed),
	}
	page := func() url.Values {
		return url.Values{"state": {myRepliesStateDismissed}, "limit": {fmt.Sprint(dismissedScalePage)}}
	}
	both := []string{"user_threads_dismissed", "user_agent_thread_dismissed_login_dismissed_at"}
	for _, read := range []struct {
		name string
		// query is the request on shape, and indexes the arms' indexes its statement reads.
		query   func(t *testing.T, shape *dismissedScaleShape) url.Values
		indexes []string
	}{
		{"the first page", func(*testing.T, *dismissedScaleShape) url.Values { return page() }, both},
		{"the first page of one issue", func(_ *testing.T, shape *dismissedScaleShape) url.Values {
			query := page()
			query.Set("issue", shape.issue)
			return query
		}, both[:1]},
		{"the page after a cursor", func(t *testing.T, shape *dismissedScaleShape) url.Values {
			first := readMeInboxAs(t, shape.handler, dismissedScaleLogin, url.Values{
				"state": {myRepliesStateDismissed}, "limit": {fmt.Sprint(dismissedPageCursorDepth)},
			})
			if first.NextCursor == "" {
				t.Fatalf("a page of %d on %s names no cursor", dismissedPageCursorDepth, shape.name)
			}
			query := page()
			query.Set("cursor", first.NextCursor)
			return query
		}, both},
	} {
		t.Run(read.name, func(t *testing.T) {
			explained := make([]dismissedPagePlan, len(piles))
			for index, shape := range piles {
				explained[index] = explainDismissedPage(t, shape, read.name, read.query(t, shape))
			}
			fewer, more := explained[0], explained[1]
			taken := func(plan dismissedPagePlan) []float64 {
				rows := make([]float64, 0, len(read.indexes))
				for _, index := range read.indexes {
					rows = append(rows, planRowsOver(t, plan.plan, index))
				}
				return rows
			}
			t.Logf("%s: its scan nodes read %.0f rows with %d dismissed and %.0f with %d; of %v it takes %v and %v; the scan nodes that read otherwise:\n%s",
				read.name, fewer.rows, dismissedPageFewer, more.rows, dismissedPageMore, read.indexes, taken(fewer), taken(more),
				dismissedPageDifference(fewer, more))
			if fewer.threads != more.threads || fewer.agents != more.agents {
				t.Fatalf("%s answers %d Reply and %d Agent rows with %d dismissed and %d and %d with %d, want the same page at either, which is what makes the two counts comparable",
					read.name, fewer.threads, fewer.agents, dismissedPageFewer, more.threads, more.agents, dismissedPageMore)
			}
			bound := float64(dismissedScalePage + 1)
			for _, plan := range explained {
				for _, index := range read.indexes {
					if !planReadsIndex(t, plan.plan, index) {
						t.Errorf("%s with %s does not read %s; its scan nodes:\n%s", read.name, plan.pile, index, plan.scans)
						continue
					}
					if rows := planRowsOver(t, plan.plan, index); rows > bound {
						t.Errorf("%s with %s takes %.0f rows of %s, want at most the page and the one past it, %.0f: the arm is read whole before it is cut; its scan nodes:\n%s",
							read.name, plan.pile, rows, index, bound, plan.scans)
					}
				}
			}
			if more.rows > fewer.rows+dismissedPageMargin {
				t.Errorf("%s: its scan nodes read %.0f rows with %d dismissed and %.0f with %d, want no more than %.0f + %d: the rows it reads grow with the pile\nits scan nodes with %d dismissed:\n%s\nits scan nodes with %d dismissed:\n%s",
					read.name, more.rows, dismissedPageMore, fewer.rows, dismissedPageFewer, fewer.rows, dismissedPageMargin,
					dismissedPageMore, more.scans, dismissedPageFewer, fewer.scans)
			}
			if t.Failed() {
				for _, plan := range explained {
					t.Logf("%s with %s, the generic plan:\n%s", read.name, plan.pile, plan.text)
				}
			}
		})
	}
}

// A dense kind selector must keep the same early bound as an unfiltered page. Sparse selectors
// can inspect more dismissal keys before finding a page; this fixture makes every key match.
func TestTheDismissedPageReadsOnePageForAHeavyPersonAmongMany(t *testing.T) {
	t.Parallel()
	shape, readers := seedDismissedPageReaders(t)
	for _, kind := range []string{"", graphstore.TupleDismissed} {
		name := "all relation kinds"
		if kind != "" {
			name = "kind=" + kind
		}
		t.Run(name, func(t *testing.T) {
			query := url.Values{"state": {myRepliesStateDismissed}, "limit": {fmt.Sprint(dismissedScalePage)}}
			if kind != "" {
				query.Set("kind", kind)
			}
			explained := make([]dismissedPagePlan, len(readers))
			for index, reader := range readers {
				explained[index] = explainDismissedPageRequest(t, shape, reader, query)
			}
			more, fewer := explained[0], explained[1]
			morePile, fewerPile := readers[0].pile, readers[1].pile
			t.Logf("the first page: its scan nodes read %.0f rows with %d dismissed and %.0f with %d; the scan nodes that read otherwise:\n%s",
				fewer.rows, fewerPile, more.rows, morePile, dismissedPageDifference(fewer, more))
			for _, plan := range explained {
				for _, probe := range logDismissedPageProbe(t, plan) {
					if probe.RowsRemovedByFilter != 0 || probe.RowsRemovedByIndexRecheck != 0 {
						t.Errorf("the first page with %s: the person-side relation probe %s removes %.0f rows by filter and %.0f by index recheck per loop over %.0f loops, want none",
							plan.pile, probe, probe.RowsRemovedByFilter, probe.RowsRemovedByIndexRecheck, probe.Loops)
					}
				}
				if plan.threads != dismissedScalePage || plan.agents != 0 {
					t.Errorf("the first page with %s answers %d Reply and %d Agent rows, want %d Reply rows and no Agent row",
						plan.pile, plan.threads, plan.agents, dismissedScalePage)
				}
			}
			if more.rows > fewer.rows+dismissedPageMargin {
				t.Errorf("the first page: its scan nodes read %.0f rows with %d dismissed and %.0f with %d, want no more than %.0f + %d: the rows it reads grow with the pile\nits scan nodes with %d dismissed:\n%s\nits scan nodes with %d dismissed:\n%s",
					more.rows, morePile, fewer.rows, fewerPile, fewer.rows, dismissedPageMargin,
					morePile, more.scans, fewerPile, fewer.scans)
			}
			if t.Failed() {
				for _, plan := range explained {
					t.Logf("the first page with %s, the generic plan:\n%s", plan.pile, plan.text)
				}
			}
		})
	}
}

func TestTheDismissedKindMatchesBeforeItsPageIsCut(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createTestIssue(t, handler, "KIND", "Dismissed kind paging")
	const relation = "dismissed_page_selection"
	const session = "dismissed-kind-session"
	roots := make([]string, 4)
	for index := range roots {
		root := createThreadComment(t, handler, issue, map[string]any{"body": fmt.Sprintf("Thread %d", index)}, "alice")
		createThreadComment(t, handler, issue, map[string]any{"body": "A reply.", "reply_to": root.ID}, "bob")
		roots[index] = root.ID
		if changed := dismissRows(t, handler, database, "alice", inboxDismissReplyPrefix+root.ID); changed != 1 {
			t.Fatalf("dismissed %d threads, want this root alone", changed)
		}
	}
	seed := meInboxSeed{t: t, database: database}
	at := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	author := model.Actor{Kind: "user", ID: "alice", Act: &model.ActorAct{Session: session}}
	seed.node(graphstore.KindSession, session, graphstore.VisibilityProject, author, at)
	seed.write(func(ctx context.Context, tx pgx.Tx) error {
		return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
			return graphstore.QueueAuthored(b, graphstore.KindComment, roots[0], author, at, graphstore.NoEvent)
		})
	})
	retracted := meInboxTuple(graphstore.KindPerson, "alice", relation, graphstore.KindComment, roots[2], at)
	seed.tuples(
		meInboxTuple(graphstore.KindSession, session, relation, graphstore.KindComment, roots[0], at),
		meInboxTuple(graphstore.KindComment, roots[1], relation, graphstore.KindPerson, "alice", at),
		retracted,
	)
	retracted.Asserted = false
	seed.tuples(retracted)

	// A later assertion cannot admit the newest root yet, and a later retraction cannot hide
	// the first matching root. Both must be judged at the horizon before choosing the latest tuple.
	release := holdEventWrite(t, database)
	marker := createThreadComment(t, handler, issue, map[string]any{"body": "An event above the held horizon."}, "bob")
	event := writeEventOf(t, database, "comment.created", marker.ID)
	future := meInboxTuple(graphstore.KindPerson, "alice", relation, graphstore.KindComment, roots[3], at)
	future.SourceEvent = event
	ended := meInboxTuple(graphstore.KindComment, roots[1], relation, graphstore.KindPerson, "alice", at)
	ended.Asserted, ended.SourceEvent = false, event
	seed.tuples(future, ended)

	unfiltered := readMeInboxAs(t, handler, "alice", url.Values{"state": {myRepliesStateDismissed}, "limit": {"4"}})
	wantAll := []string{
		graphstore.KindComment + ":" + roots[3], graphstore.KindComment + ":" + roots[2],
		graphstore.KindComment + ":" + roots[1], graphstore.KindComment + ":" + roots[0],
	}
	if nodes := meInboxNodes(unfiltered); !slices.Equal(nodes, wantAll) || unfiltered.Horizon >= event {
		t.Fatalf("the fixture answers %v at horizon %d, want the four roots in dismissal order %v below event %d",
			nodes, unfiltered.Horizon, wantAll, event)
	}
	page := func(query url.Values, id, direction string, cursor bool) meInboxResponse {
		t.Helper()
		answer := readMeInboxAs(t, handler, "alice", query)
		want := []string{graphstore.KindComment + ":" + id}
		if nodes := meInboxNodes(answer); !slices.Equal(nodes, want) || answer.Total != 1 || answer.Limit != 1 ||
			(answer.NextCursor != "") != cursor {
			t.Fatalf("?%s answers %v, total %d, limit %d and cursor %q, want %v, total 1, limit 1 and cursor present=%t",
				query.Encode(), nodes, answer.Total, answer.Limit, answer.NextCursor, want, cursor)
		}
		if entry := answer.Entries[0]; entry.Thread == nil || !slices.Equal(meInboxKinds(entry), []string{relation + "/" + direction}) {
			t.Fatalf("?%s answers thread=%t with relations %v, want a Reply row with %s/%s",
				query.Encode(), entry.Thread != nil, meInboxKinds(entry), relation, direction)
		}
		return answer
	}
	query := url.Values{"state": {myRepliesStateDismissed}, "kind": {relation}, "limit": {"1"}}
	first := page(query, roots[1], meInboxInbound, true)
	query.Set("cursor", first.NextCursor)
	page(query, roots[0], meInboxOutbound, false)
	query.Del("cursor")
	query.Set("offset", "1")
	page(query, roots[0], meInboxOutbound, false)
	identity := readMeInboxAs(t, handler, "alice", url.Values{
		"state": {myRepliesStateDismissed}, "kind": {graphstore.TupleAliasOf}, "limit": {"1"},
	})
	if len(identity.Entries) != 0 || identity.NextCursor != "" {
		t.Fatalf("the identity kind answers %v and cursor %q, want neither", meInboxNodes(identity), identity.NextCursor)
	}
	release()
	after := readMeInboxAs(t, handler, "alice", url.Values{
		"state": {myRepliesStateDismissed}, "kind": {relation}, "limit": {"4"},
	})
	wantAfter := []string{graphstore.KindComment + ":" + roots[3], graphstore.KindComment + ":" + roots[0]}
	if nodes := meInboxNodes(after); !slices.Equal(nodes, wantAfter) || after.Horizon < event {
		t.Fatalf("after the hold ends the read answers %v at horizon %d, want %v at or above event %d",
			nodes, after.Horizon, wantAfter, event)
	}
}

// EXPLAIN rounds a scan's rows per loop, so equal work can total a row or two apart.
const meInboxKeyVersionsMargin = 2

// A page's relation reads must not walk a key's versions. Both 500 and 1,000 extra versions
// exceed the whole-read gate, so this compares the per-row path at both sizes. Assertions and
// retractions alternate without changing which relations stand; their newest moments must
// still reach the answer. Grouping once also prevents an aggregate per page row.
func TestAStatesRelationsCostOneProbeAKeyWhateverItsVersions(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	// ANALYZE would invalidate the prepared plan and let unrelated kind discovery change its
	// fixed work. Compare one generic plan while its keys grow instead.
	if _, err := database.Pool.Exec(context.Background(), "alter table graph_tuples set (autovacuum_enabled = false)"); err != nil {
		t.Fatal(err)
	}
	issue := createTestIssue(t, handler, "KEYS", "Relation keys of many versions")
	roots := make([]string, 3)
	for index := range roots {
		root := createThreadComment(t, handler, issue, map[string]any{"body": fmt.Sprintf("Thread %d", index)}, dismissedScaleLogin)
		createThreadComment(t, handler, issue, map[string]any{"body": "A reply.", "reply_to": root.ID}, "bob")
		roots[index] = root.ID
	}
	const into, outOf = "me_inbox_versions_into", "me_inbox_versions_out_of"
	type relationKey struct {
		root, kind, direction string
		stands                bool
	}
	relations := []relationKey{
		{roots[0], into, meInboxInbound, true},
		{roots[1], outOf, meInboxOutbound, true},
		{roots[2], into, meInboxInbound, false},
	}
	base := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	versions := func(relation relationKey, first, count int) []graphstore.Tuple {
		tuples := make([]graphstore.Tuple, count)
		for index := range tuples {
			at := base.Add(time.Duration(first+index) * time.Second)
			if relation.direction == meInboxInbound {
				tuples[index] = meInboxTuple(graphstore.KindComment, relation.root, relation.kind, graphstore.KindPerson, dismissedScaleLogin, at)
			} else {
				tuples[index] = meInboxTuple(graphstore.KindPerson, dismissedScaleLogin, relation.kind, graphstore.KindComment, relation.root, at)
			}
			tuples[index].Asserted = ((count-1-index)%2 == 0) == relation.stands
		}
		return tuples
	}
	seed := meInboxSeed{t: t, database: database}
	for _, relation := range relations {
		count := 1
		if !relation.stands {
			count = 2
		}
		seed.tuples(versions(relation, 0, count)...)
	}
	connection, err := database.Pool.Acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Release()
	statement, args, err := meInboxStatement(model.Actor{Kind: "user", ID: dismissedScaleLogin}, 0,
		meInboxRequest{state: myRepliesStateInbox}, false, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	const prepared = "relation_versions"
	described, err := connection.Conn().Prepare(context.Background(), prepared, statement)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := connection.Conn().Deallocate(context.Background(), prepared); err != nil {
			t.Error(err)
		}
	}()
	read := func(extra int) dismissedPagePlan {
		t.Helper()
		when := fmt.Sprintf("each key at %d extra versions", extra)
		newest := base.Add(time.Duration(1+extra) * time.Second)
		answer := readMeInboxAs(t, handler, dismissedScaleLogin, url.Values{"state": {myRepliesStateInbox}})
		if len(answer.Entries) != len(roots) {
			t.Fatalf("%s: alice's Inbox holds %v, want the three roots", when, meInboxNodes(answer))
		}
		for _, relation := range relations {
			entry, held := meInboxEntryOfNode(answer, graphstore.KindComment, relation.root)
			if !held || entry.Thread == nil {
				t.Fatalf("%s: alice's Inbox holds %v, want root %s as a Reply row", when, meInboxNodes(answer), relation.root)
			}
			stands := slices.ContainsFunc(entry.Relations, func(carried meInboxRelation) bool {
				return carried.Kind == relation.kind && carried.Direction == relation.direction && carried.At.Equal(newest)
			})
			named := slices.ContainsFunc(entry.Relations, func(carried meInboxRelation) bool { return carried.Kind == relation.kind })
			if stands != relation.stands || named != relation.stands {
				t.Errorf("%s: root %s carries %+v, want %s/%s at %s: %t", when, relation.root, entry.Relations,
					relation.kind, relation.direction, newest, relation.stands)
			}
		}
		args[4] = answer.Horizon
		execute := "execute " + prepared + dismissedScaleLiterals(t, connection.Conn(), when, described.ParamOIDs, args)
		t.Logf("explaining %s at the actual request's horizon %d", when, answer.Horizon)
		plan := dismissedPagePlan{pile: when, byNode: map[string]float64{}}
		plan.plan, plan.text = explainDismissedScaleStatement(t, connection.Conn(), when, execute, nil, meInboxSettings...)
		countDismissedPageScans(t, &plan)
		requireRelationsGroupedOnce(t, plan)
		return plan
	}
	for _, relation := range relations {
		seed.tuples(versions(relation, 2, 500)...)
	}
	if _, err := database.Pool.Exec(context.Background(), "analyze graph_tuples"); err != nil {
		t.Fatal(err)
	}
	few := read(500)
	for _, relation := range relations {
		seed.tuples(versions(relation, 502, 500)...)
	}
	many := read(1_000)
	fewRows, fewBuffers := meInboxTupleReads(t, few)
	manyRows, manyBuffers := meInboxTupleReads(t, many)
	// Index growth can add a level to every descent without walking a key's versions.
	t.Logf("the statement's scans of graph_tuples take %.0f rows in %.0f buffer accesses at 500 extra versions, and %.0f in %.0f at 1000 extra versions",
		fewRows, fewBuffers, manyRows, manyBuffers)
	if math.Abs(manyRows-fewRows) > meInboxKeyVersionsMargin {
		t.Errorf("the statement's scans of graph_tuples take %.0f rows at 1000 extra versions of each key and %.0f at 500, want within %d: a key costs a read of its versions\nat 500:\n%s\nat 1000:\n%s",
			manyRows, fewRows, meInboxKeyVersionsMargin, few.scans, many.scans)
	}
	if t.Failed() {
		for _, plan := range []dismissedPagePlan{few, many} {
			t.Logf("%s, the generic plan:\n%s", plan.pile, plan.text)
		}
	}
}

// The whole-read gate counts tuples, not standing keys: at a page's worth it may read them
// whole; one past that it must probe each row instead. A second kind's long history makes an
// ungated whole read exceed the page-derived bound in either direction. Its first page key is
// retracted and its next is above the horizon, so only its last key can make an outbound kind
// stand. Explicit page and kind lists isolate the fragment's counts, whole reads and probes.
func TestAStatesWholeRelationReadStopsAtThePagesSize(t *testing.T) {
	t.Parallel()
	for _, direction := range []string{meInboxInbound, meInboxOutbound} {
		t.Run(direction, func(t *testing.T) {
			handler, database := newTestHandlerWithStore(t)
			issue := createTestIssue(t, handler, "GATE", "The whole relation read's bound")
			roots := make([]string, 3)
			for index := range roots {
				root := createThreadComment(t, handler, issue, map[string]any{"body": fmt.Sprintf("Thread %d", index)}, dismissedScaleLogin)
				roots[index] = root.ID
			}
			const boundary, history = "me_inbox_gate_boundary", "me_inbox_gate_history"
			base := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
			tuple := func(root, kind string, at time.Time) graphstore.Tuple {
				if direction == meInboxInbound {
					return meInboxTuple(graphstore.KindComment, root, kind, graphstore.KindPerson, dismissedScaleLogin, at)
				}
				return meInboxTuple(graphstore.KindPerson, dismissedScaleLogin, kind, graphstore.KindComment, root, at)
			}
			seed := meInboxSeed{t: t, database: database}
			versions := make([]graphstore.Tuple, 1_000)
			for index := range versions {
				versions[index] = tuple(roots[2], history, base.Add(time.Duration(index)*time.Second))
			}
			seed.tuples(versions...)
			retracted := tuple(roots[0], history, base)
			seed.tuples(retracted)
			retracted.Asserted = false
			future := tuple(roots[1], history, base)
			future.SourceEvent = writeEventOf(t, database, "comment.created", roots[1])
			seed.tuples(retracted, future)
			versions = versions[:len(roots)]
			for index := range versions {
				versions[index] = tuple(roots[0], boundary, base.Add(time.Duration(index)*time.Second))
			}
			seed.tuples(versions...)
			fragment := strings.NewReplacer(meInboxVisibility, "$1", meInboxKindsParam, "$2", meInboxProject, "$3").
				Replace(meInboxPageEntries("(t.source_event <= $8::bigint or t.source_event = 0)", func(string) string { return "true" }))
			kinds := func(end string) string {
				if direction == end {
					return `select 'person'::text, $4::text, kind from unnest($6::text[]) k(kind)`
				}
				return `select null::text, null::text, null::text where false`
			}
			statement := `with
				person_nodes(kind, id) as (values ('person'::text, $4::text)),
				page_rows(node_kind, node_id, page, moment, agent_session, agent) as (
					select 'comment'::text, id, 'thread'::text, now(), null::text, null::jsonb
					from unnest($5::text[]) p(id)
				),
				kinds_in(node_kind, node_id, kind) as (` + kinds(meInboxInbound) + `),
				kinds_out(node_kind, node_id, kind) as (` + kinds(meInboxOutbound) + `),` + fragment + `
				answer as (select count(*) from entries)
				select (select whole from kind_reads where kind = $7::text), (select count from answer),
				       (select array_agg(node_id order by node_id) from entries where $9::text = any(kinds))`
			_, requestArgs, err := meInboxStatement(model.Actor{Kind: "user", ID: dismissedScaleLogin}, 0,
				meInboxRequest{state: myRepliesStateInbox}, false, false, nil)
			if err != nil {
				t.Fatal(err)
			}
			args := []any{requestArgs[3], nil, "", dismissedScaleLogin, roots, []string{boundary, history}, boundary, int64(0), history}
			connection, err := database.Pool.Acquire(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			defer connection.Release()
			for _, extra := range []int{0, 1} {
				if extra != 0 {
					seed.tuples(tuple(roots[0], boundary, base.Add(time.Duration(len(roots))*time.Second)))
				}
				if _, err := connection.Exec(context.Background(), "analyze graph_tuples"); err != nil {
					t.Fatal(err)
				}
				wantWhole := extra == 0
				var whole bool
				var entries int
				var historyNodes []string
				if err := connection.QueryRow(context.Background(), statement, args...).Scan(&whole, &entries, &historyNodes); err != nil {
					t.Fatal(err)
				}
				if whole != wantWhole || entries != len(roots) || !slices.Equal(historyNodes, []string{roots[2]}) {
					t.Errorf("at %d tuples: whole=%t entries=%d history nodes=%v, want whole=%t entries=%d and only %s",
						len(roots)+extra, whole, entries, historyNodes, wantWhole, len(roots), roots[2])
				}
				plan := dismissedPagePlan{pile: fmt.Sprintf("%s: %d tuples for %d page rows", direction, len(roots)+extra, len(roots))}
				plan.plan, plan.text = explainDismissedScaleGeneric(t, connection.Conn(), plan.pile, statement, args, meInboxSettings...)
				var wholeLoops, probeLoops float64
				nodes := explaintest.Nodes(t, plan.plan)
				for _, node := range nodes {
					if node.Relation != "graph_tuples" {
						continue
					}
					condition := node.IndexCond + " " + node.RecheckCond + " " + node.Filter
					if meInboxWholeRelationNode.MatchString(condition) {
						wholeLoops += node.Loops
					}
					probe := direction == meInboxInbound && strings.Contains(condition, "ki.kind")
					if direction == meInboxOutbound {
						for above := node.Parent; above >= 0; above = nodes[above].Parent {
							if nodes[above].SubplanName == "CTE probes" {
								probe = true
								break
							}
						}
					}
					if node.Index == "graph_tuples_current" && probe {
						probeLoops += node.Loops
					}
				}
				wantWholeLoops, wantProbeLoops := float64(1), float64(len(roots))
				relationRows := 2 * len(roots)
				if !wantWhole {
					wantWholeLoops, wantProbeLoops = 0, 2*float64(len(roots))
				} else if direction == meInboxOutbound {
					wantProbeLoops++
					relationRows += len(roots)
				}
				if wholeLoops != wantWholeLoops || probeLoops != wantProbeLoops {
					t.Errorf("%s: whole scans run %.0f times and per-row probes %.0f, want %.0f and %.0f\n%s",
						plan.pile, wholeLoops, probeLoops, wantWholeLoops, wantProbeLoops, plan.text)
				}
				rows, _ := meInboxTupleReads(t, plan)
				bound := float64(2*(len(roots)+1) + relationRows + meInboxKeyVersionsMargin)
				t.Logf("%s: whole=%t whole_scan_loops=%.0f per_row_probe_loops=%.0f graph_tuples_rows=%.0f bound=%.0f",
					plan.pile, whole, wholeLoops, probeLoops, rows, bound)
				if rows > bound {
					t.Errorf("%s: the statement's scans of graph_tuples take %.0f rows, want at most %.0f: two counts of at most page+1, the whole read or cached probes, the whole choice's lazy prefix, and rounding\n%s",
						plan.pile, rows, bound, plan.text)
				}
			}
		})
	}
}

func meInboxTupleReads(t *testing.T, plan dismissedPagePlan) (rows, buffers float64) {
	t.Helper()
	for _, node := range explaintest.Nodes(t, plan.plan) {
		if node.Relation == "graph_tuples" {
			rows += node.Loops * (node.Rows + node.RowsRemovedByFilter + node.RowsRemovedByIndexRecheck)
			buffers += node.SharedHitBlocks + node.SharedReadBlocks
		}
	}
	return rows, buffers
}

var (
	meInboxPageRowNode       = regexp.MustCompile(`\bp(_\d+)?\.node_id\b`)
	meInboxWholeRelationNode = regexp.MustCompile(`\br(_\d+)?\.node_id\b`)
)

// An aggregate per row repeats the grouping even when each underlying key probe is bounded.
func requireRelationsGroupedOnce(t *testing.T, plan dismissedPagePlan) {
	t.Helper()
	nodes := explaintest.Nodes(t, plan.plan)
	probes := 0
	repeated := map[int]bool{}
	for _, node := range nodes {
		probe := node.Relation == "graph_tuples" || node.Type == "Bitmap Index Scan"
		if !probe || node.Index != "graph_tuples_current" || !meInboxPageRowNode.MatchString(node.IndexCond) {
			continue
		}
		probes++
		for above := node.Parent; above >= 0; above = nodes[above].Parent {
			if nodes[above].Type == "Aggregate" && nodes[above].Loops > 1 && !repeated[above] {
				repeated[above] = true
				t.Errorf("%s: the %s above the relation probe %s (%s) runs %.0f times, want once: the page's relations are grouped a row at a time",
					plan.pile, nodes[above], node, node.IndexCond, nodes[above].Loops)
			}
		}
	}
	if probes == 0 {
		t.Errorf("%s: no scan of graph_tuples_current is keyed by a page row's node; the generic plan:\n%s", plan.pile, plan.text)
	}
}

// seedDismissedPagePile keeps the projection-only corpus of the existing page tests: pile
// dismissed threads, dismissedPageAgents of them Agent roots, on a database of its own.
func seedDismissedPagePile(t *testing.T, pile int, statistics func(*testing.T, *dismissedScaleShape)) *dismissedScaleShape {
	t.Helper()
	handler, database, _ := newTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "SCALE", "A pile of dismissed threads", "A spec")
	replies := pile - dismissedPageAgents
	shape := &dismissedScaleShape{
		name: fmt.Sprintf("%d dismissed", pile), handler: handler, database: database, issue: issue.Key,
		dismissedReplies: replies, dismissedAgents: dismissedPageAgents,
	}
	dismissedScaleCommentPairs(t, shape, dismissedScalePileLabel, "alice", replies, dismissedScalePileAge)
	markDismissedScaleThreads(t, shape, replies)
	dismissedScaleMessagePairs(t, shape, dismissedScaleAgentPileLabel, dismissedPageAgents, dismissedScaleAgentAge)
	markDismissedScaleAgentThreads(t, shape, dismissedPageAgents)
	statistics(t, shape)
	var threads, roots int
	if err := database.Pool.QueryRow(context.Background(), `
		select (select count(*) from user_threads where login = $1 and dismissed_at is not null),
		       (select count(*) from user_agent_thread_dismissed where login = $1)
	`, dismissedScaleLogin).Scan(&threads, &roots); err != nil {
		t.Fatalf("count %s: %v", shape.name, err)
	}
	if threads != replies || roots != dismissedPageAgents {
		t.Fatalf("%s holds %d dismissed Reply threads and %d Agent roots, want %d and %d", shape.name, threads, roots, replies, dismissedPageAgents)
	}
	return shape
}

func dismissedPageAnalyzed(t *testing.T, shape *dismissedScaleShape) {
	t.Helper()
	if _, err := shape.database.Pool.Exec(context.Background(), "vacuum analyze"); err != nil {
		t.Fatalf("analyze %s: %v", shape.name, err)
	}
}

const (
	dismissedPageBrowserPile  = 5_000
	dismissedPageOtherPeople  = 300
	dismissedPageOtherThreads = 2
)

type dismissedPageReader struct {
	login string
	pile  int
	issue string
}

// Raw comments need the ordinary SQL triggers to queue their graph facts. The measured people's
// marks then come from the real dismiss route, not projection-only updates.
func seedDismissedPageReaders(t *testing.T) (*dismissedScaleShape, []dismissedPageReader) {
	t.Helper()
	const name = "analyzed with many people"
	ctx := context.Background()
	trace := &dismissedScaleTrace{}
	handler, database, _ := newTestServer(t, testServerOptions{tracer: trace, listenerRosterUncached: true})
	shape := &dismissedScaleShape{name: name, handler: handler, database: database, trace: trace}
	readers := []dismissedPageReader{{login: "alice", pile: dismissedPageBrowserPile}, {login: "bob", pile: dismissedPageFewer}}
	// These are the test's cloned database's tables, never the shared template's. With autovacuum
	// off, the statistics the pages are explained under are the ones dismissedPageAnalyzed takes.
	if _, err := database.Pool.Exec(ctx, `do $$
		declare
			r record;
		begin
			for r in select c.oid::regclass as rel from pg_class c
				where c.relkind = 'r' and c.relpersistence = 'p'
				  and c.relnamespace::regnamespace::text !~ '^pg_' and c.relnamespace <> 'information_schema'::regnamespace
			loop
				execute format('alter table %s set (autovacuum_enabled = false, toast.autovacuum_enabled = false)', r.rel);
			end loop;
		end $$`); err != nil {
		t.Fatalf("hold autovacuum off on %s: %v", name, err)
	}
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "SCALE", "name": "Dismissed pages",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create the project: status=%d body=%s", response.Code, response.Body.String())
	}
	for index := range readers {
		response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
			"project": "SCALE", "title": readers[index].login + "'s dismissed threads",
		}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create %s's issue: status=%d body=%s", readers[index].login, response.Code, response.Body.String())
		}
		readers[index].issue = decodeBody[struct{ Key string }](t, response).Key
	}
	shape.issue = readers[0].issue
	raw := *shape
	raw.database = &store.Store{Pool: storetest.Traced(t, database.Pool, nil, map[string]string{
		store.StoreMarkerWriterSetting: "off",
	})}
	for _, reader := range readers {
		raw.issue = reader.issue
		dismissedScaleCommentPairs(t, &raw, dismissedScalePileLabel, reader.login, reader.pile, 0)
		var through time.Time
		if err := database.Pool.QueryRow(ctx, "select clock_timestamp()").Scan(&through); err != nil {
			t.Fatalf("read the dismissal's mark for %s: %v", reader.login, err)
		}
		response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/me/inbox/dismiss", map[string]string{
			"dismiss_through": through.UTC().Format(time.RFC3339Nano), "issue": reader.issue,
		}, reader.login)
		if response.Code != http.StatusOK {
			t.Fatalf("dismiss %s's pile: status=%d body=%s", reader.login, response.Code, response.Body.String())
		}
		if changed := decodeBody[inboxDismissResponse](t, response).Dismissed; changed != reader.pile {
			t.Fatalf("dismissed %d of %s's threads, want %d", changed, reader.login, reader.pile)
		}
	}
	raw.issue = shape.issue
	seedDismissedPageOthers(t, &raw)
	dismissedPageAnalyzed(t, shape)
	for _, reader := range readers {
		assertDismissedPageReader(t, shape, reader)
	}
	return shape, readers
}

// assertDismissedPageReader checks the projection and the current tuples written by the real
// dismissal, including their event coverage. A projection-only mark is not this seed.
func assertDismissedPageReader(t *testing.T, shape *dismissedScaleShape, reader dismissedPageReader) {
	t.Helper()
	ctx := context.Background()
	var threads int
	if err := shape.database.Pool.QueryRow(ctx, `
		select count(*) from user_threads
		where login = $1 and issue_key = $2 and kind = 'comment' and dismissed_at is not null
	`, reader.login, reader.issue).Scan(&threads); err != nil {
		t.Fatalf("count %s's dismissed rows: %v", reader.login, err)
	}
	if threads != reader.pile {
		t.Fatalf("%s has %d dismissed Reply rows, want %d", reader.login, threads, reader.pile)
	}
	for _, relation := range []string{graphstore.TupleDismissed, graphstore.TupleReadThrough} {
		var tuples, caused int
		if err := shape.database.Pool.QueryRow(ctx, `
			select count(*), count(*) filter (where source_event <> 0)
			from (
				select distinct on (t.to_id) t.asserted, t.source_event
				from graph_tuples t
				where t.from_kind = 'person' and t.from_id = $1 and t.kind = $2 and t.to_kind = 'comment'
				order by t.to_id, t.seq desc
			) newest where newest.asserted
		`, reader.login, relation).Scan(&tuples, &caused); err != nil {
			t.Fatalf("count %s's %s tuples: %v", reader.login, relation, err)
		}
		if tuples != reader.pile || caused != reader.pile {
			t.Fatalf("%s has %d current %s tuples to comments, %d caused by events, want %d of each",
				reader.login, tuples, relation, caused, reader.pile)
		}
	}
}

// explainDismissedPageRequest captures the tree-enabled handler request and explains exactly the
// SQL and arguments it sent. The trace supplies its shape and horizon, rather than rebuilding
// either from the fixture.
func explainDismissedPageRequest(t *testing.T, shape *dismissedScaleShape, reader dismissedPageReader, query url.Values) dismissedPagePlan {
	t.Helper()
	ctx := context.WithValue(context.Background(), dismissedScaleTraced{}, true)
	request := newDispatchRequest(t, http.MethodGet, "/api/v1/me/inbox?"+query.Encode(), nil, reader.login).WithContext(ctx)
	request.Header.Set("Dispatch-Trees", "1")
	shape.trace.take()
	response := httptest.NewRecorder()
	shape.handler.ServeHTTP(response, request)
	answer := decodeMeInbox(t, response)
	var captured dismissedScaleSent
	matches := 0
	for _, sent := range shape.trace.take() {
		if strings.Contains(sent.sql, "person_nodes(kind, id)") {
			if sent.err != nil {
				t.Fatalf("read %s's page: %v", reader.login, sent.err)
			}
			captured = sent
			matches++
		}
	}
	if matches != 1 {
		t.Fatalf("%s's first Dismissed page sent %d Inbox statements, want exactly one captured statement", reader.login, matches)
	}
	want := dismissedScaleStrings(t, shape, `
		select 'comment:' || thread_id::text from user_threads
		where login = $1 and issue_key = $2 and kind = 'comment' and dismissed_at is not null
		order by dismissed_at desc, thread_id desc limit 200
	`, reader.login, reader.issue)
	if nodes := meInboxNodes(answer); !slices.Equal(nodes, want) || len(nodes) != dismissedScalePage ||
		answer.Total != dismissedScalePage || answer.Limit != dismissedScalePage || answer.NextCursor == "" {
		t.Fatalf("%s's ?%s answers %v, total %d, limit %d and cursor %q, want the newest %d roots %v and a cursor",
			reader.login, query.Encode(), nodes, answer.Total, answer.Limit, answer.NextCursor, dismissedScalePage, want)
	}
	if kind := query.Get("kind"); kind != "" {
		for _, entry := range answer.Entries {
			if kinds := meInboxKinds(entry); !slices.Equal(kinds, []string{kind + "/" + meInboxOutbound}) {
				t.Fatalf("%s's ?%s answers %s:%s with relations %v, want its %s/%s alone",
					reader.login, query.Encode(), entry.Node.Kind, entry.Node.ID, kinds, kind, meInboxOutbound)
			}
		}
	}
	explained := dismissedPagePlan{pile: fmt.Sprintf("%s's %d dismissed", reader.login, reader.pile), byNode: map[string]float64{}}
	for _, entry := range answer.Entries {
		if entry.Thread != nil {
			explained.threads++
		}
		if entry.Agent != nil {
			explained.agents++
		}
	}
	logDismissedPageInputs(t, shape, reader.login)
	connection, err := shape.database.Pool.Acquire(context.Background())
	if err != nil {
		t.Fatalf("acquire a connection for %s: %v", explained.pile, err)
	}
	defer connection.Release()
	explained.plan, explained.text = explainDismissedScaleGeneric(t, connection.Conn(), explained.pile,
		captured.sql, captured.args, meInboxSettings...)
	countDismissedPageScans(t, &explained)
	return explained
}

// logDismissedPageInputs records column statistics and physical relation sizes independently:
// a clone can carry column statistics even when its last-analysis timestamps are null.
func logDismissedPageInputs(t *testing.T, shape *dismissedScaleShape, login string) {
	t.Helper()
	var inputs string
	if err := shape.database.Pool.QueryRow(context.Background(), `
		select jsonb_build_object(
			'column_statistics', (
				select coalesce(jsonb_agg(to_jsonb(s) order by tablename, attname), '[]'::jsonb)
				from (
					select tablename, attname, null_frac, n_distinct, most_common_vals::text,
					       most_common_freqs, histogram_bounds::text, correlation
					from pg_stats where schemaname = 'public' and (
						tablename = 'user_threads' or (tablename = 'graph_tuples' and
						attname in ('from_kind', 'from_id', 'kind', 'to_kind', 'to_id', 'seq', 'source_event', 'at')))
				) s
			),
			'relation_sizes', (
				select jsonb_agg(jsonb_build_object(
					'relation', c.relname, 'reltuples', c.reltuples, 'relpages', c.relpages,
					'bytes', pg_relation_size(c.oid)
				) order by c.relname)
				from pg_class c where c.oid in (
					'graph_tuples'::regclass, 'graph_tuples_current'::regclass,
					'graph_tuples_as_of_out'::regclass, 'graph_tuples_as_of_in'::regclass)
			),
			'person_tuples', (
				select coalesce(jsonb_agg(to_jsonb(g) order by from_kind, kind, to_kind), '[]'::jsonb)
				from (
					select from_kind, kind, to_kind, count(*) as tuples, count(distinct from_id) as sources,
					       count(*) filter (where source_event = 0) as no_event
					from graph_tuples where from_kind = 'person' or to_kind = 'person'
					group by from_kind, kind, to_kind
				) g
			)
		)::text
	`).Scan(&inputs); err != nil {
		t.Fatalf("read the planner inputs before explaining %s's page on %s: %v", login, shape.name, err)
	}
	t.Logf("before explaining %s's first page on %s, the planner inputs:\n%s", login, shape.name, inputs)
}

// seedDismissedPageOthers writes two dismissed Reply threads for each of 300 other people in
// bulk, through the same comment triggers as dismissedScaleCommentPairs. Their dismissal and
// read-through marks are stated through the store writer before the caller analyzes the database.
func seedDismissedPageOthers(t *testing.T, shape *dismissedScaleShape) {
	t.Helper()
	ctx := context.Background()
	tag, err := shape.database.Pool.Exec(ctx, `
		with roots as (
			insert into comments (issue_key, author, body, created_at)
			select $1, jsonb_build_object('kind', 'user', 'id', 'dismissed-page-' || lpad(p::text, 3, '0')),
			       'Other dismissed thread ' || p || ' root ' || g,
			       now() - (($4::int + 2 * g + 1) || ' minutes')::interval
			from generate_series(1, $2::int) p cross join generate_series(1, $3::int) g
			returning id, body, created_at
		)
		insert into comments (issue_key, author, body, reply_to, created_at)
		select $1, jsonb_build_object('kind', 'session', 'id', $5::text),
		       replace(roots.body, ' root ', ' reply '), roots.id, roots.created_at + interval '1 minute'
		from roots
	`, shape.issue, dismissedPageOtherPeople, dismissedPageOtherThreads, dismissedScalePileAge, dismissedScaleSession)
	if err != nil {
		t.Fatalf("seed the other people's threads on %s: %v", shape.name, err)
	}
	if want := int64(dismissedPageOtherPeople * dismissedPageOtherThreads); tag.RowsAffected() != want {
		t.Fatalf("seeded %d replies to the other people's threads on %s, want %d", tag.RowsAffected(), shape.name, want)
	}
	tag, err = shape.database.Pool.Exec(ctx, `
		update user_threads
		set dismissed_at = now(), read_through = greatest(read_through, replied_at)
		where issue_key = $1 and login like 'dismissed-page-%'
	`, shape.issue)
	if err != nil {
		t.Fatalf("dismiss the other people's threads on %s: %v", shape.name, err)
	}
	if want := int64(dismissedPageOtherPeople * dismissedPageOtherThreads); tag.RowsAffected() != want {
		t.Fatalf("dismissed %d of the other people's threads on %s, want %d", tag.RowsAffected(), shape.name, want)
	}
	rows, err := shape.database.Pool.Query(ctx, `
		select login, kind, thread_id::text, read_through, dismissed_at
		from user_threads where issue_key = $1 and login like 'dismissed-page-%'
	`, shape.issue)
	if err != nil {
		t.Fatalf("read the other people's marks on %s: %v", shape.name, err)
	}
	defer rows.Close()
	marks := make([]graphstore.Tuple, 0, 2*dismissedPageOtherPeople*dismissedPageOtherThreads)
	for rows.Next() {
		var login, kind, id string
		var readThrough, dismissedAt time.Time
		if err := rows.Scan(&login, &kind, &id, &readThrough, &dismissedAt); err != nil {
			t.Fatalf("read one of the other people's marks on %s: %v", shape.name, err)
		}
		actor := model.Actor{Kind: "user", ID: login}
		marks = append(marks,
			personMark(actor, graphstore.TupleDismissed, kind, id, dismissedAt, true, graphstore.NoEvent),
			personMark(actor, graphstore.TupleReadThrough, kind, id, readThrough, true, graphstore.NoEvent))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the other people's marks on %s: %v", shape.name, err)
	}
	writeInTx(t, shape.database, func(tx pgx.Tx) error {
		return graphstore.FromPerson(ctx, tx, time.Now().UTC(), marks)
	})
}

// logDismissedPageProbe identifies the page's person-side relation probe by its unnest's kind
// argument, which the kind skip and the inbound probes do not use. Removed rows are per loop,
// as EXPLAIN reports them, so reading the whole pile for each row is visible even on a passing run.
func logDismissedPageProbe(t *testing.T, plan dismissedPagePlan) []explaintest.Node {
	t.Helper()
	var probes []explaintest.Node
	for _, node := range explaintest.Nodes(t, plan.plan) {
		if node.Relation != "graph_tuples" || !strings.Contains(node.IndexCond+" "+node.Filter, "kk.kind") {
			continue
		}
		probes = append(probes, node)
		t.Logf("the first page with %s: the person-side relation probe uses %s; %.0f rows removed by filter and %.0f by index recheck per loop over %.0f loops; index condition: %s; filter: %s",
			plan.pile, node, node.RowsRemovedByFilter, node.RowsRemovedByIndexRecheck, node.Loops, node.IndexCond, node.Filter)
	}
	if len(probes) == 0 {
		t.Logf("the first page with %s: no scan of the person-side relation probe is visible; the generic plan:\n%s", plan.pile, plan.text)
	}
	return probes
}

// dismissedPagePlan is one statement's analysed generic plan on one pile: the plan and its text, the
// rows its scan nodes read, those nodes each with its rows (scans) and the rows the nodes of each
// name read together (byNode), and the Reply and Agent rows the handler answers the same request
// with. Scan rows include those removed by a filter or an index recheck. A bitmap heap scan stands
// for the bitmap index scans under it, as walkScaleScan has it: those rows are counted once, and a
// planner that reads the same rows through a bitmap rather than one index scan reads no more.
type dismissedPagePlan struct {
	pile            string
	plan            json.RawMessage
	text            string
	rows            float64
	scans           string
	byNode          map[string]float64
	threads, agents int
}

// explainDismissedPage answers the request query on shape twice: through the handler, for the rows
// of each kind its page holds, and as the read runs its statement - built by meInboxStatement as
// listMeInbox builds it for this server (no display trees, no stored roster), prepared, and its
// execute explained with ANALYZE under meInboxSettings and so its generic plan
// (explainDismissedScaleGeneric).
func explainDismissedPage(t *testing.T, shape *dismissedScaleShape, name string, query url.Values) dismissedPagePlan {
	t.Helper()
	ctx := context.Background()
	explained := dismissedPagePlan{pile: shape.name, byNode: map[string]float64{}}
	for _, entry := range readMeInboxAs(t, shape.handler, dismissedScaleLogin, query).Entries {
		switch {
		case entry.Thread != nil:
			explained.threads++
		case entry.Agent != nil:
			explained.agents++
		}
	}
	request, err := parseMeInboxRequest(httptest.NewRequest(http.MethodGet, "/api/v1/me/inbox?"+query.Encode(), nil))
	if err != nil {
		t.Fatalf("read the request of %s: %v", name, err)
	}
	var horizon int64
	if err := shape.database.Pool.QueryRow(ctx, `select coalesce(max(id), 0) from events`).Scan(&horizon); err != nil {
		t.Fatalf("read the event log's horizon: %v", err)
	}
	statement, args, err := meInboxStatement(model.Actor{Kind: "user", ID: dismissedScaleLogin}, horizon, request, false, false, nil)
	if err != nil {
		t.Fatalf("build %s: %v", name, err)
	}
	connection, err := shape.database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection for %s: %v", name, err)
	}
	defer connection.Release()
	explained.plan, explained.text = explainDismissedScaleGeneric(t, connection.Conn(), name+" with "+shape.name,
		statement, args, meInboxSettings...)
	countDismissedPageScans(t, &explained)
	return explained
}

// countDismissedPageScans counts the same scan work for rebuilt and captured Inbox statements,
// including rows removed by a filter or recheck and counting a bitmap's heap rows only once.
func countDismissedPageScans(t *testing.T, explained *dismissedPagePlan) {
	t.Helper()
	type scanned struct {
		node        string
		rows, loops float64
	}
	var read []scanned
	for _, node := range explaintest.Nodes(t, explained.plan) {
		if strings.HasSuffix(node.Type, " Scan") && node.Type != "Bitmap Index Scan" {
			rows := (node.Rows + node.RowsRemovedByFilter + node.RowsRemovedByIndexRecheck) * node.Loops
			explained.rows += rows
			if rows > 0 {
				described := node.String()
				if node.Alias != "" {
					described += " as " + node.Alias
				}
				read = append(read, scanned{described, rows, node.Loops})
				explained.byNode[described] += rows
			}
		}
	}
	explained.rows = math.Round(explained.rows)
	// The scan nodes that read a row, most rows first, one a line.
	slices.SortStableFunc(read, func(a, b scanned) int { return cmp.Compare(b.rows, a.rows) })
	lines := make([]string, 0, len(read))
	for _, scan := range read {
		lines = append(lines, fmt.Sprintf("  %.0f rows over %.0f loops: %s", scan.rows, scan.loops, scan.node))
	}
	explained.scans = strings.Join(lines, "\n")
}

// dismissedPageDifference names each scan node whose rows differ between the two piles' plans, with
// the rows the nodes of that name read in each, one a line.
func dismissedPageDifference(fewer, more dismissedPagePlan) string {
	names := slices.Sorted(maps.Keys(fewer.byNode))
	for name := range more.byNode {
		if _, held := fewer.byNode[name]; !held {
			names = append(names, name)
		}
	}
	lines := []string{}
	for _, name := range names {
		if fewer.byNode[name] != more.byNode[name] {
			lines = append(lines, fmt.Sprintf("  %s: %.0f with %s, %.0f with %s", name, fewer.byNode[name], fewer.pile, more.byNode[name], more.pile))
		}
	}
	return strings.Join(lines, "\n")
}

// TestTheDismissedStateWithNoLimitAnswersOnePage holds GET /api/v1/me/inbox?state=dismissed with no
// limit to the page GET /api/v1/me/replies?state=dismissed answered, myRepliesDismissedPage entries,
// and not to the whole pile: on a pile of dismissedPageFewer dismissed threads the read answers the
// newest 200 with limit 200 and a next_cursor, and the read from that cursor answers the other 50
// and no next_cursor, so every dismissed thread is reached a page at a time and none twice.
func TestTheDismissedStateWithNoLimitAnswersOnePage(t *testing.T) {
	t.Parallel()
	shape := seedDismissedPagePile(t, dismissedPageFewer, dismissedPageAnalyzed)
	first := readMeInboxAs(t, shape.handler, dismissedScaleLogin, url.Values{"state": {myRepliesStateDismissed}})
	if len(first.Entries) != myRepliesDismissedPage || first.Limit != myRepliesDismissedPage || first.NextCursor == "" {
		t.Fatalf("state=dismissed with no limit over %d dismissed threads answers %d entries, limit %d and next_cursor %q; want one page of %d, limit %d and a next_cursor",
			dismissedPageFewer, len(first.Entries), first.Limit, first.NextCursor, myRepliesDismissedPage, myRepliesDismissedPage)
	}
	next := readMeInboxAs(t, shape.handler, dismissedScaleLogin, url.Values{
		"state": {myRepliesStateDismissed}, "cursor": {first.NextCursor},
	})
	if want := dismissedPageFewer - myRepliesDismissedPage; len(next.Entries) != want || next.NextCursor != "" {
		t.Fatalf("the page after the first page's next_cursor answers %d entries and next_cursor %q, want the other %d and none",
			len(next.Entries), next.NextCursor, want)
	}
	reached := map[string]bool{}
	for _, entry := range slices.Concat(first.Entries, next.Entries) {
		node := entry.Node.Kind + ":" + entry.Node.ID
		if reached[node] {
			t.Errorf("%s is answered on both pages", node)
		}
		reached[node] = true
	}
	if len(reached) != dismissedPageFewer {
		t.Errorf("the two pages reach %d dismissed threads, want all %d", len(reached), dismissedPageFewer)
	}
}

// TestTheDismissedStateRefusesAnOffsetItsPageCannotCountTo holds GET /api/v1/me/inbox under
// state=dismissed to the bound its statement needs: the page is read to offset + limit + 1, a
// bigint sum, so an offset that takes it past the largest integer is 400 INVALID_QUERY and not the
// 500 Postgres' bigint out of range made of it, and an offset at the bound answers an empty page.
// The other states take no such sum, so the largest offset answers them an empty page too.
func TestTheDismissedStateRefusesAnOffsetItsPageCannotCountTo(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	dismissed := func(limit string, offset int) url.Values {
		query := url.Values{"state": {myRepliesStateDismissed}, "offset": {fmt.Sprint(offset)}}
		if limit != "" {
			query.Set("limit", limit)
		}
		return query
	}
	for _, query := range []url.Values{
		// The largest offset, under a page of one.
		dismissed("1", math.MaxInt),
		// One past the bound of a page of one.
		dismissed("1", math.MaxInt-1),
		// One past the bound of the page of 200 an absent limit reads.
		dismissed("", math.MaxInt-myRepliesDismissedPage),
	} {
		response := meInboxRequestAs(t, handler, context.Background(), "alice", query)
		var refusal struct{ Code, Error string }
		if response.Code != http.StatusBadRequest || json.Unmarshal(response.Body.Bytes(), &refusal) != nil ||
			refusal.Code != "INVALID_QUERY" || !strings.HasPrefix(refusal.Error, "offset must be at most ") {
			t.Errorf("?%s answers %d %s, want 400 INVALID_QUERY naming the bound of offset", query.Encode(), response.Code, response.Body.String())
		}
	}
	for _, query := range []url.Values{
		dismissed("1", math.MaxInt-2),
		dismissed("", math.MaxInt-myRepliesDismissedPage-1),
		{"state": {myRepliesStateInbox}, "limit": {"1"}, "offset": {fmt.Sprint(math.MaxInt)}},
		{"limit": {"1"}, "offset": {fmt.Sprint(math.MaxInt)}},
	} {
		if answer := readMeInboxAs(t, handler, "alice", query); len(answer.Entries) != 0 || answer.NextCursor != "" {
			t.Errorf("?%s answers %d entries and next_cursor %q, want an empty page", query.Encode(), len(answer.Entries), answer.NextCursor)
		}
	}
}
