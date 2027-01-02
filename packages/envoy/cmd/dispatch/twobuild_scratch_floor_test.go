//go:build twobuild && testhooks

package main

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const expiriesApartSQL = `
	with of_attempts as (
		select ended.key as envelope_id, substring(d.target from 6) as role, d.comment_id as post_id, coalesce((ended.value ->> 'forward_unconfirmed')::boolean, false) as unconfirmed
		from comment_deliveries d, jsonb_each(d.send_ended_envelopes) ended where d.target like 'role:%'
	), kept as (
		select envelope_id, role, post_id, forward_unconfirmed as unconfirmed from kept_delivery_expiries where post_kind = 'comment'
	)
	select (select count(*) from (table of_attempts except table kept) a) + (select count(*) from (table kept except table of_attempts) b)`

// The statements with which each build keeps the end of a copy: attempts.KeptCopyEnded of the newer one and
// store.RecordKeptDeliveryExpiry of the floor's.
const (
	newerKeepsAnEndSQL = `
		update comment_deliveries
		set send_ended_envelopes = coalesce(send_ended_envelopes, '{}') || jsonb_build_object($3::text,
		        coalesce(send_ended_envelopes -> $3::text, '{}') || jsonb_build_object('forward_unconfirmed',
		            $4::boolean or coalesce((send_ended_envelopes -> $3::text ->> 'forward_unconfirmed')::boolean, false)))
		where comment_id = $1 and target = $2`
	floorKeepsAnEndSQL = `
		insert into kept_delivery_expiries (envelope_id, role, post_kind, post_id, forward_unconfirmed)
		values ($1, $2, $3, $4, $5)
		on conflict (envelope_id, role, post_kind, post_id) do update
		set forward_unconfirmed = kept_delivery_expiries.forward_unconfirmed or excluded.forward_unconfirmed`
)

type scratchRoleAttempt struct{ post, target string }

func (r *deliveryRoll) scratchRoleAttempts(t *testing.T) []scratchRoleAttempt {
	t.Helper()
	var attempts []scratchRoleAttempt
	for _, post := range r.load.posts {
		if len(post.target) > len("role:") && post.target[:len("role:")] == "role:" {
			attempts = append(attempts, scratchRoleAttempt{post.id, post.target})
		}
	}
	if len(attempts) == 0 {
		t.Fatal("setup: the load wrote no post to a role")
	}
	return attempts
}

func (r *deliveryRoll) scratchExec(t *testing.T, statement string, arguments ...any) {
	t.Helper()
	tag, err := r.database.Pool.Exec(testwait.Context(t), statement, arguments...)
	if err != nil || tag.RowsAffected() == 0 {
		t.Fatalf("run %.60s: %d rows, %v", statement, tag.RowsAffected(), err)
	}
}

func (r *deliveryRoll) scratchFollows(t *testing.T, p *dispatchProcess, comment, session string) bool {
	t.Helper()
	var listed struct {
		Followers []struct {
			SessionID string `json:"session_id"`
		} `json:"followers"`
	}
	getJSON(t, p, "/api/v1/comments/"+comment+"/followers", &listed)
	for _, follower := range listed.Followers {
		if follower.SessionID == session {
			return true
		}
	}
	return false
}

func (r *deliveryRoll) scratchFollow(t *testing.T, p *dispatchProcess, method, comment, session string) {
	t.Helper()
	answer := p.send(t, method, "/api/v1/comments/"+comment+"/followers/"+session, `{"actor":{"kind":"session","id":"`+session+`"}}`, agentBearer())
	if answer.status != http.StatusNoContent {
		t.Fatalf("the %s: %s a follow answers %s", r.buildName(p), method, answer)
	}
}

func (r *deliveryRoll) scratchAgreed(t *testing.T, p *dispatchProcess, login string) map[string]bool {
	t.Helper()
	var list struct {
		Rows []struct {
			AskID string `json:"ask_id"`
		} `json:"rows"`
	}
	answer := p.send(t, http.MethodGet, "/api/v1/me/agreements?limit=200", "", asUser(login))
	if answer.status != http.StatusOK || json.Unmarshal(answer.body, &list) != nil {
		t.Fatalf("the %s lists the agreements of %s: %s", r.buildName(p), login, answer)
	}
	agreed := map[string]bool{}
	for _, row := range list.Rows {
		agreed[row.AskID] = true
	}
	return agreed
}

func (r *deliveryRoll) scratchAgree(t *testing.T, p *dispatchProcess, by agreer, ask answeredAsk, agreed bool) {
	t.Helper()
	var mark struct {
		Agreed bool `json:"agreed"`
	}
	if err := by.write(p, http.MethodPut, "/api/v1/asks/"+ask.id+"/agreement", map[string]any{"answer_event_id": ask.event, "agreed": agreed}, &mark); err != nil || mark.Agreed != agreed {
		t.Fatalf("the %s answers the agreement %+v: %v", r.buildName(p), mark, err)
	}
}

// TestScratchTheFloorOnTheFinishedDatabase: every migration of the newer build has run and only that build serves. Then the floor's build takes its place.
func TestScratchTheFloorOnTheFinishedDatabase(t *testing.T) {
	floor := openPreviousBuild(t)
	roll := &deliveryRoll{twoBuilds: twoBuildsOn(t, floor, twoBuildCurrentBeside(t, floor), previousOnlyDatabase(t, floor))}
	roll.listener = startRollListener(t)
	conn := testnats.Connect(t, roll.nats)
	defer conn.Close()
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	older := roll.startRollPrevious(t)
	before := newRollLoad(t, roll.listener, older)
	stop(t, older)
	roll.migrateLane(t, roll.executable)
	for _, table := range []string{"comment_thread_follows", "decision_keeps"} {
		if roll.scratchCount(t, table, `select count(*) from pg_class where oid = to_regclass('public.' || $1)`, table) != 0 {
			t.Fatalf("setup: the newer build's migrations left %s", table)
		}
	}
	newer := roll.startAsCurrent(t)
	head, began := streamHead(t, js), roll.databaseNow(t)
	roll.load = newRollLoad(t, roll.listener, newer)
	roll.scratchAwaitSent(t)

	scene := newAgreementScene(t, roll.twoBuilds, newer, "scratch1")
	byNewer, byFloor := scene.question(t, newer, "Ship under the newer build?"), scene.question(t, newer, "Ship under the floor?")
	keeper := scene.person("scratch-keeper")
	roll.scratchAgree(t, newer, keeper, byNewer, true)
	scene.agree(t, newer, keeper, "scratch1", postKeep)
	const session = "ses_scratch_follows"
	roll.scratchFollow(t, newer, http.MethodPut, before.roots, session)
	roll.scratchAwaitSent(t)

	if _, err := roll.database.Pool.Exec(testwait.Context(t), `insert into duty_holds (name, holder, token, expires_at, token_write) values ($1, gen_random_uuid(), 'scratch/0', now() + interval '1 hour', gen_random_uuid())
		on conflict (name) do update set holder = excluded.holder, token = excluded.token, expires_at = excluded.expires_at, token_write = excluded.token_write`, handOverHold); err != nil {
		t.Fatalf("take the right to send: %v", err)
	}
	for n := range int64(scratchPosts) {
		roll.load.writeOne(newer, rollCurrent, n)
	}
	roll.load.message(newer, rollCurrent)
	roll.load.broadcast(newer, rollCurrent)
	ended := roll.scratchRoleAttempts(t)
	roll.scratchExec(t, newerKeepsAnEndSQL, ended[0].post, ended[0].target, "scratch-ended-by-the-newer", false)
	waited := roll.scratchCount(t, "waiting before the way back", scratchWaitingSQL)
	roll.scratchCount(t, "unpublished before the way back", scratchUnpublishedSQL)
	if waited == 0 {
		t.Fatal("setup: no post waits under the newer build")
	}
	stop(t, newer)
	if left := roll.scratchCount(t, "waiting after the stop", scratchWaitingSQL); left != waited {
		t.Fatalf("setup: %d posts wait after the stop, want %d", left, waited)
	}
	unsent := roll.scratchCount(t, "unpublished after the stop", scratchUnpublishedSQL)
	if _, err := roll.database.Pool.Exec(testwait.Context(t), `delete from duty_holds where name = $1`, handOverHold); err != nil {
		t.Fatal(err)
	}

	roll.scratchVersions(t, floor, false)
	roll.migrateLane(t, floor.executable())
	roll.scratchVersions(t, floor, false)
	server := roll.startRollPrevious(t)
	roll.scratchAwaitSent(t)
	t.Logf("scratch the floor's server sent what waited")
	warnings := func(when string) int {
		n := len(server.linesMatching(logLine("dispatch outbox: published an event whose write recorded no recipients")))
		t.Logf("scratch count warnings of the floor's server %s = %d", when, n)
		return n
	}
	warned := warnings("after it sent what waited")
	if warned != unsent {
		t.Errorf("the floor's server warned of %d events without recorded recipients, want one warning for each of the %d that waited", warned, unsent)
	}
	for n := range int64(scratchPosts) {
		roll.load.writeOne(server, rollPrevious, n)
	}
	roll.load.message(server, rollPrevious)
	roll.load.broadcast(server, rollPrevious)
	for range 3 {
		roll.load.retryOne(server, rollPrevious)
	}
	roll.scratchAwaitSent(t)

	for _, comment := range []string{before.roots, roll.load.roots} {
		if !roll.scratchFollows(t, server, comment, rollFollowerSession) {
			t.Errorf("the floor's server lists no follow of %s in the thread %s", rollFollowerSession, comment)
		}
	}
	if !roll.scratchFollows(t, server, before.roots, session) {
		t.Errorf("the floor's server does not list the follow that the newer build wrote")
	}
	roll.scratchFollow(t, server, http.MethodDelete, before.roots, session)
	if roll.scratchFollows(t, server, before.roots, session) {
		t.Errorf("the floor's server still lists a follow that it ended")
	}
	roll.scratchFollow(t, server, http.MethodPut, roll.load.roots, session)
	if !roll.scratchFollows(t, server, roll.load.roots, session) {
		t.Errorf("the floor's server does not list the follow that it wrote")
	}
	if agreed := roll.scratchAgreed(t, server, keeper.login); !agreed[byNewer.id] || agreed[byFloor.id] {
		t.Errorf("the floor's server lists the agreements %v, want the one with %s alone", agreed, byNewer.id)
	}
	roll.scratchAgree(t, server, keeper, byFloor, true)
	roll.scratchAgree(t, server, keeper, byNewer, false)
	if agreed := roll.scratchAgreed(t, server, keeper.login); agreed[byNewer.id] || !agreed[byFloor.id] {
		t.Errorf("after one agreement and one taken back the floor's server lists %v, want %s alone", agreed, byFloor.id)
	}
	scene.agree(t, server, scene.person("scratch-second-keeper"), "scratch1", putState)

	ended = append(ended[:1], roll.scratchRoleAttempts(t)...)
	last := ended[len(ended)-1]
	if last == ended[0] {
		t.Fatal("setup: the floor's server wrote no post to a role")
	}
	roll.scratchExec(t, floorKeepsAnEndSQL, "scratch-ended-by-the-floor", last.target[len("role:"):], "comment", last.post, false)
	roll.scratchExec(t, floorKeepsAnEndSQL, "scratch-ended-by-the-newer", ended[0].target[len("role:"):], "comment", ended[0].post, true)

	roll.scratchChecks(t)
	roll.requireEventsInStreamOnce(t, js, head, roll.events(t, began, roll.databaseNow(t)))
	roll.requireAttemptsAndQueueAlike(t)
	if kept := roll.scratchCount(t, "kept expiries, unconfirmed and not", `select count(distinct forward_unconfirmed) from kept_delivery_expiries where post_kind = 'comment' and envelope_id like 'scratch-ended-by-%'`); kept != 2 {
		t.Errorf("the kept expiries hold %d of the two answers", kept)
	}
	if apart := roll.scratchCount(t, "kept expiries unlike their attempt", expiriesApartSQL); apart != 0 {
		t.Errorf("%d kept expiries differ from their attempts", apart)
	}
	if again := warnings("at the end"); again != warned {
		t.Errorf("the floor's server warned of %d more events, which it wrote itself", again-warned)
	}
	stop(t, server)
}
