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
	roll.load = newRollLoad(t, roll.listener, newer)
	roll.scratchAwaitSent(t)
	head, began := streamHead(t, js), roll.databaseNow(t)

	scene := newAgreementScene(t, roll.twoBuilds, newer, "scratch1")
	byNewer, byFloor := scene.question(t, newer, "Ship under the newer build?"), scene.question(t, newer, "Ship under the floor?")
	keeper := scene.person("scratch-keeper")
	roll.scratchAgree(t, newer, keeper, byNewer, true)
	scene.agree(t, newer, keeper, "scratch1", postKeep)
	const session = "ses_scratch_follows"
	roll.scratchFollow(t, newer, http.MethodPut, roll.load.roots, session)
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
	waited := roll.scratchCount(t, "waiting before the way back", scratchWaitingSQL)
	roll.scratchCount(t, "unpublished before the way back", scratchUnpublishedSQL)
	if waited == 0 {
		t.Fatal("setup: no post waits under the newer build")
	}
	stop(t, newer)
	if left := roll.scratchCount(t, "waiting after the stop", scratchWaitingSQL); left != waited {
		t.Fatalf("setup: %d posts wait after the stop, want %d", left, waited)
	}
	if _, err := roll.database.Pool.Exec(testwait.Context(t), `delete from duty_holds where name = $1`, handOverHold); err != nil {
		t.Fatal(err)
	}

	roll.scratchVersions(t, floor, true)
	roll.migrateLane(t, floor.executable())
	roll.scratchVersions(t, floor, true)
	server := roll.startRollPrevious(t)
	roll.scratchAwaitSent(t)
	t.Logf("scratch the floor's server sent what waited")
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
	if !roll.scratchFollows(t, server, roll.load.roots, session) {
		t.Errorf("the floor's server does not list the follow that the newer build wrote")
	}
	roll.scratchFollow(t, server, http.MethodDelete, roll.load.roots, session)
	if roll.scratchFollows(t, server, roll.load.roots, session) {
		t.Errorf("the floor's server still lists a follow that it ended")
	}
	roll.scratchFollow(t, server, http.MethodPut, before.roots, session)
	if !roll.scratchFollows(t, server, before.roots, session) {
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

	roll.scratchChecks(t)
	roll.requireEventsInStreamOnce(t, js, head, roll.events(t, began, roll.databaseNow(t)))
	roll.requireAttemptsAndQueueAlike(t)
	roll.scratchCount(t, "kept expiries", `select count(*) from kept_delivery_expiries where post_kind = 'comment'`)
	if apart := roll.scratchCount(t, "kept expiries unlike their attempt", expiriesApartSQL); apart != 0 {
		t.Errorf("%d kept expiries differ from their attempts", apart)
	}
	stop(t, server)
}
