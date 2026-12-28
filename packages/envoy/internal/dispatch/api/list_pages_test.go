package api

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/listseed"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

type seededTemplate struct {
	key              string
	sizes            func() listseed.Sizes
	corpus           listseed.Corpus
	seeded, vacuumed time.Duration
	vacuums          int
}

var (
	listPagesTemplate = &seededTemplate{key: "the list pages' corpus (listseed.TestSizes)", sizes: listseed.TestSizes}
	rosterTemplate    = &seededTemplate{key: "the agents rows' roster corpus (rosterSizes)", sizes: rosterSizes}
)

var listPagesTests = []string{
	"TestEveryV2AgentsPageAnswersTheNextSessionsWithNoneRepeatedOrLost",
	"TestEveryV2ListPageWalkAnswersTheWholeListOnce",
	"TestOwnedPodSessionsReadsTheListenerProjectsOnceAcrossThreeHundredBindings",
	"TestTheRowsReadMeasureCountsRowsAFilterDiscarded",
	"TestTheV2AgentMarksReadTheSameRowsForTenThreadsAndTenThousand",
	"TestTheV2AgentsPageAnswersEachReaderTheLiveOpenAskCount",
	"TestTheV2AgentsPageReadsAtMostTwoHundredSessionRowsThroughAnIndex",
	"TestTheV2AgentsPageReadsNoMoreRowsDeepInTheRosterAfterHeartbeats",
	"TestTheV2CommentPageReadsItsRowsThroughItsListsIndex",
	"TestTheV2FilteredAgentsPagesReadOnlyTheirPageAfterAFullRosterStore",
	"TestTheV2MarksPageReadsAtMostItsPageOfRows",
}

const mostVacuums = 10

const listPagesTemplateBeforeTests = "DISPATCH_TEST_LIST_PAGES_TEMPLATE_BEFORE_TESTS"

func listPagesFrom(beforeTests string) []storetest.From {
	if beforeTests == "" {
		return nil
	}
	return []storetest.From{{Key: listPagesTemplate.key, Migrate: listPagesTemplate.build}}
}

func rosterSizes() listseed.Sizes {
	few := listseed.Person{Threads: 4, ThreadSessions: 2, IssueMarks: 2, DocumentMarks: 2, ThreadMarks: 2, MessageMarks: 1, AskMarks: 2}
	return listseed.Sizes{
		Sessions: 300, SessionEvents: 100, Asks: 20, IssueComments: 50, IssueEvents: 50, DocumentComments: 50,
		People: []listseed.Person{few, few, few},
	}
}

func (s *seededTemplate) open(t *testing.T) (*store.Store, listseed.Corpus) {
	t.Helper()
	if name, _, _ := strings.Cut(t.Name(), "/"); s == listPagesTemplate && !slices.Contains(listPagesTests, name) {
		t.Fatalf("%s opens %s, which TestMain makes before the access cases: add %s to listPagesTests and a membership file under api/test_membership/access_cases/", name, s.key, name)
	}
	var database *store.Store
	if s == listPagesTemplate {
		database = storetest.OpenFrom(t, s.key, s.build)
	} else {
		database = storetest.OpenFilled(t, storetest.Filled{Key: s.key, Fill: s.fill})
	}
	t.Logf("%s: listseed.Seed took %v and its %d vacuums (analyze) %v in the template this database is a clone of",
		s.key, s.seeded.Round(time.Millisecond), s.vacuums, s.vacuumed.Round(time.Millisecond))
	return database, s.corpus
}

func (s *seededTemplate) build(databaseURL string) error {
	ctx := context.Background()
	database, err := store.Open(ctx, databaseURL)
	if err != nil {
		return fmt.Errorf("open the template: %w", err)
	}
	defer database.Pool.Close()
	if err := database.Migrate(ctx); err != nil {
		return fmt.Errorf("migrate the template: %w", err)
	}
	return s.fill(ctx, database)
}

func (s *seededTemplate) fill(ctx context.Context, database *store.Store) error {
	began := time.Now()
	corpus, err := listseed.Seed(ctx, database.Pool, s.sizes())
	if err != nil {
		return err
	}
	s.seeded = time.Since(began)
	began = time.Now()
	if s.vacuums, err = vacuumUntilAllVisible(ctx, database.Pool); err != nil {
		return fmt.Errorf("vacuum the template: %w", err)
	}
	s.vacuumed = time.Since(began)
	s.corpus = corpus
	return nil
}

func vacuumUntilAllVisible(ctx context.Context, pool *store.Pool, tables ...string) (int, error) {
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		for _, statement := range []string{`set local synchronous_commit = on`, `create temporary table log_flush () on commit drop`} {
			if _, err := tx.Exec(ctx, statement); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return 0, fmt.Errorf("flush the log: %w", err)
	}
	for vacuums := 1; ; vacuums++ {
		if err := testdb.ExecSetupMaintenance(ctx, pool, `vacuum (analyze, index_cleanup on)`); err != nil {
			return vacuums, err
		}
		var unmarked string
		if err := pool.QueryRow(ctx, `
			select coalesce(string_agg(relname || ' ' || relallvisible || '/' || relpages, ', ' order by relname), '')
			from pg_class
			where relnamespace = 'public'::regnamespace and relkind = 'r' and relallvisible < relpages
			  and (cardinality($1::text[]) = 0 or relname = any($1))`, append([]string{}, tables...)).Scan(&unmarked); err != nil {
			return vacuums, fmt.Errorf("read the pages that are not all-visible: %w", err)
		}
		if unmarked == "" {
			return vacuums, nil
		}
		if vacuums == mostVacuums {
			return vacuums, fmt.Errorf("after %d vacuums tables still hold pages that are not all-visible: %s", vacuums, unmarked)
		}
	}
}

func newRecordedRig(t *testing.T, database *store.Store, options testServerOptions, roster []envoy.Session) recordedRig {
	t.Helper()
	sent := &storetest.SentStatements{}
	options.store = storetest.SentStore(t, database, sent)
	if roster != nil {
		options.envoyURL, _ = sessionsListener(t, listenerAnswer(t, roster))
	}
	handler, _, _, served := newRegisteredTestServer(t, options)
	if served.bootMark != nil {
		testwait.Receive(t, "the recorded server's boot mark", served.bootMark)
	}
	return recordedRig{handler: handler, database: database, sent: sent}
}

func listenerAnswer(t *testing.T, roster []envoy.Session) string {
	t.Helper()
	encoded, err := json.Marshal(roster)
	if err != nil {
		t.Fatalf("encode the listener's answer: %v", err)
	}
	return string(encoded)
}

func rosterOrder(roster []envoy.Session) []string {
	sorted := slices.Clone(roster)
	slices.SortStableFunc(sorted, func(left, right envoy.Session) int {
		return cmp.Or(cmp.Compare(right.LastSeen, left.LastSeen), strings.Compare(left.SessionID, right.SessionID))
	})
	ids := make([]string, len(sorted))
	for index, session := range sorted {
		ids[index] = session.SessionID
	}
	return ids
}

type agentsPage struct {
	Items  []json.RawMessage `json:"items"`
	Total  int               `json:"total"`
	Limit  int               `json:"limit"`
	Offset int               `json:"offset"`
}

type agentRow struct {
	SessionID    string  `json:"session_id"`
	LastSeen     int64   `json:"last_seen"`
	OpenAsks     int     `json:"open_asks"`
	LastActivity *string `json:"last_activity"`
}

func (row agentRow) position() string { return rosterRow{row.LastSeen, row.SessionID}.position() }

type rosterRow struct {
	lastSeen  int64
	sessionID string
}

func (row rosterRow) position() string {
	return time.UnixMilli(row.lastSeen).UTC().Format("2006-01-02T15:04:05.000Z07:00") + "," + row.sessionID
}

func agentRosterRows(t *testing.T, database *store.Store) []rosterRow {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(),
		`select last_seen, session_id from agent_roster order by last_seen desc, session_id collate "C"`)
	if err != nil {
		t.Fatalf("read agent_roster: %v", err)
	}
	stored, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (rosterRow, error) {
		var held rosterRow
		err := row.Scan(&held.lastSeen, &held.sessionID)
		return held, err
	})
	if err != nil {
		t.Fatalf("read agent_roster: %v", err)
	}
	return stored
}

func walkAgentsByAfter(t *testing.T, handler http.Handler, limit, total int) ([]json.RawMessage, int) {
	t.Helper()
	var walked []json.RawMessage
	target := fmt.Sprintf("/api/v2/agents?limit=%d", limit)
	for pages := 1; ; pages++ {
		response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s: status %d: %s", target, response.Code, response.Body.String())
		}
		page := decodeBody[agentsPage](t, response)
		if page.Total != total || page.Offset != 0 {
			t.Fatalf("GET %s says the total is %d at offset %d, want the roster's %d at offset 0", target, page.Total, page.Offset, total)
		}
		walked = append(walked, page.Items...)
		if len(page.Items) < limit {
			return walked, pages
		}
		if pages > total/limit {
			t.Fatalf("GET %s answered a full page %d, past the %d sessions of the roster", target, pages, total)
		}
		last := agentRowsOf(t, page.Items[len(page.Items)-1:])[0]
		target = fmt.Sprintf("/api/v2/agents?limit=%d&after=%s", limit, url.QueryEscape(last.position()))
	}
}

func walkAgentsByBefore(t *testing.T, handler http.Handler, limit, total int, start string) ([]json.RawMessage, int) {
	t.Helper()
	var read [][]json.RawMessage
	before := start
	for pages := 1; ; pages++ {
		target := fmt.Sprintf("/api/v2/agents?limit=%d&before=%s", limit, url.QueryEscape(before))
		response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s: status %d: %s", target, response.Code, response.Body.String())
		}
		page := decodeBody[agentsPage](t, response)
		if page.Total != total || page.Offset != 0 {
			t.Fatalf("GET %s says the total is %d at offset %d, want the roster's %d at offset 0", target, page.Total, page.Offset, total)
		}
		read = append(read, page.Items)
		if len(page.Items) < limit {
			var walked []json.RawMessage
			for _, items := range slices.Backward(read) {
				walked = append(walked, items...)
			}
			return walked, pages
		}
		if pages > total/limit {
			t.Fatalf("GET %s answered a full page %d, past the %d sessions of the roster", target, pages, total)
		}
		before = agentRowsOf(t, page.Items[:1])[0].position()
	}
}

func requireWalkedList(t *testing.T, what string, walked, list []json.RawMessage) {
	t.Helper()
	if len(walked) != len(list) {
		t.Fatalf("%s answered %d sessions, want the %d of GET /api/v1/agents", what, len(walked), len(list))
	}
	for index := range list {
		if string(walked[index]) != string(list[index]) {
			t.Fatalf("%s: row %d is %s, want GET /api/v1/agents's %s", what, index, walked[index], list[index])
		}
	}
}

func agentRowsOf(t *testing.T, items []json.RawMessage) []agentRow {
	t.Helper()
	rows := make([]agentRow, len(items))
	for index, item := range items {
		if err := json.Unmarshal(item, &rows[index]); err != nil {
			t.Fatalf("decode agents row %d: %v", index, err)
		}
	}
	return rows
}

func sessionIDsOf(rows []agentRow) []string {
	ids := make([]string, len(rows))
	for index, row := range rows {
		ids[index] = row.SessionID
	}
	return ids
}

func tableExists(t testing.TB, database *store.Store, name string) bool {
	t.Helper()
	var exists bool
	if err := database.Pool.QueryRow(context.Background(), `select to_regclass($1) is not null`, "public."+name).Scan(&exists); err != nil {
		t.Fatalf("ask whether %s exists: %v", name, err)
	}
	return exists
}

func indexDefinition(t testing.TB, database *store.Store, name string) (string, bool) {
	t.Helper()
	var definition string
	var primary bool
	err := database.Pool.QueryRow(context.Background(), `
		select pg_get_indexdef(c.oid), i.indisprimary
		from pg_class c join pg_index i on i.indexrelid = c.oid
		where c.relname = $1 and c.relnamespace = 'public'::regnamespace
	`, name).Scan(&definition, &primary)
	if err != nil {
		return "", false
	}
	return definition, primary
}

func indexKey(definition string) string {
	using := strings.Index(definition, " USING ")
	if using < 0 {
		return ""
	}
	open := strings.IndexByte(definition[using:], '(')
	if open < 0 {
		return ""
	}
	open += using
	depth := 0
	for at := open; at < len(definition); at++ {
		switch definition[at] {
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return normalizedKey(definition[open+1 : at])
			}
		}
	}
	return ""
}

func normalizedKey(key string) string {
	key = strings.ToLower(strings.Join(strings.Fields(key), ""))
	key = strings.ReplaceAll(key, "::text", "")
	return strings.NewReplacer("(", "", ")", "").Replace(key)
}

func readsThroughIndex(t testing.TB, database *store.Store, indexes map[string]bool, name, key string) bool {
	t.Helper()
	for index := range indexes {
		if index == name {
			return true
		}
		if definition, _ := indexDefinition(t, database, index); definition != "" && indexKey(definition) == normalizedKey(key) {
			return true
		}
	}
	return false
}

const (
	agentRosterTable      = "agent_roster"
	agentActivityTable    = "agent_activity"
	agentUnreadTable      = "user_agent_unread"
	agentRosterIndex      = "agent_roster_last_seen_session"
	agentRosterIndexKey   = `last_seen desc, session_id collate "C"`
	commentsTable         = "comments"
	issueCommentsIndex    = "comments_issue_created"
	issueCommentsKey      = "issue_key, created_at, id"
	documentCommentsIndex = "comments_artifact_created"
	documentCommentsKey   = "artifact_id, created_at, id"
)

func requireAgentsPageRead(t *testing.T, database *store.Store, reads requestReads, what string, limit int) {
	t.Helper()
	if !tableExists(t, database, agentRosterTable) {
		t.Errorf("%s read no page of agent_roster: the database has no table agent_roster, so the page was cut from the whole roster after reading every session's asks and events (%s)",
			what, heapFigures(reads, "asks", "events"))
		return
	}
	for _, plan := range reads.plans() {
		roster := plan.reads[agentRosterTable]
		switch {
		case roster == nil:
			t.Errorf("%s read no row of agent_roster on its %s", what, plan.name)
		case roster.seqScan:
			t.Errorf("%s read agent_roster whole on its %s", what, plan.name)
		case !readsThroughIndex(t, database, roster.indexes, agentRosterIndex, agentRosterIndexKey):
			t.Errorf("%s read agent_roster through no index (%s) on its %s, only %v", what, agentRosterIndexKey, plan.name, slices.Sorted(maps.Keys(roster.indexes)))
		}
		activity := plan.reads[agentActivityTable]
		if activity == nil {
			t.Errorf("%s read no row of agent_activity on its %s", what, plan.name)
		} else {
			for index := range activity.indexes {
				if _, primary := indexDefinition(t, database, index); !primary {
					t.Errorf("%s read agent_activity through %s, not its primary key, on its %s", what, index, plan.name)
				}
			}
			if activity.seqScan {
				t.Errorf("%s read agent_activity whole on its %s", what, plan.name)
			}
		}
		for _, relation := range []string{"asks", "events"} {
			if read := plan.reads[relation]; read != nil {
				t.Errorf("%s read %d heap rows of %s on its %s, which the page reads none of", what, plan.reads.heap(relation), relation, plan.name)
			}
		}
	}
	requireHeapAtMost(t, reads, what, agentRosterTable, limit)
	requireHeapAtMost(t, reads, what, agentActivityTable, limit)
	for _, statement := range reads.statements {
		if statement.custom[agentRosterTable] != nil && statement.answered > float64(limit) {
			t.Errorf("%s: a statement that read agent_roster answered %v rows, more than its page of %d, for Go to cut: %s", what, statement.answered, limit, oneLine(statement.sql))
		}
	}
}

// TestTheV2AgentsPageReadsAtMostTwoHundredSessionRowsThroughAnIndex: each page of GET
// /api/v2/agents over 22,890 sessions, the first and those read from a position in the middle of
// the roster and at its end, is one SQL statement's: at most its page of agent_roster rows through
// the index in the list's order and of agent_activity rows by its primary key, no row of asks or
// events, and no page cut in Go from a longer list (R1).
func TestTheV2AgentsPageReadsAtMostTwoHundredSessionRowsThroughAnIndex(t *testing.T) {
	t.Parallel()
	database, corpus := listPagesTemplate.open(t)
	rig := newRecordedRig(t, database, testServerOptions{}, corpus.Sessions)
	order := rosterOrder(corpus.Sessions)
	stored := agentRosterRows(t, database)
	for _, row := range []struct {
		limit, from int
	}{
		{200, 0},
		{200, 11400},
		{200, 22800},
		{50, 0},
	} {
		query := fmt.Sprintf("limit=%d", row.limit)
		if row.from > 0 {
			query += "&after=" + url.QueryEscape(stored[row.from-1].position())
		}
		what := "GET /api/v2/agents?" + query
		response, reads := rig.read(t, "/api/v2/agents?"+query, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("%s: status %d: %s", what, response.Code, response.Body.String())
		}
		page := decodeBody[agentsPage](t, response)
		want := order[row.from:min(row.from+row.limit, len(order))]
		if got := sessionIDsOf(agentRowsOf(t, page.Items)); page.Total != len(order) || !slices.Equal(got, want) {
			t.Fatalf("%s answered %d sessions of a total %d, want the %d from %d of %d in the list's order", what, len(got), page.Total, len(want), row.from, len(order))
		}
		reads.log(t, what)
		requireAgentsPageRead(t, database, reads, what, row.limit)
	}
}

type rosterShape struct {
	name    string
	reshape func(t *testing.T, sessions []envoy.Session) []envoy.Session
}

var agentsRosterShapes = []rosterShape{
	{name: "the seed's two sessions to each last_seen"},
	{name: "one last_seen for every session", reshape: oneLastSeen},
	{name: "groups of one last_seen of 1 to 9,000 sessions", reshape: lastSeenGroups},
}

func newestLastSeen(sessions []envoy.Session) int64 {
	return slices.MaxFunc(sessions, func(left, right envoy.Session) int { return cmp.Compare(left.LastSeen, right.LastSeen) }).LastSeen
}

func oneLastSeen(_ *testing.T, sessions []envoy.Session) []envoy.Session {
	shaped := slices.Clone(sessions)
	newest := newestLastSeen(sessions)
	for index := range shaped {
		shaped[index].LastSeen = newest
	}
	return shaped
}

var lastSeenGroupSizes = []int{1, 2, 150, 1, 3, 9000, 2, 40, 1, 4000, 5, 2, 700, 1, 8800, 3, 179}

func lastSeenGroups(t *testing.T, sessions []envoy.Session) []envoy.Session {
	t.Helper()
	total := 0
	for _, size := range lastSeenGroupSizes {
		total += size
	}
	if total != len(sessions) {
		t.Fatalf("the groups of one last_seen hold %d sessions, and the roster %d", total, len(sessions))
	}
	shaped := slices.Clone(sessions)
	newest := newestLastSeen(sessions)
	for index := range shaped {
		at, group := index*7919%len(shaped), 0
		for at >= lastSeenGroupSizes[group] {
			at -= lastSeenGroupSizes[group]
			group++
		}
		shaped[index].LastSeen = newest - int64(group)*1000
	}
	return shaped
}

func (shape rosterShape) open(t *testing.T) (*store.Store, []envoy.Session) {
	t.Helper()
	database, corpus := listPagesTemplate.open(t)
	if shape.reshape == nil {
		return database, corpus.Sessions
	}
	roster := shape.reshape(t, corpus.Sessions)
	storeRoster(t, database, roster, "the roster of "+shape.name)
	return database, roster
}

func storeRoster(t *testing.T, database *store.Store, roster []envoy.Session, what string) {
	t.Helper()
	encoded, err := json.Marshal(roster)
	if err != nil {
		t.Fatalf("encode %s: %v", what, err)
	}
	var stored bool
	if err := database.Pool.QueryRow(context.Background(), frozenStoreRoster, true, encoded, time.Now(), (10 * 365 * 24 * time.Hour).Seconds(),
		routeRosterSilenceTTL.Seconds(), "", "").Scan(&stored); err != nil || !stored {
		t.Fatalf("store %s: stored %v, %v", what, stored, err)
	}
}

// TestEveryV2AgentsPageAnswersTheNextSessionsWithNoneRepeatedOrLost: over each roster of
// agentsRosterShapes, the pages of 200 of GET /api/v2/agents, 115 of them, each read after the last
// row of the page before it, concatenated, are GET /api/v1/agents's list row for row in its order
// (the newest heartbeat first, then by session id); so are the pages read from the list's end, each
// before the first row of the page after it; each page says the total is the whole roster, and a
// limit of 201 is refused as the decoder refuses it.
func TestEveryV2AgentsPageAnswersTheNextSessionsWithNoneRepeatedOrLost(t *testing.T) {
	t.Parallel()
	for _, shape := range agentsRosterShapes {
		t.Run(shape.name, func(t *testing.T) {
			t.Parallel()
			database, roster := shape.open(t)
			listener, _ := sessionsListener(t, listenerAnswer(t, roster))
			handler, _, _ := newTestServer(t, testServerOptions{store: database, envoyURL: listener})
			whole := dispatchRequest(t, handler, http.MethodGet, "/api/v1/agents", nil, "alice")
			if whole.Code != http.StatusOK {
				t.Fatalf("GET /api/v1/agents: status %d: %s", whole.Code, whole.Body.String())
			}
			list := decodeBody[[]json.RawMessage](t, whole)
			if got, want := sessionIDsOf(agentRowsOf(t, list)), rosterOrder(roster); !slices.Equal(got, want) {
				t.Fatalf("GET /api/v1/agents answered %d sessions, want the roster's %d newest heartbeat first, then by id: %s", len(got), len(want), firstItemDifference(got, want))
			}
			walked, pages := walkAgentsByAfter(t, handler, maxListLimit, len(list))
			t.Logf("%d pages of %d walked by after answered %d sessions", pages, maxListLimit, len(walked))
			requireWalkedList(t, fmt.Sprintf("%d pages walked by after", pages), walked, list)
			oldest := agentRowsOf(t, list[len(list)-1:])[0]
			walked, pages = walkAgentsByBefore(t, handler, maxListLimit, len(list), rosterRow{oldest.LastSeen - 1000, ""}.position())
			t.Logf("%d pages of %d walked by before answered %d sessions", pages, maxListLimit, len(walked))
			requireWalkedList(t, fmt.Sprintf("%d pages walked by before", pages), walked, list)
			refused := dispatchRequest(t, handler, http.MethodGet, "/api/v2/agents?limit=201", nil, "alice")
			if refusal := decodeBody[refusalAnswer](t, refused); refused.Code != http.StatusBadRequest || refusal.Code != apicode.InvalidLimit.Name() {
				t.Fatalf("GET /api/v2/agents?limit=201 answered %d %s, want 400 %s as the decoder refuses it", refused.Code, refused.Body.String(), apicode.InvalidLimit.Name())
			}
		})
	}
}

func rosterIDs(rows []rosterRow) []string {
	ids := make([]string, len(rows))
	for index, row := range rows {
		ids[index] = row.sessionID
	}
	return ids
}

// TestTheV2AgentsPageReadsFromAPositionAndRefusesAnOffset: over a roster of 300 sessions, two to
// each second of last_seen, GET /api/v2/agents?after=<last_seen>,<session_id> answers the sessions
// that follow that position in the list's order (the newest heartbeat first, then by session id
// byte for byte), before= the nearest ones that precede it, in the list's order, and both the
// sessions between the two, none where the two are one position or name it in the wrong order; a
// position no session stands at reads from where one would stand there, so one past the roster's
// end answers an empty page, one above its newest heartbeat the first page, and one between the
// ids of two sessions of one last_seen the session on its side; and every page answers the
// roster's total at offset 0. An offset above 0 is refused 400 INVALID_OFFSET naming after,
// offset=0 answers the first page, and a position that is no RFC3339 time and session id joined by
// a comma is refused 400 POSITION_INVALID naming the parameter and last_seen,session_id.
func TestTheV2AgentsPageReadsFromAPositionAndRefusesAnOffset(t *testing.T) {
	t.Parallel()
	database, corpus := rosterTemplate.open(t)
	listener, _ := sessionsListener(t, listenerAnswer(t, corpus.Sessions))
	handler, _, _ := newTestServer(t, testServerOptions{store: database, envoyURL: listener})
	order := rosterOrder(corpus.Sessions)
	stored := agentRosterRows(t, database)
	if got := rosterIDs(stored); !slices.Equal(got, order) {
		t.Fatalf("agent_roster holds %d sessions, want the roster's %d in its order: %s", len(got), len(order), firstItemDifference(got, order))
	}
	tied := -1
	for index := 3; index+3 < len(stored) && tied < 0; index++ {
		if stored[index].lastSeen == stored[index+1].lastSeen {
			tied = index
		}
	}
	if tied < 0 {
		t.Fatalf("no two sessions of the roster share a last_seen, so no read here breaks a tie by session id")
	}
	last := len(stored) - 1
	above := rosterRow{stored[0].lastSeen + 1000, ""}.position()
	below := rosterRow{stored[last].lastSeen - 1000, order[0]}.position()
	zoned := time.UnixMilli(stored[99].lastSeen).In(time.FixedZone("", 5*60*60+30*60)).Format(time.RFC3339Nano) + "," + stored[99].sessionID
	inTie := rosterRow{stored[tied].lastSeen, stored[tied].sessionID + "!"}.position()
	tieStart := rosterRow{stored[tied].lastSeen, ""}.position()
	for _, read := range []struct {
		name  string
		query url.Values
		want  []string
	}{
		{"after a session", url.Values{"after": {stored[99].position()}, "limit": {"50"}}, order[100:150]},
		{"before a session", url.Values{"before": {stored[100].position()}, "limit": {"50"}}, order[50:100]},
		{"before a session nearer the first than the limit", url.Values{"before": {stored[30].position()}, "limit": {"50"}}, order[:30]},
		{"between two sessions", url.Values{"after": {stored[99].position()}, "before": {stored[130].position()}, "limit": {"50"}}, order[100:130]},
		{"between two sessions further apart than the limit", url.Values{"after": {stored[99].position()}, "before": {stored[200].position()}, "limit": {"50"}}, order[100:150]},
		{"after the first of two sessions of one last_seen", url.Values{"after": {stored[tied].position()}, "limit": {"1"}}, order[tied+1 : tied+2]},
		{"before the second of two sessions of one last_seen", url.Values{"before": {stored[tied+1].position()}, "limit": {"1"}}, order[tied : tied+1]},
		{"after a position between the ids of two sessions of one last_seen", url.Values{"after": {inTie}, "limit": {"1"}}, order[tied+1 : tied+2]},
		{"before a position between the ids of two sessions of one last_seen", url.Values{"before": {inTie}, "limit": {"1"}}, order[tied : tied+1]},
		{"between the two sessions of one last_seen", url.Values{"after": {stored[tied].position()}, "before": {stored[tied+1].position()}}, []string{}},
		{"between the start of one last_seen and the second of its two sessions", url.Values{"after": {tieStart}, "before": {stored[tied+1].position()}}, order[tied : tied+1]},
		{"between the first of two sessions of one last_seen and a later session", url.Values{"after": {stored[tied].position()}, "before": {stored[tied+3].position()}}, order[tied+1 : tied+3]},
		{"between an earlier session and the second of two sessions of one last_seen", url.Values{"after": {stored[tied-3].position()}, "before": {stored[tied+1].position()}}, order[tied-2 : tied+1]},
		{"between a session and itself", url.Values{"after": {stored[99].position()}, "before": {stored[99].position()}}, []string{}},
		{"between two sessions named in the wrong order", url.Values{"after": {stored[130].position()}, "before": {stored[99].position()}}, []string{}},
		{"after a session, its time written in another zone", url.Values{"after": {zoned}, "limit": {"50"}}, order[100:150]},
		{"after the last session", url.Values{"after": {stored[last].position()}}, []string{}},
		{"after a heartbeat older than every session's", url.Values{"after": {below}}, []string{}},
		{"after a heartbeat newer than every session's", url.Values{"after": {above}, "limit": {"50"}}, order[:50]},
		{"before the first session", url.Values{"before": {stored[0].position()}}, []string{}},
		{"before a heartbeat older than every session's", url.Values{"before": {below}, "limit": {"50"}}, order[len(order)-50:]},
		{"offset=0", url.Values{"offset": {"0"}, "limit": {"50"}}, order[:50]},
	} {
		target := "/api/v2/agents?" + read.query.Encode()
		response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
		if response.Code != http.StatusOK {
			t.Errorf("%s, GET %s: status %d: %s", read.name, target, response.Code, response.Body.String())
			continue
		}
		page := decodeBody[agentsPage](t, response)
		if got := sessionIDsOf(agentRowsOf(t, page.Items)); !slices.Equal(got, read.want) || page.Total != len(order) || page.Offset != 0 {
			t.Errorf("%s, GET %s answered %d sessions, total %d at offset %d, want %d sessions, the roster's total %d at offset 0: %s",
				read.name, target, len(got), page.Total, page.Offset, len(read.want), len(order), firstItemDifference(got, read.want))
		}
	}
	timeAlone := time.UnixMilli(stored[0].lastSeen).UTC().Format(time.RFC3339Nano)
	for _, refused := range []struct {
		query url.Values
		code  apicode.Code
		names []string
	}{
		{url.Values{"offset": {"1"}}, apicode.InvalidOffset, []string{"after"}},
		{url.Values{"offset": {"22800"}, "limit": {"200"}}, apicode.InvalidOffset, []string{"after"}},
		{url.Values{"offset": {"1"}, "after": {stored[99].position()}}, apicode.InvalidOffset, []string{"after"}},
		{url.Values{"after": {"yesterday"}}, apicode.PositionInvalid, []string{"after", "last_seen,session_id"}},
		{url.Values{"after": {timeAlone}}, apicode.PositionInvalid, []string{"after", "last_seen,session_id"}},
		{url.Values{"before": {"noon," + order[0]}}, apicode.PositionInvalid, []string{"before", "last_seen,session_id"}},
		{url.Values{"before": {"," + order[0]}}, apicode.PositionInvalid, []string{"before", "last_seen,session_id"}},
	} {
		target := "/api/v2/agents?" + refused.query.Encode()
		response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
		refusal := decodeBody[refusalAnswer](t, response)
		if response.Code != http.StatusBadRequest || refusal.Code != refused.code.Name() {
			t.Errorf("GET %s answered %d %s, want 400 %s", target, response.Code, oneLine(response.Body.String()), refused.code.Name())
			continue
		}
		for _, name := range refused.names {
			if !strings.Contains(refusal.Error, name) {
				t.Errorf("GET %s: the refusal %q does not name %s", target, refusal.Error, name)
			}
		}
	}
}

func agentsPageHeapBound(limit, stores int) int { return limit * (2 + 2*stores) }

func agentsPageIndexBound(limit, stores int) int { return limit * (1 + stores) }

type positionRead struct {
	mode                       string
	filtered, entries, fetched float64
}

func (read positionRead) String() string {
	return fmt.Sprintf("%s: %.0f rows of %s removed by filter, %.0f entries of %s, %.0f heap fetches",
		read.mode, read.filtered, agentRosterTable, read.entries, agentRosterIndex, read.fetched)
}

func positionReads(t *testing.T, database *store.Store, statements []storetest.SentStatement) []positionRead {
	t.Helper()
	ctx := context.Background()
	connection, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("take the position measure's connection: %v", err)
	}
	defer connection.Release()
	reads := []positionRead{{mode: "force_custom_plan"}, {mode: "force_generic_plan"}}
	for number, statement := range statements {
		if statement.SQL == storetest.PoolPing || statement.Failed || !readVerbs[statementVerb(statement.SQL)] {
			continue
		}
		types, literals := preparedParameters(t, ctx, connection, statement)
		for index := range reads {
			read := &reads[index]
			plan, entries, counted := runPreparedUnder(t, ctx, connection, read.mode, fmt.Sprintf("agents_position_%d_%d", number, index), statement.SQL, types, literals)
			if !counted {
				break
			}
			read.entries += float64(entries)
			for _, node := range explaintest.Nodes(t, plan) {
				if node.Relation == agentRosterTable {
					read.filtered += node.RowsRemovedByFilter * node.Loops
					read.fetched += node.HeapFetches
				}
			}
		}
	}
	return reads
}

func preparedParameters(t *testing.T, ctx context.Context, connection *pgxpool.Conn, statement storetest.SentStatement) ([]string, []string) {
	t.Helper()
	conn := connection.Conn().PgConn()
	described, err := conn.Prepare(ctx, "", statement.SQL, nil)
	if err != nil {
		t.Fatalf("prepare a statement the request sent, to measure it: %v\n%s", err, statement.SQL)
	}
	literals := make([]string, len(described.ParamOIDs))
	for index, oid := range described.ParamOIDs {
		text, bound := statement.Text(index)
		if !bound {
			literals[index] = "null"
			continue
		}
		_, literals[index] = boundLiteral(t, ctx, conn, oid, []byte(text), statement.SQL, index)
	}
	var types []string
	if err := connection.QueryRow(ctx,
		`select coalesce(array_agg(format_type(type, null) order by position), '{}') from unnest($1::oid[]) with ordinality as p(type, position)`,
		described.ParamOIDs).Scan(&types); err != nil {
		t.Fatalf("name the types of a measured statement's parameters: %v", err)
	}
	return types, literals
}

func runPreparedUnder(t *testing.T, ctx context.Context, connection *pgxpool.Conn, mode, name, statement string, types, literals []string) (json.RawMessage, int64, bool) {
	t.Helper()
	parameters, values := "", ""
	if len(types) > 0 {
		parameters, values = " ("+strings.Join(types, ", ")+")", "("+strings.Join(literals, ", ")+")"
	}
	tx, err := connection.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatalf("begin the %s run's transaction: %v", mode, err)
	}
	for _, setting := range []string{"set local plan_cache_mode = " + mode, "prepare " + name + parameters + " as " + statement} {
		if _, err := tx.Exec(ctx, setting); err != nil {
			_ = tx.Rollback(ctx)
			t.Fatalf("%s: %v", setting, err)
		}
	}
	counted := `select pg_stat_get_xact_tuples_returned('public.` + agentRosterIndex + `'::regclass)`
	var before, planned, after int64
	var raw []byte
	err = tx.QueryRow(ctx, counted).Scan(&before)
	if err == nil {
		_, err = tx.Exec(ctx, "explain (format json) execute "+name+values)
	}
	if err == nil {
		err = tx.QueryRow(ctx, counted).Scan(&planned)
	}
	if err == nil {
		err = tx.QueryRow(ctx, "explain (analyze, buffers, format json) execute "+name+values).Scan(&raw)
	}
	if err == nil {
		err = tx.QueryRow(ctx, counted).Scan(&after)
	}
	if rollback := tx.Rollback(ctx); rollback != nil {
		t.Fatalf("roll the %s run back: %v", mode, rollback)
	}
	if _, deallocated := connection.Exec(ctx, "deallocate "+name); deallocated != nil {
		t.Fatalf("deallocate %s: %v", name, deallocated)
	}
	var refused *pgconn.PgError
	switch {
	case errors.As(err, &refused) && refused.Code == sqlstateReadOnly:
		return nil, 0, false
	case err != nil:
		t.Fatalf("run a statement the request sent under %s: %v\n%s", mode, err, statement)
	}
	taken := after - planned
	if mode == "force_custom_plan" {
		taken -= planned - before
	}
	return explaintest.OnePlan(t, raw), taken, true
}

func vacuumRoster(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the log flush before the vacuum: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, statement := range []string{`set local synchronous_commit = on`, `create temporary table log_flush () on commit drop`} {
		if _, err := tx.Exec(ctx, statement); err != nil {
			t.Fatalf("flush the log before the vacuum (%s): %v", statement, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the log flush before the vacuum: %v", err)
	}
	if err := testdb.ExecSetupMaintenance(ctx, database.Pool, `vacuum (analyze, index_cleanup on) agent_roster`); err != nil {
		t.Fatalf("vacuum agent_roster: %v", err)
	}
}

// TestTheV2AgentsPageReadsNoMoreRowsDeepInTheRosterAfterHeartbeats: over each roster of
// agentsRosterShapes, vacuumed, every page of GET /api/v2/agents starts its read of
// agent_roster_last_seen_session at its position: the first page, and the pages after, before and
// between positions near the first session, in the middle and deep in the roster. Then two stores
// move sessions in agent_roster with no vacuum after them, as the listener's heartbeats do between
// vacuums: one that moves 1 session in 18 by 5 s, as one 5 s store of 90 s heartbeats does, then
// one that moves every session by 90 s, a whole heartbeat cycle. Each store updates last_seen, an
// indexed column, so no update is HOT and each clears the all-visible bit of its rows' pages, and
// an index-only read checks the heap for each entry it passes on such a page. A transaction holds
// a snapshot from before the stores, as a long one does, so their old versions stay visible to it:
// no read marks an entry of one dead, and every read passes each one it reaches.
//
// Before the stores and after each, each page answers the sessions the test's roster puts there,
// reads at most agentsPageHeapBound heap rows of agent_roster on each plan of the rows-read
// measure, and, run as a prepared statement under force_custom_plan and under force_generic_plan,
// removes at most its page of rows by filter and takes at most agentsPageIndexBound entries of
// the index (positionReads), wherever the page starts. A read that starts the index at the
// position's last_seen alone takes every entry of that last_seen before the position and removes
// each by filter, which in the roster of one last_seen is up to the whole roster. After the store
// that moved every session with no vacuum, an index read that must find the end of the list passes
// every dead version below the last live entry, which in the rosters of one last_seen and of
// groups is every old version, so there the end page is held to its sessions and not its bounds.
// After each store, the pages walked by after answer every session once, in the list's order.
func TestTheV2AgentsPageReadsNoMoreRowsDeepInTheRosterAfterHeartbeats(t *testing.T) {
	t.Parallel()
	for _, shape := range agentsRosterShapes {
		t.Run(shape.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			database, roster := shape.open(t)
			if shape.reshape != nil {
				vacuumRoster(t, database)
			}
			snapshot, err := database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
			if err != nil {
				t.Fatalf("begin the transaction that holds a snapshot: %v", err)
			}
			defer func() { _ = snapshot.Rollback(ctx) }()
			if _, err := snapshot.Exec(ctx, `select 1`); err != nil {
				t.Fatalf("take the held snapshot: %v", err)
			}
			roster = slices.Clone(roster)
			for stores, store := range []struct {
				what  string
				moved func(index int) bool
				by    int64
				every bool
			}{
				{"a vacuum", nil, 0, false},
				{"one store that moved 1 session in 18 by 5 s", func(index int) bool { return index%18 == 0 }, 5000, false},
				{"a heartbeat cycle that moved every session by 90 s", func(int) bool { return true }, 90000, true},
			} {
				if store.moved != nil {
					for index := range roster {
						if store.moved(index) {
							roster[index].LastSeen += store.by
						}
					}
					storeRoster(t, database, roster, "the roster of "+store.what)
				}
				requireAgentsPagesReadFromTheirPositions(t, database, roster, store.what, stores, shape.reshape == nil || !store.every)
			}
		})
	}
}

func requireAgentsPagesReadFromTheirPositions(t *testing.T, database *store.Store, roster []envoy.Session, state string, stores int, endBounded bool) {
	t.Helper()
	order := rosterOrder(roster)
	rows := agentRosterRows(t, database)
	if got := rosterIDs(rows); !slices.Equal(got, order) {
		t.Fatalf("agent_roster holds %d sessions after %s, want the roster's %d in its order: %s", len(got), state, len(order), firstItemDifference(got, order))
	}
	heapBound, indexBound := agentsPageHeapBound(maxListLimit, stores), agentsPageIndexBound(maxListLimit, stores)
	type pageRead struct {
		name      string
		query     url.Values
		from, to  int
		unbounded bool
	}
	end := len(rows) - 91
	requests := []pageRead{
		{"the first page", url.Values{}, 0, maxListLimit, false},
		{"the page after a position at the end", url.Values{"after": {rows[end].position()}}, end + 1, end + 1 + maxListLimit, !endBounded},
	}
	for _, position := range []struct {
		name string
		at   int
	}{{"near the first", maxListLimit}, {"in the middle", len(rows) / 2}, {"deep in the roster", len(rows) - 290}} {
		at, named := position.at, rows[position.at].position()
		requests = append(requests,
			pageRead{"after a position " + position.name, url.Values{"after": {named}}, at + 1, at + 1 + maxListLimit, false},
			pageRead{"before a position " + position.name, url.Values{"before": {named}}, at - maxListLimit, at, false},
			pageRead{"between a position " + position.name + " and one within a page of it",
				url.Values{"after": {named}, "before": {rows[at+maxListLimit/2].position()}}, at + 1, at + maxListLimit/2, false},
			pageRead{"between a position " + position.name + " and one past a page of it",
				url.Values{"after": {named}, "before": {rows[at+maxListLimit+37].position()}}, at + 1, at + 1 + maxListLimit, false},
		)
	}
	rig := newRecordedRig(t, database, testServerOptions{}, roster)
	for _, request := range requests {
		request.query.Set("limit", strconv.Itoa(maxListLimit))
		target := "/api/v2/agents?" + request.query.Encode()
		what := fmt.Sprintf("%s (GET %s), after %s", request.name, target, state)
		response, statements := rig.serve(t, newDispatchRequest(t, http.MethodGet, target, nil, "alice"))
		if response.Code != http.StatusOK {
			t.Fatalf("%s: status %d: %s", what, response.Code, response.Body.String())
		}
		want := order[max(request.from, 0):min(request.to, len(order))]
		if got := sessionIDsOf(agentRowsOf(t, decodeBody[agentsPage](t, response).Items)); !slices.Equal(got, want) {
			t.Fatalf("%s answered %d sessions, want the %d from %d of %d in the list's order: %s", what, len(got), len(want), request.from, len(order), firstItemDifference(got, want))
		}
		reads := measureRequest(t, database, statements)
		reads.log(t, what)
		positions := positionReads(t, database, statements)
		for _, run := range positions {
			t.Logf("rows read by %s: %s", what, run)
		}
		if request.unbounded {
			continue
		}
		for _, plan := range reads.plans() {
			if read := plan.reads.heap(agentRosterTable); read > heapBound {
				t.Errorf("%s read %d heap rows of agent_roster on its %s, more than its bound of %d for a page of %d after %d stores with no vacuum",
					what, read, plan.name, heapBound, maxListLimit, stores)
			}
		}
		for _, run := range positions {
			if run.filtered > float64(maxListLimit) || run.entries > float64(indexBound) || run.fetched > float64(heapBound) {
				t.Errorf("%s, run under %s, removed %.0f rows of agent_roster by filter, took %.0f entries of %s and fetched %.0f heap rows: more than its page of %d, its bound of %d entries or its bound of %d heap rows after %d stores with no vacuum",
					what, run.mode, run.filtered, run.entries, agentRosterIndex, run.fetched, maxListLimit, indexBound, heapBound, stores)
			}
		}
	}
	if stores == 0 {
		return
	}
	walked, pages := walkAgentsByAfter(t, rig.handler, maxListLimit, len(order))
	if got := sessionIDsOf(agentRowsOf(t, walked)); !slices.Equal(got, order) {
		t.Fatalf("%d pages walked by after, after %s, answered %d sessions, want each of the roster's %d once, in its order: %s",
			pages, state, len(got), len(order), firstItemDifference(got, order))
	}
}

const frozenStoreRoster = `
	insert into route_roster (answered, sessions, sent_at, expires_at, reason, retry_after, reason_sent_at)
	values ($1::boolean, $2::jsonb, $3::timestamptz,
	        case when $1::boolean then $3::timestamptz + make_interval(secs => $4::float8)
	             else now() + make_interval(secs => $5::float8) end,
	        $6::text, $7::text, $3::timestamptz)
	on conflict (id) do update
	set answered = excluded.answered, sessions = excluded.sessions,
	    sent_at = excluded.sent_at, expires_at = excluded.expires_at,
	    reason = excluded.reason, retry_after = excluded.retry_after,
	    reason_sent_at = excluded.reason_sent_at
	where route_roster.sent_at < excluded.sent_at
	returning true`

// TestTheListSeedStoresItsRosterWithTheStatementTheServerDoes holds listseed's copy of the roster
// store (listseed.StoreRosterStatement, kept word for word so listseed builds in a tree older than
// the server's kept values) to storeRouteRosterQuery, the statement the server stores a listener
// answer with: a seed whose copy had drifted would write the roster row as no build writes it, and
// every kept value a trigger on that row fills would be filled from a row the server never stores.
func TestTheListSeedStoresItsRosterWithTheStatementTheServerDoes(t *testing.T) {
	t.Parallel()
	if listseed.StoreRosterStatement != storeRouteRosterQuery {
		t.Fatalf("listseed.StoreRosterStatement is\n%s\nwant the server's storeRouteRosterQuery\n%s", listseed.StoreRosterStatement, storeRouteRosterQuery)
	}
}

func changedRoster(roster []envoy.Session, label string) []envoy.Session {
	changed := slices.Clone(roster[:len(roster)-7])
	newest := int64(0)
	for index := range changed {
		if index%5 == 0 {
			changed[index].LastSeen += int64(time.Hour / time.Millisecond)
		}
		newest = max(newest, changed[index].LastSeen)
	}
	for k := range 3 {
		changed = append(changed, envoy.Session{
			SessionID: fmt.Sprintf("ses-%s-%d", label, k), Title: "New " + label, Dir: "/work/new", MachineID: "machine-new",
			Host: "host-new", Roles: []string{}, Capabilities: []string{}, LastSeen: newest - int64(k)*1000, State: envoy.StateLive,
		})
	}
	return changed
}

func requireRosterPage(t *testing.T, response *httptest.ResponseRecorder, roster []envoy.Session, limit int, which string) {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("GET /api/v2/agents?limit=%d: status %d %s, want 200 and the page of %s", limit, response.Code, response.Body.String(), which)
	}
	page := decodeBody[agentsPage](t, response)
	order := rosterOrder(roster)
	want := order[:min(limit, len(order))]
	if got := sessionIDsOf(agentRowsOf(t, page.Items)); page.Total != len(order) || !slices.Equal(got, want) {
		t.Fatalf("GET /api/v2/agents?limit=%d answered %d sessions of a total %d, want %s's first page of %d of %d: %s",
			limit, len(got), page.Total, which, len(want), len(order), firstItemDifference(got, want))
	}
}

func requireRosterStored(t *testing.T, database *store.Store, roster []envoy.Session, which string) {
	t.Helper()
	var encoded []byte
	if err := database.Pool.QueryRow(context.Background(), `select sessions from route_roster`).Scan(&encoded); err != nil {
		t.Fatalf("read the stored roster: %v", err)
	}
	var stored []envoy.Session
	if err := json.Unmarshal(encoded, &stored); err != nil {
		t.Fatalf("decode the stored roster: %v", err)
	}
	got, want := rosterOrder(stored), rosterOrder(roster)
	if !slices.Equal(got, want) {
		t.Errorf("the stored roster holds %d sessions, want %s's %d: the roster the page was read from was not stored first", len(got), which, len(want))
	}
}

func requirePageReadFromAgentRoster(t *testing.T, database *store.Store, reads requestReads, what string) {
	t.Helper()
	switch {
	case !tableExists(t, database, agentRosterTable):
		t.Errorf("%s was not read from agent_roster: the database has no table agent_roster (%s)", what, heapFigures(reads, "asks", "events"))
	case reads.custom[agentRosterTable] == nil:
		t.Errorf("%s read no row of agent_roster", what)
	}
}

// TestTheV2AgentsPageAnswersTheRosterTheRequestAccepted (D5 of dispatch://INFRA-7293): every page
// of GET /api/v2/agents is the one SQL statement over agent_roster, and none answers a roster
// older than the one the request accepted: a stored roster; the uncached mode of an end-to-end
// process and the shutdown drain's own fetch, which each store what they fetched before the page;
// a newer roster stored between the request's read of the roster and its page, whose page it
// answers; and a listener answer whose store the database refuses, for which /api/v2 answers 503
// DATABASE_UNAVAILABLE with a Retry-After while /api/v1 answers that roster, as at the base.
func TestTheV2AgentsPageAnswersTheRosterTheRequestAccepted(t *testing.T) {
	t.Parallel()
	const page = "/api/v2/agents?limit=200"
	ctx := context.Background()

	t.Run("a stored roster", func(t *testing.T) {
		t.Parallel()
		database, corpus := rosterTemplate.open(t)
		rig := newRecordedRig(t, database, testServerOptions{}, corpus.Sessions)
		response, reads := rig.read(t, page, "alice")
		requireRosterPage(t, response, corpus.Sessions, 200, "the stored roster")
		reads.log(t, "GET "+page+" of a stored roster")
		requirePageReadFromAgentRoster(t, database, reads, "the page of a stored roster")
	})

	t.Run("the uncached mode of an end-to-end process", func(t *testing.T) {
		t.Parallel()
		database, corpus := rosterTemplate.open(t)
		listened := changedRoster(corpus.Sessions, "uncached")
		rig := newRecordedRig(t, database, testServerOptions{listenerRosterUncached: true}, listened)
		response, reads := rig.read(t, page, "alice")
		requireRosterPage(t, response, listened, 200, "the listener's answer")
		reads.log(t, "GET "+page+" in the uncached mode")
		requireRosterStored(t, database, listened, "the listener's answer")
		requirePageReadFromAgentRoster(t, database, reads, "the page of the uncached mode")
	})

	t.Run("the shutdown drain's own fetch", func(t *testing.T) {
		t.Parallel()
		database, corpus := rosterTemplate.open(t)
		if _, err := database.Pool.Exec(ctx, `update route_roster set expires_at = now() - interval '1 second'`); err != nil {
			t.Fatalf("let the stored roster go stale: %v", err)
		}
		listened := changedRoster(corpus.Sessions, "drain")
		lifetime, shutdown := context.WithCancel(t.Context())
		shutdown()
		rig := newRecordedRig(t, database, testServerOptions{lifetime: lifetime}, listened)
		response, reads := rig.read(t, page, "alice")
		requireRosterPage(t, response, listened, 200, "the listener's answer to the drain")
		reads.log(t, "GET "+page+" during a shutdown drain")
		requireRosterStored(t, database, listened, "the listener's answer to the drain")
		requirePageReadFromAgentRoster(t, database, reads, "the page of the drain")
	})

	t.Run("a newer roster stored between the request's read and its page", func(t *testing.T) {
		t.Parallel()
		database, corpus := rosterTemplate.open(t)
		rig := newRecordedRig(t, database, testServerOptions{}, corpus.Sessions)
		newer := changedRoster(corpus.Sessions, "newer")
		held := "asks"
		if tableExists(t, database, agentRosterTable) {
			held = agentRosterTable
		}
		holder, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the holder: %v", err)
		}
		defer func() { _ = holder.Rollback(ctx) }()
		if _, err := holder.Exec(ctx, "lock table "+held+" in access exclusive mode"); err != nil {
			t.Fatalf("lock %s: %v", held, err)
		}
		served := make(chan *httptest.ResponseRecorder, 1)
		request := newDispatchRequest(t, http.MethodGet, page, nil, "alice")
		before := len(rig.sent.Statements())
		go func() {
			response := httptest.NewRecorder()
			rig.handler.ServeHTTP(response, request)
			served <- response
		}()
		waitForDatabaseLocks(t, holder, 1)
		encoded, err := json.Marshal(newer)
		if err != nil {
			t.Fatalf("encode the newer roster: %v", err)
		}
		var stored bool
		if err := holder.QueryRow(ctx, frozenStoreRoster, true, encoded, time.Now(), (10 * 365 * 24 * time.Hour).Seconds(),
			routeRosterSilenceTTL.Seconds(), "", "").Scan(&stored); err != nil || !stored {
			t.Fatalf("store the newer roster under the lock: stored %v, %v", stored, err)
		}
		if err := holder.Commit(ctx); err != nil {
			t.Fatalf("commit the newer roster: %v", err)
		}
		response := testwait.Receive(t, "the page that waited on the lock", served)
		requireRosterPage(t, response, newer, 200, "the newer roster")
		if blind := rig.sent.Blind(); len(blind) > 0 {
			t.Fatalf("the statement recorder could not read what the server sent: %s", strings.Join(blind, "; "))
		}
		reads := measureRequest(t, database, rig.sent.Statements()[before:])
		reads.log(t, "GET "+page+" past a newer roster")
		requirePageReadFromAgentRoster(t, database, reads, "the page past a newer roster")
	})

	t.Run("a listener answer whose store fails", func(t *testing.T) {
		t.Parallel()
		database, corpus := rosterTemplate.open(t)
		for _, statement := range []string{
			`update route_roster set expires_at = now() - interval '1 second'`,
			`create function list_pages_refuse_roster() returns trigger language plpgsql as $$
			 begin raise exception 'the test refuses every write of the roster'; end $$`,
			`create trigger list_pages_refuse_roster before insert or update on route_roster
			 for each row execute function list_pages_refuse_roster()`,
		} {
			if _, err := database.Pool.Exec(ctx, statement); err != nil {
				t.Fatalf("make the roster's store fail: %v", err)
			}
		}
		listened := changedRoster(corpus.Sessions, "unstored")
		rig := newRecordedRig(t, database, testServerOptions{}, listened)
		response, reads := rig.read(t, page, "alice")
		reads.log(t, "GET "+page+" of a roster whose store failed")
		refusal := decodeBody[refusalAnswer](t, response)
		if response.Code != http.StatusServiceUnavailable || refusal.Code != apicode.DatabaseUnavailable.Name() || response.Header().Get("Retry-After") == "" {
			t.Errorf("GET %s, whose roster the database refused to store, answered %d %s (Retry-After %q), want 503 %s with a Retry-After, never a page of an older roster nor one cut in Go",
				page, response.Code, oneLine(response.Body.String()), response.Header().Get("Retry-After"), apicode.DatabaseUnavailable.Name())
		}
		whole := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/agents", nil, "alice")
		if whole.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/agents of a roster whose store failed: status %d %s, want 200 and that roster", whole.Code, whole.Body.String())
		}
		if got, want := sessionIDsOf(agentRowsOf(t, decodeBody[[]json.RawMessage](t, whole))), rosterOrder(listened); !slices.Equal(got, want) {
			t.Errorf("GET /api/v1/agents of a roster whose store failed answered %d sessions, want the listener's %d", len(got), len(want))
		}
	})
}

const (
	frozenAgentOpenAskCounts = `
		select a.author->>'id', count(*)::int
		from asks a
		left join issues i on i.key = a.issue_key
		where a.state = 'open'
			and a.author->>'kind' = 'session'
			and a.author->>'id' = any($1::text[])
			and (i.key is null or i.closed_at is null)
		group by a.author->>'id'
	`
	frozenAgentLastActivity = `
		select s.id, e.created_at
		from unnest($1::text[]) s(id)
		cross join lateral (
			select created_at
			from events
			where actor->>'kind' = 'session' and actor->>'id' = s.id
			order by created_at desc
			limit 1
		) e
	`
)

func TestTheV2AgentsPageAnswersEachReaderTheLiveOpenAskCount(t *testing.T) {
	t.Parallel()
	database, corpus := listPagesTemplate.open(t)
	listener, _ := sessionsListener(t, listenerAnswer(t, corpus.Sessions))
	rig := newBrokerTokenRigOn(t, testServerOptions{store: database, envoyURL: listener})

	ordered := rosterOrder(corpus.Sessions)
	var brokerVisible, personalVisible, publicPairs, privatePairs []string
	for index, id := range ordered {
		switch index % 4 {
		case 0:
			publicPairs = append(publicPairs, id)
			brokerVisible = append(brokerVisible, id)
			personalVisible = append(personalVisible, id)
		case 1:
			privatePairs = append(privatePairs, id)
			brokerVisible = append(brokerVisible, id)
		case 2:
			publicPairs = append(publicPairs, id)
			privatePairs = append(privatePairs, id)
			brokerVisible = append(brokerVisible, id)
		}
	}
	seedExec(t, database, "the private project",
		`update projects set owner = $1, visibility = 'private' where key = $2`,
		brokerTestPerson, listseed.SecondProject)
	seedExec(t, database, "clear session_projects and mark it filled", `
		delete from session_projects;
		delete from session_projects_filled;
		insert into session_projects_filled default values`)
	seedExec(t, database, "the session project pairs", `
		insert into session_projects (session_id, project_key)
		select id, $1::text from unnest($2::text[]) as listed(id)
		union all
		select id, $3::text from unnest($4::text[]) as listed(id)`,
		listseed.ListsProject, publicPairs, listseed.SecondProject, privatePairs)

	caller := newBrokerCaller(t)
	const projectToken = "a-token-of-one-project"
	named := liveNamedToken(caller.jkt)
	named.Projects = []string{listseed.SecondProject}
	rig.broker.Says(projectToken, named)
	minted := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/me/agent-tokens", map[string]string{"name": "list pages"}, listseed.Login(3))
	if minted.Code != http.StatusCreated {
		t.Fatalf("mint %s's personal token: status %d %s", listseed.Login(3), minted.Code, minted.Body.String())
	}
	personal := decodeBody[struct {
		Token string `json:"token"`
	}](t, minted).Token
	const target = "/api/v2/agents?limit=200"
	personalRequest := newDispatchRequest(t, http.MethodGet, target, nil, "")
	personalRequest.Header.Set("Authorization", "Bearer "+personal)

	live := liveActivity(t, database)
	var hiddenAsks map[string]int
	if err := database.Pool.QueryRow(t.Context(), `
		select coalesce(jsonb_object_agg(asked.session, asked.open), '{}') from (
			select a.author->>'id' as session, count(*) as open
			from asks a join issues i on i.key = a.issue_key
			where a.state = 'open' and a.author->>'kind' = 'session' and i.project_key = $1 and i.closed_at is null
			group by 1) asked`, listseed.SecondProject).Scan(&hiddenAsks); err != nil {
		t.Fatalf("count the open asks of the private project: %v", err)
	}
	for _, reader := range []struct {
		name    string
		request *http.Request
		want    []string
		total   int
		misses  map[string]int
	}{
		{
			"a token the broker scoped to " + listseed.SecondProject,
			caller.presenting(t, http.MethodGet, target, projectToken, nil),
			brokerVisible[:200],
			len(brokerVisible),
			nil,
		},
		{
			"a person's personal token",
			personalRequest,
			personalVisible[:200],
			len(personalVisible),
			hiddenAsks,
		},
	} {
		response := rig.serve(reader.request)
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s with %s: status %d %s", target, reader.name, response.Code, response.Body.String())
		}
		page := decodeBody[agentsPage](t, response)
		rows := agentRowsOf(t, page.Items)
		if got := sessionIDsOf(rows); page.Total != reader.total || !slices.Equal(got, reader.want) {
			t.Fatalf("GET %s with %s answered %d sessions of a total %d, want %d of %d: %s",
				target, reader.name, len(got), page.Total, len(reader.want), reader.total, firstItemDifference(got, reader.want))
		}
		asking, active, withheld := 0, 0, 0
		for _, row := range rows {
			counted := live[row.SessionID]
			counted.openAsks -= reader.misses[row.SessionID]
			withheld += reader.misses[row.SessionID]
			if row.OpenAsks != counted.openAsks {
				t.Errorf("with %s, %s answers open_asks %d, want the live count's %d", reader.name, row.SessionID, row.OpenAsks, counted.openAsks)
			}
			switch {
			case counted.lastActivity == nil && row.LastActivity != nil:
				t.Errorf("with %s, %s answers last_activity %s, want null: the session wrote no event", reader.name, row.SessionID, *row.LastActivity)
			case counted.lastActivity != nil && row.LastActivity == nil:
				t.Errorf("with %s, %s answers no last_activity, want the live read's %s", reader.name, row.SessionID, counted.lastActivity.UTC().Format(time.RFC3339Nano))
			case counted.lastActivity != nil:
				if got, err := time.Parse(time.RFC3339Nano, *row.LastActivity); err != nil || !got.Equal(*counted.lastActivity) {
					t.Errorf("with %s, %s answers last_activity %s, want the live read's %s", reader.name, row.SessionID, *row.LastActivity, counted.lastActivity.UTC().Format(time.RFC3339Nano))
				}
			}
			if counted.openAsks > 0 {
				asking++
			}
			if counted.lastActivity != nil {
				active++
			}
		}
		t.Logf("with %s, the page of %d sessions (total %d) holds %d with open asks and %d with activity",
			reader.name, len(rows), page.Total, asking, active)
		if reader.misses != nil && withheld == 0 {
			t.Fatalf("with %s, no session of the page asks on an issue the reader misses, so the page shows nothing of the count it withholds", reader.name)
		}
		if len(rows) != 200 || asking == 0 || asking == len(rows) || active == 0 || active == len(rows) {
			t.Fatalf("with %s, the page holds %d sessions, %d with open asks and %d with activity: a page that tells counts apart holds 200, some with open asks and some without, and some with activity and some without",
				reader.name, len(rows), asking, active)
		}
	}
}

const (
	frozenIssueMarks = `select issue_key, pinned, last_read_seq, dismissed, seq from user_issue_state
		where login = $1 and ($2::text is null or issue_key = $2) order by issue_key`
	frozenDocumentMarks = `select artifact_id::text, version, read_at from user_document_reads
		where login = $1 and ($2::text is null or artifact_id::text = $2) order by artifact_id`
	frozenThreadMarks = `select thread_id::text, read_through, dismissed_at, version from user_threads
		where login = $1 and ($2::text is null or thread_id::text = $2) order by thread_id`
	frozenMessageMarks = `select message_id::text, dismissed_at from user_agent_thread_dismissed
		where login = $1 and ($2::text is null or message_id::text = $2) order by message_id`
	frozenAskMarks = `select ask_id::text, snoozed_until from user_ask_snooze
		where login = $1 and ($2::text is null or ask_id::text = $2) order by ask_id`
	frozenUnreadDirectRepliesCTE = `
	direct_roots as (
		select id as root_id, substr(target, length('session:') + 1) as session_id
		from messages
		where issue_key is null and in_reply_to is null and target like 'session:%'
		  and author->>'kind' = 'user' and lower(author->>'id') = $1
		  and ($3::text is null or target = 'session:' || $3::text)
	),
	direct_thread as (
		select m.id, m.author, m.created_at, direct_roots.root_id, direct_roots.session_id
		from messages m join direct_roots on m.in_reply_to = direct_roots.root_id
		union all
		select m.id, m.author, m.created_at, direct_thread.root_id, direct_thread.session_id
		from messages m join direct_thread on m.in_reply_to = direct_thread.id
	),
	direct_marks as (
		select coalesce(marked.session_id, cleared.session_id) as session_id,
		       marked.read_through, cleared.cleared_before,
		       greatest(marked.read_through, cleared.cleared_before) as at
		from (
			select session_id, read_through from user_agent_read
			where login = $1 and ($3::text is null or session_id = $3::text)
		) marked
		full join (
			select session_id, cleared_before from user_agent_state
			where login = $2 and ($3::text is null or session_id = $3::text)
		) cleared on cleared.session_id = marked.session_id
	),
	unread_direct_replies as (
		select direct_thread.session_id, direct_thread.root_id,
		       direct_thread.id as reply_id, direct_thread.created_at
		from direct_thread
		left join direct_marks on direct_marks.session_id = direct_thread.session_id
		where direct_thread.author->>'kind' = 'session'
		  and direct_thread.created_at > coalesce(direct_marks.at, '-infinity'::timestamptz)
		  and not exists (
			select 1 from user_agent_reply_read
			where user_agent_reply_read.login = $1 and user_agent_reply_read.reply_id = direct_thread.id
		  )
	)`
	frozenAgentStates = `
	with recursive` + frozenUnreadDirectRepliesCTE + `,
	unread as (
		select session_id, count(*)::int as unread from unread_direct_replies group by session_id
	),
	pinned as (
		select session_id, pinned_at from user_agent_pin
		where login = $1 and ($3::text is null or session_id = $3::text)
	)
	select coalesce(direct_marks.session_id, unread.session_id, pinned.session_id),
	       direct_marks.cleared_before, direct_marks.read_through,
	       coalesce(unread.unread, 0), pinned.pinned_at
	from direct_marks
	full join unread on unread.session_id = direct_marks.session_id
	full join pinned on pinned.session_id = coalesce(direct_marks.session_id, unread.session_id)
	order by 1
`
)

var markKindsInOrder = []string{"issue", "agent", "document", "thread", "message", "ask"}

type listedMark struct {
	kind, id, detail string
}

func (m listedMark) String() string { return m.kind + " " + m.id + " " + m.detail }

func stamp(at *time.Time) string {
	if at == nil {
		return "-"
	}
	return at.UTC().Format(time.RFC3339Nano)
}

func answeredStamp(text *string) string {
	if text == nil {
		return "-"
	}
	at, err := time.Parse(time.RFC3339Nano, *text)
	if err != nil {
		return *text
	}
	return stamp(&at)
}

func frozenMarks(t *testing.T, database *store.Store, login string) []listedMark {
	t.Helper()
	read := func(kind, statement string, scan func(pgx.CollectableRow) (listedMark, error), arguments ...any) []listedMark {
		rows, err := database.Pool.Query(context.Background(), statement, arguments...)
		if err != nil {
			t.Fatalf("read %s's frozen %s marks: %v", login, kind, err)
		}
		marks, err := pgx.CollectRows(rows, scan)
		if err != nil {
			t.Fatalf("read %s's frozen %s marks: %v", login, kind, err)
		}
		return marks
	}
	marks := read("issue", frozenIssueMarks, func(row pgx.CollectableRow) (listedMark, error) {
		var key string
		var pinned bool
		var lastRead int
		var dismissed []byte
		var seq int64
		err := row.Scan(&key, &pinned, &lastRead, &dismissed, &seq)
		return listedMark{"issue", key, fmt.Sprintf("pinned=%v last_read_seq=%d seq=%d", pinned, lastRead, seq)}, err
	}, login, nil)
	agents := read("agent", frozenAgentStates, func(row pgx.CollectableRow) (listedMark, error) {
		var session string
		var cleared, readThrough, pinnedAt *time.Time
		var unread int
		err := row.Scan(&session, &cleared, &readThrough, &unread, &pinnedAt)
		return listedMark{"agent", session, fmt.Sprintf("unread_replies=%d read_through=%s cleared_before=%s pinned_at=%s",
			unread, stamp(readThrough), stamp(cleared), stamp(pinnedAt))}, err
	}, strings.ToLower(login), login, nil)
	slices.SortFunc(agents, func(left, right listedMark) int { return strings.Compare(left.id, right.id) })
	marks = append(marks, agents...)
	marks = append(marks, read("document", frozenDocumentMarks, func(row pgx.CollectableRow) (listedMark, error) {
		var id string
		var version int
		var at time.Time
		err := row.Scan(&id, &version, &at)
		return listedMark{"document", id, fmt.Sprintf("read_version=%d read_at=%s", version, stamp(&at))}, err
	}, login, nil)...)
	marks = append(marks, read("thread", frozenThreadMarks, func(row pgx.CollectableRow) (listedMark, error) {
		var id string
		var readThrough time.Time
		var dismissed *time.Time
		var version int64
		err := row.Scan(&id, &readThrough, &dismissed, &version)
		return listedMark{"thread", id, fmt.Sprintf("read_through=%s dismissed_at=%s", stamp(&readThrough), stamp(dismissed))}, err
	}, login, nil)...)
	marks = append(marks, read("message", frozenMessageMarks, func(row pgx.CollectableRow) (listedMark, error) {
		var id string
		var at time.Time
		err := row.Scan(&id, &at)
		return listedMark{"message", id, "dismissed_at=" + stamp(&at)}, err
	}, login, nil)...)
	return append(marks, read("ask", frozenAskMarks, func(row pgx.CollectableRow) (listedMark, error) {
		var id string
		var until time.Time
		err := row.Scan(&id, &until)
		return listedMark{"ask", id, "snoozed_until=" + stamp(&until)}, err
	}, login, nil)...)
}

func orZero[T any](value *T) T {
	if value == nil {
		var zero T
		return zero
	}
	return *value
}

type markItem struct {
	Kind          string  `json:"kind"`
	ID            string  `json:"id"`
	Pinned        *bool   `json:"pinned"`
	LastReadSeq   *int    `json:"last_read_seq"`
	Seq           *int64  `json:"seq"`
	UnreadReplies *int    `json:"unread_replies"`
	ReadThrough   *string `json:"read_through"`
	ClearedBefore *string `json:"cleared_before"`
	PinnedAt      *string `json:"pinned_at"`
	ReadVersion   *int    `json:"read_version"`
	ReadAt        *string `json:"read_at"`
	DismissedAt   *string `json:"dismissed_at"`
	SnoozedUntil  *string `json:"snoozed_until"`
}

func (item markItem) listed() listedMark {
	switch item.Kind {
	case "issue":
		return listedMark{item.Kind, item.ID, fmt.Sprintf("pinned=%v last_read_seq=%d seq=%d", orZero(item.Pinned), orZero(item.LastReadSeq), orZero(item.Seq))}
	case "agent":
		return listedMark{item.Kind, item.ID, fmt.Sprintf("unread_replies=%d read_through=%s cleared_before=%s pinned_at=%s",
			orZero(item.UnreadReplies), answeredStamp(item.ReadThrough), answeredStamp(item.ClearedBefore), answeredStamp(item.PinnedAt))}
	case "document":
		return listedMark{item.Kind, item.ID, fmt.Sprintf("read_version=%d read_at=%s", orZero(item.ReadVersion), answeredStamp(item.ReadAt))}
	case "thread":
		return listedMark{item.Kind, item.ID, fmt.Sprintf("read_through=%s dismissed_at=%s", answeredStamp(item.ReadThrough), answeredStamp(item.DismissedAt))}
	case "message":
		return listedMark{item.Kind, item.ID, "dismissed_at=" + answeredStamp(item.DismissedAt)}
	case "ask":
		return listedMark{item.Kind, item.ID, "snoozed_until=" + answeredStamp(item.SnoozedUntil)}
	}
	return listedMark{item.Kind, item.ID, "an unknown kind"}
}

type marksPage struct {
	Items []markItem `json:"items"`
	Total int        `json:"total"`
}

func (page marksPage) listed() []listedMark {
	marks := make([]listedMark, len(page.Items))
	for index, item := range page.Items {
		marks[index] = item.listed()
	}
	return marks
}

func markTargetSpelling(kind, id string) string {
	if kind == "issue" || kind == "agent" {
		return id
	}
	if parsed, err := uuid.Parse(id); err == nil {
		return parsed.String()
	}
	return id
}

var markRelations = []string{
	"user_issue_state", "user_document_reads", "user_threads", "user_agent_thread_dismissed", "user_ask_snooze",
	"user_agent_read", "user_agent_state", "user_agent_pin", "user_agent_reply_read", agentUnreadTable, "messages",
}

func requireMarksPageRead(t *testing.T, reads requestReads, what string, limit int, holdsAgent bool) {
	t.Helper()
	for _, relation := range markRelations {
		requireHeapAtMost(t, reads, what, relation, limit)
	}
	if holdsAgent {
		return
	}
	for _, plan := range reads.plans() {
		if plan.reads["messages"] != nil {
			t.Errorf("%s holds no agent mark and read %d heap rows of messages on its %s", what, plan.reads.heap("messages"), plan.name)
		}
	}
}

// TestTheV2MarksPageReadsAtMostItsPageOfRows: each page of person-0's marks (10,000 issue marks,
// 1,000 of each other stored kind, and the agent marks of 10,000 threads to 10 sessions) reads at
// most its page of rows of each table it reads marks from, on both plans, and a page that holds no
// agent mark reads no row of messages: the first page, a page across two kinds, the last page, a
// page past the end (no item and the whole total), each kind, id= with and without kind=,
// equivalent and repeated ids, and an id no mark has. Each page answers the base's list's items.
// The statement of every kind at once binds no id, text ids alone, or text and uuid ids: with
// each, a page across two kinds answers its marks, and the pages at the three largest offsets the
// decoder accepts, where limit + offset passes 2^63 - 1 for two of them, answer no item and the
// whole total.
func TestTheV2MarksPageReadsAtMostItsPageOfRows(t *testing.T) {
	t.Parallel()
	database, corpus := listPagesTemplate.open(t)
	rig := newRecordedRig(t, database, testServerOptions{}, nil)
	person := corpus.People[0]
	marks := frozenMarks(t, database, person.Login)
	firstOf := func(kind string) int {
		return slices.IndexFunc(marks, func(mark listedMark) bool { return mark.kind == kind })
	}
	if firstOf("thread") < 25 || len(marks) < 10000 {
		t.Fatalf("%s holds %d marks, the first thread mark at %d: the corpus is not the one these pages are of", person.Login, len(marks), firstOf("thread"))
	}
	document := person.DocumentMarks[1]
	rows := []struct {
		name  string
		query string
	}{
		{"the first page", "limit=50"},
		{"a page across the document and thread kinds", fmt.Sprintf("limit=50&offset=%d", firstOf("thread")-25)},
		{"the last page", fmt.Sprintf("limit=50&offset=%d", (len(marks)-1)/50*50)},
		{"a page past the end", fmt.Sprintf("limit=50&offset=%d", len(marks)+100)},
	}
	for _, kind := range markKindsInOrder {
		rows = append(rows, struct{ name, query string }{"kind=" + kind, "kind=" + kind})
	}
	rows = append(rows, []struct{ name, query string }{
		{"id= of an issue with no kind", "id=" + person.IssueMarks[0]},
		{"id= of a session with no kind", "id=" + person.Sessions[0]},
		{"id= with its kind", "kind=document&id=" + document},
		{"equivalent and repeated ids", "kind=document&id=" + strings.ToUpper(document) + "&id=" + document + "&id=" + document},
		{"an id no mark has", "id=00000000-0000-4000-8000-000000000000"},
	}...)
	textIDs := "id=" + person.IssueMarks[1] + "&id=" + person.IssueMarks[2] + "&id=" + person.Sessions[0] + "&id=" + person.Sessions[1]
	mixedIDs := textIDs + "&id=" + person.DocumentMarks[2] + "&id=" + person.DocumentMarks[3] + "&id=" + person.ThreadMarks[0]
	across := map[string]bool{
		"text ids, a page across the issue and agent kinds":             true,
		"text and uuid ids, a page across the agent and document kinds": true,
	}
	rows = append(rows, []struct{ name, query string }{
		{"text ids, a page across the issue and agent kinds", "limit=2&offset=1&" + textIDs},
		{"text and uuid ids, a page across the agent and document kinds", "limit=2&offset=3&" + mixedIDs},
	}...)
	for _, ids := range []struct{ name, query string }{{"no id", ""}, {"text ids", "&" + textIDs}, {"text and uuid ids", "&" + mixedIDs}} {
		for _, offset := range []struct {
			name  string
			value int
		}{
			{"2^63 - 1 less the limit", math.MaxInt64 - 50},
			{"2^63 - 1 less the limit, plus one", math.MaxInt64 - 49},
			{"2^63 - 1", math.MaxInt64},
		} {
			rows = append(rows, struct{ name, query string }{ids.name + " at offset " + offset.name, fmt.Sprintf("limit=50&offset=%d%s", offset.value, ids.query)})
		}
	}
	for _, row := range rows {
		query, err := url.ParseQuery(row.query)
		if err != nil {
			t.Fatalf("parse %q: %v", row.query, err)
		}
		limit, offset := 50, 0
		if value := query.Get("limit"); value != "" {
			if _, err := fmt.Sscan(value, &limit); err != nil {
				t.Fatalf("parse the limit of %q: %v", row.query, err)
			}
		}
		if value := query.Get("offset"); value != "" {
			if _, err := fmt.Sscan(value, &offset); err != nil {
				t.Fatalf("parse the offset of %q: %v", row.query, err)
			}
		}
		var wanted []listedMark
		for _, mark := range marks {
			if kind := query.Get("kind"); kind != "" && mark.kind != kind {
				continue
			}
			if ids := query["id"]; len(ids) > 0 && !slices.ContainsFunc(ids, func(id string) bool { return markTargetSpelling(mark.kind, id) == mark.id }) {
				continue
			}
			wanted = append(wanted, mark)
		}
		start := min(offset, len(wanted))
		want := wanted[start : start+min(limit, len(wanted)-start)]
		if across[row.name] && (len(want) != 2 || want[0].kind == want[1].kind) {
			t.Fatalf("%s: the marks it names hold %v from its offset, not two of two kinds: the corpus is not the one these pages are of", row.name, want)
		}
		what := row.name + " (GET /api/v2/me/marks?" + row.query + ")"
		response, reads := rig.read(t, "/api/v2/me/marks?"+row.query, person.Login)
		if response.Code != http.StatusOK {
			t.Fatalf("%s: status %d %s", what, response.Code, response.Body.String())
		}
		page := decodeBody[marksPage](t, response)
		if got := page.listed(); page.Total != len(wanted) || !slices.Equal(got, want) {
			t.Fatalf("%s answered %d marks of a total %d, want %d of %d: %v", what, len(got), page.Total, len(want), len(wanted), firstItemDifference(got, want))
		}
		reads.log(t, what)
		requireMarksPageRead(t, reads, what, limit, slices.ContainsFunc(want, func(mark listedMark) bool { return mark.kind == "agent" }))
	}
}

func firstItemDifference[T comparable](got, want []T) string {
	for index := range max(len(got), len(want)) {
		switch {
		case index >= len(got):
			return fmt.Sprintf("item %d is missing, want %v", index, want[index])
		case index >= len(want):
			return fmt.Sprintf("item %d is %v, want none", index, got[index])
		case got[index] != want[index]:
			return fmt.Sprintf("item %d is %v, want %v", index, got[index], want[index])
		}
	}
	return "no item differs"
}

// TestTheV2AgentMarksReadTheSameRowsForTenThreadsAndTenThousand: the agent marks of person-2, whose
// 10 threads go to 10 sessions, and of person-0, whose 10,000 threads go to the same 10, read the
// same rows of each table on both plans, none of them of messages; and a page of 50 of person-1's,
// whose 10,000 threads go to 10,000 sessions, reads at most 50 rows of the kept unread counter
// (R1: the agents' state read reads rows that do not grow with the threads).
func TestTheV2AgentMarksReadTheSameRowsForTenThreadsAndTenThousand(t *testing.T) {
	t.Parallel()
	database, corpus := listPagesTemplate.open(t)
	rig := newRecordedRig(t, database, testServerOptions{}, nil)
	readAgentMarks := func(login, query string, limit int) requestReads {
		what := "GET /api/v2/me/marks?" + query + " of " + login
		response, reads := rig.read(t, "/api/v2/me/marks?"+query, login)
		if response.Code != http.StatusOK {
			t.Fatalf("%s: status %d %s", what, response.Code, response.Body.String())
		}
		var want []listedMark
		for _, mark := range frozenMarks(t, database, login) {
			if mark.kind == "agent" {
				want = append(want, mark)
			}
		}
		page := decodeBody[marksPage](t, response)
		if got := page.listed(); page.Total != len(want) || !slices.Equal(got, want[:min(limit, len(want))]) {
			t.Fatalf("%s answered %d marks of a total %d, want %d of %d: %v", what, len(got), page.Total, min(limit, len(want)), len(want), firstItemDifference(got, want[:min(limit, len(want))]))
		}
		reads.log(t, what)
		for _, plan := range reads.plans() {
			if plan.reads["messages"] != nil {
				t.Errorf("%s read %d heap rows of messages on its %s", what, plan.reads.heap("messages"), plan.name)
			}
		}
		return reads
	}
	for _, person := range corpus.People {
		seedExec(t, database, "the person "+person.Login, `insert into people (email) values ($1) on conflict (email) do nothing`, person.Login)
	}
	few := readAgentMarks(corpus.People[2].Login, "kind=agent", 50)
	many := readAgentMarks(corpus.People[0].Login, "kind=agent", 50)
	for _, plan := range []struct {
		name      string
		few, many planReads
	}{{"custom plan", few.custom, many.custom}, {"generic plan", few.generic, many.generic}} {
		if len(plan.few) == 0 || len(plan.many) == 0 {
			t.Errorf("on the %s, the agent marks of 10 threads read %d relations and those of 10,000 threads %d: reads that name no relation are equal whatever they read",
				plan.name, len(plan.few), len(plan.many))
		}
		relations := map[string]bool{}
		for relation := range plan.few {
			relations[relation] = true
		}
		for relation := range plan.many {
			relations[relation] = true
		}
		for relation := range relations {
			if plan.few.heap(relation) != plan.many.heap(relation) {
				t.Errorf("on the %s, the agent marks of 10 threads read %d heap rows of %s and those of 10,000 threads to the same sessions %d",
					plan.name, plan.few.heap(relation), relation, plan.many.heap(relation))
			}
		}
	}
	wide := readAgentMarks(corpus.People[1].Login, "kind=agent&limit=50", 50)
	if !tableExists(t, database, agentUnreadTable) {
		t.Errorf("a page of 50 of %s's agent marks read no kept unread counter: the database has no table user_agent_unread (%s)", corpus.People[1].Login, heapFigures(wide, "messages"))
		return
	}
	for _, plan := range wide.plans() {
		if plan.reads[agentUnreadTable] == nil {
			t.Errorf("a page of 50 of %s's agent marks read no row of user_agent_unread on its %s", corpus.People[1].Login, plan.name)
		}
	}
	requireHeapAtMost(t, wide, "a page of 50 of "+corpus.People[1].Login+"'s agent marks", agentUnreadTable, 50)
}

const frozenOwnerComments = `
		select id::text
		from comments
		where %s = $1 and ($2 = '' or anchor->>'artifact_id' = $2)
		order by created_at, id
	`

func frozenCommentIDs(t *testing.T, database *store.Store, column, value, artifact string) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), fmt.Sprintf(frozenOwnerComments, column), value, artifact)
	if err != nil {
		t.Fatalf("read the frozen comment list of %s %s: %v", column, value, err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the frozen comment list of %s %s: %v", column, value, err)
	}
	return ids
}

type commentsPage struct {
	Items []struct {
		ID string `json:"id"`
	} `json:"items"`
	Total int `json:"total"`
}

func (page commentsPage) ids() []string {
	ids := make([]string, len(page.Items))
	for index, item := range page.Items {
		ids[index] = item.ID
	}
	return ids
}

type pagedCommentList struct {
	name, path string
	ids        []string
	index, key string
	statement  string
}

func commentLists(t *testing.T, database *store.Store, corpus listseed.Corpus) []pagedCommentList {
	t.Helper()
	return []pagedCommentList{
		{"the issue's comments", "/api/v2/issues/" + listseed.BigIssue + "/comments?",
			frozenCommentIDs(t, database, "issue_key", listseed.BigIssue, ""), issueCommentsIndex, issueCommentsKey, issueCommentPageQuery},
		{"the issue's comments in its document", "/api/v2/issues/" + listseed.BigIssue + "/comments?artifact=" + corpus.AnchorDocument + "&",
			frozenCommentIDs(t, database, "issue_key", listseed.BigIssue, corpus.AnchorDocument), issueCommentsIndex, issueCommentsKey, ""},
		{"the document's comments", "/api/v2/artifacts/" + corpus.BigDocument + "/comments?",
			frozenCommentIDs(t, database, "artifact_id", corpus.BigDocument, ""), documentCommentsIndex, documentCommentsKey, documentCommentPageQuery},
	}
}

type crossPageReply struct {
	document, quote string
}

func requireCrossPageCommentHydration(t *testing.T, response *httptest.ResponseRecorder, wanted map[string]crossPageReply, document bool) {
	t.Helper()
	page := decodeBody[struct {
		Items []struct {
			ID               string          `json:"id"`
			QuestionDocument *string         `json:"question_document"`
			ReplyBlock       *replyBlockRead `json:"reply_block"`
		} `json:"items"`
	}](t, response)
	found := make(map[string]bool)
	for _, row := range page.Items {
		want, checked := wanted[row.ID]
		if !checked {
			continue
		}
		found[row.ID] = true
		if row.QuestionDocument == nil || *row.QuestionDocument != want.document {
			t.Errorf("cross-page reply %s resolves against %v, want %s", row.ID, row.QuestionDocument, want.document)
		}
		if want.quote == "" {
			if row.ReplyBlock != nil {
				t.Errorf("ordinary reply %s names a block: %+v", row.ID, row.ReplyBlock)
			}
			continue
		}
		if row.ReplyBlock == nil || row.ReplyBlock.Text != want.quote || row.ReplyBlock.Quote == nil ||
			*row.ReplyBlock.Quote != want.quote || row.ReplyBlock.Occurrence == nil ||
			*row.ReplyBlock.Occurrence != 0 || row.ReplyBlock.QuestionDocument.Document != want.document {
			t.Errorf("cross-page reply %s lost its quote or scope: %+v", row.ID, row.ReplyBlock)
		}
	}
	for id, want := range wanted {
		if (strings.Contains(want.quote, "document") == document || want.quote == "" && !document) && !found[id] {
			t.Errorf("offset-5000 page omits cross-page reply %s", id)
		}
	}
}

func TestTheV2CommentPageReadsItsRowsThroughItsListsIndex(t *testing.T) {
	t.Parallel()
	database, corpus := listPagesTemplate.open(t)
	rig := newRecordedRig(t, database, testServerOptions{}, nil)
	wanted := map[string]crossPageReply{
		listseed.ID("issue-comment", 5005):    {document: corpus.AnchorDocument},
		listseed.ID("issue-comment", 5015):    {document: corpus.AnchorDocument, quote: "Comment 1 on the issue."},
		listseed.ID("document-comment", 5005): {document: corpus.BigDocument, quote: "Comment 1 on the document."},
	}
	const limit = 50
	for _, list := range commentLists(t, database, corpus) {
		if len(list.ids) <= 5000 {
			t.Fatalf("%s holds %d comments: the corpus is not the one these pages are of", list.name, len(list.ids))
		}
		for _, offset := range []int{0, 5000, (len(list.ids) - 1) / limit * limit, len(list.ids) + limit} {
			target := fmt.Sprintf("%slimit=%d&offset=%d", list.path, limit, offset)
			what := list.name + " (GET " + target + ")"
			response, reads := rig.read(t, target, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("%s: status %d %s", what, response.Code, response.Body.String())
			}
			answered := decodeBody[page[shapedComment]](t, response).Items
			page := decodeBody[commentsPage](t, response)
			want := list.ids[min(offset, len(list.ids)):min(offset+limit, len(list.ids))]
			if got := page.ids(); page.Total != len(list.ids) || !slices.Equal(got, want) {
				t.Fatalf("%s answered %d comments of a total %d, want %d of %d: %v", what, len(got), page.Total, len(want), len(list.ids), firstItemDifference(got, want))
			}
			if offset == 5000 && !strings.Contains(list.path, "artifact=") {
				requireCrossPageCommentHydration(t, response, wanted, strings.Contains(list.path, "/artifacts/"))
			}
			reads.log(t, what)
			if list.statement != "" {
				for _, over := range commentPageOverreads(reads, list.statement, answered, limit) {
					t.Errorf("%s: %s", what, over)
				}
			}
			for _, plan := range reads.plans() {
				indexed := plan.reads[commentsTable]
				switch {
				case indexed == nil:
					t.Errorf("%s read no row of %s on its %s", what, commentsTable, plan.name)
				case list.statement != "" && !readsThroughIndex(t, database, indexed.indexes, list.index, list.key):
					t.Errorf("%s read %s through no index %s (%s) on its %s, only %v", what, commentsTable, list.index, list.key, plan.name, slices.Sorted(maps.Keys(indexed.indexes)))
				}
			}
		}
	}
}

type commentPageCost struct {
	custom, generic int
}

func costOf(reads requestReads) commentPageCost {
	return commentPageCost{reads.custom.heap(commentsTable), reads.generic.heap(commentsTable)}
}

func commentPageOverreads(reads requestReads, statement string, answered []shapedComment, limit int) []string {
	beside := 0
	for _, row := range answered {
		if row.ReplyTo != nil {
			beside++
		}
		if row.ReplyBlock != nil {
			beside += 4
		}
	}
	var over []string
	for _, plan := range reads.plans() {
		if read := plan.reads.heap(commentsTable); read > limit+beside {
			over = append(over, fmt.Sprintf("the request read %d rows of comments on its %s, more than its page of %d and the %d beside it", read, plan.name, limit, beside))
		}
	}
	sent := 0
	for _, read := range reads.statements {
		if read.sql != statement {
			continue
		}
		sent++
		for _, plan := range (requestReads{custom: read.custom, generic: read.generic}).plans() {
			if read := plan.reads.heap(commentsTable); read > limit {
				over = append(over, fmt.Sprintf("the page's own statement read %d rows of comments on its %s, more than its page of %d", read, plan.name, limit))
			}
		}
	}
	if sent != 1 {
		over = append(over, fmt.Sprintf("the request sent the page's own statement %d times, want once", sent))
	}
	return over
}

func (cost commentPageCost) plus(more commentPageCost) commentPageCost {
	return commentPageCost{cost.custom + more.custom, cost.generic + more.generic}
}

// A page answers through rows beside its own two of its comments: a reply reads the head of its
// thread, and a quote the comment it quotes, with their ancestors. Neither reads the rest of a
// thread, and a document's list reads no reply of the approval request that stands on it.
//
// commentPageOverreads takes its bound from the statements. The page's own reads each comment of
// the page once. The scopes (refs.CommentScopes) read the head of each reply. A quote costs four:
// refs.ReplyBlocksStatement reads the quoting comment again and the quoted one, and the scopes read
// the quoted one and its head. Both lists stand in one table, so only the bound can see a page that
// scans it. The longer list holds more quotes and the table many small issues, since a plan made for
// any arguments takes its estimates from them.
//
// With artifact= the page reads the comments of its issue once for the total and once for the page,
// and none of another issue.
func TestTheV2CommentPageReadsNoMoreCommentRowsInALongerList(t *testing.T) {
	t.Parallel()
	const limit, offset, shorter, longer, quotedByTheSeventh = 50, 500, 1000, 10000, 80
	_, handler, database, served := browserDocumentServer(t)
	ctx := testwait.Context(t)
	type list struct {
		name, column, owner, path, statement string
		size                                 int
		spec, ask                            *string
	}
	issueList := func(project, name string, size int) list {
		issue := createInteractionIssue(t, handler, project, name, "The spec.\n")
		return list{name: name, column: "issue_key", owner: issue.Key, path: "/api/v2/issues/" + issue.Key + "/comments", statement: issueCommentPageQuery, size: size, spec: &issue.PrimaryArtifactID}
	}
	documentList := func(project, name string, size int) list {
		document := createProjectDocument(t, handler, project, strings.ReplaceAll(name, " ", "-")+".md", "A document.\n")
		return list{name: name, column: "artifact_id", owner: document.ID, path: "/api/v2/artifacts/" + document.ID + "/comments", statement: documentCommentPageQuery, size: size,
			ask: new(requestApproval(t, handler, document.ID).ID)}
	}
	pairs := [][2]list{
		{issueList("SHORT", "a short issue list", shorter), issueList("LONG", "a long issue list", longer)},
		{documentList("SHORT", "a short document list", shorter), documentList("LONG", "a long document list", longer)},
	}
	beginRowsAlone := func() pgx.Tx {
		t.Helper()
		tx := beginRowTx(t, database)
		// The marks of a comment's list fire at the commit whatever the replication role, once for each
		// row, and each reads the replies below its comment.
		execAll(t, tx, "write rows alone", `set local session_replication_role = replica`,
			`alter table comments disable trigger comments_watermark, disable trigger comments_scope_marks`)
		return tx
	}
	commitRowsAlone := func(tx pgx.Tx, what string) {
		t.Helper()
		execAll(t, tx, "mark later comments", `alter table comments enable always trigger comments_watermark, enable always trigger comments_scope_marks`)
		commitTx(t, tx, what)
	}
	for _, pair := range pairs {
		for _, listed := range pair {
			ids := make([]string, listed.size)
			for n := range ids {
				ids[n] = listseed.ID(listed.name, n+1)
			}
			tx := beginRowsAlone()
			execNamed(t, tx, "write the comments of "+listed.name, `
				insert into comments (id, `+listed.column+`, author, body, reply_to, ask_id, anchor, created_at)
				select listed.id, $2, '{"kind":"user","id":"alice"}', 'Comment ' || listed.n,
				       case when listed.n > 20 and listed.n % 5 = 0 then ($1::uuid[])[1 + listed.n / 5 % 20] end,
				       case when listed.n > 600 and listed.n % 5 = 1 then $3::uuid end,
				       case when listed.n % 5 = 3 and $4::text is not null then jsonb_build_object('artifact_id', $4::text) end,
				       timestamptz '2026-01-01' + listed.n * interval '1 minute'
				from unnest($1::uuid[]) with ordinality as listed (id, n) order by listed.n`, ids, listed.owner, listed.ask, listed.spec)
			execNamed(t, tx, "index the comments of "+listed.name, `
				insert into comment_blocks (comment_id, block_id, node_id, position, type, text_sha256, excerpt, created_at, made_at, changed_revision, changed_at)
				select c.id, 'b1', 'comment/' || c.id::text || '#b1', 0, 'paragraph',
				       encode(sha256(convert_to(c.body, 'UTF8')), 'hex'), c.body, c.created_at, c.created_at, 1, c.created_at
				from comments c where c.id = any($1::uuid[])`, ids)
			execNamed(t, tx, "quote early replies through "+listed.name, `
				update comments c set reply_to = source.reply_to, replies_to_block = 'comment/' || source.id::text || '#b1',
				       replies_to_quote = source.body, replies_to_occurrence = 0
				from unnest($1::uuid[]) with ordinality as listed (id, n)
				join comments source on source.id = ($1::uuid[])[25 + 5 * (listed.n / 5 % 15)]
				where c.id = listed.id and listed.n > 100 and listed.n % 5 = 2`, ids)
			commitRowsAlone(tx, listed.name)
		}
	}
	small := beginRowsAlone()
	execAll(t, small, "write many small issues", `
		insert into issues (key, project_key, number, title, created_by, rank)
		select 'SHORT-' || n, 'SHORT', n, 'A small issue', '{"kind":"user","id":"alice"}', 'U' || n || 'V' from generate_series(1001, 1200) n`, `
		insert into comments (issue_key, author, body) select 'SHORT-' || n, '{"kind":"user","id":"alice"}', 'Beside the lists.'
		from generate_series(1001, 1200) n, generate_series(1, 20)`)
	commitRowsAlone(small, "the small issues")
	if _, err := vacuumUntilAllVisible(ctx, database.Pool, "comments", "comment_blocks"); err != nil {
		t.Fatal(err)
	}

	rig := newRecordedRig(t, database, testServerOptions{}, nil)
	measured := func(what string, read func(ctx context.Context, database *store.Store) error) requestReads {
		t.Helper()
		sent := &storetest.SentStatements{}
		if err := read(ctx, storetest.SentStore(t, database, sent)); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		return measureRequest(t, database, sent.Statements())
	}
	for _, pair := range pairs {
		var costs, threads, details [2]commentPageCost
		for index, listed := range pair {
			target := fmt.Sprintf("%s?limit=%d&offset=%d", listed.path, limit, offset)
			response, reads := rig.read(t, target, "alice")
			wantStatus(t, "read "+target, response, http.StatusOK)
			answered := decodeBody[page[shapedComment]](t, response)
			if answered.Total != listed.size || len(answered.Items) != limit {
				t.Fatalf("%s: a total of %d and %d comments, want %d and %d", listed.name, answered.Total, len(answered.Items), listed.size, limit)
			}
			onPage := func(id *string) bool {
				return id != nil && slices.ContainsFunc(answered.Items, func(row shapedComment) bool { return row.ID == *id })
			}
			reply, quote := answered.Items[4], answered.Items[6]
			if reply.ReplyTo == nil || onPage(reply.ReplyTo) {
				t.Fatalf("%s: the page's fifth comment answers %v, want a head off the page", listed.name, reply.ReplyTo)
			}
			if quoted := listseed.ID(listed.name, quotedByTheSeventh); quote.ReplyBlock == nil || quote.ReplyBlock.Text != fmt.Sprintf("Comment %d", quotedByTheSeventh) || onPage(&quoted) || *quote.ReplyTo == quoted {
				t.Fatalf("%s: the page's seventh comment quotes %+v, want the reply Comment %d, off the page", listed.name, quote.ReplyBlock, quotedByTheSeventh)
			}
			reads.log(t, target)
			costs[index] = costOf(reads)
			for _, over := range commentPageOverreads(reads, listed.statement, answered.Items, limit) {
				t.Errorf("%s: %s", listed.name, over)
			}
			scanning := commentPageQuery(`select id from comments where ` + listed.column + `::text || '' = $3 and body <> '' order by created_at, id`)
			scanned := measured("read the page with a scan of the table", func(ctx context.Context, database *store.Store) error {
				_, err := database.Pool.Exec(ctx, scanning, limit, offset, listed.owner)
				return err
			})
			if over := commentPageOverreads(scanned, scanning, answered.Items, limit); len(over) != 4 {
				t.Errorf("control: a page of %s read with a scan of the table is over the bounds in %q, want the request and the statement over on both plans", listed.name, over)
			}

			var heads []string
			for _, row := range answered.Items {
				if row.ReplyTo != nil {
					heads = append(heads, *row.ReplyTo)
				}
			}
			threads[index] = costs[index].plus(costOf(measured("read the page's whole threads", func(ctx context.Context, database *store.Store) error {
				_, err := database.Pool.Exec(ctx, `select c.body from comments c where c.reply_to = any($1::uuid[])`, heads)
				return err
			})))
			if listed.ask != nil {
				details[index] = costs[index].plus(costOf(measured("read the document with its approval request", func(ctx context.Context, database *store.Store) error {
					_, err := served.loadArtifact(ctx, database.Pool, listed.owner)
					return err
				})))
			}
		}
		t.Logf("a page of %d reads %+v rows of comments in %s of %d, and %+v in %s of %d", limit, costs[0], pair[0].name, shorter, costs[1], pair[1].name, longer)
		if costs[0] != costs[1] {
			t.Errorf("the page reads %+v rows of comments in %s and %+v in %s, want the same", costs[0], pair[0].name, costs[1], pair[1].name)
		}
		if least := min(costs[1].custom, costs[1].generic); least < limit {
			t.Errorf("the page reads %d rows of comments, fewer than its own %d, so the measure misses them", least, limit)
		}
		if threads[0].custom >= threads[1].custom || threads[0].generic >= threads[1].generic {
			t.Errorf("control: with its whole threads the page reads %+v rows of comments in %s and %+v in %s, want more in the longer", threads[0], pair[0].name, threads[1], pair[1].name)
		}
		if pair[0].ask != nil && (details[0].custom >= details[1].custom || details[0].generic >= details[1].generic) {
			t.Errorf("control: with the approval request's replies the page reads %+v rows of comments in %s and %+v in %s, want more in the longer", details[0], pair[0].name, details[1], pair[1].name)
		}
	}

	filtered := pairs[0][0]
	target := fmt.Sprintf("%s?artifact=%s&limit=%d&offset=100", filtered.path, *filtered.spec, limit)
	response, reads := rig.read(t, target, "alice")
	wantStatus(t, "read "+target, response, http.StatusOK)
	if answered := decodeBody[page[shapedComment]](t, response); answered.Total != shorter/5 || len(answered.Items) != limit {
		t.Fatalf("%s: a total of %d and %d comments, want %d and %d", target, answered.Total, len(answered.Items), shorter/5, limit)
	}
	reads.log(t, target)
	for _, plan := range reads.plans() {
		if read := plan.reads.heap(commentsTable); read > 2*shorter+limit {
			t.Errorf("%s read %d rows of comments on its %s, more than its issue's %d for the total and for the page and its own %d", target, read, plan.name, shorter, limit)
		}
	}
}

// TestEveryV2ListPageWalkAnswersTheWholeListOnce: a walk of the pages of 200 of person-0's marks,
// of the issue's comments and of the document's comments, concatenated, is the whole list the base
// answers (its frozen statements), in its order, each item once, and every page says the same
// total.
func TestEveryV2ListPageWalkAnswersTheWholeListOnce(t *testing.T) {
	t.Parallel()
	database, corpus := listPagesTemplate.open(t)
	handler, _, _ := newTestServer(t, testServerOptions{store: database})
	walk := func(what, path, login string, total int, read func(*httptest.ResponseRecorder) int) int {
		pages := 0
		for offset := 0; offset < total; offset += maxListLimit {
			target := fmt.Sprintf("%slimit=%d&offset=%d", path, maxListLimit, offset)
			response := dispatchRequest(t, handler, http.MethodGet, target, nil, login)
			if response.Code != http.StatusOK {
				t.Fatalf("%s: GET %s: status %d %s", what, target, response.Code, response.Body.String())
			}
			if got := read(response); got != total {
				t.Fatalf("%s: GET %s says the total is %d, want %d", what, target, got, total)
			}
			pages++
		}
		return pages
	}

	person := corpus.People[0]
	marks := frozenMarks(t, database, person.Login)
	var walkedMarks []listedMark
	pages := walk(person.Login+"'s marks", "/api/v2/me/marks?", person.Login, len(marks), func(response *httptest.ResponseRecorder) int {
		page := decodeBody[marksPage](t, response)
		walkedMarks = append(walkedMarks, page.listed()...)
		return page.Total
	})
	t.Logf("%d pages walked %d of %s's marks", pages, len(walkedMarks), person.Login)
	if !slices.Equal(walkedMarks, marks) {
		t.Errorf("the walk of %s's marks answered %d marks, want the base's %d: %s", person.Login, len(walkedMarks), len(marks), firstItemDifference(walkedMarks, marks))
	}

	for _, list := range commentLists(t, database, corpus) {
		var walked []string
		pages := walk(list.name, list.path, "alice", len(list.ids), func(response *httptest.ResponseRecorder) int {
			page := decodeBody[commentsPage](t, response)
			walked = append(walked, page.ids()...)
			return page.Total
		})
		t.Logf("%d pages walked %d of %s", pages, len(walked), list.name)
		if !slices.Equal(walked, list.ids) {
			t.Errorf("the walk of %s answered %d comments, want the base's %d: %s", list.name, len(walked), len(list.ids), firstItemDifference(walked, list.ids))
		}
	}
}
