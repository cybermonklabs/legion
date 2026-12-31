//go:build testhooks

package apitest

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/listseed"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

type seededTemplate struct {
	key              string
	sizes            func() listseed.Sizes
	corpus           listseed.Corpus
	seeded, vacuumed time.Duration
	vacuums          int
}

var (
	ListPagesTemplate = &seededTemplate{key: "the list pages' corpus (listseed.TestSizes)", sizes: listseed.TestSizes}
	RosterTemplate    = &seededTemplate{key: "the agents rows' roster corpus (rosterSizes)", sizes: rosterSizes}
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

const ListPagesTemplateBeforeTests = "DISPATCH_TEST_LIST_PAGES_TEMPLATE_BEFORE_TESTS"

func ListPagesFrom(beforeTests string) []storetest.From {
	if beforeTests == "" {
		return nil
	}
	return []storetest.From{{Key: ListPagesTemplate.key, Migrate: ListPagesTemplate.build}}
}

func rosterSizes() listseed.Sizes {
	few := listseed.Person{Threads: 4, ThreadSessions: 2, IssueMarks: 2, DocumentMarks: 2, ThreadMarks: 2, MessageMarks: 1, AskMarks: 2}
	return listseed.Sizes{
		Sessions: 300, SessionEvents: 100, Asks: 20, IssueComments: 50, IssueEvents: 50, DocumentComments: 50,
		People: []listseed.Person{few, few, few},
	}
}

func (s *seededTemplate) Open(t *testing.T) (*store.Store, listseed.Corpus) {
	t.Helper()
	if name, _, _ := strings.Cut(t.Name(), "/"); s == ListPagesTemplate && !slices.Contains(listPagesTests, name) {
		t.Fatalf("%s opens %s, which TestMain makes before the access cases: add %s to listPagesTests and a membership file under api/test_membership/access_cases/", name, s.key, name)
	}
	var database *store.Store
	if s == ListPagesTemplate {
		database = storetest.OpenFrom(t, s.key, s.build)
	} else {
		database = storetest.OpenFilled(t, storetest.Filled{Key: s.key, Fill: s.Fill})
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
	return s.Fill(ctx, database)
}

func (s *seededTemplate) Fill(ctx context.Context, database *store.Store) error {
	began := time.Now()
	corpus, err := listseed.Seed(ctx, database.Pool, s.sizes())
	if err != nil {
		return err
	}
	s.seeded = time.Since(began)
	began = time.Now()
	if s.vacuums, err = VacuumUntilAllVisible(ctx, database.Pool); err != nil {
		return fmt.Errorf("vacuum the template: %w", err)
	}
	s.vacuumed = time.Since(began)
	s.corpus = corpus
	return nil
}

func VacuumUntilAllVisible(ctx context.Context, pool *store.Pool, tables ...string) (int, error) {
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

func ListenerAnswer(t *testing.T, roster []envoy.Session) string {
	t.Helper()
	encoded, err := json.Marshal(roster)
	if err != nil {
		t.Fatalf("encode the listener's answer: %v", err)
	}
	return string(encoded)
}

type AgentsPage struct {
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

func (row agentRow) Position() string { return RosterRow{row.LastSeen, row.SessionID}.Position() }

type RosterRow struct {
	LastSeen  int64
	SessionID string
}

func (row RosterRow) Position() string {
	return time.UnixMilli(row.LastSeen).UTC().Format("2006-01-02T15:04:05.000Z07:00") + "," + row.SessionID
}

func AgentRowsOf(t *testing.T, items []json.RawMessage) []agentRow {
	t.Helper()
	rows := make([]agentRow, len(items))
	for index, item := range items {
		if err := json.Unmarshal(item, &rows[index]); err != nil {
			t.Fatalf("decode agents row %d: %v", index, err)
		}
	}
	return rows
}

func SessionIDsOf(rows []agentRow) []string {
	ids := make([]string, len(rows))
	for index, row := range rows {
		ids[index] = row.SessionID
	}
	return ids
}

const (
	AgentActivityTable = "agent_activity"
	AgentUnreadTable   = "user_agent_unread"
)

const FrozenStoreRoster = `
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

func ChangedRoster(roster []envoy.Session, label string) []envoy.Session {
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

func FirstItemDifference[T comparable](got, want []T) string {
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
