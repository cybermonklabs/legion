//go:build testhooks

package testserver

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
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
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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
	moved       map[movedShape][]string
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
		moved: map[movedShape][]string{}, kept: map[string]string{},
	}
	rig.Document = CreateProjectDocument(t, rig.Handler, apitest.ReleaseOneProject, "Release one notes", "# Release one notes\n").ID
	rig.seedMovedPosts(t)
	return rig
}

type movedShape string

const (
	movedIssueMessage   movedShape = "an issue message"
	movedReplyToAReply  movedShape = "a reply that answers a reply"
	movedTargeted       movedShape = "a targeted message with a failed attempt and a pending one"
	movedDirectFollowUp movedShape = "a direct message with its answer and its follow-up reply"
	movedPendingDirect  movedShape = "a person's direct message to a session whose one attempt is pending"
	movedBroadcast      movedShape = "a broadcast with three copies"
	movedEdited         movedShape = "an edited message with its history"
	movedPinned         movedShape = "an issue pin of a message"
	movedKeptExpiry     movedShape = "a kept-delivery expiry of an issue message to a role"
	movedSideQuestion   movedShape = "an Ask Rewrite side question with its ask_rewrites row"
)

type movedPost struct {
	author, body              string
	session, replyTo, answers string
}

func (rig *ReleaseOneRig) seedMovedPosts(t *testing.T) {
	t.Helper()
	const person, alpha = `{"kind":"user","id":"alice","proven":true}`, `{"kind":"session","id":"s-alpha"}`
	exec := func(what, statement string, args ...any) {
		t.Helper()
		apitest.SeedExec(t, rig.Database, what, statement, args...)
	}
	written := func(what, statement string, args ...any) string {
		t.Helper()
		var id string
		if err := rig.Database.Pool.QueryRow(context.Background(), statement, args...).Scan(&id); err != nil {
			t.Fatalf("seed %s: %v", what, err)
		}
		return id
	}
	post := func(shape movedShape, post movedPost) string {
		t.Helper()
		id := written(string(shape), `
			insert into comments (issue_key, direct_session_id, author, body, reply_to, answers, answer_target, moved)
			values (case when $2 = '' then $1 end, nullif($2, ''), $3::jsonb, $4, nullif($5, '')::uuid, nullif($6, '')::uuid,
			        case when $2 <> '' and $6 <> '' and $3::jsonb->>'kind' = 'session' then 'session:' || $2 end, true)
			returning id::text`, rig.Issue, post.session, post.author, post.body, post.replyTo, post.answers)
		rig.moved[shape] = append(rig.moved[shape], id)
		return id
	}
	attempt := func(post, target, mode, state, intent string) {
		t.Helper()
		session, direct := strings.CutPrefix(target, "session:")
		if !direct {
			session = "s-alpha"
		}
		exec("the mention of "+post, `
			insert into comment_mentions (comment_id, target, delivery, resolved_session_id) values ($1, $2, $3, case when $4 then $5 end)
			on conflict do nothing`, post, target, mode, direct, session)
		exec("an attempt of "+post, `
			insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, envelope_id, state, error, requested_by, queues_unknown_session)
			select $1::uuid, $2, count(*) + 1, $3, $4, case when $5 in ('sent', 'queued') then 'env-' || $1 || '-' || count(*) + 1 end, $5,
			       case when $5 = 'failed' then 'the listener refused the send' end, $6::jsonb, true
			from comment_deliveries where comment_id = $1::uuid and target = $2`, post, target, mode, session, state, person)
		if intent == "" {
			return
		}
		exec("the delivery intent of "+post, `
			insert into delivery_intents (post_kind, post_id, target, attempt, event_owner, addressee, reason, delivery, connected_only, dedupe_id)
			select $2, c.id, $3, (select max(attempt) from comment_deliveries where comment_id = c.id), case when c.issue_key is null then 'agent:' || $4 else $5 end,
			       $4, case when $2 = 'broadcast' then 'broadcast' else 'direct' end, $6, false, c.id || ':' || $6
			from comments c where c.id = $1::uuid`, post, intent, target, session, store.IssueOwner(rig.Issue).LockKey(), mode)
	}

	post(movedIssueMessage, movedPost{author: person, body: "An issue message."})

	root := post(movedReplyToAReply, movedPost{author: person, body: "The thread's root."})
	reply := post(movedReplyToAReply, movedPost{author: alpha, body: "A reply to the root.", replyTo: root, answers: root})
	post(movedReplyToAReply, movedPost{author: person, body: "A reply that answers the reply.", replyTo: root, answers: reply})

	targeted := post(movedTargeted, movedPost{author: person, body: "A message to a session on the issue."})
	attempt(targeted, "session:s-alpha", "btw", "failed", "")
	attempt(targeted, "session:s-alpha", "btw", "pending", model.IntentPostMessage)

	direct := post(movedDirectFollowUp, movedPost{author: person, body: "A direct message.", session: "s-alpha"})
	attempt(direct, "session:s-alpha", "steer", "sent", "")
	answer := post(movedDirectFollowUp, movedPost{author: alpha, body: "The session's answer.", session: "s-alpha", replyTo: direct, answers: direct})
	post(movedDirectFollowUp, movedPost{author: alpha, body: "The session's follow-up.", session: "s-alpha", replyTo: direct, answers: direct})
	exec("the answer of the direct message's attempt", `update comment_deliveries set reply_id = $2 where comment_id = $1`, direct, answer)

	pending := post(movedPendingDirect, movedPost{author: person, body: "A direct message still on its way.", session: "s-alpha"})
	attempt(pending, "session:s-alpha", "steer", "pending", model.IntentPostMessage)

	broadcast := written("the broadcast", `insert into broadcasts (author, body, delivery) values ($1::jsonb, 'A broadcast.', 'steer') returning id::text`, person)
	for position, session := range []string{apitest.ReleaseOneGone, "s-alpha", "s-beta"} {
		copied := post(movedBroadcast, movedPost{author: person, body: "A broadcast.", session: session})
		exec("the broadcast of a copy", `update comments set broadcast_id = $2, broadcast_position = $3 where id = $1`, copied, broadcast, position)
		if position == 2 {
			attempt(copied, "session:"+session, "steer", "pending", model.IntentPostBroadcast)
		} else {
			attempt(copied, "session:"+session, "steer", "sent", "")
		}
	}

	edited := post(movedEdited, movedPost{author: person, body: "The edited text."})
	exec("the edit's history", `insert into post_body_history (comment_id, body, edited_by) values ($1, 'The first text.', $2::jsonb)`, edited, person)
	exec("the edit's time", `update comments set edited_at = now() where id = $1`, edited)

	pinned := post(movedPinned, movedPost{author: person, body: "A pinned message."})
	exec("the pin", `
		insert into user_issue_state (login, issue_key, dismissed) values ('alice', $1, jsonb_build_array('pinned_items:message:' || $2))
		on conflict (login, issue_key) do update set dismissed = user_issue_state.dismissed || excluded.dismissed`, rig.Issue, pinned)

	kept := post(movedKeptExpiry, movedPost{author: person, body: "A message to the role that its holder kept."})
	attempt(kept, "role:"+apitest.ReleaseOneRole, "steer", "sent", "")
	exec("the kept-delivery expiry", `
		insert into kept_delivery_expiries (envelope_id, role, post_kind, post_id) values ('env-' || $1 || '-1', $2, 'message', $1::uuid)`, kept, apitest.ReleaseOneRole)

	question := post(movedSideQuestion, movedPost{author: `{"kind":"system","id":"dispatch-reviewer"}`, body: "What does your ask mean by it?", session: "s-alpha"})
	attempt(question, "session:s-alpha", "btw", "pending", model.IntentPostMessage)
	exec("the ask rewrite", `
		with ask as (insert into asks (issue_key, author, question) values ($1, $2::jsonb, 'Ship it?') returning id)
		insert into ask_rewrites (ask_id, run, state, asked_by, original, question_comment)
		select id, gen_random_uuid(), 'rewriting', $2::jsonb, '{}', $3 from ask`, rig.Issue, alpha, question)

	for index := range 4 {
		id := written("a moved direct thread to dismiss", `
			insert into comments (direct_session_id, author, body, moved) values ('s-alpha', '{"kind":"user","id":"alice"}', $1, true) returning id::text`,
			fmt.Sprintf("A moved thread to dismiss, %d", index))
		attempt(id, "session:s-alpha", "btw", "sent", "")
		rig.dismissable = append(rig.dismissable, id)
	}
}

func (rig *ReleaseOneRig) movedIDs() []string {
	return slices.Concat(slices.Collect(maps.Values(rig.moved))...)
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
	apitest.RunOutboxUntil(deps, func(stop func()) { testcleanup.Add(t, stop) })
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
			execute 'select substring((' || tg_argv[0] || ') from ''`+apitest.ReleaseOneUUID+`'')' using written into post;
			insert into release_one_audit (table_name, op, post, depth) values (tg_table_name, tg_op, post, pg_trigger_depth());
			return null;
		end
		$audit$`); err != nil {
		t.Fatalf("install the audit's table and function: %v", err)
	}
	for _, table := range slices.Sorted(maps.Keys(apitest.AuditedRows)) {
		rows := apitest.AuditedRows[table]
		if _, err := rig.Database.Pool.Exec(ctx, fmt.Sprintf(`
			create trigger release_one_audit after insert or update or delete on %s
			for each row execute function release_one_audit(%s, %s)`,
			pgx.Identifier{table}.Sanitize(), apitest.SqlLiteral(rows.Post), apitest.SqlLiteral(rows.Of))); err != nil {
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
			where state = 'pending' and post_id <> all($1::uuid[])`, rig.movedIDs())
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
