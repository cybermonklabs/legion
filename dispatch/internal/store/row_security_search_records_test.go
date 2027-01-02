//go:build testhooks

package store

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/internal/testkit/testwait"
)

const (
	searchingSession  = "searching-session"
	searchBeforePlace = "96000000-0000-4000-8000-000000000001"
	searchAfterPlace  = "96000000-0000-4000-8000-000000000002"

	insertSessionSearch = `insert into search_records
		(id, searched_at, source, caller_kind, caller_id, client, words, words_cut, filters, keywords_only, page_limit,
		page_offset, total, broadened, shape, result_kinds, result_ids, steps, total_us, status, pipeline_version)
		values ($1, '2026-01-02', '/api/v2/search-results', 'session', '` + searchingSession + `', 'client', 'needle', false,
		'{"projects":["ALPHA"],"project_count":1}', true, 10, 0, 1, false, 'shape', '{issue}', '{ALPHA-1}', '[]', 12, 'ok', 'pipeline')`
	insertOpenedHit = `insert into search_opened_hits (search_id, rank, kind, item_id) values ($1, 1, 'issue', 'ALPHA-1')`
)

func openSearchingSessionStore(t *testing.T) *Store {
	t.Helper()
	database := openTestStore(t)
	for _, project := range []string{"ALPHA", "BETA"} {
		plant(t, database, "projects", map[string]any{"key": project})
	}
	if _, err := RecordSessionUse(t.Context(), database.Pool, SessionUse{Session: searchingSession, Person: "carol"}); err != nil {
		t.Fatal(err)
	}
	requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(t) from agent_sessions t`), `{"project_key":null}`)
	changeRow(t, database, `insert into key_fills (table_name, started_at) values ('search_records', now())
		on conflict (table_name) do update set started_at = excluded.started_at`)
	return database
}

func placeSearchingSession(t *testing.T, database *Store) {
	t.Helper()
	if _, err := RecordSessionUse(t.Context(), database.Pool, SessionUse{
		Session: searchingSession, Person: "carol", Project: "BETA", Projects: []string{"BETA"}, Broker: true,
	}); err != nil {
		t.Fatal(err)
	}
	requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(t) from agent_sessions t`), `{"project_key":"BETA"}`)
}

func requireSearchKeys(t *testing.T, database *Store, search, want string) {
	t.Helper()
	requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(t) from search_records t where id = $1`, search), want)
	requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(t) from search_opened_hits t where search_id = $1`, search), want)
}

func TestASearchRecordKeepsTheProjectItsSessionHadWhenItWasWritten(t *testing.T) {
	t.Parallel()
	database := openSearchingSessionStore(t)
	changeRow(t, database, insertSessionSearch, searchBeforePlace)
	placeSearchingSession(t, database)
	changeRow(t, database, insertSessionSearch, searchAfterPlace)
	changeRow(t, database, insertOpenedHit, searchBeforePlace)
	changeRow(t, database, insertOpenedHit, searchAfterPlace)

	requireSearchKeys(t, database, searchBeforePlace, `{"maker_key":"session:`+searchingSession+`", "maker_project_key":null}`)
	requireSearchKeys(t, database, searchAfterPlace, `{"maker_key":"session:`+searchingSession+`", "maker_project_key":"BETA"}`)
	requireRowSecurityExpectedKeys(t, database, []string{"search_records", "search_opened_hits"})

	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `set local session_replication_role = replica`); err != nil {
			return err
		}
		_, err := tx.Exec(t.Context(), `update search_records set maker_key = 'session:another' where id = $1`, searchBeforePlace)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if rows := countRowSecurityRows(t, database, "search_records", rowSecurityExpectedKeyDifferenceSQL(rowSecurityMetadataOf(t, "search_records"))); rows != 1 {
		t.Errorf("%d search records hold other keys than expected after one took another maker, want 1", rows)
	}
}

func TestASearchWithoutAProjectFilterSaysSo(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	contentSearchRecordKeyCase().Seed(t, database)
	const search = "40000000-0000-4000-8000-000000000001"
	for _, filters := range []struct{ given, want string }{
		{`{"projects":["ALPHA"],"project_count":1}`, `{"filter_project_keys":["ALPHA"],"names_project":true}`},
		{`{"number_project":"ALPHA"}`, `{"filter_project_keys":["ALPHA"],"names_project":false}`},
		{`{}`, `{"filter_project_keys":[],"names_project":false}`},
	} {
		changeRow(t, database, `update search_records set filters = $1::jsonb`, filters.given)
		requireSearchKeys(t, database, search, filters.want)
	}
	requireRowSecurityExpectedKeys(t, database, []string{"search_records", "search_opened_hits"})
}

func TestAnUnfilledSearchRecordTakesItsSessionsProjectOfNow(t *testing.T) {
	t.Parallel()
	database := openSearchingSessionStore(t)
	changeRow(t, database, insertSessionSearch, searchBeforePlace)
	changeRow(t, database, insertOpenedHit, searchBeforePlace)
	stripRowSecurityProtection(t, database, []string{"search_records", "search_opened_hits"})
	placeSearchingSession(t, database)

	requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(k) from search_records t
		cross join lateral (`+rowSecurityMetadataOf(t, "search_records").ExpectedKeys+`) k`), `{"key_maker_project_key":"BETA"}`)
	fillRowSecurityKeys(t, database)
	requireSearchKeys(t, database, searchBeforePlace, `{"maker_key":"session:`+searchingSession+`", "maker_project_key":"BETA"}`)
	requireRowSecurityExpectedKeys(t, database, []string{"search_records", "search_opened_hits"})
}

func TestTheFirstKeysOfASearchLeaveItsOpenedHitsForTheirOwnFill(t *testing.T) {
	t.Parallel()
	database := openSearchingSessionStore(t)
	fillClock(t, database)
	changeRow(t, database, insertSessionSearch, searchBeforePlace)
	changeRow(t, database, `insert into search_opened_hits (search_id, rank, kind, item_id)
		select $1, n, 'issue', 'ALPHA-' || n from generate_series(1, 80) n`, searchBeforePlace)
	stripRowSecurityProtection(t, database, []string{"search_records", "search_opened_hits"})
	changeRow(t, database, `delete from key_fills where table_name = 'search_opened_hits'`)
	var records, hits keyFill
	for _, fill := range rowSecurityKeyFills() {
		switch fill.table {
		case "search_records":
			records = fill
		case "search_opened_hits":
			hits = fill
		}
	}
	if err := database.fillKeys(t.Context(), discardLog, RowSecurityClasses, []keyFill{records}); err != nil {
		t.Fatal(err)
	}
	contentWant(t, database, `select count(*)::text from search_opened_hits where maker_key is null`, "80")
	requireRowSecurityExpectedKeys(t, database, []string{"search_records"})
	if err := database.fillKeys(t.Context(), discardLog, RowSecurityClasses, []keyFill{hits}); err != nil {
		t.Fatal(err)
	}
	contentWant(t, database, `select count(*)::text from search_opened_hits where maker_key = 'session:`+searchingSession+`'`, "80")
	requireRowSecurityExpectedKeys(t, database, []string{"search_records", "search_opened_hits"})
	changeRow(t, database, `update search_records set filters = '{"projects":["BETA"],"project_count":1}' where id = $1`, searchBeforePlace)
	contentWant(t, database, `select count(*)::text from search_opened_hits where filter_project_keys = '{BETA}'`, "80")
}

var insertSearchOf = strings.Replace(insertSessionSearch, "'"+searchingSession+"'", "$2", 1)

// TestASearchOfAnAgentWaitsForItsProject: before the fill nobody may have recorded the agent, or known its project, so its
// record and the hits opened from it stay without a maker. The fill makes the agents' rows first. An agent that is then
// still without a row is unknown, and only a reader who sees every project, or that agent, reads its searches once
// something is private. The control's stamp decides at once.
func TestASearchOfAnAgentWaitsForItsProject(t *testing.T) {
	t.Parallel()
	searches := map[string]string{
		"placed":   "96000000-0000-4000-8000-000000000011",
		"unplaced": "96000000-0000-4000-8000-000000000012",
		"unknown":  "96000000-0000-4000-8000-000000000013",
	}
	for _, stamp := range []struct {
		name   string
		waits  bool
		placed string
	}{
		{"the stamp waits", true, `"BETA"`},
		{"control: a stamp that does not wait", false, `"*"`},
	} {
		t.Run(stamp.name, func(t *testing.T) {
			t.Parallel()
			database := openTestStore(t)
			fillClock(t, database)
			for _, project := range []string{"ALPHA", "BETA"} {
				plant(t, database, "projects", map[string]any{"key": project})
			}
			changeRow(t, database, `delete from key_fills`)
			if !stamp.waits {
				var definition string
				if err := database.Pool.QueryRow(t.Context(), `select pg_get_functiondef('public.dispatch_stamp_search_record()'::regprocedure)`).Scan(&definition); err != nil {
					t.Fatal(err)
				}
				const waiting = "if coalesce(new.maker_project_key, '*') = '*' and "
				if strings.Count(definition, waiting) != 1 {
					t.Fatalf("the stamp does not wait in one place:\n%s", definition)
				}
				changeRow(t, database, strings.Replace(definition, waiting, "if false and ", 1))
			}
			for agent, search := range searches {
				changeRow(t, database, insertSearchOf, search, agent)
				changeRow(t, database, insertOpenedHit, search)
				if stamp.waits {
					requireSearchKeys(t, database, search, `{"maker_key":null, "maker_project_key":null}`)
				}
			}
			plantEntries(t, database, "placed", "BETA")
			plantEntries(t, database, "unplaced", "")

			if err := database.fillKeys(t.Context(), discardLog, RowSecurityClasses, rowSecurityKeyFills()); err != nil {
				t.Fatal(err)
			}
			requireSearchKeys(t, database, searches["placed"], `{"maker_key":"session:placed", "maker_project_key":`+stamp.placed+`}`)
			if !stamp.waits {
				return
			}
			requireSearchKeys(t, database, searches["unplaced"], `{"maker_key":"session:unplaced", "maker_project_key":null}`)
			requireSearchKeys(t, database, searches["unknown"], `{"maker_key":"session:unknown", "maker_project_key":"*"}`)
			requireRowSecurityExpectedKeys(t, database, []string{"search_records", "search_opened_hits"})
			contentWant(t, database, `select string_agg(table_name || ' ' || unsourced, ', ') from key_fills where table_name in ('search_records', 'search_opened_hits') and unsourced is not null`, "search_records 1")
			if done, err := database.KeyFillsDone(t.Context()); err != nil || !done {
				t.Errorf("KeyFillsDone answers %t (%v), want true", done, err)
			}
			const late = "96000000-0000-4000-8000-000000000014"
			changeRow(t, database, insertSearchOf, late, "never recorded")
			requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(t) from search_records t where id = $1`, late), `{"maker_key":"session:never recorded", "maker_project_key":"*"}`)
			changeRow(t, database, `delete from search_records where id = $1`, late)

			for _, reader := range []struct{ name, projects, session, want string }{
				{"a full member outside BETA", "{ALPHA}", "null::text", "unplaced"},
				{"a full member who sees every project", "{ALPHA,BETA}", "null::text", "placed unknown unplaced"},
				{"the unknown agent itself", "{ALPHA}", "'unknown'", "unknown unplaced"},
			} {
				for _, table := range []string{"search_records", "search_opened_hits"} {
					predicate, err := RowSecurityPredicate(RowSecurityClasses, table, "t", RowSecurityViewer{
						Projects: "'" + reader.projects + "'::text[]", Open: "true", Parties: "'{}'::text[]", Session: reader.session})
					if err != nil {
						t.Fatal(err)
					}
					contentWant(t, database, `select coalesce(string_agg(substring(t.maker_key from 9), ' ' order by t.maker_key), '') from `+table+` t where `+predicate, reader.want)
				}
			}
		})
	}
}

// TestASearchWithoutAProjectFilterStaysWithItsMaker: such a search can show words and items of every project that its maker
// sees. A number that was looked up in one project is no filter. A search that an agent made for a person is the agent's too,
// but while a project is private a person's own search without a project filter is not its agents', and a limited person's
// agent keeps the searches of that person that name projects, and while nothing is private its number alone too. A limited
// reader keeps its own search without a project filter, the person's where it names no session, the agent's own and the one
// that the agent made for the person, as the server's rule of a hit it opened has it. Another agent of the limited person
// reads neither of the first agent's, and no agent of the limited person reads the person's own.
func TestASearchWithoutAProjectFilterStaysWithItsMaker(t *testing.T) {
	t.Parallel()
	database := openSearchingSessionStore(t)
	names := map[string]string{}
	for i, search := range []struct{ name, kind, caller, filters, acting string }{
		{"an agent's", "session", searchingSession, `{}`, ""},
		{"filtered", "user", "carol", `{"projects":["ALPHA"],"project_count":1}`, ""},
		{"filtered to BETA", "user", "carol", `{"projects":["BETA"],"project_count":1}`, ""},
		{"number alone", "user", "carol", `{"number_project":"ALPHA"}`, ""},
		{"unfiltered", "user", "carol", `{}`, ""},
		{"by the agent for her", "user", "carol", `{}`, searchingSession},
	} {
		id := fmt.Sprintf("96000000-0000-4000-8000-0000000001%02d", i)
		names[id] = search.name
		changeRow(t, database, insertSessionSearch, id)
		changeRow(t, database, insertOpenedHit, id)
		changeRow(t, database, `update search_records set caller_kind = $2, caller_id = $3, filters = $4::jsonb, acting_session = nullif($5, '') where id = $1`, id, search.kind, search.caller, search.filters, search.acting)
	}
	every := []string{"an agent's", "by the agent for her", "filtered", "filtered to BETA", "number alone", "unfiltered"}
	for _, state := range []struct {
		visibility string
		readers    map[string]Viewer
		want       map[string][]string
	}{
		{"private", map[string]Viewer{
			"a full member outside BETA":         {Person: "dave", Open: true, Sees: []string{"ALPHA"}},
			"a reader of every project":          {Person: "erin", Open: true, Sees: []string{"ALPHA", "BETA"}},
			"the maker":                          {Person: "carol", Open: true, Sees: []string{"ALPHA"}},
			"the maker as a limited member":      {Person: "carol", Sees: []string{"ALPHA"}},
			"the agent itself":                   {Session: searchingSession, Open: true, Sees: []string{"ALPHA"}},
			"an agent of the maker":              {Person: "carol", Session: searchingSession, Open: true, Sees: []string{"ALPHA"}},
			"a limited maker's agent":            {Person: "carol", Session: searchingSession, Sees: []string{"ALPHA"}},
			"another agent of the limited maker": {Person: "carol", Session: "another-session", Sees: []string{"ALPHA"}},
		}, map[string][]string{
			"a full member outside BETA":         {"filtered"},
			"a reader of every project":          every,
			"the maker":                          {"by the agent for her", "filtered", "number alone", "unfiltered"},
			"the maker as a limited member":      {"by the agent for her", "filtered", "number alone", "unfiltered"},
			"the agent itself":                   {"an agent's", "by the agent for her", "filtered"},
			"an agent of the maker":              {"an agent's", "by the agent for her", "filtered"},
			"a limited maker's agent":            {"an agent's", "by the agent for her", "filtered"},
			"another agent of the limited maker": {"filtered"},
		}},
		{"public", map[string]Viewer{
			"a full member":                      {Person: "dave", Open: true},
			"a limited member":                   {Person: "dave", Sees: []string{"ALPHA"}},
			"a limited maker's agent":            {Person: "carol", Session: searchingSession, Sees: []string{"ALPHA"}},
			"another agent of the limited maker": {Person: "carol", Session: "another-session", Sees: []string{"ALPHA"}},
		}, map[string][]string{"a full member": every, "a limited member": {}, "a limited maker's agent": {"an agent's", "by the agent for her", "filtered", "number alone"},
			"another agent of the limited maker": {"filtered", "number alone"}}},
	} {
		changeRow(t, database, `update projects set visibility = $1 where key = 'BETA'`, state.visibility)
		for reader, viewer := range state.readers {
			readAsTextSearcher(t, database, viewer, func(tx pgx.Tx) {
				for table, key := range map[string]string{"search_records": "id", "search_opened_hits": "search_id"} {
					got := []string{}
					for _, id := range readNames(t, tx, `select `+key+`::text from public.`+table) {
						got = append(got, names[id])
					}
					if slices.Sort(got); !slices.Equal(got, state.want[reader]) {
						t.Errorf("with BETA %s, %s reads %q of %s, want %q", state.visibility, reader, got, table, state.want[reader])
					}
				}
			})
		}
	}
}

func TestTheKeyFillIsNotDoneBeforeBothSearchTables(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	if err := database.fillKeys(t.Context(), discardLog, RowSecurityClasses, rowSecurityKeyFills()); err != nil {
		t.Fatal(err)
	}
	changeRow(t, database, `update key_fills set done_at = null where table_name in ('search_records', 'search_opened_hits')`)
	left, err := keyFillsLeft(t.Context(), database.Pool)
	if want := []string{"the key fill of search_records has not ended", "the key fill of search_opened_hits has not ended"}; err != nil || !slices.Equal(left, want) {
		t.Errorf("without both tables the fill lacks %q (%v), want %q", left, err, want)
	}
}

// TestNothingThatReadsASessionIsFilledInARoundWithoutTheSessions: a row that is filled before its agent has a project would
// keep none. The stamps of the two search tables stand in a migration alone, so they are named here.
func TestNothingThatReadsASessionIsFilledInARoundWithoutTheSessions(t *testing.T) {
	t.Parallel()
	held := map[string]bool{"agent_sessions": true}
	RowSecurityClasses.holdDependents(held)
	reads := []string{"search_records", "search_opened_hits"}
	for _, fill := range rowSecurityKeyFills() {
		if slices.Contains(reads, fill.table) {
			continue
		}
		stamp, err := RowSecurityClasses.stampSQL(fill.table)
		if err != nil {
			t.Fatalf("the stamp of %s: %v", fill.table, err)
		}
		if strings.Contains(stamp, "public.agent_sessions") || strings.Contains(stamp, "public.dispatch_writer_keys(") {
			reads = append(reads, fill.table)
		}
	}
	for _, table := range []string{"messages", "message_deliveries", "comment_deliveries"} {
		if !slices.Contains(reads, table) {
			t.Errorf("the stamp of %s reads no session, so this test finds too few tables", table)
		}
	}
	for _, table := range reads {
		if !held[table] {
			t.Errorf("a round whose session steps failed goes on with %s", table)
		}
	}
}

func writeWhileItsSourceMoves(t *testing.T, database *Store, move func(context.Context, pgx.Tx) error, statement string) {
	t.Helper()
	ctx := testwait.Context(t)
	mover, moverPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
	if err := move(ctx, mover); err != nil {
		t.Fatal(err)
	}
	writer, writerPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
	written := startRowSecurityStatement(t, ctx, writer, statement, searchBeforePlace)
	if err, early := awaitBlockedBy(t, database, moverPID, writerPID, written); early {
		t.Fatalf("the write did not wait for its source: %v", err)
	}
	if err := mover.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the write after its source commits", written); err != nil {
		t.Fatal(err)
	}
	if err := writer.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

func readSearchSourcesAsTheyLock(t *testing.T, database *Store) {
	t.Helper()
	for name, source := range map[string]string{
		"dispatch_stamp_search_record":     "from public.agent_sessions s where s.id = new.caller_id",
		"dispatch_stamp_search_opened_hit": "from public.search_records r where r.id = new.search_id",
	} {
		var definition string
		if err := database.Pool.QueryRow(t.Context(), `select pg_get_functiondef(('public.' || $1 || '()')::regprocedure)`, name).Scan(&definition); err != nil {
			t.Fatal(err)
		}
		lock := "perform 1 " + source + " for key share;"
		if strings.Count(definition, lock) != 1 || strings.Count(definition, source+";") != 1 {
			t.Fatalf("%s does not lock its source in one statement and read it in the next:\n%s", name, definition)
		}
		definition = strings.Replace(definition, lock, "perform 1;", 1)
		changeRow(t, database, strings.Replace(definition, source+";", source+" for key share;", 1))
	}
}

// TestASearchStampReadsWhatCommittedWhileItWaited also locks the updated row: the update changes no unique key, so
// without that lock no stamp would wait for it.
func TestASearchStampReadsWhatCommittedWhileItWaited(t *testing.T) {
	t.Parallel()
	for _, stamp := range []struct {
		name          string
		earlier       bool
		maker, filter string
	}{
		{"as installed", false, `{"maker_project_key":"BETA"}`, `{"filter_project_keys":["BETA"]}`},
		{"with the lock and the read in one statement", true, `{"maker_project_key":null}`, `{"filter_project_keys":["ALPHA"]}`},
	} {
		open := func(t *testing.T) *Store {
			t.Helper()
			database := openSearchingSessionStore(t)
			if stamp.earlier {
				readSearchSourcesAsTheyLock(t, database)
			}
			return database
		}
		t.Run("a record, "+stamp.name, func(t *testing.T) {
			database := open(t)
			writeWhileItsSourceMoves(t, database, func(ctx context.Context, tx pgx.Tx) error {
				_, err := tx.Exec(ctx, recordSessionUse, searchingSession, "carol", "BETA", []string{"BETA"}, true, []string{})
				return err
			}, insertSessionSearch)
			requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(t) from search_records t`), stamp.maker)
		})
		t.Run("an opened hit, "+stamp.name, func(t *testing.T) {
			database := open(t)
			changeRow(t, database, insertSessionSearch, searchBeforePlace)
			writeWhileItsSourceMoves(t, database, func(ctx context.Context, tx pgx.Tx) error {
				if _, err := tx.Exec(ctx, `update search_records set filters = '{"projects":["BETA"],"project_count":1}' where id = $1`, searchBeforePlace); err != nil {
					return err
				}
				_, err := tx.Exec(ctx, `select 1 from search_records where id = $1 for update`, searchBeforePlace)
				return err
			}, insertOpenedHit)
			requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(t) from search_opened_hits t`), stamp.filter)
		})
	}
}

func TestTheSearchStampsRunAsTheOwnerAndStayPrivate(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	for _, name := range []string{"dispatch_stamp_search_record", "dispatch_stamp_search_opened_hit"} {
		var definer, volatile, pinned, public, reader, request bool
		if err := database.Pool.QueryRow(t.Context(), `select p.prosecdef, p.provolatile = 'v',
			coalesce(p.proconfig = array['search_path=pg_catalog, public, pg_temp'], false),
			has_function_privilege('public'::name, p.oid, 'EXECUTE'),
			has_function_privilege($2::name, p.oid, 'EXECUTE'),
			has_function_privilege($3::name, p.oid, 'EXECUTE')
			from pg_catalog.pg_proc p where p.oid = ('public.' || $1 || '()')::regprocedure`,
			name, LimitedReaderRole, RequestRole).Scan(&definer, &volatile, &pinned, &public, &reader, &request); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !definer || !volatile || !pinned || public || reader || request {
			t.Errorf("%s definer=%t volatile=%t pinned=%t EXECUTE PUBLIC=%t read login=%t request=%t, want true/true/true/false/false/false",
				name, definer, volatile, pinned, public, reader, request)
		}
	}
}

func contentSearchRecordKeyCase() rowSecurityKeyCase {
	return rowSecurityKeyCase{
		Name:   "search-filter-maker-and-opened-hit",
		Tables: []string{"search_records", "search_opened_hits"},
		Seed: func(t *testing.T, database *Store) {
			seedContentProjects(t, database)
			contentExec(t, database, `insert into search_records (id, searched_at, source, caller_kind, caller_id, client, words, words_cut, filters, keywords_only, page_limit, page_offset, total, broadened, shape, result_kinds, result_ids, steps, total_us, status, pipeline_version) values ('40000000-0000-4000-8000-000000000001', '2026-01-02', '/api/v2/search-results', 'user', 'carol', 'surface-client', 'needle words', false, '{"projects":["ALPHA","BETA"],"number_project":"ALPHA","project_count":3}', true, 10, 0, 1, false, 'surface-shape', '{issue}', '{KEYCASE-1}', '[]', 12, 'ok', 'surface-pipeline')`)
			contentExec(t, database, `insert into search_opened_hits (search_id, rank, kind, item_id) values ('40000000-0000-4000-8000-000000000001', 1, 'issue', 'KEYCASE-1')`)
		},
		Move: func(t *testing.T, database *Store) {
			contentExec(t, database, `update search_records set filters = '{"projects":["GAMMA"],"project_count":1}', caller_id = 'dave'`)
		},
		WriteOld: func(t *testing.T, database *Store) {
			contentExec(t, database, `update search_records set words = 'updated needle words'`)
			contentExec(t, database, `update search_opened_hits set rank = 2`)
		},
		Verify: func(t *testing.T, database *Store, phase string) {
			want := "{ALPHA,BETA} true true person:carol"
			if phase == "moved" {
				want = "{GAMMA} false true person:dave"
			}
			for _, table := range []string{"search_records", "search_opened_hits"} {
				contentWant(t, database, `select filter_project_keys::text || ' ' || filter_projects_truncated::text || ' ' || names_project::text || ' ' || maker_key from `+table, want)
			}
			words := "needle words"
			if phase == "old-write" {
				words = "updated needle words"
			}
			contentWant(t, database, `select words from search_records`, words)
			contentWant(t, database, `select item_id from search_opened_hits`, "KEYCASE-1")
		},
	}
}
