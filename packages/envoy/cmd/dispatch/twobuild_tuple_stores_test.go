//go:build twobuild && testhooks

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The release before and this build each write one history to a store of their own. After each step both stores answer
// the same, now and at the end of each step: to a reader of every tuple, to one who may not read the event of some
// tuples, and to one who sees a block and not the block that holds it. Ids, times and events differ between the stores,
// so each is compared by its name: a block by its text, a time by its step, an event by its type and its place in its
// owner's log. The store of this build lacks only the states, the joins and the writers that another row holds.
func TestTwoBuildsAnswerOneHistoryFromStoresOfTheirOwnAlike(t *testing.T) {
	t.Parallel()
	stores := openTupleStores(t)
	stores.writeDocuments(t, uploadsHistory(t, holdingBlocks()+tupleSubject+tupleBack+tupleLeaver+tupleTyped))
	stores.settledStep(t, "a block moves into another", uploadsHistory(t, holdingBlocks(tupleSubject)+tupleBack+tupleLeaver+tupleTyped))
	stores.settledStep(t, "two blocks go", uploadsHistory(t, holdingBlocks(tupleSubject)+tupleTyped))
	stores.settledStep(t, "one of them comes back to its place", uploadsHistory(t, holdingBlocks(tupleSubject)+tupleBack+tupleTyped))
	stores.settledStep(t, "it goes again", uploadsHistory(t, holdingBlocks(tupleSubject)+tupleTyped))
	stores.settledStep(t, "it comes back to another place", uploadsHistory(t, holdingBlocks(tupleSubject, tupleBack)+tupleTyped))
	stores[1].requireOnlyWhatAnotherRowHoldsIsMissing(t)
	stores[1].requireAHiddenPlacementIsReadForItsBlock(t)
	requireBlockValuesLine(t, runTwoBuildStoreCensus(t, stores[1].builds), "rows_without_a_node=0", "nodes_without_a_row=0")
	stores.requireOnePast(t)
}

func tupleReaderClock(t *testing.T, scope string) func(string) {
	t.Helper()
	if t.Name() != "TestTwoBuildsAnswerEachReaderAlikeWhoeverMaySeeTheBlocks" {
		return func(string) {}
	}
	return twoBuildFixtureClock(t, scope)
}

// Each store answers the same where a reader loses a block, gets it back or loses the whole document, and where a
// comment and a finding point at one.
func TestTwoBuildsAnswerEachReaderAlikeWhoeverMaySeeTheBlocks(t *testing.T) {
	t.Parallel()
	phase := tupleReaderClock(t, "reader visibility case")
	stores := openTupleStores(t)
	phase("open stores and seed projects")
	stores.writeDocuments(t, uploadsHistory(t, holdingBlocks()+tupleSubject+tupleBack+tupleLeaver+tupleTyped))
	stores.settledStep(t, "a block moves into another and two go", uploadsHistory(t, holdingBlocks(tupleSubject)+tupleTyped))
	stores.settledStep(t, "one of them comes back to another place", uploadsHistory(t, holdingBlocks(tupleSubject, tupleBack)+tupleTyped))
	stores.settledStep(t, "a comment and a finding point at a block", func(held *tupleStore) {
		target := "dispatch://" + held.issues[1] + "/spec#b-r1"
		held.process.call(t, http.MethodPost, "/api/v2/issues/"+held.issues[1]+"/comments",
			jsonBody(t, map[string]any{"body": "- See " + target + ".\n- And dispatch://" + held.issues[0] + "/spec#b-r1.\n"}), http.StatusCreated)
		held.process.call(t, http.MethodPost, "/api/v2/issues/"+held.issues[1]+"/lenses",
			jsonBody(t, map[string]any{"on": target, "kind": "trade-off", "findings": []string{"One store halves the writes."}}), http.StatusCreated)
	})
	phase("document and graph writes")
	stores[1].requireEachWriterIsHeldOrItsEvents(t)
	requireBlockValuesLine(t, runTwoBuildStoreCensus(t, stores[1].builds), "rows_without_a_node=0", "nodes_without_a_row=0")
	phase("write oracle and graph census")

	holderRow := func(held *tupleStore) string { return held.document(t, "history.md").refKey + "#holder" }
	stores.step(t, "its author alone may see the block that holds others", func(held *tupleStore) {
		migrateSQL(t, held.builds.database, `update projects set owner = 'alice', visibility = 'private' where key = $1`, held.closed)
		migrateSQL(t, held.builds.database, `update graph_nodes set visibility = $2, made_by = '{"kind":"user","id":"carol"}' where kind = 'block' and id = $1`, holderRow(held), graphstore.VisibilityAuthor)
	})
	stores.step(t, "everyone may see it again", func(held *tupleStore) {
		migrateSQL(t, held.builds.database, `update graph_nodes set visibility = $2 where kind = 'block' and id = $1`, holderRow(held), graphstore.VisibilityProject)
	})
	stores.step(t, "the document moves to the closed project", func(held *tupleStore) {
		migrateSQL(t, held.builds.database, `
			update graph_nodes set project_key = $2
			where kind = 'artifact' and id = $1 or kind = 'block' and split_part(id, '#', 1) = $1`, held.document(t, "history.md").refKey, held.closed)
	})
	phase("block and document visibility changes")
	stores.requireOnePast(t)
	phase("historical reads and comparison")
}

// The blocks of a document longer than one request indexes reach the store after their document's version, and are
// answered alike too.
func TestTwoBuildsAnswerBlocksThatJoinTheirDocumentLateAlike(t *testing.T) {
	t.Parallel()
	stores := openTupleStores(t)
	stores.writeDocuments(t, func(*tupleStore) {})
	var long strings.Builder
	for paragraph := range 2001 {
		fmt.Fprintf(&long, "Paragraph %d past the bound of one request.\n\n", paragraph)
	}
	long.WriteString(":::decision{#d1}\nThe long document takes the node store.\n:::\n")
	stores.step(t, "a document longer than one request indexes is written", func(held *tupleStore) {
		held.release = holdExcerptWorkerLeases(t, "the store of the "+held.name, held.builds.database, held.process)
		held.upload(t, held.issues[1], "long.md", long.String())
	})
	stores.settledStep(t, "its blocks join it later", func(held *tupleStore) { held.release() })
	stores[1].requireLateBlocksKeepTheirJoins(t, stores[1].requireOnlyWhatAnotherRowHoldsIsMissing(t))
	requireBlockValuesLine(t, runTwoBuildStoreCensus(t, stores[1].builds), "rows_without_a_node=0", "nodes_without_a_row=0")
	stores.requireOnePast(t)
}

// So are the blocks of a document that each build finds without nodes and fills.
func TestTwoBuildsAnswerBlocksThatABackfillGivesTheirNodesAlike(t *testing.T) {
	t.Parallel()
	stores := openTupleStores(t)
	stores.writeDocuments(t, func(held *tupleStore) {
		held.upload(t, held.issues[1], "older.md", ":::requirement{#o1}\nA block that a build before the store wrote.\n:::\n")
	})
	stores.step(t, "each build fills the blocks of a document that it finds without nodes", func(held *tupleStore) {
		held.release = holdExcerptWorkerLeases(t, "the store of the "+held.name, held.builds.database, held.process)
		for _, statement := range []string{
			`delete from graph_tuples t using artifacts a where a.id = $1::uuid and t.from_kind = 'block' and split_part(t.from_id, '#', 1) = a.ref_key`,
			`delete from graph_tuples t using artifacts a where a.id = $1::uuid and t.to_kind = 'block' and split_part(t.to_id, '#', 1) = a.ref_key`,
			`update document_blocks set node_kind = null, node_address = null, parent_block_id = null where artifact_id = $1::uuid`,
			`delete from graph_nodes n using artifacts a where a.id = $1::uuid and n.kind = 'block' and split_part(n.id, '#', 1) = a.ref_key`,
		} {
			migrateSQL(t, held.builds.database, statement, held.document(t, "older.md").id)
		}
		runCurrentCommand(t, held.builds, []int{0}, "backfill-graph-store")
	})
	stores.settledStep(t, "the index places those blocks", func(held *tupleStore) { held.release() })
	stores[1].requireOnlyWhatAnotherRowHoldsIsMissing(t)
	requireBlockValuesLine(t, runTwoBuildStoreCensus(t, stores[1].builds), "rows_without_a_node=0", "nodes_without_a_row=0")
	stores.requireOnePast(t)
}

const (
	tupleInner   = "\n:::callout{#inner kind=\"note\" title=\"\"}\nThe block that stands in another from the first.\n:::\n"
	tupleSubject = "\n:::callout{#subject kind=\"note\" title=\"\"}\nThe block that moves.\n:::\n"
	tupleBack    = "\n:::callout{#back kind=\"note\" title=\"\"}\nThe block that goes and comes back.\n:::\n"
	tupleLeaver  = "\n:::callout{#leaver kind=\"note\" title=\"\"}\nThe block that goes for good.\n:::\n"
	tupleTyped   = "\n:::requirement{#r1}\nEvery write is idempotent.\n:::\n\n:::check{#k1 surface=\"cli\" run=\"go test ./...\"}\nThe tests pass.\n:::\n"
)

func holdingBlocks(inner ...string) string {
	return "::::callout{#holder kind=\"note\" title=\"\"}\nThe block that holds others.\n" + tupleInner + strings.Join(inner, "") + "\n::::\n"
}

func uploadsHistory(t *testing.T, markdown string) func(*tupleStore) {
	return func(held *tupleStore) {
		for _, issue := range held.issues {
			held.upload(t, issue, "history.md", markdown)
		}
	}
}

type tupleStores [2]*tupleStore

func openTupleStores(t *testing.T) tupleStores {
	t.Helper()
	phase := tupleReaderClock(t, "reader visibility setup")
	build := openPreviousBuild(t)
	current := twoBuildCurrentBeside(t, build)
	phase("select binaries")
	dispatchSlots.reserve(t, 2)
	open, closed := uniqueProjectKey(t, "TUP"), uniqueProjectKey(t, "TUQ")
	phase("reserve slots and select project names")
	var stores tupleStores
	for index, binary := range []twoBuildExecutable{build.executable(), current} {
		builds := twoBuildsOn(t, build, binary, laneDatabaseAfter(t, build, current))
		requireEarlierBuildFirst(t, builds.database, build.commit)
		stores[index] = &tupleStore{builds: builds, open: open, closed: closed}
		phase(fmt.Sprintf("open fixture %d", index))
	}
	settings := map[string]string{blockIndexWakeSetting: "1", "DISPATCH_TEST_SETTLE_DELAY": "100ms"}
	stores[0].process = stores[0].builds.startPrevious(t, maps.Clone(settings))
	phase("start previous build")
	stores[1].process = stores[1].builds.startCurrent(t, maps.Clone(settings))
	phase("start current build")
	for _, held := range stores {
		held.name = held.builds.buildName(held.process)
		held.process.createProject(t, open, "Two stores' open project")
		held.process.createProject(t, closed, "Two stores' closed project")
		if err := held.builds.database.Pool.QueryRow(t.Context(), `select coalesce(max(seq), 0) from graph_tuples`).Scan(&held.floor); err != nil {
			t.Fatalf("read the newest tuple that the store of the %s holds before the history: %v", held.name, err)
		}
		held.endStep(t)
		phase("seed and take first cut through " + held.name)
	}
	return stores
}

func (s tupleStores) writeDocuments(t *testing.T, more func(*tupleStore)) {
	t.Helper()
	s.settledStep(t, "the documents are written", func(held *tupleStore) {
		spec := "An opening paragraph.\n\n:::requirement{#r1}\nA reader sees what it may see.\n:::\n"
		for _, project := range []string{held.closed, held.open} {
			issue, document := createDocument(t, held.process, project, "A document of two stores", spec)
			held.issues = append(held.issues, issue)
			held.add(t, document)
			spec += "\nIt rests on dispatch://" + issue + "/spec#b-r1.\n"
		}
		more(held)
	})
	if !slices.Equal(s[0].issues, s[1].issues) {
		t.Fatalf("the two stores hold the issues %v and %v, want the same keys", s[0].issues, s[1].issues)
	}
}

func (s tupleStores) step(t *testing.T, what string, write func(*tupleStore)) {
	t.Helper()
	phase := tupleReaderClock(t, "reader visibility step: "+what)
	for _, held := range s {
		write(held)
		phase("write through " + held.name)
	}
	s.compare(t, what)
	phase("compare current and previous cuts")
}

func (s tupleStores) settledStep(t *testing.T, what string, write func(*tupleStore)) {
	t.Helper()
	phase := tupleReaderClock(t, "reader visibility step: "+what)
	for _, held := range s {
		write(held)
		phase("write through " + held.name)
	}
	for _, held := range s {
		held.settle(t)
		phase("settle through " + held.name)
	}
	s.compare(t, what)
	phase("compare current and previous cuts")
}

func (s tupleStores) compare(t *testing.T, what string) {
	t.Helper()
	phase := tupleReaderClock(t, "reader visibility comparison: "+what)
	var answers [2][]string
	for index, held := range s {
		held.endStep(t)
		phase("complete cut through " + held.name)
		answers[index] = held.answers(t, len(held.cuts)-2)
		phase("read both cuts through " + held.name)
	}
	requireTheSameLines(t, "after the step "+what, s, answers)
}

func (s tupleStores) requireOnePast(t *testing.T) {
	t.Helper()
	phase := tupleReaderClock(t, "reader visibility past")
	var past [2][]string
	for index, held := range s {
		for cut := range held.cuts {
			past[index] = append(past[index], held.served(t, held.labels(t), cut)...)
		}
		phase("read all cuts through " + held.name)
	}
	requireTheSameLines(t, "at the end of each step, read after the last", s, past)
}

type tupleStore struct {
	builds       *twoBuilds
	process      *dispatchProcess
	name         string
	open, closed string
	floor        int64
	cuts         []asof.Cut
	issues       []string
	documents    []tupleDocument
	release      func()
}

type tupleDocument struct{ id, refKey, issue, slug, name string }

func (d tupleDocument) blocks() []string {
	switch d.name {
	case "history.md":
		return []string{"holder", "inner", "subject", "back", "leaver", "r1", "k1"}
	case "older.md":
		return []string{"o1"}
	case "long.md":
		return []string{"d1"}
	default:
		return []string{"r1"}
	}
}

func (s *tupleStore) add(t *testing.T, id string) {
	t.Helper()
	if slices.ContainsFunc(s.documents, func(held tupleDocument) bool { return held.id == id }) {
		return
	}
	document := tupleDocument{id: id}
	if err := s.builds.database.Pool.QueryRow(t.Context(), `select ref_key, issue_key, slug, name from artifacts where id = $1::uuid`, id).Scan(
		&document.refKey, &document.issue, &document.slug, &document.name); err != nil {
		t.Fatalf("read the document %s of the %s: %v", id, s.name, err)
	}
	s.documents = append(s.documents, document)
}

func (s *tupleStore) upload(t *testing.T, issue, name, markdown string) {
	t.Helper()
	id, _ := uploadVersionedDocument(t, s.process, issue, name, markdown)
	s.add(t, id)
}

func (s *tupleStore) document(t *testing.T, name string) tupleDocument {
	t.Helper()
	index := slices.IndexFunc(s.documents, func(held tupleDocument) bool { return held.issue == s.issues[1] && held.name == name })
	if index < 0 {
		t.Fatalf("the store of the %s holds no %s of %s: %+v", s.name, name, s.issues[1], s.documents)
	}
	return s.documents[index]
}

func (s *tupleStore) settle(t *testing.T) {
	t.Helper()
	for _, document := range s.documents {
		waitForSettlementOwed(t, s.builds.database, document.id, false)
	}
	wakeTwoBuildBlockIndex(t, s.builds.database)
	for _, document := range s.documents {
		awaitReferencesSettled(t, s.builds, document.id)
	}
	waitForNoOwnerOwedWindows(t, s.builds.database)
}

func (s *tupleStore) endStep(t *testing.T) {
	t.Helper()
	cut := databaseCutNow(t, s.builds.database)
	awaitDatabaseClockPast(t, s.builds.database, cut.Time())
	s.cuts = append(s.cuts, cut)
}

func (s *tupleStore) answers(t *testing.T, earlier int) []string {
	t.Helper()
	phase := tupleReaderClock(t, fmt.Sprintf("reader comparison components: %s cut %d", s.name, earlier))
	labels := s.labels(t)
	phase("load comparison labels")
	tuples := labels.lines(s.tuples(t, s.builds.database.Pool, storetest.StatedRowsSQL))
	phase("read tuples as the owner")
	apart := labels.lines(s.tuplesApartFromTheirEvents(t))
	requireTheSameLines(t, "to a reader of the open project's events alone", [2]*tupleStore{s, s}, [2][]string{tuples, apart})
	phase("read tuples without their event")
	unheld := labels.lines(s.tuplesApartFromTheHolder(t, storetest.SeenStatedRowsSQL))
	for index := range unheld {
		unheld[index] = "to one who may not see the block that holds others: " + unheld[index]
	}
	phase("read tuples without the holder")
	edges := s.edges(t, labels)
	phase("read reference edges and counts")
	now := s.served(t, labels, -1)
	phase("read current served views")
	past := s.served(t, labels, earlier)
	phase("read historical served views")
	return slices.Concat(tuples, unheld, edges, now, past)
}

type heldTuple struct {
	Seq                    int64
	FromKind, FromID, Kind string
	ToKind, ToID           string
	At                     time.Time
	Who                    string
	Event                  int64
	Asserted               bool
}

func (s *tupleStore) tuples(t *testing.T, q store.Queryer, stated string) []heldTuple {
	t.Helper()
	rows, err := q.Query(t.Context(), `
		select seq, from_kind, from_id, kind, to_kind, to_id, at, who::text, source_event, asserted from (`+stated+`) stated
		where seq > $1
		order by from_kind, from_id, kind, seq`, s.floor)
	if err != nil {
		t.Fatalf("read the tuples of the %s: %v", s.name, err)
	}
	tuples, err := pgx.CollectRows(rows, pgx.RowToStructByPos[heldTuple])
	if err != nil {
		t.Fatalf("read the tuples of the %s: %v", s.name, err)
	}
	return tuples
}

func (s *tupleStore) tuplesApartFromTheirEvents(t *testing.T) []heldTuple {
	t.Helper()
	tx := s.beginUnder(t, map[string]string{"events": `subject_project = '` + s.open + `'`})
	defer tx.Rollback(context.WithoutCancel(t.Context()))
	var unread int
	if err := tx.QueryRow(t.Context(), `
		select count(*) from graph_tuples t
		where t.seq > $1 and t.source_event <> 0 and not exists (select from events e where e.id = t.source_event)`, s.floor).Scan(&unread); err != nil || unread == 0 {
		t.Fatalf("%d tuples have an event that the reader may not read (%v), want some", unread, err)
	}
	return s.tuples(t, tx, storetest.SeenStatedRowsSQL)
}

func (s *tupleStore) tuplesApartFromTheHolder(t *testing.T, stated string) []heldTuple {
	t.Helper()
	tx := s.beginUnder(t, map[string]string{
		"graph_nodes":  `not (kind = 'block' and id like '%#holder')`,
		"graph_tuples": `not (from_kind = 'block' and from_id like '%#holder' or to_kind = 'block' and to_id like '%#holder')`,
	})
	defer tx.Rollback(context.WithoutCancel(t.Context()))
	return s.tuples(t, tx, stated)
}

func (s *tupleStore) beginUnder(t *testing.T, policies map[string]string) pgx.Tx {
	t.Helper()
	statements := []string{`set local lock_timeout = '300ms'`}
	for _, table := range slices.Sorted(maps.Keys(policies)) {
		statements = append(statements,
			`alter table `+table+` enable row level security`,
			`create policy of_the_reader on `+table+` for select to dispatch_app using (`+policies[table]+`)`)
	}
	begin := func() (pgx.Tx, error) {
		tx, err := s.builds.database.Pool.Begin(t.Context())
		if err != nil {
			return nil, err
		}
		err = storetest.LetReadersReadPlacements(t.Context(), tx)
		for _, statement := range append(statements, `set local role dispatch_app`) {
			if err == nil {
				_, err = tx.Exec(t.Context(), statement)
			}
		}
		if err != nil {
			return nil, errors.Join(err, tx.Rollback(context.WithoutCancel(t.Context())))
		}
		return tx, nil
	}
	tx, err := begin()
	for tries := 1; tries < 40 && store.ReadSQLState(err).Is(pgerrcode.LockNotAvailable); tries++ {
		tx, err = begin()
	}
	if err != nil {
		t.Fatalf("begin the read of the %s under the policies %v: %v", s.name, policies, err)
	}
	return tx
}

func (s *tupleStore) requireAHiddenPlacementIsReadForItsBlock(t *testing.T) {
	t.Helper()
	inner := s.document(t, "history.md").refKey + "#inner"
	for _, read := range []struct {
		rights, stated string
		want           []string
	}{
		{"the rights of the tables' owner", storetest.SeenStatedRowsSQL, []string{graphstore.TupleInDocument, graphstore.AttributeState}},
		{"the reader's own rights", storetest.StatedRowsSQL, nil},
	} {
		var got []string
		for _, tuple := range s.tuplesApartFromTheHolder(t, read.stated) {
			if tuple.FromID == inner {
				got = append(got, tuple.Kind)
			}
		}
		if !slices.Equal(got, read.want) {
			t.Errorf("one who may not see the block that holds %s reads its rows %v where the placement is read with %s, want %v", inner, got, read.rights, read.want)
		}
	}
}

// tupleEdgePlans reuses the plan for the same reference statement while the
// comparison still executes every read and checks its result.
type tupleEdgePlans struct {
	refs.BatchQueryer
}

func (q tupleEdgePlans) SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	planned := &pgx.Batch{}
	for _, query := range batch.QueuedQueries {
		if strings.HasPrefix(query.SQL, "select "+refs.EdgesTag+" ") {
			restore := store.QueuePlanCacheMode(planned, "force_generic_plan")
			planned.QueuedQueries = append(planned.QueuedQueries, query)
			restore()
		} else {
			planned.QueuedQueries = append(planned.QueuedQueries, query)
		}
	}
	return q.BatchQueryer.SendBatch(ctx, planned)
}

func (s *tupleStore) edges(t *testing.T, labels tupleLabels) []string {
	t.Helper()
	type linkRead struct {
		what string
		read func(ctx context.Context) (any, error)
	}
	var reads []linkRead
	refKeys := make([]string, len(s.documents))
	for index, document := range s.documents {
		refKeys[index] = document.refKey
	}
	for _, reader := range []*model.Viewer{
		{Person: "alice", AtOwnSignIn: true, Open: true, AnyPrivate: true, Sees: []string{s.open, s.closed}},
		{Person: "bob", AtOwnSignIn: true, Open: true, AnyPrivate: true, Sees: []string{s.open}},
	} {
		who := model.Actor{Kind: "user", ID: reader.Person, Viewer: reader}
		reads = append(reads, linkRead{"the documents' backlink counts for " + who.ID, func(ctx context.Context) (any, error) {
			return refs.BacklinkCounts(ctx, s.builds.database.Pool, who, graphstore.KindArtifact, refKeys, nil)
		}})
		links := func(what string, query refs.Query) {
			reads = append(reads, linkRead{what + " for " + who.ID, func(ctx context.Context) (any, error) {
				return refs.Edges(ctx, tupleEdgePlans{s.builds.database.Pool}, who, query)
			}})
		}
		for _, document := range s.documents {
			links("the edges into "+document.refKey, refs.Query{Direction: "in", Kind: graphstore.KindArtifact, ID: document.refKey})
			for _, block := range document.blocks() {
				for _, direction := range []string{"in", "out"} {
					links("the edges "+direction+" of "+document.refKey+"#"+block, refs.Query{Direction: direction, Kind: refs.BlockNodeKind, ID: document.refKey + "#" + block})
				}
			}
		}
	}
	answers, failures := make([][]byte, len(reads)), make([]error, len(reads))
	slots := make(chan struct{}, 4)
	var readers sync.WaitGroup
	for index, link := range reads {
		slots <- struct{}{}
		readers.Go(func() {
			defer func() { <-slots }()
			answer, err := link.read(t.Context())
			if err == nil {
				answers[index], err = json.Marshal(answer)
			}
			if err != nil {
				failures[index] = fmt.Errorf("read %s of the %s: %w", link.what, s.name, err)
			}
		})
	}
	readers.Wait()
	if err := errors.Join(failures...); err != nil {
		t.Fatal(err)
	}
	lines := make([]string, len(reads))
	for index, link := range reads {
		lines[index] = link.what + ": " + labels.answer(t, answers[index])
	}
	return lines
}

func (s *tupleStore) served(t *testing.T, labels tupleLabels, cut int) []string {
	t.Helper()
	when, past := "now", url.Values{}
	if cut >= 0 {
		when = fmt.Sprintf("at the end of step %d", cut)
		past.Set("as_of", s.cuts[cut].String())
	}
	var lines []string
	answered := 0
	read := func(what, path string, query url.Values) {
		t.Helper()
		route := path[strings.LastIndexByte(path, '/')+1:]
		phase := tupleReaderClock(t, fmt.Sprintf("reader served request: %s step %d %s route %s", s.name, len(s.cuts)-1, when, route))
		answer := s.process.send(t, http.MethodGet, path+"?"+query.Encode(), "", asUser(dispatchTestLogin))
		phase("read HTTP response")
		if answer.status == http.StatusOK {
			answered++
		}
		lines = append(lines, fmt.Sprintf("%s, %s: %d %s", what, when, answer.status, labels.answer(t, answer.body)))
		phase("process the response")
	}
	for _, document := range s.documents {
		text := maps.Clone(past)
		text.Set("blocks", "true")
		read("the blocks of "+document.refKey, "/api/v1/issues/"+document.issue+"/artifacts/"+document.slug+"/blocks", past)
		read("the text of "+document.refKey, "/api/v1/artifacts/"+document.id+"/text", text)
	}
	if cut < 0 {
		for _, issue := range s.issues {
			for _, direction := range []string{"to", "from"} {
				read("the references "+direction+" a block of "+issue, "/api/v1/references", url.Values{direction: {"dispatch://" + issue + "/spec#b-r1"}})
			}
		}
	}
	if answered == 0 && cut != 0 {
		t.Errorf("the %s answers no read %s with 200, so the comparison proves nothing: %.400s", s.name, when, lines[0])
	}
	return lines
}

type blockRowsKept struct{ states, joins int }

func (s *tupleStore) requireEachWriterIsHeldOrItsEvents(t *testing.T) {
	t.Helper()
	var left, lost, apart int
	if err := s.builds.database.Pool.QueryRow(t.Context(), `
		select count(*) filter (where t.who is null),
		       count(*) filter (where t.who is null and not coalesce(n.project_key = e.subject_project and (t.to_kind = 'value' or f.project_key = e.subject_project), false)),
		       count(*) filter (where t.who is not null and t.to_kind <> 'value' and n.project_key = e.subject_project and f.project_key <> e.subject_project)
		from graph_tuples t
		left join events e on e.id = t.source_event
		left join graph_nodes n on n.kind = t.from_kind and n.id = t.from_id
		left join graph_nodes f on f.kind = t.to_kind and f.id = t.to_id
		where t.seq > $1`, s.floor).Scan(&left, &lost, &apart); err != nil || left == 0 || lost != 0 || apart == 0 {
		t.Errorf("%d tuples hold no writer, %d of them apart from the project of their event, and %d that point into another project hold theirs (%v), want some, none and some",
			left, lost, apart, err)
	}
}

func (s *tupleStore) requireOnlyWhatAnotherRowHoldsIsMissing(t *testing.T) map[string]blockRowsKept {
	t.Helper()
	s.requireEachWriterIsHeldOrItsEvents(t)
	keeps := map[string]blockRowsKept{"back": {4, 2}, "leaver": {1, 0}, "o1": {1, 1}, "d1": {1, 1}}
	want := map[string]blockRowsKept{}
	for _, document := range s.documents {
		for _, block := range document.blocks() {
			want[document.refKey+"#"+block] = keeps[block]
		}
	}
	rows, err := s.builds.database.Pool.Query(t.Context(), `
		select b.id, count(*) filter (where t.kind = 'state') as states, count(*) filter (where t.kind = 'in_document') as joins
		from graph_nodes b
		left join graph_tuples t on t.from_kind = b.kind and t.from_id = b.id
		where b.kind = 'block' and split_part(b.id, '#', 1) in (select ref_key from artifacts)
		group by b.id`)
	if err != nil {
		t.Fatalf("count the states and the joins of each block: %v", err)
	}
	held := map[string]blockRowsKept{}
	var block string
	var states, joins int
	if _, err := pgx.ForEachRow(rows, []any{&block, &states, &joins}, func() error {
		held[block] = blockRowsKept{states, joins}
		return nil
	}); err != nil {
		t.Fatalf("count the states and the joins of each block: %v", err)
	}
	for _, block := range slices.Sorted(maps.Keys(want)) {
		if got, stored := held[block]; !stored || got != want[block] {
			t.Errorf("the block %s, stored %t, keeps %+v, want %+v", block, stored, got, want[block])
		}
	}
	return held
}

func (s *tupleStore) requireLateBlocksKeepTheirJoins(t *testing.T, held map[string]blockRowsKept) {
	t.Helper()
	long := s.document(t, "long.md").refKey + "#"
	late, others := 0, []string{}
	for block, got := range held {
		if !strings.HasPrefix(block, long) || block == long+"d1" {
			continue
		}
		if got == (blockRowsKept{joins: 1}) {
			late++
		} else {
			others = append(others, block)
		}
	}
	if late == 0 || len(others) != 0 {
		t.Errorf("of the blocks that joined long.md after the time of its version, %d keep their join alone and %d keep other rows: %.400s", late, len(others), strings.Join(others, " "))
	}
}

type tupleLabels struct {
	ids    map[string]string
	events map[int64]tupleEvent
	cuts   []asof.Cut
}

type tupleEvent struct {
	name string
	at   time.Time
}

func (s *tupleStore) labels(t *testing.T) tupleLabels {
	t.Helper()
	labels := tupleLabels{ids: map[string]string{}, events: map[int64]tupleEvent{}, cuts: s.cuts}
	rows, err := s.builds.database.Pool.Query(t.Context(), `
		select id, kind || ' ' || row_number() over (partition by kind order by made_at, id)
		from graph_nodes where id ~ '^[0-9a-f]{8}-[0-9a-f-]{27}$'
		union all
		(select distinct on (block_id) block_id, 'block ' || left(text, 60)
		from document_block_texts where text is not null order by block_id, version)
		union all
		select id::text, 'document ' || ref_key from artifacts where ref_key is not null`)
	if err != nil {
		t.Fatalf("name the ids of the %s: %v", s.name, err)
	}
	var id, name string
	if _, err := pgx.ForEachRow(rows, []any{&id, &name}, func() error {
		labels.ids[id] = name
		return nil
	}); err != nil {
		t.Fatalf("name the ids of the %s: %v", s.name, err)
	}
	rows, err = s.builds.database.Pool.Query(t.Context(), `
		select id, created_at, type || ' ' || coalesce(issue_key, project_key, '') || ' ' ||
		       row_number() over (partition by type, issue_key, project_key order by id)
		from events`)
	if err != nil {
		t.Fatalf("name the events of the %s: %v", s.name, err)
	}
	var event int64
	var at time.Time
	if _, err := pgx.ForEachRow(rows, []any{&event, &at, &name}, func() error {
		labels.events[event] = tupleEvent{name, at}
		return nil
	}); err != nil {
		t.Fatalf("name the events of the %s: %v", s.name, err)
	}
	return labels
}

func (l tupleLabels) step(at time.Time) string {
	for index, cut := range l.cuts {
		if !at.After(cut.Time()) {
			return fmt.Sprintf("step %d", index)
		}
	}
	return "after the last step"
}

func (l tupleLabels) event(id int64) string {
	if event, stored := l.events[id]; stored {
		return event.name
	}
	if id == graphstore.NoEvent {
		return "no event"
	}
	return "an event that is not stored"
}

func (l tupleLabels) lines(tuples []heldTuple) []string {
	lines := make([]string, len(tuples))
	placed := map[[3]string]int{}
	for index, tuple := range tuples {
		of := [3]string{tuple.FromKind, tuple.FromID, tuple.Kind}
		placed[of]++
		at := l.step(tuple.At)
		if event, stored := l.events[tuple.Event]; stored && event.at.Equal(tuple.At) {
			at += ", at its event"
		}
		lines[index] = l.named(fmt.Sprintf("%s %s %s %d: %s %s, asserted %t, %s, by %s, under %s", tuple.FromKind, tuple.FromID, tuple.Kind, placed[of],
			tuple.ToKind, tuple.ToID, tuple.Asserted, at, tuple.Who, l.event(tuple.Event)))
	}
	return lines
}

var (
	randomIDs    = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)
	writtenTimes = regexp.MustCompile(`[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9:.]+(?:Z|[+-][0-9]{2}:[0-9]{2})`)
)

func (l tupleLabels) named(text string) string {
	text = randomIDs.ReplaceAllStringFunc(text, func(id string) string {
		if name, known := l.ids[id]; known {
			return name
		}
		return "an id without a name"
	})
	return writtenTimes.ReplaceAllStringFunc(text, func(written string) string {
		at, err := time.Parse(time.RFC3339Nano, written)
		if err != nil {
			return written
		}
		return l.step(at)
	})
}

func (l tupleLabels) answer(t *testing.T, text []byte) string {
	t.Helper()
	var body any
	if err := json.Unmarshal(text, &body); err != nil {
		t.Fatalf("an answer is no JSON: %v: %.400s", err, text)
	}
	return jsonBody(t, l.canonical(t, body))
}

func (l tupleLabels) canonical(t *testing.T, value any) any {
	t.Helper()
	switch value := value.(type) {
	case map[string]any:
		named := make(map[string]any, len(value))
		for key, held := range value {
			if event, numbered := held.(float64); numbered && key == "source_seq" {
				named[key] = l.event(int64(event))
				continue
			}
			named[l.named(key)] = l.canonical(t, held)
		}
		return named
	case []any:
		items := make([]string, len(value))
		for index, held := range value {
			items[index] = jsonBody(t, l.canonical(t, held))
		}
		slices.Sort(items)
		return items
	case string:
		return l.named(value)
	default:
		return value
	}
}

func requireTheSameLines(t *testing.T, what string, stores [2]*tupleStore, lines [2][]string) {
	t.Helper()
	counts := map[string]int{}
	for index, held := range lines {
		if len(held) == 0 {
			t.Errorf("%s, the store of the %s answers nothing, so the comparison proves nothing", what, stores[index].name)
		}
		for _, line := range held {
			counts[line] += 1 - 2*index
		}
	}
	shown := 0
	for _, line := range slices.Sorted(maps.Keys(counts)) {
		if counts[line] == 0 {
			continue
		}
		if shown++; shown > 20 {
			t.Errorf("%s, the stores differ in more lines than these", what)
			return
		}
		holder := stores[0].name
		if counts[line] < 0 {
			holder = stores[1].name
		}
		t.Errorf("%s, the store of the %s alone answers\n  %.2000s", what, holder, line)
	}
}
