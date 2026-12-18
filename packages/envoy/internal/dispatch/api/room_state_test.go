package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

type roomStateRow struct {
	exists     bool
	generation int64
	head       int64
	removed    bool
	removedAt  *time.Time
}

// same is this row compared with other by value: removedAt is a pointer, so == on the struct
// compares the two addresses rather than the times they hold.
func (r roomStateRow) same(other roomStateRow) bool {
	if r.exists != other.exists || r.generation != other.generation || r.head != other.head || r.removed != other.removed {
		return false
	}
	if r.removedAt == nil || other.removedAt == nil {
		return r.removedAt == other.removedAt
	}
	return r.removedAt.Equal(*other.removedAt)
}

type docHeadPayload struct {
	R string `json:"r"`
	V int64  `json:"v"`
	P string `json:"p"`
	G *int64 `json:"g"`
}

type docNotification struct {
	channel string
	payload string
}

type docNotifyListener struct {
	conn *pgx.Conn
	pool *store.Pool
}

// sentinelChannel carries this listener's drain marker, a channel of the test's own: a marker on
// dispatch_doc_head reaches every room sync listening on it, which logs a WARN for a payload it
// cannot read as a head announcement.
const sentinelChannel = "ta1_sentinel"

func listenDocChannels(t *testing.T, database *store.Store) *docNotifyListener {
	t.Helper()
	ctx := testwait.Context(t)
	conn, err := database.Pool.Listener(ctx)
	if err != nil {
		t.Fatalf("open LISTEN connection: %v", err)
	}
	t.Cleanup(func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = conn.Close(closeCtx)
	})
	for _, channel := range []string{"dispatch_doc_head", "dispatch_doc_removed", sentinelChannel} {
		if _, err := conn.Exec(ctx, "listen "+channel); err != nil {
			t.Fatalf("listen %s: %v", channel, err)
		}
	}
	return &docNotifyListener{conn: conn, pool: database.Pool}
}

// collect drains every notification committed on dispatch_doc_head and dispatch_doc_removed
// before this call by sending a sentinel on sentinelChannel and reading until it arrives:
// Postgres hands one session its notifications in the order they were sent, whatever channel
// each went to.
func (l *docNotifyListener) collect(t *testing.T) []docNotification {
	t.Helper()
	ctx := testwait.Context(t)
	sentinel := "ta1-sentinel-" + uuid.NewString()
	if _, err := l.pool.Exec(ctx, `select pg_notify($1, $2)`, sentinelChannel, sentinel); err != nil {
		t.Fatalf("send LISTEN sentinel: %v", err)
	}
	var got []docNotification
	for {
		n, err := l.conn.WaitForNotification(ctx)
		if err != nil {
			t.Fatalf("wait for notification before sentinel: %v", err)
		}
		if n.Channel == sentinelChannel && n.Payload == sentinel {
			return got
		}
		got = append(got, docNotification{channel: n.Channel, payload: n.Payload})
	}
}

func headPayloadsFor(t *testing.T, notes []docNotification, artifactID string) []docHeadPayload {
	t.Helper()
	var out []docHeadPayload
	for _, n := range notes {
		if n.channel != "dispatch_doc_head" {
			continue
		}
		var payload docHeadPayload
		if err := json.Unmarshal([]byte(n.payload), &payload); err != nil {
			t.Fatalf("decode dispatch_doc_head payload %q: %v", n.payload, err)
		}
		if payload.R == artifactID {
			out = append(out, payload)
		}
	}
	return out
}

func removedPayloadsFor(notes []docNotification, artifactID string) []string {
	var out []string
	for _, n := range notes {
		if n.channel == "dispatch_doc_removed" && n.payload == artifactID {
			out = append(out, n.payload)
		}
	}
	return out
}

func readRoomState(t *testing.T, database *store.Store, artifactID string) roomStateRow {
	t.Helper()
	var row roomStateRow
	err := database.Pool.QueryRow(testwait.Context(t), `
		select generation, head, removed, removed_at
		from doc_room_state
		where artifact_id = $1
	`, artifactID).Scan(&row.generation, &row.head, &row.removed, &row.removedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return roomStateRow{}
	}
	if err != nil {
		t.Fatalf("read doc_room_state for %s: %v", artifactID, err)
	}
	row.exists = true
	return row
}

// readHeadVersion computes the stored head per docs' headVersion expression (checkpoint ceiling
// when a prune checkpoint stands, otherwise max(version), 0 for none), never bare max(version).
func readHeadVersion(t *testing.T, ctx context.Context, database *store.Store, artifactID string) int64 {
	t.Helper()
	var head int64
	if err := database.Pool.QueryRow(ctx, `
		select coalesce(
			(select ceiling from doc_checkpoints where artifact_id = $1),
			(select max(version) from doc_updates where artifact_id = $1),
			0
		)
	`, artifactID).Scan(&head); err != nil {
		t.Fatalf("read headVersion for %s: %v", artifactID, err)
	}
	return head
}

func readCheckpointCeiling(t *testing.T, database *store.Store, artifactID string) (int64, bool) {
	t.Helper()
	var ceiling int64
	err := database.Pool.QueryRow(testwait.Context(t), `
		select ceiling from doc_checkpoints where artifact_id = $1
	`, artifactID).Scan(&ceiling)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false
	}
	if err != nil {
		t.Fatalf("read doc_checkpoints for %s: %v", artifactID, err)
	}
	return ceiling, true
}

func requireRoomState(t *testing.T, what string, got roomStateRow, wantGen, wantHead int64, wantRemoved bool) {
	t.Helper()
	if !got.exists {
		t.Fatalf("%s: no doc_room_state row written, want (generation=%d, head=%d, removed=%t)", what, wantGen, wantHead, wantRemoved)
	}
	if got.generation != wantGen || got.head != wantHead || got.removed != wantRemoved {
		t.Fatalf("%s: doc_room_state = (generation=%d, head=%d, removed=%t, removed_at=%v), want (%d, %d, %t)",
			what, got.generation, got.head, got.removed, got.removedAt, wantGen, wantHead, wantRemoved)
	}
	if wantRemoved != (got.removedAt != nil) {
		t.Fatalf("%s: removed=%t but removed_at=%v", what, got.removed, got.removedAt)
	}
}

func requireHeadAnnouncement(t *testing.T, what string, payloads []docHeadPayload, wantGen, wantHead int64) {
	t.Helper()
	if len(payloads) == 0 {
		t.Fatalf("%s: no dispatch_doc_head payload heard, want {v:%d, g:%d}", what, wantHead, wantGen)
	}
	last := payloads[len(payloads)-1]
	if last.G == nil {
		t.Fatalf("%s: dispatch_doc_head payload %+v has no g field, want g=%d and v=%d", what, last, wantGen, wantHead)
	}
	if last.V != wantHead || *last.G != wantGen {
		t.Fatalf("%s: dispatch_doc_head payload = {r:%s, v:%d, p:%s, g:%d}, want v=%d g=%d",
			what, last.R, last.V, last.P, *last.G, wantHead, wantGen)
	}
}

func clearRoomState(t *testing.T, database *store.Store, artifactID string) {
	t.Helper()
	if _, err := database.Pool.Exec(testwait.Context(t), `delete from doc_room_state where artifact_id = $1`, artifactID); err != nil {
		t.Fatalf("delete doc_room_state for %s: %v", artifactID, err)
	}
}

// standingGeneration is the generation of the row a rollback row's document stands at before its
// writer runs (standRoomState): past the 0 a first write leaves and the 1 a first replacement
// does, so a row any writer wrote reads apart from the one standing.
const standingGeneration = 3

// standRoomState gives artifactID a room state row at (standingGeneration, the head its stored
// history stands at), the row a writer of this build leaves, and answers it as read back.
func standRoomState(t *testing.T, ctx context.Context, database *store.Store, artifactID string) roomStateRow {
	t.Helper()
	head := readHeadVersion(t, ctx, database, artifactID)
	if _, err := database.Pool.Exec(ctx, `
		insert into doc_room_state (artifact_id, generation, head) values ($1, $2, $3)
		on conflict (artifact_id) do update set generation = excluded.generation, head = excluded.head, removed = false, removed_at = null
	`, artifactID, standingGeneration, head); err != nil {
		t.Fatalf("stand doc_room_state for %s at (%d, %d): %v", artifactID, standingGeneration, head, err)
	}
	row := readRoomState(t, database, artifactID)
	requireRoomState(t, "the standing row", row, standingGeneration, head, false)
	return row
}

func makeDocUpdate(t *testing.T, client crdt.ClientID, text string) []byte {
	t.Helper()
	doc := crdt.New(crdt.WithClientID(client))
	parsed, err := pmdoc.Parse(text)
	if err != nil {
		t.Fatalf("parse markdown %q: %v", text, err)
	}
	fragment := doc.GetXmlFragment("prosemirror")
	if err := doc.TransactE(func(txn *crdt.Transaction) error {
		return pmdoc.Update(txn, fragment, parsed)
	}); err != nil {
		t.Fatalf("encode update for %q: %v", text, err)
	}
	return crdt.EncodeStateAsUpdateV1(doc, nil)
}

// makeNearCapHistory builds one valid V1 update holding markdown in the prosemirror fragment and
// enough non-mergeable items in an unused array to sit just under ygo's 1,048,576-item decode cap,
// so the next whole-document upload pushes the live state past the cap and triggers rebuildUpload.
func makeNearCapHistory(t *testing.T, markdown string) []byte {
	t.Helper()
	const decodeCap = 1 << 20
	doc := crdt.New(crdt.WithClientID(11))
	parsed, err := pmdoc.Parse(markdown)
	if err != nil {
		t.Fatalf("parse near-cap markdown: %v", err)
	}
	fragment := doc.GetXmlFragment("prosemirror")
	if err := doc.TransactE(func(txn *crdt.Transaction) error {
		return pmdoc.Update(txn, fragment, parsed)
	}); err != nil {
		t.Fatalf("write near-cap tree: %v", err)
	}
	const padCount = decodeCap - 32
	pad := doc.GetArray("pad")
	doc.Transact(func(txn *crdt.Transaction) {
		for range padCount {
			pad.Insert(txn, 0, []any{true})
		}
	})
	return crdt.EncodeStateAsUpdateV1(doc, nil)
}

// installRollbackTriggers installs the deferred constraint triggers that make a writer's
// transaction roll back at its commit for one document: on that document's room state row
// (ta1_abort_room_state), on its prune checkpoint's delete (ta1_abort_checkpoint_delete), and on
// each of the writes that change its stored history or remove it, other than the row
// (ta1_abort_other_writes): an insert or a delete of a doc_updates row, an insert of a
// doc_checkpoints row, the delete of its artifacts row.
func installRollbackTriggers(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := testwait.Context(t)
	for _, stmt := range []string{
		`create table if not exists ta1_abort_room_state (artifact_id uuid primary key)`,
		`create or replace function ta1_abort_room_state_fn() returns trigger as $$
		begin
			if exists (select 1 from ta1_abort_room_state where artifact_id = new.artifact_id) then
				raise exception 'ta1 deferred rollback on doc_room_state for %', new.artifact_id;
			end if;
			return null;
		end;
		$$ language plpgsql`,
		`drop trigger if exists ta1_abort_room_state_trig on doc_room_state`,
		`create constraint trigger ta1_abort_room_state_trig
			after insert or update on doc_room_state
			deferrable initially deferred
			for each row execute function ta1_abort_room_state_fn()`,
		`create table if not exists ta1_abort_checkpoint_delete (artifact_id uuid primary key)`,
		`create or replace function ta1_abort_checkpoint_delete_fn() returns trigger as $$
		begin
			if exists (select 1 from ta1_abort_checkpoint_delete where artifact_id = old.artifact_id) then
				raise exception 'ta1 deferred rollback on doc_checkpoints delete for %', old.artifact_id;
			end if;
			return null;
		end;
		$$ language plpgsql`,
		`drop trigger if exists ta1_abort_checkpoint_delete_trig on doc_checkpoints`,
		`create constraint trigger ta1_abort_checkpoint_delete_trig
			after delete on doc_checkpoints
			deferrable initially deferred
			for each row execute function ta1_abort_checkpoint_delete_fn()`,
		`create table if not exists ta1_abort_other_writes (artifact_id uuid primary key)`,
		`create or replace function ta1_abort_other_writes_fn() returns trigger as $$
		declare
			target uuid;
		begin
			if tg_table_name = 'artifacts' then
				target := old.id;
			elsif tg_op = 'DELETE' then
				target := old.artifact_id;
			else
				target := new.artifact_id;
			end if;
			if exists (select 1 from ta1_abort_other_writes where artifact_id = target) then
				raise exception 'ta1 deferred rollback on % of % for %', tg_op, tg_table_name, target;
			end if;
			return null;
		end;
		$$ language plpgsql`,
		`drop trigger if exists ta1_abort_other_writes_updates_trig on doc_updates`,
		`create constraint trigger ta1_abort_other_writes_updates_trig
			after insert or delete on doc_updates
			deferrable initially deferred
			for each row execute function ta1_abort_other_writes_fn()`,
		`drop trigger if exists ta1_abort_other_writes_checkpoints_trig on doc_checkpoints`,
		`create constraint trigger ta1_abort_other_writes_checkpoints_trig
			after insert on doc_checkpoints
			deferrable initially deferred
			for each row execute function ta1_abort_other_writes_fn()`,
		`drop trigger if exists ta1_abort_other_writes_artifacts_trig on artifacts`,
		`create constraint trigger ta1_abort_other_writes_artifacts_trig
			after delete on artifacts
			deferrable initially deferred
			for each row execute function ta1_abort_other_writes_fn()`,
	} {
		if _, err := database.Pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("install rollback trigger (%s): %v", stmt[:min(len(stmt), 60)], err)
		}
	}
}

func setAbortRoomState(t *testing.T, database *store.Store, artifactID string, on bool) {
	t.Helper()
	ctx := testwait.Context(t)
	var stmt string
	if on {
		stmt = `insert into ta1_abort_room_state (artifact_id) values ($1) on conflict do nothing`
	} else {
		stmt = `delete from ta1_abort_room_state where artifact_id = $1`
	}
	if _, err := database.Pool.Exec(ctx, stmt, artifactID); err != nil {
		t.Fatalf("set room state abort=%t for %s: %v", on, artifactID, err)
	}
}

func setAbortCheckpointDelete(t *testing.T, database *store.Store, artifactID string, on bool) {
	t.Helper()
	ctx := testwait.Context(t)
	var stmt string
	if on {
		stmt = `insert into ta1_abort_checkpoint_delete (artifact_id) values ($1) on conflict do nothing`
	} else {
		stmt = `delete from ta1_abort_checkpoint_delete where artifact_id = $1`
	}
	if _, err := database.Pool.Exec(ctx, stmt, artifactID); err != nil {
		t.Fatalf("set checkpoint delete abort=%t for %s: %v", on, artifactID, err)
	}
}

// setAbortOtherWrites arms ta1_abort_other_writes for artifactID: the transaction that next
// writes the document's stored history, or removes it, rolls back at its commit for a write
// other than its room state row.
func setAbortOtherWrites(t *testing.T, database *store.Store, artifactID string) {
	t.Helper()
	if _, err := database.Pool.Exec(testwait.Context(t), `
		insert into ta1_abort_other_writes (artifact_id) values ($1) on conflict do nothing
	`, artifactID); err != nil {
		t.Fatalf("arm the other writes' abort for %s: %v", artifactID, err)
	}
}

// TestEachStoredChangeWritesItsDocumentsRoomStateInItsTransaction:
// every transaction that changes a document's stored history writes doc_room_state in that same
// transaction and announces {r,v,p,g} on dispatch_doc_head; no-write operations leave the row
// alone; a joined transaction that appends and rebuilds, in either order, leaves the row the
// history it commits stands at; a transaction that rolls back leaves a standing row, history,
// checkpoint and notifications unchanged, whether its row's write or another of its writes failed;
// and a removal cleans up removed rows older than one day while keeping younger ones.
func TestEachStoredChangeWritesItsDocumentsRoomStateInItsTransaction(t *testing.T) {
	// Not parallel: its upload rebuild rows each build a history of about a million items
	// (makeNearCapHistory, just under ygo's decode cap) and store it, and docs' own upload
	// rebuild test is serial for a history of that size.
	ctx := testwait.Context(t)

	newDocument := func(t *testing.T, handler http.Handler, issueKey, name, content string) model.Artifact {
		t.Helper()
		resp := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issueKey+"/artifacts", map[string]string{
			"name": name, "content": content,
		}, "alice")
		if resp.Code != http.StatusCreated {
			t.Fatalf("create document %q: status=%d body=%s", name, resp.Code, resp.Body.String())
		}
		return decodeBody[uploadedArtifact](t, resp).Artifact
	}

	t.Run("browser batch", func(t *testing.T) {
		handler, database, deps := newTestServer(t, testServerOptions{settle: time.Hour, documentSocket: true})
		docService := deps.Docs.(*docs.Service)
		issue := createArtifactIssue(t, handler)
		art := newDocument(t, handler, issue.Key, "browser.md", "Initial paragraph.\n")
		clearRoomState(t, database, art.ID)
		listener := listenDocChannels(t, database)

		if before := readRoomState(t, database, art.ID); before.exists {
			t.Fatalf("row before browser batch = %+v, want none", before)
		}
		headBefore := readHeadVersion(t, ctx, database, art.ID)
		peer := connectBrowserPeer(t, docService, art.ID)
		peer.appendParagraph(t, "Typed from browser.\n")
		testwait.Until(t, "browser batch to append to doc_updates", func() (int64, bool) {
			head := readHeadVersion(t, ctx, database, art.ID)
			return head, head > headBefore
		})
		headAfter := readHeadVersion(t, ctx, database, art.ID)
		notes := listener.collect(t)
		requireRoomState(t, "browser batch from no row", readRoomState(t, database, art.ID), 0, headAfter, false)
		requireHeadAnnouncement(t, "browser batch from no row", headPayloadsFor(t, notes, art.ID), 0, headAfter)

		// Second batch with an existing row keeps generation and advances head.
		peer.appendParagraph(t, "Second browser paragraph.\n")
		testwait.Until(t, "second browser batch to append to doc_updates", func() (int64, bool) {
			head := readHeadVersion(t, ctx, database, art.ID)
			return head, head > headAfter
		})
		headSecond := readHeadVersion(t, ctx, database, art.ID)
		notes = listener.collect(t)
		requireRoomState(t, "browser batch from existing row", readRoomState(t, database, art.ID), 0, headSecond, false)
		requireHeadAnnouncement(t, "browser batch from existing row", headPayloadsFor(t, notes, art.ID), 0, headSecond)
	})

	t.Run("parked append", func(t *testing.T) {
		handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
		issue := createArtifactIssue(t, handler)
		art := newDocument(t, handler, issue.Key, "parked.md", "Base.\n")
		clearRoomState(t, database, art.ID)
		listener := listenDocChannels(t, database)
		versioned := docs.NewPgVersioned(database)

		other := crdt.New(crdt.WithClientID(88))
		otherText := other.GetText("t")
		other.Transact(func(txn *crdt.Transaction) { otherText.Insert(txn, 0, "base", nil) })
		atBase := other.StateVector()
		other.Transact(func(txn *crdt.Transaction) { otherText.Insert(txn, 4, " parked", nil) })
		parked := crdt.EncodeStateAsUpdateV1(other, atBase)

		if before := readRoomState(t, database, art.ID); before.exists {
			t.Fatalf("row before parked append = %+v, want none", before)
		}
		v, err := versioned.AppendParkedUpdate(ctx, art.ID, parked)
		if err != nil {
			t.Fatalf("AppendParkedUpdate: %v", err)
		}
		headAfter := readHeadVersion(t, ctx, database, art.ID)
		if int64(v) != headAfter {
			t.Fatalf("AppendParkedUpdate version = %d, headVersion = %d", v, headAfter)
		}
		notes := listener.collect(t)
		requireRoomState(t, "parked append", readRoomState(t, database, art.ID), 0, headAfter, false)
		requireHeadAnnouncement(t, "parked append", headPayloadsFor(t, notes, art.ID), 0, headAfter)
	})

	t.Run("append outside a ledger", func(t *testing.T) {
		handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
		issue := createArtifactIssue(t, handler)
		art := newDocument(t, handler, issue.Key, "no-ledger.md", "Seed.\n")
		clearRoomState(t, database, art.ID)
		listener := listenDocChannels(t, database)
		versioned := docs.NewPgVersioned(database)

		if before := readRoomState(t, database, art.ID); before.exists {
			t.Fatalf("row before append outside a ledger = %+v, want none", before)
		}
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin tx: %v", err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		v, err := versioned.AppendUpdateTx(ctx, tx, art.ID, makeDocUpdate(t, 41, "Outside ledger.\n"), true)
		if err != nil {
			t.Fatalf("AppendUpdateTx outside a ledger: %v", err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit AppendUpdateTx: %v", err)
		}
		headAfter := readHeadVersion(t, ctx, database, art.ID)
		if int64(v) != headAfter {
			t.Fatalf("AppendUpdateTx version = %d, headVersion = %d", v, headAfter)
		}
		notes := listener.collect(t)
		requireRoomState(t, "append outside a ledger", readRoomState(t, database, art.ID), 0, headAfter, false)
		requireHeadAnnouncement(t, "append outside a ledger", headPayloadsFor(t, notes, art.ID), 0, headAfter)
	})

	t.Run("api edit", func(t *testing.T) {
		handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
		issue := createArtifactIssue(t, handler)
		art := newDocument(t, handler, issue.Key, "api-edit.md", "Alpha.\n")
		clearRoomState(t, database, art.ID)
		listener := listenDocChannels(t, database)

		if before := readRoomState(t, database, art.ID); before.exists {
			t.Fatalf("row before api edit = %+v, want none", before)
		}
		resp := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+art.ID+"/edits", map[string]any{
			"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": "Beta.\n"}},
		}, "alice")
		if resp.Code != http.StatusOK {
			t.Fatalf("api edit: status=%d body=%s", resp.Code, resp.Body.String())
		}
		headAfter := readHeadVersion(t, ctx, database, art.ID)
		notes := listener.collect(t)
		requireRoomState(t, "api edit", readRoomState(t, database, art.ID), 0, headAfter, false)
		requireHeadAnnouncement(t, "api edit", headPayloadsFor(t, notes, art.ID), 0, headAfter)
	})

	t.Run("rebuild route", func(t *testing.T) {
		handler, database, broken := newBrokenTestServer(t)
		issue := createArtifactIssue(t, handler)
		art := newDocument(t, handler, issue.Key, "rebuild-route.md", "Before rebuild.\n")
		clearRoomState(t, database, art.ID)
		listener := listenDocChannels(t, database)

		if before := readRoomState(t, database, art.ID); before.exists {
			t.Fatalf("row before rebuild route = %+v, want none", before)
		}
		broken.failNextLoad(art.ID)
		rebuilt := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+art.ID+"/rebuild", map[string]any{}, "alice")
		if rebuilt.Code != http.StatusOK {
			t.Fatalf("rebuild route (no row): status=%d body=%s", rebuilt.Code, rebuilt.Body.String())
		}
		head1 := readHeadVersion(t, ctx, database, art.ID)
		notes := listener.collect(t)
		requireRoomState(t, "rebuild route from no row", readRoomState(t, database, art.ID), 1, head1, false)
		requireHeadAnnouncement(t, "rebuild route from no row", headPayloadsFor(t, notes, art.ID), 1, head1)

		// Second rebuild raises generation from 1 to 2.
		broken.failNextLoad(art.ID)
		rebuilt2 := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+art.ID+"/rebuild", map[string]any{}, "alice")
		if rebuilt2.Code != http.StatusOK {
			t.Fatalf("rebuild route (second): status=%d body=%s", rebuilt2.Code, rebuilt2.Body.String())
		}
		head2 := readHeadVersion(t, ctx, database, art.ID)
		notes = listener.collect(t)
		requireRoomState(t, "rebuild route from row (1, h)", readRoomState(t, database, art.ID), 2, head2, false)
		requireHeadAnnouncement(t, "rebuild route from row (1, h)", headPayloadsFor(t, notes, art.ID), 2, head2)
	})

	t.Run("upload rebuild", func(t *testing.T) {
		handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
		issue := createArtifactIssue(t, handler)
		art := newDocument(t, handler, issue.Key, "upload-rebuild.md", "Before.\n")
		// Replace the document's single stored update with a history just under ygo's decode cap
		// so the upload hits rebuildUpload instead of an ordinary append.
		nearCap := makeNearCapHistory(t, "Before.\n")
		if _, err := database.Pool.Exec(ctx, `update doc_updates set update = $2 where artifact_id = $1`, art.ID, nearCap); err != nil {
			t.Fatalf("seed near-cap history: %v", err)
		}
		clearRoomState(t, database, art.ID)
		listener := listenDocChannels(t, database)

		if before := readRoomState(t, database, art.ID); before.exists {
			t.Fatalf("row before upload rebuild = %+v, want none", before)
		}
		uploaded := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{
			"name": "upload-rebuild.md", "content": "After upload rebuild.\n\n" + strings.Repeat("Extra paragraph.\n\n", 40),
		}, "alice")
		if uploaded.Code != http.StatusCreated && uploaded.Code != http.StatusOK {
			t.Fatalf("upload rebuild: status=%d body=%s", uploaded.Code, uploaded.Body.String())
		}
		var retiredCount int
		if err := database.Pool.QueryRow(ctx, `select count(*) from doc_retired_clients where artifact_id = $1`, art.ID).Scan(&retiredCount); err != nil {
			t.Fatalf("count doc_retired_clients: %v", err)
		}
		if retiredCount == 0 {
			t.Fatalf("upload wrote no doc_retired_clients rows; upload did not take the rebuildUpload path")
		}
		headAfter := readHeadVersion(t, ctx, database, art.ID)
		notes := listener.collect(t)
		requireRoomState(t, "upload rebuild", readRoomState(t, database, art.ID), 1, headAfter, false)
		requireHeadAnnouncement(t, "upload rebuild", headPayloadsFor(t, notes, art.ID), 1, headAfter)
	})

	t.Run("prune", func(t *testing.T) {
		handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
		issue := createArtifactIssue(t, handler)
		art := newDocument(t, handler, issue.Key, "prune.md", "First.\n")
		versioned := docs.NewPgVersioned(database)
		if _, err := versioned.AppendUpdate(ctx, art.ID, makeDocUpdate(t, 52, "Second.\n")); err != nil {
			t.Fatalf("append second update: %v", err)
		}
		clearRoomState(t, database, art.ID)
		listener := listenDocChannels(t, database)

		// Hold FOR UPDATE on doc_updates above target=1 so PruneAfter commits tx 1 and blocks at
		// tx 2's delete, letting us observe tx 1's committed row, headVersion and notification
		// separately from tx 2's.
		holderConn, err := database.Pool.Listener(ctx)
		if err != nil {
			t.Fatalf("open holder connection: %v", err)
		}
		defer func() { _ = holderConn.Close(context.Background()) }()
		holderTx, err := holderConn.Begin(ctx)
		if err != nil {
			t.Fatalf("begin holder tx: %v", err)
		}
		defer func() { _ = holderTx.Rollback(context.Background()) }()
		var heldVersion int64
		if err := holderTx.QueryRow(ctx, `
			select version from doc_updates where artifact_id = $1 and version > 1 for update
		`, art.ID).Scan(&heldVersion); err != nil {
			t.Fatalf("lock doc_updates row above target: %v", err)
		}
		holderPID := int32(holderConn.PgConn().PID())

		pruneState := makeDocUpdate(t, 51, "First.\n")
		pruneErr := make(chan error, 1)
		go func() {
			pruneErr <- versioned.PruneAfter(ctx, art.ID, persistence.Version(1), pruneState)
		}()

		// Wait until tx 2 is queued behind our row lock on doc_updates.
		testwait.Until(t, "prune tx 2 to wait on holder's row lock on doc_updates", func() (int, bool) {
			var waiters int
			if err := database.Pool.QueryRow(ctx, `
				select count(*) from pg_stat_activity
				where datname = current_database()
				  and `+lockwaittest.WaitingOn("transactionid")+`
				  and array_position(pg_blocking_pids(pid), $1) is not null
				  and query ilike '%delete from doc_updates%'
			`, holderPID).Scan(&waiters); err != nil {
				t.Fatalf("read prune tx 2 waiter: %v", err)
			}
			return waiters, waiters >= 1
		})

		// Transaction 1 committed: checkpoint stands at ceiling=1, max(version) is still 2,
		// headVersion is 1, doc_room_state is (1, 1), and tx 1 announced {v:1, g:1}.
		if ceiling, ok := readCheckpointCeiling(t, database, art.ID); !ok || ceiling != 1 {
			t.Fatalf("after prune tx 1: checkpoint = (%d, %t), want (1, true)", ceiling, ok)
		}
		if head := readHeadVersion(t, ctx, database, art.ID); head != 1 {
			t.Fatalf("after prune tx 1: headVersion = %d, want 1", head)
		}
		tx1Notes := listener.collect(t)
		tx1Row := readRoomState(t, database, art.ID)
		tx1Payloads := headPayloadsFor(t, tx1Notes, art.ID)

		// Release the row lock so tx 2 can finish regardless of whether tx 1 assertions fail.
		if err := holderTx.Rollback(ctx); err != nil {
			t.Fatalf("release holder lock: %v", err)
		}
		if err := testwait.Receive(t, "PruneAfter to finish tx 2", pruneErr); err != nil {
			t.Fatalf("PruneAfter: %v", err)
		}

		requireRoomState(t, "prune transaction 1", tx1Row, 1, 1, false)
		requireHeadAnnouncement(t, "prune transaction 1", tx1Payloads, 1, 1)

		// Transaction 2 committed: checkpoint gone, headVersion still 1, row unchanged at (1, 1),
		// and tx 2 announced {v:1, g:1} without incrementing generation.
		if _, ok := readCheckpointCeiling(t, database, art.ID); ok {
			t.Fatalf("after prune tx 2: doc_checkpoints row still stands")
		}
		if head := readHeadVersion(t, ctx, database, art.ID); head != 1 {
			t.Fatalf("after prune tx 2: headVersion = %d, want 1", head)
		}
		tx2Notes := listener.collect(t)
		requireRoomState(t, "prune transaction 2", readRoomState(t, database, art.ID), 1, 1, false)
		requireHeadAnnouncement(t, "prune transaction 2", headPayloadsFor(t, tx2Notes, art.ID), 1, 1)
	})

	t.Run("history delete", func(t *testing.T) {
		handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
		issue := createArtifactIssue(t, handler)
		art := newDocument(t, handler, issue.Key, "delete-history.md", "Delete me.\n")
		clearRoomState(t, database, art.ID)
		listener := listenDocChannels(t, database)
		versioned := docs.NewPgVersioned(database)

		if err := versioned.Delete(ctx, art.ID); err != nil {
			t.Fatalf("Delete (no row): %v", err)
		}
		if head := readHeadVersion(t, ctx, database, art.ID); head != 0 {
			t.Fatalf("headVersion after Delete = %d, want 0", head)
		}
		notes := listener.collect(t)
		requireRoomState(t, "history delete from no row", readRoomState(t, database, art.ID), 1, 0, false)
		requireHeadAnnouncement(t, "history delete from no row", headPayloadsFor(t, notes, art.ID), 1, 0)

		// Second delete after an append raises generation from 1 to 2 and resets head to 0.
		if _, err := versioned.AppendUpdate(ctx, art.ID, makeDocUpdate(t, 61, "Regrown.\n")); err != nil {
			t.Fatalf("append after delete: %v", err)
		}
		_ = listener.collect(t)
		if err := versioned.Delete(ctx, art.ID); err != nil {
			t.Fatalf("Delete (existing row): %v", err)
		}
		notes = listener.collect(t)
		requireRoomState(t, "history delete from row (1, 1)", readRoomState(t, database, art.ID), 2, 0, false)
		requireHeadAnnouncement(t, "history delete from row (1, 1)", headPayloadsFor(t, notes, art.ID), 2, 0)
	})

	t.Run("removal", func(t *testing.T) {
		handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
		issue := createArtifactIssue(t, handler)

		// Removal on an untouched document with no row before: inserts (0, 0, removed=true).
		docA := emptyDocument(t, handler, issue.Key, "untouched-no-row.md")
		clearRoomState(t, database, docA.ID)
		listener := listenDocChannels(t, database)
		removedDocument(t, handler, docA.ID)
		notes := listener.collect(t)
		requireRoomState(t, "removal from no row", readRoomState(t, database, docA.ID), 0, 0, true)
		if got := removedPayloadsFor(notes, docA.ID); len(got) != 1 {
			t.Fatalf("dispatch_doc_removed payloads for %s = %v, want 1", docA.ID, got)
		}

		// Removal on an untouched document with an existing row (3, 5): preserves (3, 5) and sets removed=true.
		docB := emptyDocument(t, handler, issue.Key, "untouched-with-row.md")
		if _, err := database.Pool.Exec(ctx, `
			insert into doc_room_state (artifact_id, generation, head, removed, removed_at)
			values ($1, 3, 5, false, null)
			on conflict (artifact_id) do update set generation = 3, head = 5, removed = false, removed_at = null
		`, docB.ID); err != nil {
			t.Fatalf("seed doc_room_state before removal: %v", err)
		}
		removedDocument(t, handler, docB.ID)
		notes = listener.collect(t)
		requireRoomState(t, "removal from existing row (3, 5)", readRoomState(t, database, docB.ID), 3, 5, true)
		if got := removedPayloadsFor(notes, docB.ID); len(got) != 1 {
			t.Fatalf("dispatch_doc_removed payloads for %s = %v, want 1", docB.ID, got)
		}
	})

	t.Run("removal cleanup", func(t *testing.T) {
		handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
		issue := createArtifactIssue(t, handler)
		oldDoc := emptyDocument(t, handler, issue.Key, "old-removed.md")
		youngDoc := emptyDocument(t, handler, issue.Key, "young-removed.md")
		triggerDoc := emptyDocument(t, handler, issue.Key, "trigger-removed.md")

		removedDocument(t, handler, oldDoc.ID)
		removedDocument(t, handler, youngDoc.ID)
		// Seed/backdate removed_at so this subtest directly tests the 1-day cleanup rule even if
		// an earlier removal already wrote the rows, and fail if removal did not write them.
		requireRoomState(t, "oldDoc removed row before backdate", readRoomState(t, database, oldDoc.ID), 0, 1, true)
		requireRoomState(t, "youngDoc removed row before backdate", readRoomState(t, database, youngDoc.ID), 0, 1, true)
		if _, err := database.Pool.Exec(ctx, `
			update doc_room_state set removed_at = now() - interval '25 hours' where artifact_id = $1
		`, oldDoc.ID); err != nil {
			t.Fatalf("backdate oldDoc removed_at 25h: %v", err)
		}
		if _, err := database.Pool.Exec(ctx, `
			update doc_room_state set removed_at = now() - interval '23 hours' where artifact_id = $1
		`, youngDoc.ID); err != nil {
			t.Fatalf("backdate youngDoc removed_at 23h: %v", err)
		}

		removedDocument(t, handler, triggerDoc.ID)
		if got := readRoomState(t, database, oldDoc.ID); got.exists {
			t.Fatalf("removed row 25h old still exists: %+v, want deleted by next removal", got)
		}
		if got := readRoomState(t, database, youngDoc.ID); !got.exists || !got.removed {
			t.Fatalf("removed row 23h old = %+v, want kept", got)
		}
		requireRoomState(t, "triggerDoc removed row", readRoomState(t, database, triggerDoc.ID), 0, 1, true)
	})

	t.Run("snapshot", func(t *testing.T) {
		handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
		issue := createArtifactIssue(t, handler)
		art := newDocument(t, handler, issue.Key, "snapshot.md", "Snapshot text.\n")
		headBefore := readHeadVersion(t, ctx, database, art.ID)
		requireRoomState(t, "document creation before snapshot", readRoomState(t, database, art.ID), 0, headBefore, false)

		listener := listenDocChannels(t, database)
		versioned := docs.NewPgVersioned(database)
		if _, err := versioned.CaptureSnapshot(ctx, art.ID, "snap-1", makeDocUpdate(t, 71, "Snapshot text.\n")); err != nil {
			t.Fatalf("CaptureSnapshot: %v", err)
		}
		notes := listener.collect(t)
		requireRoomState(t, "snapshot leaves row unchanged", readRoomState(t, database, art.ID), 0, headBefore, false)
		if got := headPayloadsFor(t, notes, art.ID); len(got) != 0 {
			t.Fatalf("snapshot announced dispatch_doc_head %+v, want none", got)
		}
	})

	t.Run("compaction", func(t *testing.T) {
		handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
		issue := createArtifactIssue(t, handler)
		art := newDocument(t, handler, issue.Key, "compaction.md", "Line one.\n")
		edited := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+art.ID+"/edits", map[string]any{
			"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": "Line two.\n"}},
		}, "alice")
		if edited.Code != http.StatusOK {
			t.Fatalf("edit before compaction: status=%d body=%s", edited.Code, edited.Body.String())
		}
		headBefore := readHeadVersion(t, ctx, database, art.ID)
		requireRoomState(t, "edit before compaction", readRoomState(t, database, art.ID), 0, headBefore, false)

		listener := listenDocChannels(t, database)
		versioned := docs.NewPgVersioned(database)
		deleted, err := versioned.Compact(ctx, art.ID, 1)
		if err != nil {
			t.Fatalf("Compact: %v", err)
		}
		if deleted == 0 {
			t.Fatalf("Compact deleted 0 rows, want >= 1")
		}
		notes := listener.collect(t)
		requireRoomState(t, "compaction leaves row unchanged", readRoomState(t, database, art.ID), 0, headBefore, false)
		if got := headPayloadsFor(t, notes, art.ID); len(got) != 0 {
			t.Fatalf("compaction announced dispatch_doc_head %+v, want none", got)
		}
	})

	t.Run("recovery by a snapshot", func(t *testing.T) {
		handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
		installRollbackTriggers(t, database)
		issue := createArtifactIssue(t, handler)
		art := newDocument(t, handler, issue.Key, "recovery.md", "Keep.\n")
		versioned := docs.NewPgVersioned(database)
		if _, err := versioned.AppendUpdate(ctx, art.ID, makeDocUpdate(t, 72, "Pruned.\n")); err != nil {
			t.Fatalf("append update to prune: %v", err)
		}
		clearRoomState(t, database, art.ID)

		// Abort prune tx 2 so tx 1 commits a stranded checkpoint with row (1, 1).
		setAbortCheckpointDelete(t, database, art.ID, true)
		if err := versioned.PruneAfter(ctx, art.ID, persistence.Version(1), makeDocUpdate(t, 73, "Keep.\n")); err == nil {
			t.Fatalf("PruneAfter with tx 2 trigger succeeded, want rollback error")
		}
		setAbortCheckpointDelete(t, database, art.ID, false)

		if ceiling, ok := readCheckpointCeiling(t, database, art.ID); !ok || ceiling != 1 {
			t.Fatalf("stranded checkpoint = (%d, %t), want (1, true)", ceiling, ok)
		}
		requireRoomState(t, "stranded prune tx 1 before recovery", readRoomState(t, database, art.ID), 1, 1, false)

		listener := listenDocChannels(t, database)
		if _, err := versioned.CaptureSnapshot(ctx, art.ID, "after-recovery", makeDocUpdate(t, 73, "Keep.\n")); err != nil {
			t.Fatalf("CaptureSnapshot recovery: %v", err)
		}
		if _, ok := readCheckpointCeiling(t, database, art.ID); ok {
			t.Fatalf("checkpoint still present after CaptureSnapshot recovery")
		}
		if head := readHeadVersion(t, ctx, database, art.ID); head != 1 {
			t.Fatalf("headVersion after recovery = %d, want 1", head)
		}
		notes := listener.collect(t)
		requireRoomState(t, "recovery by a snapshot leaves row unchanged", readRoomState(t, database, art.ID), 1, 1, false)
		if got := headPayloadsFor(t, notes, art.ID); len(got) != 0 {
			t.Fatalf("recovery by a snapshot announced dispatch_doc_head %+v, want none", got)
		}
	})

	// requireRecordedRoomHead requires the room head contract's read through the pool to answer
	// the row's own pair, recording the history the joined transaction left.
	requireRecordedRoomHead := func(t *testing.T, what string, database *store.Store, artifactID string, wantGen, wantHead int64) {
		t.Helper()
		head, err := docs.ReadRoomHead(ctx, database.Pool, artifactID)
		if err != nil {
			t.Fatalf("%s: ReadRoomHead: %v", what, err)
		}
		if head != (docs.RoomHead{Generation: wantGen, Head: wantHead, Recorded: true}) {
			t.Fatalf("%s: ReadRoomHead = %+v, want generation %d, head %d, Recorded", what, head, wantGen, wantHead)
		}
	}

	// A transaction a caller joined that appends to a document and then rebuilds it leaves the row
	// the rebuild wrote: the generation raised once and the seed's version as the head, which is
	// where the history stands. The appended version is gone with the rest of the history the
	// rebuild replaced, so the commit writes no row and announces nothing of it.
	t.Run("append then rebuild in one joined transaction", func(t *testing.T) {
		handler, database, deps := newTestServer(t, testServerOptions{settle: time.Hour})
		docService := deps.Docs.(*docs.Service)
		issue := createArtifactIssue(t, handler)
		art := newDocument(t, handler, issue.Key, "append-rebuild.md", "Before.\n")
		headBefore := readHeadVersion(t, ctx, database, art.ID)
		requireRoomState(t, "document creation before the joined transaction", readRoomState(t, database, art.ID), 0, headBefore, false)
		listener := listenDocChannels(t, database)
		versioned := docs.NewPgVersioned(database)

		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the joined transaction: %v", err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		joined, ledger := docService.Join(ctx, tx)
		defer ledger.Discard()
		appended, err := versioned.AppendUpdateTx(joined, tx, art.ID, makeDocUpdate(t, 91, "Appended.\n"), true)
		if err != nil {
			t.Fatalf("append in the joined transaction: %v", err)
		}
		if int64(appended) != headBefore+1 {
			t.Fatalf("the joined append stored version %d, want %d", appended, headBefore+1)
		}
		if _, err := versioned.RebuildTx(joined, tx, art.ID, persistence.Version(headBefore), 0, makeDocUpdate(t, 92, "Rebuilt.\n")); err != nil {
			t.Fatalf("rebuild after the append in the joined transaction: %v", err)
		}
		if err := ledger.Commit(ctx); err != nil {
			t.Fatalf("commit the joined transaction: %v", err)
		}

		seedHead := headBefore + 2
		if head := readHeadVersion(t, ctx, database, art.ID); head != seedHead {
			t.Fatalf("headVersion after the joined append and rebuild = %d, want the seed's %d", head, seedHead)
		}
		if count := storedUpdateCount(t, database, art.ID); count != 1 {
			t.Fatalf("doc_updates holds %d rows after the rebuild, want the seed alone", count)
		}
		notes := listener.collect(t)
		requireRoomState(t, "append then rebuild", readRoomState(t, database, art.ID), 1, seedHead, false)
		requireHeadAnnouncement(t, "append then rebuild", headPayloadsFor(t, notes, art.ID), 1, seedHead)
		requireRecordedRoomHead(t, "append then rebuild", database, art.ID, 1, seedHead)
	})

	// The other order: a rebuild and then an append past the seed in one joined transaction leaves
	// the generation the rebuild raised and the append's version as the head.
	t.Run("rebuild then append in one joined transaction", func(t *testing.T) {
		handler, database, deps := newTestServer(t, testServerOptions{settle: time.Hour})
		docService := deps.Docs.(*docs.Service)
		issue := createArtifactIssue(t, handler)
		art := newDocument(t, handler, issue.Key, "rebuild-append.md", "Before.\n")
		headBefore := readHeadVersion(t, ctx, database, art.ID)
		requireRoomState(t, "document creation before the joined transaction", readRoomState(t, database, art.ID), 0, headBefore, false)
		listener := listenDocChannels(t, database)
		versioned := docs.NewPgVersioned(database)

		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the joined transaction: %v", err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		joined, ledger := docService.Join(ctx, tx)
		defer ledger.Discard()
		report, err := versioned.RebuildTx(joined, tx, art.ID, persistence.Version(headBefore), 0, makeDocUpdate(t, 93, "Rebuilt.\n"))
		if err != nil {
			t.Fatalf("rebuild in the joined transaction: %v", err)
		}
		if report.Head != headBefore+1 {
			t.Fatalf("the rebuild's seed is at version %d, want %d", report.Head, headBefore+1)
		}
		appended, err := versioned.AppendUpdateTx(joined, tx, art.ID, makeDocUpdate(t, 94, "Appended after the rebuild.\n"), true)
		if err != nil {
			t.Fatalf("append after the rebuild in the joined transaction: %v", err)
		}
		if int64(appended) != headBefore+2 {
			t.Fatalf("the append after the rebuild stored version %d, want %d", appended, headBefore+2)
		}
		if err := ledger.Commit(ctx); err != nil {
			t.Fatalf("commit the joined transaction: %v", err)
		}

		appendedHead := headBefore + 2
		if head := readHeadVersion(t, ctx, database, art.ID); head != appendedHead {
			t.Fatalf("headVersion after the joined rebuild and append = %d, want the append's %d", head, appendedHead)
		}
		if count := storedUpdateCount(t, database, art.ID); count != 2 {
			t.Fatalf("doc_updates holds %d rows after the rebuild and the append, want the seed and the append", count)
		}
		notes := listener.collect(t)
		requireRoomState(t, "rebuild then append", readRoomState(t, database, art.ID), 1, appendedHead, false)
		requireHeadAnnouncement(t, "rebuild then append", headPayloadsFor(t, notes, art.ID), 1, appendedHead)
		requireRecordedRoomHead(t, "rebuild then append", database, art.ID, 1, appendedHead)
	})

	t.Run("rollback", func(t *testing.T) {
		assertUnchangedAfterRollback := func(t *testing.T, what string, database *store.Store, listener *docNotifyListener, artID string, rowBefore roomStateRow, headBefore int64, countBefore int) {
			t.Helper()
			if rowAfter := readRoomState(t, database, artID); !rowAfter.same(rowBefore) {
				t.Fatalf("%s rollback: doc_room_state changed from %+v to %+v", what, rowBefore, rowAfter)
			}
			if headAfter := readHeadVersion(t, ctx, database, artID); headAfter != headBefore {
				t.Fatalf("%s rollback: headVersion changed from %d to %d", what, headBefore, headAfter)
			}
			if countAfter := storedUpdateCount(t, database, artID); countAfter != countBefore {
				t.Fatalf("%s rollback: doc_updates count changed from %d to %d", what, countBefore, countAfter)
			}
			if _, cpAfter := readCheckpointCeiling(t, database, artID); cpAfter {
				t.Fatalf("%s rollback: doc_checkpoints holds a row for the document where none stood before", what)
			}
			notes := listener.collect(t)
			if got := headPayloadsFor(t, notes, artID); len(got) != 0 {
				t.Fatalf("%s rollback: heard dispatch_doc_head %+v, want none", what, got)
			}
			if got := removedPayloadsFor(notes, artID); len(got) != 0 {
				t.Fatalf("%s rollback: heard dispatch_doc_removed %+v, want none", what, got)
			}
		}

		// Each writer's transaction is made to roll back at its commit two ways, from a document
		// whose row stands at (standingGeneration, its head) (standRoomState). Its room state
		// row's write fails: its other writes must go back with the row. Another of its writes
		// fails: the row must go back with them. A writer whose row write ran outside its
		// transaction keeps that row written in the second; in the first the trigger refuses that
		// write wherever it runs, so only the second shows it.
		causes := []struct {
			name string
			arm  func(t *testing.T, database *store.Store, artifactID string)
		}{
			{"its room state write fails", func(t *testing.T, database *store.Store, artifactID string) {
				setAbortRoomState(t, database, artifactID, true)
			}},
			{"another of its writes fails", setAbortOtherWrites},
		}
		eachCause := func(t *testing.T, row func(t *testing.T, arm func(*testing.T, *store.Store, string))) {
			for _, cause := range causes {
				t.Run(cause.name, func(t *testing.T) { row(t, cause.arm) })
			}
		}

		t.Run("browser batch", func(t *testing.T) {
			eachCause(t, func(t *testing.T, arm func(*testing.T, *store.Store, string)) {
				handler, database, deps := newTestServer(t, testServerOptions{settle: time.Hour, documentSocket: true})
				installRollbackTriggers(t, database)
				docService := deps.Docs.(*docs.Service)
				issue := createArtifactIssue(t, handler)
				art := newDocument(t, handler, issue.Key, "rb-browser.md", "Initial.\n")
				rowBefore := standRoomState(t, ctx, database, art.ID)
				peer := connectBrowserPeer(t, docService, art.ID)
				listener := listenDocChannels(t, database)
				headBefore := readHeadVersion(t, ctx, database, art.ID)
				countBefore := storedUpdateCount(t, database, art.ID)

				arm(t, database, art.ID)
				peer.appendParagraph(t, "Should roll back.\n")

				// Wait until either the room fails and closes the peer (expected rollback) or the
				// update committed (a batch whose commit the trigger did not stop).
				ended := false
				testwait.Until(t, "browser batch to fail or commit", func() (string, bool) {
					select {
					case <-peer.connection().Ended:
						ended = true
						return "peer ended", true
					default:
					}
					if readHeadVersion(t, ctx, database, art.ID) > headBefore {
						return "committed past head", true
					}
					return "waiting", false
				})
				if !ended {
					t.Fatalf("browser batch rollback: peer socket stayed open and doc_updates advanced to %d (the deferred abort did not fire)", readHeadVersion(t, ctx, database, art.ID))
				}
				assertUnchangedAfterRollback(t, "browser batch", database, listener, art.ID, rowBefore, headBefore, countBefore)
			})
		})

		t.Run("parked append", func(t *testing.T) {
			eachCause(t, func(t *testing.T, arm func(*testing.T, *store.Store, string)) {
				handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
				installRollbackTriggers(t, database)
				issue := createArtifactIssue(t, handler)
				art := newDocument(t, handler, issue.Key, "rb-parked.md", "Initial.\n")
				rowBefore := standRoomState(t, ctx, database, art.ID)
				listener := listenDocChannels(t, database)
				headBefore := readHeadVersion(t, ctx, database, art.ID)
				countBefore := storedUpdateCount(t, database, art.ID)

				arm(t, database, art.ID)
				versioned := docs.NewPgVersioned(database)
				if _, err := versioned.AppendParkedUpdate(ctx, art.ID, makeDocUpdate(t, 81, "Parked.\n")); err == nil {
					t.Fatalf("AppendParkedUpdate succeeded with the deferred abort armed, want error")
				}
				assertUnchangedAfterRollback(t, "parked append", database, listener, art.ID, rowBefore, headBefore, countBefore)
			})
		})

		t.Run("append outside a ledger", func(t *testing.T) {
			eachCause(t, func(t *testing.T, arm func(*testing.T, *store.Store, string)) {
				handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
				installRollbackTriggers(t, database)
				issue := createArtifactIssue(t, handler)
				art := newDocument(t, handler, issue.Key, "rb-no-ledger.md", "Initial.\n")
				rowBefore := standRoomState(t, ctx, database, art.ID)
				listener := listenDocChannels(t, database)
				headBefore := readHeadVersion(t, ctx, database, art.ID)
				countBefore := storedUpdateCount(t, database, art.ID)

				arm(t, database, art.ID)
				versioned := docs.NewPgVersioned(database)
				tx, err := database.Pool.Begin(ctx)
				if err != nil {
					t.Fatalf("begin tx: %v", err)
				}
				defer func() { _ = tx.Rollback(ctx) }()
				_, appendErr := versioned.AppendUpdateTx(ctx, tx, art.ID, makeDocUpdate(t, 82, "Outside.\n"), true)
				commitErr := tx.Commit(ctx)
				if appendErr == nil && commitErr == nil {
					t.Fatalf("AppendUpdateTx + Commit succeeded with the deferred abort armed, want error")
				}
				assertUnchangedAfterRollback(t, "append outside a ledger", database, listener, art.ID, rowBefore, headBefore, countBefore)
			})
		})

		t.Run("api edit", func(t *testing.T) {
			eachCause(t, func(t *testing.T, arm func(*testing.T, *store.Store, string)) {
				handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
				installRollbackTriggers(t, database)
				issue := createArtifactIssue(t, handler)
				art := newDocument(t, handler, issue.Key, "rb-edit.md", "Initial.\n")
				rowBefore := standRoomState(t, ctx, database, art.ID)
				listener := listenDocChannels(t, database)
				headBefore := readHeadVersion(t, ctx, database, art.ID)
				countBefore := storedUpdateCount(t, database, art.ID)

				arm(t, database, art.ID)
				resp := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+art.ID+"/edits", map[string]any{
					"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": "Rolled back.\n"}},
				}, "alice")
				if resp.Code == http.StatusOK {
					t.Fatalf("api edit succeeded (200) with the deferred abort armed, want error")
				}
				assertUnchangedAfterRollback(t, "api edit", database, listener, art.ID, rowBefore, headBefore, countBefore)
			})
		})

		t.Run("rebuild route", func(t *testing.T) {
			eachCause(t, func(t *testing.T, arm func(*testing.T, *store.Store, string)) {
				handler, database, broken := newBrokenTestServer(t)
				installRollbackTriggers(t, database)
				issue := createArtifactIssue(t, handler)
				art := newDocument(t, handler, issue.Key, "rb-rebuild.md", "Initial.\n")
				rowBefore := standRoomState(t, ctx, database, art.ID)
				listener := listenDocChannels(t, database)
				headBefore := readHeadVersion(t, ctx, database, art.ID)
				countBefore := storedUpdateCount(t, database, art.ID)

				arm(t, database, art.ID)
				broken.failNextLoad(art.ID)
				resp := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+art.ID+"/rebuild", map[string]any{}, "alice")
				if resp.Code == http.StatusOK {
					t.Fatalf("rebuild route succeeded (200) with the deferred abort armed, want error")
				}
				assertUnchangedAfterRollback(t, "rebuild route", database, listener, art.ID, rowBefore, headBefore, countBefore)
			})
		})

		t.Run("upload rebuild", func(t *testing.T) {
			eachCause(t, func(t *testing.T, arm func(*testing.T, *store.Store, string)) {
				handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
				installRollbackTriggers(t, database)
				issue := createArtifactIssue(t, handler)
				art := newDocument(t, handler, issue.Key, "rb-upload.md", "Before.\n")
				nearCap := makeNearCapHistory(t, "Before.\n")
				if _, err := database.Pool.Exec(ctx, `update doc_updates set update = $2 where artifact_id = $1`, art.ID, nearCap); err != nil {
					t.Fatalf("seed near-cap history: %v", err)
				}
				rowBefore := standRoomState(t, ctx, database, art.ID)
				listener := listenDocChannels(t, database)
				headBefore := readHeadVersion(t, ctx, database, art.ID)
				countBefore := storedUpdateCount(t, database, art.ID)

				arm(t, database, art.ID)
				resp := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{
					"name": "rb-upload.md", "content": "After rolled back upload rebuild.\n\n" + strings.Repeat("Extra paragraph.\n\n", 40),
				}, "alice")
				if resp.Code == http.StatusOK || resp.Code == http.StatusCreated {
					t.Fatalf("upload rebuild succeeded (%d) with the deferred abort armed, want error", resp.Code)
				}
				assertUnchangedAfterRollback(t, "upload rebuild", database, listener, art.ID, rowBefore, headBefore, countBefore)
			})
		})

		t.Run("prune tx 1", func(t *testing.T) {
			eachCause(t, func(t *testing.T, arm func(*testing.T, *store.Store, string)) {
				handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
				installRollbackTriggers(t, database)
				issue := createArtifactIssue(t, handler)
				art := newDocument(t, handler, issue.Key, "rb-prune1.md", "First.\n")
				versioned := docs.NewPgVersioned(database)
				if _, err := versioned.AppendUpdate(ctx, art.ID, makeDocUpdate(t, 83, "Second.\n")); err != nil {
					t.Fatalf("append second update: %v", err)
				}
				rowBefore := standRoomState(t, ctx, database, art.ID)
				listener := listenDocChannels(t, database)
				headBefore := readHeadVersion(t, ctx, database, art.ID)
				countBefore := storedUpdateCount(t, database, art.ID)

				arm(t, database, art.ID)
				if err := versioned.PruneAfter(ctx, art.ID, persistence.Version(1), makeDocUpdate(t, 84, "First.\n")); err == nil {
					t.Fatalf("PruneAfter tx 1 succeeded with the deferred abort armed, want error")
				}
				assertUnchangedAfterRollback(t, "prune tx 1", database, listener, art.ID, rowBefore, headBefore, countBefore)
			})
		})

		t.Run("prune tx 2", func(t *testing.T) {
			handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
			installRollbackTriggers(t, database)
			issue := createArtifactIssue(t, handler)
			art := newDocument(t, handler, issue.Key, "rb-prune2.md", "First.\n")
			versioned := docs.NewPgVersioned(database)
			if _, err := versioned.AppendUpdate(ctx, art.ID, makeDocUpdate(t, 85, "Second.\n")); err != nil {
				t.Fatalf("append second update: %v", err)
			}
			standRoomState(t, ctx, database, art.ID)
			listener := listenDocChannels(t, database)

			setAbortCheckpointDelete(t, database, art.ID, true)
			if err := versioned.PruneAfter(ctx, art.ID, persistence.Version(1), makeDocUpdate(t, 86, "First.\n")); err == nil {
				t.Fatalf("PruneAfter tx 2 succeeded under deferred doc_checkpoints delete abort trigger, want error")
			}
			// tx 1 committed: checkpoint stands at ceiling=1, both doc_updates rows remain,
			// doc_room_state holds (standingGeneration+1, 1), and only tx 1's single notification
			// was heard.
			if ceiling, ok := readCheckpointCeiling(t, database, art.ID); !ok || ceiling != 1 {
				t.Fatalf("after prune tx 2 rollback: checkpoint = (%d, %t), want (1, true)", ceiling, ok)
			}
			if count := storedUpdateCount(t, database, art.ID); count != 2 {
				t.Fatalf("after prune tx 2 rollback: doc_updates count = %d, want 2 (tx 2 delete rolled back)", count)
			}
			if head := readHeadVersion(t, ctx, database, art.ID); head != 1 {
				t.Fatalf("after prune tx 2 rollback: headVersion = %d, want 1", head)
			}
			requireRoomState(t, "after prune tx 2 rollback", readRoomState(t, database, art.ID), standingGeneration+1, 1, false)
			notes := listener.collect(t)
			payloads := headPayloadsFor(t, notes, art.ID)
			if len(payloads) != 1 {
				t.Fatalf("after prune tx 2 rollback: heard %d dispatch_doc_head payloads (%+v), want 1 (tx 1 only)", len(payloads), payloads)
			}
			requireHeadAnnouncement(t, "prune tx 1 before tx 2 rollback", payloads, standingGeneration+1, 1)
		})

		t.Run("history delete", func(t *testing.T) {
			eachCause(t, func(t *testing.T, arm func(*testing.T, *store.Store, string)) {
				handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
				installRollbackTriggers(t, database)
				issue := createArtifactIssue(t, handler)
				art := newDocument(t, handler, issue.Key, "rb-delete.md", "Keep.\n")
				rowBefore := standRoomState(t, ctx, database, art.ID)
				listener := listenDocChannels(t, database)
				headBefore := readHeadVersion(t, ctx, database, art.ID)
				countBefore := storedUpdateCount(t, database, art.ID)

				arm(t, database, art.ID)
				versioned := docs.NewPgVersioned(database)
				if err := versioned.Delete(ctx, art.ID); err == nil {
					t.Fatalf("Delete succeeded with the deferred abort armed, want error")
				}
				assertUnchangedAfterRollback(t, "history delete", database, listener, art.ID, rowBefore, headBefore, countBefore)
			})
		})

		t.Run("removal", func(t *testing.T) {
			eachCause(t, func(t *testing.T, arm func(*testing.T, *store.Store, string)) {
				handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
				installRollbackTriggers(t, database)
				issue := createArtifactIssue(t, handler)
				art := emptyDocument(t, handler, issue.Key, "rb-removal.md")
				rowBefore := standRoomState(t, ctx, database, art.ID)
				listener := listenDocChannels(t, database)
				headBefore := readHeadVersion(t, ctx, database, art.ID)
				countBefore := storedUpdateCount(t, database, art.ID)

				arm(t, database, art.ID)
				resp := removeDocument(t, handler, art.ID)
				if resp.Code == http.StatusNoContent {
					t.Fatalf("DELETE artifact succeeded (204) with the deferred abort armed, want error")
				}
				var stillThere bool
				if err := database.Pool.QueryRow(ctx, `select exists(select 1 from artifacts where id = $1)`, art.ID).Scan(&stillThere); err != nil {
					t.Fatalf("check artifact still exists: %v", err)
				}
				if !stillThere {
					t.Fatalf("artifact %s was deleted despite the rollback", art.ID)
				}
				assertUnchangedAfterRollback(t, "removal", database, listener, art.ID, rowBefore, headBefore, countBefore)
			})
		})
	})
}
