package main

import (
	"context"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The rows of TestTheStoreCensusCountsMovedPostsInTheirOwnClass: the two base messages the copy
// carries, by a person and by a session no other row names; a comment the store holds; and the two
// rows the test writes as differences, one naming no node with no moved mark and one moved row
// naming the held comment's node.
const (
	movedCensusByPerson  = "7c0e5a10-6d1f-4b2a-9e33-1a2b3c4d5e01"
	movedCensusBySession = "7c0e5a10-6d1f-4b2a-9e33-1a2b3c4d5e02"
	movedCensusHeld      = "7c0e5a10-6d1f-4b2a-9e33-1a2b3c4d5e03"
	movedCensusNoMark    = "7c0e5a10-6d1f-4b2a-9e33-1a2b3c4d5e04"
	movedCensusDisagrees = "7c0e5a10-6d1f-4b2a-9e33-1a2b3c4d5e05"
	movedCensusPerson    = "census-mover"
	movedCensusSession   = "census-moved-session"
)

var (
	censusDifference = regexp.MustCompile(`(?m)^census: store kind=(\S+) difference at (\S+ \S+): (.*)$`)
	censusIncomplete = regexp.MustCompile(`(?m)^census: project incomplete (\S+ \S+): `)
	censusVerdict    = regexp.MustCompile(`(?m)^census: store (ok|REFUSED.*)$`)
)

// TestTheStoreCensusCountsMovedPostsInTheirOwnClass takes `census --store` over a database where
// release 1's copy has run and its comment pass has not (movedCensusStore): the comment rows of the
// two moved posts name no node and carry comments.moved, and the census counts them in a class of
// their own, as no difference of the comment kind and no finding of the project census, and counts
// neither post's writer, a person and a session no other row names, as a person or a session
// difference. Two rows the test writes are each a difference: a comment row that names no node and
// carries no moved mark, and a moved comment row that names a node that disagrees with it. Once
// they are removed the census passes, and once the comment pass (graphcensus.WriteOwedObjectNodes)
// states the moved posts' nodes the class is empty, the person and the session are held to the
// nodes it wrote, and the census passes still.
//
// Production change that fails it: the class keyed to rows that name no node alone (the unmarked
// row is no difference); keyed to the moved mark alone (the moved row naming a node is no
// difference); the project census read without the class (the moved posts are its findings and the
// census refuses); the person kind's read of the comment writers counting rows of the class (a
// person difference).
func TestTheStoreCensusCountsMovedPostsInTheirOwnClass(t *testing.T) {
	t.Parallel()
	db := movedCensusStore(t)
	alice := `{"kind":"user","id":"alice"}`
	migrateSQL(t, db, `insert into comments (id, issue_key, author, body) values ($1, 'REL-1', $2, 'No node and no mark.')`,
		movedCensusNoMark, alice)
	migrateSQL(t, db, `
		insert into comments (id, issue_key, author, body, created_at, moved, node_kind, node_address)
		select $1, issue_key, author, 'A moved row naming the held comment''s node.', created_at - interval '1 day', true, node_kind, node_address
		from comments where id = $2`, movedCensusDisagrees, movedCensusHeld)

	code, out := movedCensusReport(t, db)
	if code != 1 {
		t.Errorf("census --store with the two rows exits %d, want 1:\n%s", code, out)
	}
	requireCensusCount(t, out, `census: store kind=comment moved_rows=`, 2)
	requireCensusCount(t, out, `census: project moved kind=comment rows=`, 2)
	requireCensusCount(t, out, `census: project kind=comment rows=\d+ missing=`, 2)
	want := map[string]string{
		"comment comment " + movedCensusNoMark:    "the row names no node",
		"comment comment " + movedCensusDisagrees: "the row and its node disagree",
	}
	for _, found := range censusDifference.FindAllStringSubmatch(out, -1) {
		cause, wanted := want[found[1]+" "+found[2]]
		if !wanted || !strings.HasPrefix(found[3], cause) {
			t.Errorf("the census reads a difference of kind %s at %s: %s; want only the two rows the test wrote", found[1], found[2], found[3])
		}
		delete(want, found[1]+" "+found[2])
	}
	for at, cause := range want {
		t.Errorf("the census reads no difference at %s, want %q", at, cause)
	}
	var incomplete []string
	for _, found := range censusIncomplete.FindAllStringSubmatch(out, -1) {
		incomplete = append(incomplete, found[1])
	}
	if wanted := []string{"comment " + movedCensusNoMark, "comment " + movedCensusDisagrees}; !slices.Equal(incomplete, wanted) {
		t.Errorf("the project census finds %q incomplete, want only the two rows the test wrote, %q", incomplete, wanted)
	}

	migrateSQL(t, db, `delete from comments where id in ($1, $2)`, movedCensusNoMark, movedCensusDisagrees)
	code, out = movedCensusReport(t, db)
	if verdict := censusVerdict.FindStringSubmatch(out); code != 0 || verdict == nil || verdict[1] != "ok" {
		t.Fatalf("census --store without the two rows exits %d, want 0 and `census: store ok`:\n%s", code, out)
	}
	requireCensusCount(t, out, `census: store kind=comment moved_rows=`, 2)
	people, sessions := censusRows(t, out, "person"), censusRows(t, out, "session")

	if _, err := graphcensus.WriteOwedObjectNodes(testwait.Context(t), db, 0); err != nil {
		t.Fatalf("the comment pass: %v", err)
	}
	code, out = movedCensusReport(t, db)
	if verdict := censusVerdict.FindStringSubmatch(out); code != 0 || verdict == nil || verdict[1] != "ok" {
		t.Fatalf("census --store after the comment pass exits %d, want 0 and `census: store ok`:\n%s", code, out)
	}
	requireCensusCount(t, out, `census: store kind=comment moved_rows=`, 0)
	if got := censusRows(t, out, "person"); got != people+1 {
		t.Errorf("after the comment pass the person kind reads %d rows, want %d: the moved post's person held to its node", got, people+1)
	}
	if got := censusRows(t, out, "session"); got != sessions+1 {
		t.Errorf("after the comment pass the session kind reads %d rows, want %d: the moved post's session held to its node", got, sessions+1)
	}
	if held := migrateRead[int](t, db, `select count(*) from graph_nodes where (kind, id) in (('person', $1), ('session', $2))`,
		movedCensusPerson, movedCensusSession); held != 2 {
		t.Errorf("after the comment pass the store holds %d of the moved posts' person and session nodes, want both", held)
	}
}

// movedCensusStore is a database where release 1's copy has run and its comment pass has not: two
// messages a build before release 1 stored (copiedPostsBase), one by a person and one by a session
// no other row names, migrated through release 1 and copied (storetest.CopyMovedPosts), beside an
// issue routed to a role, a document whose block cites the issue, a person's comment and a
// session's, each of whose nodes the store holds, written before the copy through the block index
// and the backfill.
func movedCensusStore(t *testing.T) *store.Store {
	t.Helper()
	ctx := testwait.Context(t)
	db := copiedPostsBase(t)
	migrateSQL(t, db, `
		insert into messages (id, issue_key, author, body) values
			($1, 'REL-1', jsonb_build_object('kind', 'user', 'id', $3::text), 'A message only its author wrote.'),
			($2, 'REL-1', jsonb_build_object('kind', 'session', 'id', $4::text), 'A message only its session wrote.')`,
		movedCensusByPerson, movedCensusBySession, movedCensusPerson, movedCensusSession)
	if err := db.Migrate(ctx); err != nil {
		t.Fatalf("migrate the base's messages through release 1: %v", err)
	}

	service := docs.New(docs.Deps{Store: db, Events: events.NewBroker(), Origins: text.NewOrigins("https://dispatch.example"), Settle: time.Hour})
	t.Cleanup(func() { _ = service.Shutdown(context.Background()) })
	alice := model.Actor{Kind: "user", ID: "alice"}
	document := migrateRead[string](t, db, `
		insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ('REL-1', 'REL', 'census-moved', 'census-moved.md', 'doc', false, '{"kind":"user","id":"alice"}')
		returning id::text`)
	backfillJoinedWrite(t, db, service, func(ctx context.Context, _ pgx.Tx) error {
		_, err := service.SeedText(ctx, document, ":::callout{#note kind=\"note\" title=\"\"}\nA note after dispatch://REL-1.\n:::\n\nA tail.\n", alice)
		return err
	})
	stored, _, err := service.TextWithBlocks(ctx, document)
	if err != nil {
		t.Fatalf("read the document's text: %v", err)
	}
	migrateSQL(t, db, `insert into artifact_versions (artifact_id, number, markdown, authors) values ($1, 1, $2, '[{"kind":"user","id":"alice"}]')`,
		document, stored)
	migrateSQL(t, db, `delete from doc_settlements_pending where artifact_id = $1`, document)
	migrateSQL(t, db, `update issues set route = 'role:census-moved-reader' where key = 'REL-1'`)
	migrateSQL(t, db, `
		insert into comments (id, issue_key, author, body) values
			($1, 'REL-1', '{"kind":"user","id":"alice"}', 'A remark the store holds.'),
			(gen_random_uuid(), 'REL-1', '{"kind":"session","id":"census-held-session"}', 'A session''s remark the store holds.')`,
		movedCensusHeld)
	drainMovedCensusBlockIndex(t, service)
	if _, err := graphcensus.Backfill(ctx, db, io.Discard); err != nil {
		t.Fatalf("backfill the store before the copy: %v", err)
	}
	drainMovedCensusBlockIndex(t, service)
	storetest.CopyMovedPosts(t, db)
	return db
}

func backfillJoinedWrite(t *testing.T, database *store.Store, service *docs.Service, write func(context.Context, pgx.Tx) error) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)
	joined, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	if err := write(joined, tx); err != nil {
		t.Fatal(err)
	}
	if err := ledger.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}
}

// drainMovedCensusBlockIndex runs block-index ticks until none indexes or owes a document.
func drainMovedCensusBlockIndex(t *testing.T, service *docs.Service) {
	t.Helper()
	cursor := ""
	for range 64 {
		tick, err := service.ReconcileBlockIndex(testwait.Context(t), docs.BlockIndexCursors{Documents: cursor}, nil)
		if err != nil {
			t.Fatalf("a block-index tick: %v", err)
		}
		cursor = tick.Cursor.Documents
		if tick.Documents == 0 && tick.OwedDocuments == 0 {
			return
		}
	}
	t.Fatal("the block index still owes a document after 64 ticks")
}

// movedCensusReport runs `census --store` over db as the command runs it, answering its exit code
// and its report.
func movedCensusReport(t *testing.T, db *store.Store) (int, string) {
	t.Helper()
	var out, errOut strings.Builder
	code := census(testwait.Context(t), []string{"--store"}, db.Pool.Config().ConnString(), &out, &errOut)
	if code == 2 {
		t.Fatalf("census --store could not be taken: %s", errOut.String())
	}
	return code, out.String()
}

// requireCensusCount fails t unless the report holds one line that starts with prefix, a regular
// expression, followed by the count want.
func requireCensusCount(t *testing.T, report, prefix string, want int) {
	t.Helper()
	found := regexp.MustCompile(`(?m)^`+prefix+`(\d+)\b`).FindAllStringSubmatch(report, -1)
	if len(found) != 1 || found[0][1] != strconv.Itoa(want) {
		t.Errorf("the census reads %q, want one line %s%d", found, prefix, want)
	}
}

// censusRows is how many rows the report says the census checked of kind.
func censusRows(t *testing.T, report, kind string) int {
	t.Helper()
	found := regexp.MustCompile(`(?m)^census: store kind=` + kind + ` nodes=\S+ rows=(\d+) `).FindStringSubmatch(report)
	if found == nil {
		t.Fatalf("the census reads no line of kind %s", kind)
	}
	rows, err := strconv.Atoi(found[1])
	if err != nil {
		t.Fatal(err)
	}
	return rows
}
