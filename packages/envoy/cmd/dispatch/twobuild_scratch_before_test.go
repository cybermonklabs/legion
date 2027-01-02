//go:build twobuild && testhooks

package main

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const scratchPostsOfEach = 16

// TestScratchTheReleaseBeforeOnTheMigratedDatabase: every migration of the newer build has run and only that build serves, until it is killed during a send. Then the release before takes its place.
func TestScratchTheReleaseBeforeOnTheMigratedDatabase(t *testing.T) {
	before := openPreviousBuild(t)
	began := time.Now()
	roll := &deliveryRoll{twoBuilds: twoBuildsOn(t, before, twoBuildCurrentBeside(t, before), previousOnlyDatabase(t, before)), began: began, phase: began}
	roll.listener = startRollListener(t)
	conn := testnats.Connect(t, roll.nats)
	defer conn.Close()
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	older := roll.startPreviousAndReadItsKind(t)
	first := newRollLoad(t, roll.listener, older)
	scene := newAgreementScene(t, roll.twoBuilds, older, "scratch1")
	byOlder := scene.question(t, older, "Ship under the release before?")
	keeper := scene.person("scratch-keeper")
	roll.scratchAgree(t, older, keeper, byOlder, true)
	scene.agree(t, older, keeper, "scratch1", postKeep)
	roll.awaitSent(t)
	stop(t, older)
	roll.migrateLane(t, roll.executable)
	for _, table := range []string{"comment_thread_follows", "decision_keeps"} {
		if roll.scratchCount(t, table, `select count(*) from pg_class where oid = to_regclass('public.' || $1)`, table) != 0 {
			t.Fatalf("setup: the newer build's migrations left %s", table)
		}
	}
	newer := roll.startCurrent(t, roll.listener.quickSweepEnv())
	roll.tellTroublesOnFailure(t, newer)
	head := streamHead(t, js)
	roll.load = newRollLoad(t, roll.listener, newer)
	alone := roll.databaseNow(t)
	byNewer, later := scene.question(t, newer, "Ship under the newer build?"), scene.question(t, newer, "Ship after the way back?")
	roll.scratchAgree(t, newer, keeper, byNewer, true)
	const session = "ses_scratch_follows"
	roll.scratchFollow(t, newer, http.MethodPut, first.roots, session)
	for n := range int64(scratchPostsOfEach) {
		roll.load.post(newer, "current", n)
	}
	roll.awaitSent(t)
	stops := roll.databaseNow(t)
	roll.listener.holdAnswerTo(rollHeldSession)
	roll.load.mention(newer, "current", "session:"+rollHeldSession, rollHeldSession, false)
	untilWithin(t, rollWaitWithin, testwait.Poll, "the listener to hold back the answer to the newer build's send", func() (int, bool) {
		return len(roll.listener.held), len(roll.listener.held) > 0
	})
	if err := newer.Cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	newer.WaitExit(t, "SIGKILL")
	if waits := roll.scratchCount(t, "waiting after the kill", `select count(*) from delivery_intents where state = 'pending'`); waits == 0 {
		t.Fatal("setup: no post waits after the kill")
	}

	roll.scratchVersions(t, before, false)
	roll.migrateLane(t, before.executable())
	server := roll.startPrevious(t, roll.listener.quickSweepEnv())
	roll.tellTroublesOnFailure(t, server)
	roll.awaitSent(t)
	t.Logf("scratch the release before sent what waited")
	for n := range int64(scratchPostsOfEach) {
		roll.load.post(server, "previous", n)
	}
	roll.awaitSent(t)

	for _, thread := range []string{first.roots, roll.load.roots} {
		if !roll.scratchFollows(t, server, thread, rollFollowerSession) {
			t.Errorf("the release before lists no follow of %s in the thread %s", rollFollowerSession, thread)
		}
	}
	if !roll.scratchFollows(t, server, first.roots, session) {
		t.Errorf("the release before does not list the follow that the newer build wrote")
	}
	roll.scratchFollow(t, server, http.MethodDelete, first.roots, session)
	if roll.scratchFollows(t, server, first.roots, session) {
		t.Errorf("the release before still lists a follow that it ended")
	}
	roll.scratchFollow(t, server, http.MethodPut, roll.load.roots, session)
	if !roll.scratchFollows(t, server, roll.load.roots, session) {
		t.Errorf("the release before does not list the follow that it wrote")
	}
	if agreed := roll.scratchAgreed(t, server, keeper.login); !agreed[byOlder.id] || !agreed[byNewer.id] || agreed[later.id] {
		t.Errorf("the release before lists the agreements %v, want those with %s and %s", agreed, byOlder.id, byNewer.id)
	}
	roll.scratchAgree(t, server, keeper, later, true)
	roll.scratchAgree(t, server, keeper, byNewer, false)
	if agreed := roll.scratchAgreed(t, server, keeper.login); !agreed[byOlder.id] || agreed[byNewer.id] || !agreed[later.id] {
		t.Errorf("after one agreement and one taken back the release before lists %v, want %s and %s", agreed, byOlder.id, later.id)
	}
	scene.agree(t, server, scene.person("scratch-second-keeper"), "scratch1", putState)
	roll.awaitSent(t)
	stop(t, server)

	if len(roll.load.faults) != 0 {
		t.Errorf("writes failed: %v", roll.load.faults)
	}
	roll.requireMentionsStoredOnce(t)
	roll.requireEventsInStreamOnce(t, js, head, roll.events(t, alone, stops))
	t.Logf("scratch the trial ended")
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

func (r *deliveryRoll) scratchCount(t *testing.T, what, query string, arguments ...any) int {
	t.Helper()
	var n int
	if err := r.database.Pool.QueryRow(testwait.Context(t), query, arguments...).Scan(&n); err != nil {
		t.Fatalf("count %s: %v", what, err)
	}
	t.Logf("scratch count %s = %d", what, n)
	return n
}

func (r *deliveryRoll) scratchVersions(t *testing.T, build previousBuild, must bool) {
	t.Helper()
	command := dispatchCommand(t, build.executable().path, map[string]string{"DATABASE_URL": r.databaseURL(t)}, "versions")
	output, err := command.CombinedOutput()
	t.Logf("scratch versions of %s: %v\n%s", shortCommit(build.commit), err, output)
	if err != nil && must {
		t.Errorf("versions refuses the database: %v", err)
	}
}
