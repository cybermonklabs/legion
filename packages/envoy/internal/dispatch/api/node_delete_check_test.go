package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/lockwaittest"
)

// c-node-delete's own helpers.

// heldVersions is what holdDeleteVersions read at the start of the first query drain after a
// delete, by document name: each document's version count and newest markdown, and the greatest
// events.id and graph_tuples.seq the store held then. The delete has committed and the drain has
// written nothing yet, so these are the versions, the events and the tuples the delete wrote, apart
// from the drain's.
type heldVersions struct {
	counts               map[string]int
	texts                map[string]string
	lastEvent, lastTuple int64
}

// holdDeleteVersions reads, at the start of the first query drain of any of issues
// (docs.Service.HoldDrains), heldVersions of documents. Its function takes the hold off and answers
// them, read then where no drain ran.
func holdDeleteVersions(t *testing.T, service *docs.Service, database *store.Store, documents map[string]string, issues ...string) func() heldVersions {
	t.Helper()
	var once sync.Once
	held := heldVersions{counts: map[string]int{}, texts: map[string]string{}}
	read := func() {
		for name, id := range documents {
			held.counts[name], held.texts[name] = versionCount(t, database, id), newestQueryVersion(t, database, id).markdown
		}
		if err := database.Pool.QueryRow(context.Background(), `
			select coalesce((select max(id) from events), 0), coalesce((select max(seq) from graph_tuples), 0)`).Scan(
			&held.lastEvent, &held.lastTuple); err != nil {
			t.Errorf("read the newest event and tuple at the start of the query drain: %v", err)
		}
	}
	service.HoldDrains(func(issueKey string) {
		if slices.Contains(issues, issueKey) {
			once.Do(read)
		}
	})
	t.Cleanup(func() { service.HoldDrains(nil) })
	return func() heldVersions {
		service.HoldDrains(nil)
		once.Do(read)
		return held
	}
}

// deleteVersionEvents is the id of each artifact.version event the store holds for version number
// of the document artifactID, up to the event lastEvent: the delete's own, where lastEvent is the
// newest event at the start of the query drain after it (heldVersions), which a version the drain
// writes and its event follow.
func deleteVersionEvents(t *testing.T, database *store.Store, artifactID string, number int, lastEvent int64) []int64 {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select id from events where type = 'artifact.version' and payload->>'artifact_id' = $1
		  and (payload->'version'->>'number')::int = $2 and id <= $3 order by id`, artifactID, number, lastEvent)
	if err == nil {
		var events []int64
		if events, err = pgx.CollectRows(rows, pgx.RowTo[int64]); err == nil {
			return events
		}
	}
	t.Fatalf("read the artifact.version events of version %d of %s: %v", number, artifactID, err)
	return nil
}

// emptyCallouts is the id of each callout markdown holds with no content. A callout's content is
// block+ (pmdoc/schema/blocks.json), and a version writes a callout that holds no block, and one
// that holds one empty paragraph alone, as its opening fence, a blank line and its closing fence:
// each callout whose closing fence is the first line after its opening one that is not blank, and
// else each callout a parse of markdown reads holding no block but empty paragraphs.
func emptyCallouts(t *testing.T, markdown string) []string {
	t.Helper()
	var fenced []string
	lines := strings.Split(markdown, "\n")
	for index, line := range lines {
		line = strings.TrimLeft(line, " \t")
		fence := len(line) - len(strings.TrimLeft(line, ":"))
		rest, opens := strings.CutPrefix(line[fence:], "callout{#")
		if fence < 3 || !opens {
			continue
		}
		next := index + 1
		for next < len(lines) && strings.TrimSpace(lines[next]) == "" {
			next++
		}
		if next < len(lines) && strings.TrimSpace(lines[next]) == strings.Repeat(":", fence) {
			id, _, _ := strings.Cut(rest, " ")
			fenced = append(fenced, strings.TrimSuffix(id, "}"))
		}
	}
	if len(fenced) > 0 {
		return fenced
	}
	parsed, err := pmdoc.ParseRendering(markdown)
	if err != nil {
		t.Fatalf("parse a version's markdown: %v\n%s", err, markdown)
	}
	var empty []string
	pmdoc.Walk(parsed, func(node *pmdoc.Node) bool {
		if node.Type == "callout" && !slices.ContainsFunc(node.Children, func(child *pmdoc.Node) bool {
			return child.Type != "paragraph" || len(child.Children) > 0
		}) {
			empty = append(empty, fmt.Sprint(node.Attrs[pmdoc.BlockIDAttr]))
		}
		return true
	})
	return empty
}

// placementValueOf is the newest placement value the block node address holds, "" for none.
func placementValueOf(t *testing.T, database *store.Store, address string) string {
	t.Helper()
	var placement string
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce((select to_id from graph_tuples where from_kind = $1 and from_id = $2 and kind = $3 and to_kind = $4 and asserted
		                 order by seq desc limit 1), '')`, refs.BlockNodeKind, address, refs.AttributePlacement, graphstore.KindValue).Scan(&placement); err != nil {
		t.Fatalf("read the placement of %s: %v", address, err)
	}
	return placement
}

// requireNoEventTuples fails unless every tuple out of the node kind and id past the sequence after
// stands at graphstore.NoEvent, as the node routes write their tuples, and one does.
func requireNoEventTuples(t *testing.T, database *store.Store, what, kind, id string, after int64) {
	t.Helper()
	var written, evented int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*), count(*) filter (where source_event <> $4) from graph_tuples where from_kind = $1 and from_id = $2 and seq > $3`,
		kind, id, after, graphstore.NoEvent).Scan(&written, &evented); err != nil {
		t.Fatalf("read the tuples %s wrote out of %s %s: %v", what, kind, id, err)
	}
	if written == 0 || evented != 0 {
		t.Errorf("%s wrote %d tuples out of %s %s, %d of them under an event, want them written at graphstore.NoEvent", what, written, kind, id, evented)
	}
}

// requireDeleteTuplesAtNoEvent fails unless each tuple the delete wrote out of the node kind and id
// - past the sequence after, up to through, the newest the store held at the start of the query
// drain after it (heldVersions) - stands at graphstore.NoEvent, as the node routes write their
// tuples, or is a fact that a document version's own index pass writes under one of versions
// (stating the removed block gone, or retracting a link kind that pass owns); every other tuple
// out of the block — every retraction the delete's own write appends — must stand at
// graphstore.NoEvent, and at least one must be written there.
func requireDeleteTuplesAtNoEvent(t *testing.T, database *store.Store, what, name, kind, id string, after, through int64, versions []int64) {
	t.Helper()
	type written struct {
		kind, toKind, toID string
		asserted           bool
		event              int64
	}
	rows, err := database.Pool.Query(context.Background(), `
		select kind, to_kind, to_id, asserted, source_event from graph_tuples
		where from_kind = $1 and from_id = $2 and seq > $3 and seq <= $4 order by seq`, kind, id, after, through)
	if err != nil {
		t.Fatalf("read the tuples %s wrote out of %s %s: %v", what, name, id, err)
	}
	tuples, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (written, error) {
		var tuple written
		err := row.Scan(&tuple.kind, &tuple.toKind, &tuple.toID, &tuple.asserted, &tuple.event)
		return tuple, err
	})
	if err != nil {
		t.Fatalf("read the tuples %s wrote out of %s %s: %v", what, name, id, err)
	}
	passKinds, err := refs.BlockRefKinds(context.Background(), database.Pool)
	if err != nil {
		t.Fatalf("read block ref kinds for %s: %v", what, err)
	}
	passKinds = append(passKinds, graphstore.TupleDecidedBy, refs.TupleFromAsk, refs.TupleShaped, graphstore.TupleConstrainedBy, graphstore.TupleCopiedFrom)
	versionPassTuple := func(tuple written) bool {
		if tuple.kind == graphstore.AttributeState && tuple.toKind == graphstore.KindValue && tuple.toID == graphstore.StateGone && tuple.asserted {
			return true
		}
		return !tuple.asserted && slices.Contains(passKinds, tuple.kind)
	}
	sentinel := 0
	var evented []string
	for _, tuple := range tuples {
		switch {
		case tuple.event == graphstore.NoEvent:
			sentinel++
		case slices.Contains(versions, tuple.event) && versionPassTuple(tuple):
		default:
			evented = append(evented, fmt.Sprintf("%s to %s %s (asserted %t) at the event %d", tuple.kind, tuple.toKind, tuple.toID, tuple.asserted, tuple.event))
		}
	}
	if sentinel == 0 || len(evented) > 0 {
		t.Errorf("%s wrote %d tuples out of %s %s, %d of them at graphstore.NoEvent, and these node tuples under an event (not a document version's state/link pass under %v): %v; want every node tuple written at graphstore.NoEvent",
			what, len(tuples), name, id, sentinel, versions, evented)
	}
}

// topLevelBlocks is each block markdown holds at its top level, in its order, as its type and,
// where it holds one, its block id.
func topLevelBlocks(t *testing.T, markdown string) []string {
	t.Helper()
	parsed, err := pmdoc.ParseRendering(markdown)
	if err != nil {
		t.Fatalf("parse a version's markdown: %v\n%s", err, markdown)
	}
	blocks := make([]string, len(parsed.Children))
	for index, block := range parsed.Children {
		blocks[index] = block.Type
		if id, _ := block.Attrs[pmdoc.BlockIDAttr].(string); id != "" {
			blocks[index] += "#" + id
		}
	}
	return blocks
}

// requireCoverageChecks fails unless the coverage read of issueKey counts len(checks) checks under
// the requirement blockID and lists each of checks among them, by its node, and not never.
func requireCoverageChecks(t *testing.T, handler http.Handler, issueKey, blockID, never string, checks ...string) {
	t.Helper()
	requirement := requirementOf(t, readCoverage(t, handler, issueKey), blockID)
	listed := make([]string, len(requirement.Proof))
	for index, proof := range requirement.Proof {
		listed[index] = proof.Check
	}
	missing := slices.ContainsFunc(checks, func(check string) bool { return !slices.Contains(listed, check) })
	if requirement.Checks != len(checks) || missing || slices.Contains(listed, never) {
		t.Errorf("%s's coverage counts %d checks and lists %v after the delete, want %v and not %s", blockID, requirement.Checks, listed, checks, never)
	}
}

// anchorWords is a comment as the comments read answers it with node_anchor=true, by value.
func anchorWords(comment anchoredComment) string {
	words := "{id:" + comment.ID
	if comment.Anchor != nil {
		words += fmt.Sprintf(" anchor:{orphaned:%t quote:%q}", comment.Anchor.Orphaned, comment.Anchor.Quote)
	}
	if anchor := comment.NodeAnchor; anchor != nil {
		words += fmt.Sprintf(" node_anchor:{node:%s state:%s orphaned:%t quote:%q}", anchor.Node.ID, anchor.Node.State, anchor.Orphaned, anchor.Quote)
	}
	return words + "}"
}

// nodeTagOf is the If-Match of the node a store address names: its current part_of's seq, else its
// child_of's; `"1"` for a node holding neither, which no tag matches (matchesPlacement).
func nodeTagOf(t *testing.T, database *store.Store, address string) string {
	t.Helper()
	held, err := graphstore.CurrentOut(context.Background(), database.Pool, refsKindOf(address), storeIDOf(address), []string{graphstore.TuplePartOf, graphstore.TupleChildOf})
	if err != nil {
		t.Fatalf("read the placement of %s: %v", address, err)
	}
	for _, kind := range []string{graphstore.TuplePartOf, graphstore.TupleChildOf} {
		if at := slices.IndexFunc(held, func(tuple graphstore.Tuple) bool { return tuple.Kind == kind }); at >= 0 {
			return `"` + strconv.FormatInt(held[at].Seq, 10) + `"`
		}
	}
	return `"1"`
}

// requireSameRefusal fails unless the dry run's answer and the write's to the same delete hold the
// same status, the same code and the same visible words.
func requireSameRefusal(t *testing.T, what string, dry, write *httptest.ResponseRecorder) {
	t.Helper()
	dryRefusal, writeRefusal := decodeBody[refusalAnswer](t, dry), decodeBody[refusalAnswer](t, write)
	if dry.Code != write.Code || dryRefusal != writeRefusal {
		t.Errorf("%s: the dry run answered %d %+v and the write %d %+v, want the same status, code and words", what, dry.Code, dryRefusal, write.Code, writeRefusal)
	}
}

// holdWriteLocks opens a transaction of the test's own holding the write locks of issues a delete
// takes, room's: each issue's owner lock, else the lock of each issue's room.
func holdWriteLocks(t *testing.T, database *store.Store, room bool, issues []string) pgx.Tx {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the hold of the write locks of %v: %v", issues, err)
	}
	if room {
		_, err = tx.Exec(ctx, `select pg_advisory_xact_lock(hashtext(t.artifact_id::text)) from issue_trees t where t.issue_key = any($1)`, issues)
	}
	for _, issue := range issues {
		if !room {
			err = errors.Join(err, store.LockOwner(ctx, tx, store.IssueOwner(issue)))
		}
	}
	if err != nil {
		tx.Rollback(ctx)
		t.Fatalf("take the write locks of %v (rooms %t): %v", issues, room, err)
	}
	return tx
}

// waitingIn is the statement each backend of the database that waits on a lock is running.
func waitingIn(t *testing.T, database *store.Store) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(),
		`select left(query, 240) from pg_stat_activity where `+lockwaittest.Waiting+` and datname = current_database()`)
	if err == nil {
		var waiting []string
		if waiting, err = pgx.CollectRows(rows, pgx.RowTo[string]); err == nil {
			return waiting
		}
	}
	t.Fatalf("read the backends that wait on a lock: %v", err)
	return nil
}

// requireDryRunTakesNoWriteLock fails unless dry, a delete's dry run under issues, answers while the
// test holds each issue's owner lock, and again each room's lock (holdWriteLocks). It first waits
// until no settlement or query drain is owed (awaitNoSettlementOwed), so no writer of the store but
// the test's hold contends for those locks.
func requireDryRunTakesNoWriteLock(t *testing.T, database *store.Store, what string, dry func() *httptest.ResponseRecorder, issues ...string) *httptest.ResponseRecorder {
	t.Helper()
	awaitNoSettlementOwed(t, database)
	var response *httptest.ResponseRecorder
	for _, room := range []bool{false, true} {
		tx := holdWriteLocks(t, database, room, issues)
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() { answered <- dry() }()
		select {
		case response = <-answered:
		case <-time.After(10 * time.Second):
			t.Errorf("%s waited 10s on the write locks (rooms %t) of %v a transaction of the test holds, in %q: a dry run takes no write lock", what, room, issues, waitingIn(t, database))
			tx.Rollback(context.Background())
			response = <-answered
		}
		tx.Rollback(context.Background())
	}
	return response
}

// roomLockWaitedOn reports whether a backend of the database waits for the advisory lock of the
// room of one of issues (issue_trees), the lock lockDocumentRoom takes on hashtext of the room's id:
// Postgres shows that bigint key's high half as the lock's classid and its low half as its objid,
// objsubid 1.
func roomLockWaitedOn(t *testing.T, database *store.Store, issues []string) bool {
	t.Helper()
	var waited bool
	if err := database.Pool.QueryRow(context.Background(), `
		select exists (
			select 1 from pg_locks l join issue_trees t on t.issue_key = any($1)
			where l.locktype = 'advisory' and not l.granted and l.objsubid = 1
			  and l.database = (select oid from pg_database where datname = current_database())
			  and l.classid = ((hashtext(t.artifact_id::text)::bigint >> 32) & 4294967295)::oid
			  and l.objid = (hashtext(t.artifact_id::text)::bigint & 4294967295)::oid)`, issues).Scan(&waited); err != nil {
		t.Fatalf("read the backends that wait on the room locks of %v: %v", issues, err)
	}
	return waited
}

// requireDeleteWaitsOnWriteLocks fails unless write, a delete under issues, waits in the exclusive
// owner lock while the test holds the issues' owner locks, holding no lock of their rooms there;
// and then, once the test lets the owner locks go and holds each of those rooms' locks
// (issue_trees), waits in a room's lock before it answers, while unwritten still reports its write
// uncommitted: it writes each document's text under the room locks, after the owner locks, as the
// PATCH writes its text. It then lets them go and answers.
func requireDeleteWaitsOnWriteLocks(t *testing.T, database *store.Store, what string, write func() *httptest.ResponseRecorder, unwritten func() bool, issues ...string) *httptest.ResponseRecorder {
	t.Helper()
	ctx := context.Background()
	tx := holdWriteLocks(t, database, false, issues)
	defer tx.Rollback(ctx)
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- write() }()
	waitedOnOwner := false
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		select {
		case response := <-answered:
			t.Errorf("%s answered %d while a transaction of the test held the owner locks of %v, want it waiting in the owner lock the delete takes", what, response.Code, issues)
			return response
		default:
		}
		if slices.ContainsFunc(waitingIn(t, database), func(query string) bool { return strings.Contains(query, "owner_lock('exclusive'") }) {
			waitedOnOwner = true
			break
		}
	}
	if !waitedOnOwner {
		t.Errorf("%s did not wait in an owner lock within 20s while the test held the owner locks of %v", what, issues)
		tx.Rollback(ctx)
		return <-answered
	}
	rooms, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the hold of the room locks of %v: %v", issues, err)
	}
	defer rooms.Rollback(ctx)
	var taken bool
	if err := rooms.QueryRow(ctx, `select coalesce(bool_and(pg_try_advisory_xact_lock(hashtext(t.artifact_id::text))), false) from issue_trees t where t.issue_key = any($1)`,
		issues).Scan(&taken); err != nil {
		t.Fatalf("take the room locks of %v: %v", issues, err)
	}
	if !taken {
		t.Errorf("%s held the lock of a room of %v while it waited in the owner lock, want it taking each room's lock after the owner locks", what, issues)
	}
	tx.Rollback(ctx)
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		select {
		case response := <-answered:
			t.Errorf("%s answered %d while a transaction of the test held the locks of the rooms of %v, want it waiting in a room's lock: it writes each document's text under the room locks, as the PATCH writes its text", what, response.Code, issues)
			return response
		default:
		}
		if roomLockWaitedOn(t, database, issues) {
			if !unwritten() {
				t.Errorf("%s committed its write before it waited in the lock of a room of %v, which a transaction of the test held: it writes each document's text under the room locks, as the PATCH writes its text", what, issues)
			}
			rooms.Rollback(ctx)
			return <-answered
		}
	}
	t.Errorf("%s did not wait in a room's lock within 20s while the test held the locks of the rooms of %v: it writes each document's text under the room locks, as the PATCH writes its text", what, issues)
	rooms.Rollback(ctx)
	return <-answered
}
