//go:build testhooks

package testserver

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"slices"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type ReleaseOneRig struct {
	*InventoryRig
	daemon      *BrokerCaller
	sends       *apitest.SendLog
	stream      *agentstream.Memory
	queued      *conversations.AgentPublishRecorder
	published   *apitest.RecordingOutboxPublisher
	keptLanes   *apitest.KeptLaneStandIn
	moved       storetest.MessageShapes
	dismissable []string
	dismissed   int

	mu   sync.Mutex
	kept map[string]string
}

func NewReleaseOneRig(t *testing.T) *ReleaseOneRig {
	t.Helper()
	steer := []string{"steer"}
	listener := apitest.NewReadAsBeforeListener(t, map[string]apitest.ReadAsBeforeSession{
		"s-alpha":                 {Title: "alpha", Capabilities: steer},
		"s-beta":                  {Title: "beta", Capabilities: steer},
		apitest.AskWriter:         {Title: "writer", Capabilities: []string{"btw", "steer"}},
		apitest.ReleaseOneStopped: {Title: "stop target", Capabilities: steer},
		apitest.ReleaseOneGone:    {Title: "gone", Capabilities: steer, Registry: apitest.ReadAsBeforeGone},
	}, map[string]string{apitest.ReleaseOneRole: "s-alpha"})
	sends := apitest.NewSendLog(t, listener.Url)
	listener.Url = sends.Url
	stand := modeltest.New(t,
		modeltest.Rule{Contains: apitest.RewriteMarker, Reply: modeltest.Reply{Text: apitest.KeptRewrite(t)}},
		modeltest.Rule{Contains: apitest.DefineMarker, Reply: modeltest.Reply{Text: `{"definitions":[{"words":"store","meaning":"The table where a held text waits until it posts.","links":[]}]}`}},
	)
	stream := agentstream.NewMemory()
	broker, daemon := ciphertokentest.NewStubBroker(t), NewBrokerCaller(t)
	broker.Says(apitest.ReleaseOneDaemonToken, LiveDaemonTokenOf(daemon.Jkt, apitest.ReleaseOneProject))
	intent := NewIntentRig(t, apitest.ReleaseOneProject, listener, nil, TestServerOptions{
		BrokerTokens:  apitest.StubBrokerTokens(t, broker),
		RewriteDefine: requestkit.NewRewriteDefine(core.RewriteDefineConfig{Model: apitest.StandInModel(stand.URL), Rules: reviewer.DefaultRules}),
		AgentStream:   stream,
	})
	queued, ok := api.ServerDepsForTest(intent.Served).AgentPublisher.(*conversations.AgentPublishRecorder)
	if !ok {
		t.Fatalf("the rig's server queues through %T, not a recorder", api.ServerDepsForTest(intent.Served).AgentPublisher)
	}
	rig := &ReleaseOneRig{
		InventoryRig: &InventoryRig{IntentRig: intent}, daemon: daemon,
		sends: sends, stream: stream, queued: queued, published: &apitest.RecordingOutboxPublisher{}, keptLanes: &apitest.KeptLaneStandIn{},
		kept: map[string]string{},
	}
	rig.Document = CreateProjectDocument(t, rig.Handler, apitest.ReleaseOneProject, "Release one notes", "# Release one notes\n").ID
	rig.moved = storetest.SeedMessageShapes(t, rig.Database, storetest.MessageShapesOn{
		IssueKey: rig.Issue, Login: "alice", Sessions: [3]string{"s-alpha", "s-beta", apitest.ReleaseOneGone}, Role: apitest.ReleaseOneRole,
	})
	rig.queueMessageWindow(t)
	rig.dismissable = seedDirectThreadsToAnswer(t, rig, 4)
	return rig
}

func seedDirectThreadsToAnswer(t *testing.T, rig *ReleaseOneRig, count int) []string {
	t.Helper()
	ctx := context.Background()
	roots := make([]string, count)
	for index := range roots {
		if err := rig.Database.Pool.QueryRow(ctx, `
			insert into messages (author, body, target) values ('{"kind":"user","id":"alice"}', $1, 'session:s-alpha')
			returning id::text`, fmt.Sprintf("A moved thread to dismiss, %d", index)).Scan(&roots[index]); err != nil {
			t.Fatalf("write a moved direct message: %v", err)
		}
		if _, err := rig.Database.Pool.Exec(ctx, `
			insert into message_deliveries (message_id, attempt, delivery, session_id, state, envelope_id, requested_by)
			values ($1, 1, 'btw', 's-alpha', 'sent', $2, '{"kind":"user","id":"alice"}')`, roots[index], "envelope-"+roots[index]); err != nil {
			t.Fatalf("write the attempt of the moved direct message %s: %v", roots[index], err)
		}
	}
	return roots
}

func (rig *ReleaseOneRig) queueMessageWindow(t *testing.T) {
	t.Helper()
	tag, err := rig.Database.Pool.Exec(context.Background(), `
		insert into embeddings (kind, id, text_snapshot, content_hash, covers, project_key)
		select 'message_block', 'message/' || b.message_id || '#' || b.block_id, 'A queued window.',
		       encode(sha256(convert_to('A queued window.', 'UTF8')), 'hex'),
		       array['message/' || b.message_id || '#' || b.block_id],
		       embeddings_owner_project_key('message_block', 'message/' || b.message_id)
		from message_blocks b where b.message_id = $1::uuid
		order by b.block_id limit 1
		on conflict (kind, id) do update set embedded_hash = null, embedding = null, model = null, next_attempt_at = now()`,
		rig.MovedPost(t, storetest.ShapeCitedBlock))
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("queue a window of the cited moved post: rows=%d err=%v", tag.RowsAffected(), err)
	}
	if _, err := rig.Database.Pool.Exec(context.Background(), `
		insert into embedding_queue (kind, id, text_snapshot, content_hash, covers, project_key, next_attempt_at, pending_since)
		select kind, id, text_snapshot, content_hash, covers, project_key, next_attempt_at, pending_since
		from embeddings where kind = 'message_block' and embedded_hash is distinct from content_hash`); err != nil {
		t.Fatalf("queue the windows of the moved posts: %v", err)
	}
}

func (rig *ReleaseOneRig) RequireMessageWindowsEmbedded(t *testing.T) {
	t.Helper()
	var windows, pending int
	if err := rig.Database.Pool.QueryRow(context.Background(), `
		select count(*), count(*) filter (where embedded_hash is distinct from content_hash)
		from embeddings where kind = 'message_block'`).Scan(&windows, &pending); err != nil {
		t.Fatalf("read the message_block windows: %v", err)
	}
	if windows == 0 || pending != 0 {
		t.Errorf("%d message_block windows stand, %d of them pending after the embed scan, want some and none pending", windows, pending)
	}
}

func (rig *ReleaseOneRig) StartRelay(t *testing.T) {
	t.Helper()
	name := rig.Database.Pool.Config().ConnConfig.Database
	at := slices.IndexFunc(QuietServersOn(name), func(quiet *QuietServer) bool { return quiet.Served == rig.Served })
	if at < 0 {
		t.Fatalf("the rig's server is not registered on %s", name)
	}
	quiet := QuietServersOn(name)[at]
	quiet.Relaying.Store(true)
	testcleanup.Add(t, func() { quiet.Relaying.Store(false) })
	deps := relayBesideDeps(rig.Served, rig.published)
	deps.KeptLanes = rig.keptLanes
	runOutboxOnItsOwnWake(t, deps, func(stop func()) { testcleanup.Add(t, stop) })
}

func (rig *ReleaseOneRig) keep(kind, post string) {
	rig.mu.Lock()
	defer rig.mu.Unlock()
	rig.kept[kind] = post
}

func (rig *ReleaseOneRig) CapturedFrames(t *testing.T) []apitest.CapturedFrame {
	t.Helper()
	rig.sends.Mu.Lock()
	sends := slices.Clone(rig.sends.Sends)
	rig.sends.Mu.Unlock()
	var frames []apitest.CapturedFrame
	add := func(to, payload string) {
		frame := apitest.CapturedFrame{To: to, Raw: json.RawMessage(payload)}
		if err := json.Unmarshal(frame.Raw, &frame); err != nil {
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

func (rig *ReleaseOneRig) waitFrameOf(t *testing.T, post string) apitest.CapturedFrame {
	t.Helper()
	return rig.waitFrame(t, "a frame of post "+post, func(frame apitest.CapturedFrame) bool { return frame.Post() == post })
}

func (rig *ReleaseOneRig) waitFrame(t *testing.T, what string, matches func(apitest.CapturedFrame) bool) apitest.CapturedFrame {
	t.Helper()
	return testwait.Until(t, what, func() (apitest.CapturedFrame, bool) {
		for _, frame := range rig.CapturedFrames(t) {
			if matches(frame) {
				return frame, true
			}
		}
		return apitest.CapturedFrame{}, false
	})
}

func (rig *ReleaseOneRig) WriteFrames(t *testing.T, frames []apitest.CapturedFrame) {
	t.Helper()
	type fixtureFrame struct {
		Kind  string          `json:"kind"`
		Frame json.RawMessage `json:"frame"`
	}
	var written []fixtureFrame
	for _, kind := range apitest.ReleaseOneFrameKinds {
		rig.mu.Lock()
		post, kept := rig.kept[kind]
		rig.mu.Unlock()
		if !kept {
			t.Fatalf("-update: no writer kept a post whose frame is a %s", kind)
		}
		at := slices.IndexFunc(frames, func(frame apitest.CapturedFrame) bool { return frame.Post() == post })
		if at < 0 {
			t.Fatalf("-update: no frame of post %s, the %s, was sent", post, kind)
		}
		written = append(written, fixtureFrame{Kind: kind, Frame: frames[at].Raw})
	}
	encoded, err := json.MarshalIndent(written, "", "  ")
	if err != nil {
		t.Fatalf("encode the frames fixture: %v", err)
	}
	if err := os.WriteFile(apitest.ReleaseOneFramesFixture, append(encoded, '\n'), 0o644); err != nil {
		t.Fatalf("write the frames fixture: %v", err)
	}
}

func (rig *ReleaseOneRig) InstallAudit(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	if _, err := rig.Database.Pool.Exec(ctx, `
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
			if tg_table_name = 'embedding_queue' and tg_op <> 'INSERT' then
				return null;
			end if;
			if tg_table_name = 'embeddings' and tg_op = 'UPDATE'
			   and before - '`+apitest.EmbedQueueColumns+`'::text[] = to_jsonb(new) - '`+apitest.EmbedQueueColumns+`'::text[] then
				return null;
			end if;
			execute 'select substring((' || tg_argv[0] || ') from ''`+apitest.ReleaseOneUUID+`'')' using written into post;
			insert into release_one_audit (table_name, op, post, depth) values (tg_table_name, tg_op, post, pg_trigger_depth());
			return null;
		end
		$audit$`); err != nil {
		t.Fatalf("install the audit's table and function: %v", err)
	}
	for _, table := range slices.Sorted(maps.Keys(apitest.AuditedRows)) {
		rows := apitest.AuditedRows[table]
		of := cmp.Or(rows.Of, "true")
		if _, err := rig.Database.Pool.Exec(ctx, fmt.Sprintf(`
			create trigger release_one_audit after insert or update or delete on %s
			for each row execute function release_one_audit(%s, %s)`,
			pgx.Identifier{table}.Sanitize(), apitest.SqlLiteral(rows.Post), apitest.SqlLiteral(of))); err != nil {
			t.Fatalf("install the audit on %s: %v", table, err)
		}
	}
}

func (rig *ReleaseOneRig) Audited(t *testing.T) []apitest.AuditedWrite {
	t.Helper()
	rows, err := rig.Database.Pool.Query(context.Background(),
		`select table_name, op, coalesce(post, ''), depth from release_one_audit order by seq`)
	if err != nil {
		t.Fatalf("read the audit: %v", err)
	}
	writes, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (apitest.AuditedWrite, error) {
		var write apitest.AuditedWrite
		return write, row.Scan(&write.Table, &write.Op, &write.Post, &write.Depth)
	})
	if err != nil {
		t.Fatalf("read the audit: %v", err)
	}
	return writes
}

func (rig *ReleaseOneRig) MovedPosts() map[string]bool {
	moved := map[string]bool{}
	for _, id := range append(rig.moved.IDs(), rig.dismissable...) {
		moved[id] = true
	}
	return moved
}

func (rig *ReleaseOneRig) NewestEvent(t *testing.T) int64 {
	t.Helper()
	var newest int64
	if err := rig.Database.Pool.QueryRow(context.Background(), `select coalesce(max(id), 0) from events`).Scan(&newest); err != nil {
		t.Fatalf("read the newest event: %v", err)
	}
	return newest
}

func (rig *ReleaseOneRig) MessageEventsAfter(t *testing.T, since int64) []apitest.AppendedMessageEvent {
	t.Helper()
	rows, err := rig.Database.Pool.Query(context.Background(), `
		select type, coalesce(payload->>'id', payload->>'message_id', '') from events
		where id > $1 and starts_with(type, 'message.') order by id`, since)
	if err != nil {
		t.Fatalf("read the message.* events after %d: %v", since, err)
	}
	events, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (apitest.AppendedMessageEvent, error) {
		var event apitest.AppendedMessageEvent
		return event, row.Scan(&event.Kind, &event.Post)
	})
	if err != nil {
		t.Fatalf("read the message.* events after %d: %v", since, err)
	}
	return events
}

func (rig *ReleaseOneRig) SettleEveryIntent(t *testing.T) {
	t.Helper()
	for range 3 {
		rows, err := rig.Database.Pool.Query(context.Background(), `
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
		RelayOutOfItsRetries(t, rig.Database, posts...)
		AwaitIntentsSettled(t, rig.Database, posts...)
	}
	t.Fatal("delivery intents are still pending after three passes of the relay's retries")
}
