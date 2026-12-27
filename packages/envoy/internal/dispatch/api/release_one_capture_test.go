package api

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// TestReleaseOneWritesNoMessage drives every writer of a post (postWriters) once on a server whose
// database holds a moved post of each shape, written by SQL into the message tables as a base
// write after the migration writes it, and an audit trigger of the test's own on every row a
// message holds: each message-side table, and each shared table's rows of a message. Once every
// delivery intent has settled, no frame the listener stand-in or the queue's publisher took is a
// message.* frame, no event the writers appended is a message.* event, and every audited write
// came from inside a trigger (pg_trigger_depth() of 2 or more, the mirror's) and names a moved
// post: release 1 sends no statement that writes a message, and the base, which serves beside it,
// reads its writes of a moved post through the mirror alone. One write is allowed: the queue's
// claim, embed or settle of a message_block window the base left pending (embedQueueColumns).
//
// Under -update it writes the frames fixture of cmd/listener before its assertions, so the
// fixture is written from the run whose frames the assertions judge.
func TestReleaseOneWritesNoMessage(t *testing.T) {
	t.Parallel()
	rig := newReleaseOneRig(t)
	rig.installAudit(t)
	since := rig.newestEvent(t)
	rig.startRelay(t)
	for _, writer := range postWriters {
		t.Run(writer.name(), func(t *testing.T) { writer.drive(t, rig) })
	}
	rig.settleEveryIntent(t)
	rig.requireMessageWindowsEmbedded(t)
	frames := rig.capturedFrames(t)
	if *updateFixtures {
		rig.writeFrames(t, frames)
	}
	faults := map[string]int{}
	for _, frame := range frames {
		if strings.HasPrefix(frame.Event.Type, "message.") {
			faults[fmt.Sprintf("%s was sent a %s frame of post %s: release 1 sends every targeted delivery as a comment.* frame",
				frame.to, frame.Event.Type, frame.post())]++
		}
	}
	for _, event := range rig.messageEventsAfter(t, since) {
		faults[fmt.Sprintf("the writers appended a %s of %s: release 1 appends no message.* event", event.kind, event.post)]++
	}
	moved := rig.movedPosts(t)
	for _, write := range rig.audited(t) {
		if write.depth < 2 {
			faults[fmt.Sprintf("%s of a %s row of post %s came from a statement the server sent (trigger depth %d): release 1 writes a message table only through the mirror",
				write.op, write.table, write.post, write.depth)]++
		}
		if !moved[write.post] {
			faults[fmt.Sprintf("%s of a %s row of post %s names no moved post: the mirror carries only a moved post, and a reply in a moved thread",
				write.op, write.table, write.post)]++
		}
	}
	for _, fault := range slices.Sorted(maps.Keys(faults)) {
		t.Errorf("%s (%d times)", fault, faults[fault])
	}
}

// releaseOneFramesFixture is the frames fixture of cmd/listener, from this package's directory.
const releaseOneFramesFixture = "../../../cmd/listener/testdata/release_one_direct_post_frames.json"

// The kinds of frame the fixture holds, in its order: the six kinds of a direct post's frame, and
// a carried role post's frame, which is none of them and which the edge listener withholds.
const (
	frameDirectPost        = "direct post"
	frameDirectReply       = "reply in a direct conversation"
	frameBroadcastCopy     = "broadcast copy"
	frameRewriteQuestion   = "Ask Rewrite side question"
	frameDefineQuestion    = "Define side question"
	frameCarriedDirectPost = "carried direct post"
	frameCarriedRolePost   = "carried role post"
)

var releaseOneFrameKinds = []string{
	frameDirectPost, frameDirectReply, frameBroadcastCopy, frameRewriteQuestion, frameDefineQuestion,
	frameCarriedDirectPost, frameCarriedRolePost,
}

// The sessions and the role the rig's listener stand-in knows besides s-alpha and s-beta: the
// writer session of an ask, whose host takes btw (askWriter); a session whose id is a uuid, which
// a Stop names; and a session the listener holds no record of, whose message Dispatch queues.
const (
	releaseOneStopped = interruptTestSession
	releaseOneGone    = "s-gone"
	releaseOneRole    = "r-alpha"
)

// releaseOneRig is the server the release-1 capture drives every writer and reader of a post on:
// newIntentRig's server, as newInventoryRig builds it, with the inventory's sessions, role and
// project document; its listener stand-in reached through a front that keeps every send whole
// (sends); Rewrite and Define on a stand-in model; the agent stream a Stop asks (stream); the
// recorder of the queue's direct publishes (queued); what the outbox beside it publishes once it
// runs (published); the kept lanes and expiry notices that outbox reads (keptLanes); one moved
// post of each shape (moved); and the moved direct conversations the Inbox dismissal writers each
// take one of (dismissable). kept is the post whose frame stands for each kind in the frames
// fixture.
type releaseOneRig struct {
	*inventoryRig
	sends       *sendLog
	stream      *agentstream.Memory
	queued      *AgentPublishRecorder
	published   *recordingOutboxPublisher
	keptLanes   *keptLaneStandIn
	moved       storetest.MessageShapes
	dismissable []string
	dismissed   int

	mu   sync.Mutex
	kept map[string]string
}

// baseWriteMarker is written into each statement a releaseOneRig sends in a base process's place
// once the rig serves (expireKeptCopy, baseEditOfAMovedPost), after its first word, since
// pg_stat_statements records a statement from its first token and drops a comment before it: a
// write of a message table that only a build before release 1 makes, which
// TestReleaseOneSendsNoStatementThatNamesAMessageTable leaves out of the statements release 1
// sends.
const baseWriteMarker = "/* a base process's write */"

func newReleaseOneRig(t *testing.T) *releaseOneRig {
	t.Helper()
	steer := []string{"steer"}
	listener := newReadAsBeforeListener(t, map[string]readAsBeforeSession{
		"s-alpha":         {title: "alpha", capabilities: steer},
		"s-beta":          {title: "beta", capabilities: steer},
		askWriter:         {title: "writer", capabilities: []string{"btw", "steer"}},
		releaseOneStopped: {title: "stop target", capabilities: steer},
		releaseOneGone:    {title: "gone", capabilities: steer, registry: readAsBeforeGone},
	}, map[string]string{releaseOneRole: "s-alpha"})
	sends := newSendLog(t, listener.url)
	listener.url = sends.url
	stand := modeltest.New(t,
		modeltest.Rule{Contains: rewriteMarker, Reply: modeltest.Reply{Text: keptRewrite(t)}},
		modeltest.Rule{Contains: defineMarker, Reply: modeltest.Reply{Text: `{"definitions":[{"words":"store","meaning":"The table where a held text waits until it posts.","links":[]}]}`}},
	)
	stream := agentstream.NewMemory()
	intent := newIntentRig(t, "REL", listener, nil, testServerOptions{
		rewriteDefine: NewRewriteDefine(RewriteDefineConfig{Model: standInModel(stand.URL), Rules: reviewer.DefaultRules}),
		agentStream:   stream,
	})
	queued, ok := intent.served.deps.AgentPublisher.(*AgentPublishRecorder)
	if !ok {
		t.Fatalf("the rig's server queues through %T, not a recorder", intent.served.deps.AgentPublisher)
	}
	rig := &releaseOneRig{
		inventoryRig: &inventoryRig{intentRig: intent},
		sends:        sends, stream: stream, queued: queued, published: &recordingOutboxPublisher{}, keptLanes: &keptLaneStandIn{},
		kept: map[string]string{},
	}
	rig.document = createProjectDocument(t, rig.handler, "REL", "Release one notes", "# Release one notes\n").ID
	rig.moved = storetest.SeedMessageShapes(t, rig.database, storetest.MessageShapesOn{
		IssueKey: rig.issue, Login: "alice", Sessions: [3]string{"s-alpha", "s-beta", releaseOneGone}, Role: releaseOneRole,
	})
	rig.queueMessageWindow(t)
	rig.dismissable = seedDirectThreadsToAnswer(t, rig, 4)
	return rig
}

// seedDirectThreadsToAnswer writes, by SQL as the release before wrote them, count direct
// messages of alice's to s-alpha, each with its attempt 1 sent to s-alpha, and answers their ids:
// moved conversations the Inbox draws once s-alpha answers one (answeredThread), which its
// dismissal writers dismiss.
func seedDirectThreadsToAnswer(t *testing.T, rig *releaseOneRig, count int) []string {
	t.Helper()
	ctx := context.Background()
	roots := make([]string, count)
	for index := range roots {
		if err := rig.database.Pool.QueryRow(ctx, `
			insert into messages (author, body, target) values ('{"kind":"user","id":"alice"}', $1, 'session:s-alpha')
			returning id::text`, fmt.Sprintf("A moved thread to dismiss, %d", index)).Scan(&roots[index]); err != nil {
			t.Fatalf("write a moved direct message: %v", err)
		}
		if _, err := storetest.ExecAttempts(ctx, rig.database.Pool, `
			insert into message_deliveries (message_id, attempt, delivery, session_id, state, envelope_id, requested_by)
			values ($1, 1, 'btw', 's-alpha', 'sent', $2, '{"kind":"user","id":"alice"}')`, roots[index], "envelope-"+roots[index]); err != nil {
			t.Fatalf("write the attempt of the moved direct message %s: %v", roots[index], err)
		}
	}
	return roots
}

// queueMessageWindow leaves a message_block window of the cited moved post's first block pending
// and due, as the base's window arm leaves one: either build's queue takes any pending row, so
// release 1's embed scan embeds it.
func (rig *releaseOneRig) queueMessageWindow(t *testing.T) {
	t.Helper()
	tag, err := rig.database.Pool.Exec(context.Background(), `
		insert into embeddings (kind, id, text_snapshot, content_hash, covers)
		select 'message_block', 'message/' || b.message_id || '#' || b.block_id, 'A queued window.',
		       encode(sha256(convert_to('A queued window.', 'UTF8')), 'hex'),
		       array['message/' || b.message_id || '#' || b.block_id]
		from message_blocks b where b.message_id = $1::uuid
		order by b.block_id limit 1
		on conflict (kind, id) do update set embedded_hash = null, embedding = null, model = null, next_attempt_at = now()`,
		rig.movedPost(t, storetest.ShapeCitedBlock))
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("queue a window of the cited moved post: rows=%d err=%v", tag.RowsAffected(), err)
	}
}

// requireMessageWindowsEmbedded fails t unless release 1's queue embedded every message_block
// window, so the audit saw the writes embedQueueColumns allows.
func (rig *releaseOneRig) requireMessageWindowsEmbedded(t *testing.T) {
	t.Helper()
	var windows, pending int
	if err := rig.database.Pool.QueryRow(context.Background(), `
		select count(*), count(*) filter (where embedded_hash is distinct from content_hash)
		from embeddings where kind = 'message_block'`).Scan(&windows, &pending); err != nil {
		t.Fatalf("read the message_block windows: %v", err)
	}
	if windows == 0 || pending != 0 {
		t.Errorf("%d message_block windows stand, %d of them pending after the embed scan, want some and none pending", windows, pending)
	}
}

// startRelay starts the outbox beside the server, as relayBesideOnce starts it, publishing to
// published and reading the expiry notices off keptLanes: from then on it relays every delivery
// intent, the moved posts' pending attempts among them, and publishes every event.
func (rig *releaseOneRig) startRelay(t *testing.T) {
	t.Helper()
	name := rig.database.Pool.Config().ConnConfig.Database
	at := slices.IndexFunc(quietServersOn(name), func(quiet *quietServer) bool { return quiet.served == rig.served })
	if at < 0 {
		t.Fatalf("the rig's server is not registered on %s", name)
	}
	quiet := quietServersOn(name)[at]
	quiet.relaying.Store(true)
	testcleanup.Add(t, func() { quiet.relaying.Store(false) })
	deps := relayBesideDeps(rig.served, rig.published)
	deps.KeptLanes = rig.keptLanes
	runOutboxUntil(deps, func(stop func()) { testcleanup.Add(t, stop) })
}

// keep records post as the post whose frame stands for kind in the frames fixture.
func (rig *releaseOneRig) keep(kind, post string) {
	rig.mu.Lock()
	defer rig.mu.Unlock()
	rig.kept[kind] = post
}

// sendLog stands in front of the listener stand-in and keeps the body of every send that reaches
// it whole, then lets the call through.
type sendLog struct {
	url string

	mu    sync.Mutex
	sends []listenerwire.SendRequest
}

func newSendLog(t *testing.T, upstream string) *sendLog {
	t.Helper()
	target, err := url.Parse(upstream)
	if err != nil {
		t.Fatalf("parse the stand-in listener's address %q: %v", upstream, err)
	}
	forward := httputil.NewSingleHostReverseProxy(target)
	// A transport of its own, so no other test server's Close reaches the connections it holds
	// (docs/testing/a-request-on-httpdefaulttransport-beside-other-tests-servers.md).
	forward.Transport = &http.Transport{}
	l := &sendLog{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send" {
			body, err := io.ReadAll(r.Body)
			if err != nil {
				t.Errorf("read a send at the send log: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			var send listenerwire.SendRequest
			if err := json.Unmarshal(body, &send); err != nil {
				t.Errorf("decode a send at the send log: %v", err)
			}
			l.mu.Lock()
			l.sends = append(l.sends, send)
			l.mu.Unlock()
			r.Body, r.ContentLength = io.NopCloser(bytes.NewReader(body)), int64(len(body))
		}
		forward.ServeHTTP(w, r)
	}))
	testcleanup.Add(t, server.Close)
	l.url = server.URL
	return l
}

// capturedFrame is one targeted frame Dispatch sent: to the session a send named, or on the
// subject of the session the queue published it for. raw is the frame as it was sent.
type capturedFrame struct {
	to    string
	raw   json.RawMessage
	Event struct {
		Type    string `json:"type"`
		Payload struct {
			ID   string `json:"id"`
			Body string `json:"body"`
		} `json:"payload"`
	} `json:"event"`
	Delivery struct {
		CommentID string `json:"comment_id"`
	} `json:"delivery"`
}

// post is the post the frame carries: its delivery's comment, or its event's post.
func (frame capturedFrame) post() string {
	if frame.Delivery.CommentID != "" {
		return frame.Delivery.CommentID
	}
	return frame.Event.Payload.ID
}

// capturedFrames is every frame the listener stand-in was sent and every frame the queue
// published, in that order.
func (rig *releaseOneRig) capturedFrames(t *testing.T) []capturedFrame {
	t.Helper()
	rig.sends.mu.Lock()
	sends := slices.Clone(rig.sends.sends)
	rig.sends.mu.Unlock()
	var frames []capturedFrame
	add := func(to, payload string) {
		frame := capturedFrame{to: to, raw: json.RawMessage(payload)}
		if err := json.Unmarshal(frame.raw, &frame); err != nil {
			t.Fatalf("decode the frame sent to %s: %v (%s)", to, err, payload)
		}
		frames = append(frames, frame)
	}
	for _, send := range sends {
		if send.Payload != nil {
			add("session "+send.TargetSession, *send.Payload)
		}
	}
	for _, envelope := range rig.queued.Published() {
		add("the queue's "+envelope.Topic, envelope.Payload)
	}
	return frames
}

// waitFrameOf waits until a frame of post has been sent, and answers the first.
func (rig *releaseOneRig) waitFrameOf(t *testing.T, post string) capturedFrame {
	t.Helper()
	return rig.waitFrame(t, "a frame of post "+post, func(frame capturedFrame) bool { return frame.post() == post })
}

// waitFrame waits until a frame that matches has been sent, and answers the first.
func (rig *releaseOneRig) waitFrame(t *testing.T, what string, matches func(capturedFrame) bool) capturedFrame {
	t.Helper()
	return testwait.Until(t, what, func() (capturedFrame, bool) {
		for _, frame := range rig.capturedFrames(t) {
			if matches(frame) {
				return frame, true
			}
		}
		return capturedFrame{}, false
	})
}

// writeFrames writes the frames fixture: for each kind, in releaseOneFrameKinds' order, the first
// frame of the post kept for it, the carried role post's marked withheld.
func (rig *releaseOneRig) writeFrames(t *testing.T, frames []capturedFrame) {
	t.Helper()
	type fixtureFrame struct {
		Kind     string          `json:"kind"`
		Frame    json.RawMessage `json:"frame"`
		Withheld bool            `json:"withheld,omitempty"`
	}
	var written []fixtureFrame
	for _, kind := range releaseOneFrameKinds {
		rig.mu.Lock()
		post, kept := rig.kept[kind]
		rig.mu.Unlock()
		if !kept {
			t.Fatalf("-update: no writer kept a post whose frame is a %s", kind)
		}
		at := slices.IndexFunc(frames, func(frame capturedFrame) bool { return frame.post() == post })
		if at < 0 {
			t.Fatalf("-update: no frame of post %s, the %s, was sent", post, kind)
		}
		written = append(written, fixtureFrame{Kind: kind, Frame: frames[at].raw, Withheld: kind == frameCarriedRolePost})
	}
	encoded, err := json.MarshalIndent(written, "", "  ")
	if err != nil {
		t.Fatalf("encode the frames fixture: %v", err)
	}
	if err := os.WriteFile(releaseOneFramesFixture, append(encoded, '\n'), 0o644); err != nil {
		t.Fatalf("write the frames fixture: %v", err)
	}
}

// releaseOneUUID matches a post's id inside the text a row names it in ('message/<id>#<block>',
// 'pinned_items:message:<id>', 'message:<id>').
const releaseOneUUID = `[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`

// embedQueueColumns are the columns of embeddings the embed queue and its coverage pass write
// (package embedqueue). A window's text, hash, covers and project are its window arm's, and
// release 1 has none for a message.
const embedQueueColumns = `{embedding,model,embedded_hash,embedded_at,attempt_count,confirmed_failures,next_attempt_at,pending_since,dead,dead_model}`

// auditedRows is how the audit watches each message-side table of storetest.MovedPairs, and the two
// tables that hold a message's own windows, which no pair maps (messageWindowTables): post is
// SQL over $1, the row as jsonb, that holds the id of the post the row is of, and of, where it is
// set, is SQL over $1 that holds for every row of a message in a table that holds other rows too,
// a message the mirror does not carry among them.
var auditedRows = map[string]struct{ post, of string }{
	"messages":                       {post: `$1->>'id'`},
	"message_deliveries":             {post: `$1->>'message_id'`},
	"message_blocks":                 {post: `$1->>'message_id'`},
	"message_block_state":            {post: `$1->>'message_id'`},
	"message_block_refs":             {post: `$1->>'message_id'`},
	"message_send_request_keys":      {post: `$1->>'message_id'`},
	"user_agent_thread_dismissed":    {post: `$1->>'message_id'`},
	"post_body_history":              {post: `$1->>'message_id'`, of: `$1->>'message_id' is not null`},
	"going_request_posts":            {post: `$1->>'message_id'`, of: `$1->>'message_id' is not null`},
	"item_person_mentions":           {post: `$1->>'message_id'`, of: `$1->>'message_id' is not null`},
	"ask_rewrites":                   {post: `$1->>'question_message'`, of: `$1->>'question_message' is not null`},
	"outbox_role_undelivered_notes":  {post: `$1->>'message_id'`, of: `$1->>'message_id' is not null`},
	"request_keys":                   {post: `$1->'recovery'->>'message_id'`, of: `coalesce($1->'recovery' ? 'message_id', false)`},
	"kept_delivery_expiries":         {post: `$1->>'post_id'`, of: `$1->>'post_kind' = 'message'`},
	"embeddings":                     {post: `$1->>'id'`, of: `$1->>'kind' in ('message_block', 'message')`},
	"embedding_window_states":        {post: `$1->>'owner_key'`, of: `$1->>'kind' = 'message_block'`},
	"refs":                           {post: `$1->>'from_id'`, of: `$1->>'from_kind' = 'message'`},
	"word_questions":                 {post: `$1->>'answers'`, of: `$1->>'answers' like 'message:%'`},
	"refs_grammar_owed":              {post: `$1->>'id'`, of: `$1->>'kind' = 'message'`},
	"block_grammar_owed":             {post: `$1->>'id'`, of: `$1->>'kind' = 'message'`},
	"refs_forms_owed":                {post: `$1->>'id'`, of: `$1->>'kind' = 'message'`},
	"refs_decisions_forms_owed":      {post: `$1->>'id'`, of: `$1->>'kind' = 'message'`},
	"refs_result_forms_owed":         {post: `$1->>'id'`, of: `$1->>'kind' = 'message'`},
	"refs_store_forms_owed":          {post: `$1->>'id'`, of: `$1->>'kind' = 'message'`},
	"refs_decisions_forms_seed_owed": {post: `$1->>'id'`, of: `$1->>'kind' = 'message'`},
	"refs_one_source_owed":           {post: `$1->>'id'`, of: `$1->>'kind' = 'message'`},
	"refs_one_source_seed_owed":      {post: `$1->>'id'`, of: `$1->>'kind' = 'message'`},
	"user_issue_state": {
		post: `(select e from jsonb_array_elements_text($1->'dismissed') e where e like 'pinned_items:message:%' limit 1)`,
		of:   `exists (select 1 from jsonb_array_elements_text($1->'dismissed') e where e like 'pinned_items:message:%')`,
	},
}

// messageWindowTables are the tables that hold a message's own windows, which each build keeps for
// its own side, so no pair of storetest.MovedPairs maps them.
var messageWindowTables = []string{"embeddings", "embedding_window_states"}

// installAudit installs the test's audit: a table of the writes it saw, and a trigger on each
// audited table that records each insert, update and delete of a message's row (auditedRows) but
// an update of embedQueueColumns alone, with the post it names and the trigger depth it was
// written at, which is 1 for a statement a client sent and 2 or more for a write a trigger made.
func (rig *releaseOneRig) installAudit(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	if _, err := rig.database.Pool.Exec(ctx, `
		create table release_one_audit (
			seq bigint generated always as identity primary key,
			table_name text not null, op text not null, post text, depth integer not null
		);
		create function release_one_audit() returns trigger language plpgsql as $audit$
		declare
			written jsonb := case when tg_op = 'DELETE' then to_jsonb(old) else to_jsonb(new) end;
			before jsonb := case when tg_op = 'UPDATE' then to_jsonb(old) end;
			kept boolean;
			post text;
		begin
			execute 'select ' || tg_argv[1] using written into kept;
			if not coalesce(kept, false) and before is not null then
				execute 'select ' || tg_argv[1] using before into kept;
				written := before;
			end if;
			if not coalesce(kept, false) then
				return null;
			end if;
			if tg_table_name = 'embeddings' and tg_op = 'UPDATE'
			   and before - '`+embedQueueColumns+`'::text[] = to_jsonb(new) - '`+embedQueueColumns+`'::text[] then
				return null;
			end if;
			execute 'select substring((' || tg_argv[0] || ') from ''`+releaseOneUUID+`'')' using written into post;
			insert into release_one_audit (table_name, op, post, depth) values (tg_table_name, tg_op, post, pg_trigger_depth());
			return null;
		end
		$audit$`); err != nil {
		t.Fatalf("install the audit's table and function: %v", err)
	}
	tables := slices.Clone(messageWindowTables)
	for _, pair := range storetest.MovedPairs {
		if !slices.Contains(tables, pair.MessageTable) {
			tables = append(tables, pair.MessageTable)
		}
	}
	for table := range auditedRows {
		if !slices.Contains(tables, table) {
			t.Errorf("auditedRows watches %s, which no pair of storetest.MovedPairs names and which holds no window", table)
		}
	}
	for _, table := range tables {
		rows, watched := auditedRows[table]
		if !watched {
			t.Fatalf("storetest.MovedPairs pairs %s, and auditedRows does not say which of its rows are a message's", table)
		}
		of := cmp.Or(rows.of, "true")
		if _, err := rig.database.Pool.Exec(ctx, fmt.Sprintf(`
			create trigger release_one_audit after insert or update or delete on %s
			for each row execute function release_one_audit(%s, %s)`,
			pgx.Identifier{table}.Sanitize(), sqlLiteral(rows.post), sqlLiteral(of))); err != nil {
			t.Fatalf("install the audit on %s: %v", table, err)
		}
	}
}

// sqlLiteral is text as an SQL string literal.
func sqlLiteral(text string) string {
	return "'" + strings.ReplaceAll(text, "'", "''") + "'"
}

// auditedWrite is one write the audit saw: the table, the operation, the post the row names and
// the trigger depth it was written at.
type auditedWrite struct {
	table, op, post string
	depth           int
}

// audited is every write the audit saw, in the order they were made.
func (rig *releaseOneRig) audited(t *testing.T) []auditedWrite {
	t.Helper()
	rows, err := rig.database.Pool.Query(context.Background(),
		`select table_name, op, coalesce(post, ''), depth from release_one_audit order by seq`)
	if err != nil {
		t.Fatalf("read the audit: %v", err)
	}
	writes, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (auditedWrite, error) {
		var write auditedWrite
		return write, row.Scan(&write.table, &write.op, &write.post, &write.depth)
	})
	if err != nil {
		t.Fatalf("read the audit: %v", err)
	}
	return writes
}

// movedPosts is every post the audit may name: each moved post, the seeded threads the dismissal
// writers take among them, and each comment in the thread of one, which the mirror carries.
func (rig *releaseOneRig) movedPosts(t *testing.T) map[string]bool {
	t.Helper()
	seeded := append(rig.moved.IDs(), rig.dismissable...)
	rows, err := rig.database.Pool.Query(context.Background(), `
		select id::text from comments
		where id = any($1::uuid[]) or reply_to = any($1::uuid[]) or answers = any($1::uuid[])`, seeded)
	if err != nil {
		t.Fatalf("read the comments of the moved threads: %v", err)
	}
	threaded, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the comments of the moved threads: %v", err)
	}
	moved := map[string]bool{}
	for _, id := range append(seeded, threaded...) {
		moved[id] = true
	}
	return moved
}

// newestEvent is the id of the newest event the database holds.
func (rig *releaseOneRig) newestEvent(t *testing.T) int64 {
	t.Helper()
	var newest int64
	if err := rig.database.Pool.QueryRow(context.Background(), `select coalesce(max(id), 0) from events`).Scan(&newest); err != nil {
		t.Fatalf("read the newest event: %v", err)
	}
	return newest
}

// appendedMessageEvent is one message.* event: its type and the post its payload names.
type appendedMessageEvent struct {
	kind, post string
}

// messageEventsAfter is every message.* event above since, oldest first.
func (rig *releaseOneRig) messageEventsAfter(t *testing.T, since int64) []appendedMessageEvent {
	t.Helper()
	rows, err := rig.database.Pool.Query(context.Background(), `
		select type, coalesce(payload->>'id', payload->>'message_id', '') from events
		where id > $1 and starts_with(type, 'message.') order by id`, since)
	if err != nil {
		t.Fatalf("read the message.* events after %d: %v", since, err)
	}
	events, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (appendedMessageEvent, error) {
		var event appendedMessageEvent
		return event, row.Scan(&event.kind, &event.post)
	})
	if err != nil {
		t.Fatalf("read the message.* events after %d: %v", since, err)
	}
	return events
}

// settleEveryIntent waits until no delivery intent of a post the writers wrote is pending: each
// the relay backed off is run out of its retries (relayOutOfItsRetries), which queues a message
// to a session no store holds. The moved posts' intents are the relay writer's (postWriters).
func (rig *releaseOneRig) settleEveryIntent(t *testing.T) {
	t.Helper()
	for range 3 {
		rows, err := rig.database.Pool.Query(context.Background(), `
			select distinct post_id::text from delivery_intents
			where state = 'pending' and post_id <> all($1::uuid[])`, rig.moved.IDs())
		if err != nil {
			t.Fatalf("read the posts of the pending delivery intents: %v", err)
		}
		posts, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("read the posts of the pending delivery intents: %v", err)
		}
		if len(posts) == 0 {
			return
		}
		relayOutOfItsRetries(t, rig.database, posts...)
		awaitIntentsSettled(t, rig.database, posts...)
	}
	t.Fatal("delivery intents are still pending after three passes of the relay's retries")
}
