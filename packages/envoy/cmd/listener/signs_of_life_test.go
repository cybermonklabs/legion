package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/presence"
)

func (p *sessionConsumerRig) showsSignsOfLife(t *testing.T, logs io.Writer) *stateClock {
	t.Helper()
	p.readsListEntries(t)
	now := &stateClock{}
	p.deps.signs = &signsOfLife{
		client: p.harness.client, sessions: p.deps.sessions, known: p.deps.known,
		clock: clocktest.WithNow(clock.Real(), now.Now), logger: logging.NewWithWriter("test", logs),
	}
	return now
}

func (p *sessionConsumerRig) putSign(t *testing.T, record native.Presence) {
	t.Helper()
	record.ClientInstanceID = "process-1"
	if _, err := presence.Write(testwait.Context(t), p.harness.client.Conn, record.SessionID, record); err != nil {
		t.Fatalf("write the presence of %s: %v", record.SessionID, err)
	}
}

func (p *sessionConsumerRig) loseSigns(t *testing.T) {
	t.Helper()
	closed, err := bus.Connect([]string{testnats.URL(t)})
	if err != nil {
		t.Fatalf("connect a client of its own: %v", err)
	}
	closed.Close()
	p.deps.signs.client = closed
}

func (p *privateRig) putRegistration(t *testing.T, sessionID, project string) {
	t.Helper()
	entry := session.SessionEntry{MachineID: "test-machine", Title: "registered", SelfSubscribed: true, Projects: []string{project}, AdmissionToken: sessionID, Delivery: session.DeliveryConsumer, Epoch: "e"}
	if err := p.deps.sessions.Put(sessionID, entry); err != nil {
		t.Fatalf("register %s: %v", sessionID, err)
	}
}

func (p *privateRig) listedRows(t *testing.T, token, query string) []listenerwire.SessionInfo {
	t.Helper()
	answer := p.call(t, http.MethodGet, token, "/v1/sessions"+query, "")
	requireStatus(t, answer, http.StatusOK, "GET /v1/sessions"+query)
	var rows []listenerwire.SessionInfo
	if err := json.Unmarshal(answer.Body.Bytes(), &rows); err != nil {
		t.Fatalf("decode GET /v1/sessions%s %s: %v", query, answer.Body.String(), err)
	}
	return rows
}

func (p *privateRig) requireListed(t *testing.T, when, token, query string, want ...string) {
	t.Helper()
	var got []string
	for _, row := range p.listedRows(t, token, query) {
		got = append(got, row.SessionID)
	}
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("%s, GET /v1/sessions%s lists %v, want %v", when, query, got, want)
	}
}

func (p *privateRig) lookUp(t *testing.T, token, sessionID, query string) *httptest.ResponseRecorder {
	t.Helper()
	return p.call(t, http.MethodGet, token, "/v1/registry/"+sessionID+query, "")
}

func (p *privateRig) requireLookedUp(t *testing.T, when, token, sessionID, query string, want int) {
	t.Helper()
	if answer := p.lookUp(t, token, sessionID, query); answer.Code != want {
		t.Errorf("%s, GET /v1/registry/%s%s is answered %d %s, want %d", when, sessionID, query, answer.Code, strings.TrimSpace(answer.Body.String()), want)
	}
}

func (p *privateRig) requireToldAsUnknown(t *testing.T, when, token string, lookup, list int, hidden ...string) {
	t.Helper()
	for path, want := range map[string]int{"/v1/registry/": lookup, "/v1/sessions?ids=": list} {
		unknown := p.call(t, http.MethodGet, token, path+noTarget, "")
		requireStatus(t, unknown, want, when+", GET "+path+noTarget)
		for _, sessionID := range hidden {
			answer := p.call(t, http.MethodGet, token, path+sessionID, "")
			if got := strings.ReplaceAll(answer.Body.String(), sessionID, noTarget); answer.Code != unknown.Code || got != unknown.Body.String() {
				t.Errorf("%s, GET %s%s, which the caller may not see, is answered %d %s, want the answer of an unknown one, %d %s", when, path, sessionID, answer.Code, got, unknown.Code, unknown.Body.String())
			}
		}
	}
}

func TestAnAgentWithOnlyASignOfLifeIsInTheListAndTheLookup(t *testing.T) {
	t.Parallel()
	const (
		runs, listless, signless  = "ses_sign_runs", "ses_sign_without_list", "ses_list_without_sign"
		registered, marked, stale = "ses_sign_and_registration", "ses_sign_and_marked_registration", "ses_sign_and_old_registration"
		hidden                    = "ses_sign_private"
		topic                     = "notifications.dispatch.issue.INFRA.INFRA-1.>"
		unresponsive              = "?include=unresponsive"
	)
	rig := newPrivateRig(t)
	later := rig.showsSignsOfLife(t, io.Discard)
	caller := rig.personToken(privIntruder, "INFRA", "PRIV")

	rig.putRegistration(t, stale, "INFRA")
	rig.harness.sessionClock.Advance(session.LiveWindow + time.Minute)
	rig.putRegistration(t, registered, "INFRA")
	rig.putRegistration(t, marked, "INFRA")
	if err := rig.deps.sessions.MarkServedElsewhere(testwait.Context(t), marked, marked, nil); err != nil {
		t.Fatal(err)
	}
	rig.putSign(t, native.Presence{
		SessionID: runs, Plugin: "test-plugin", PluginVersion: "1.2.3", MachineID: "machine-a", Host: "host-a", MachineLabel: "label-a",
		Dir: "/work/a", Title: "builds the list", Capabilities: []string{"steer"},
		TmuxPlace: &native.TmuxPlace{Socket: "/run/tmux", ServerPID: "12", SessionName: "main", WindowID: "@1", WindowIndex: 1, WindowName: "work", PaneID: "%2", PaneIndex: 2},
	})
	for _, sessionID := range []string{listless, registered, marked, stale, hidden} {
		rig.putSign(t, native.Presence{SessionID: sessionID, MachineID: "machine-b", Host: "host-b", Dir: "/work/b", Title: "signed"})
	}
	rig.putListEntry(t, runs, "INFRA", func(list *listentry.List) { list.Topics = []string{topic} })
	for _, sessionID := range []string{signless, registered, marked, stale} {
		rig.putListEntry(t, sessionID, "INFRA", nil)
	}
	rig.putListEntry(t, hidden, "PRIV", nil)
	claims, err := rig.harness.client.JS().KeyValue(bus.RoleClaimBucket)
	if err != nil {
		t.Fatalf("open the role bucket: %v", err)
	}
	if _, err := claims.Put("reviewer", storedClaim(t, runs)); err != nil {
		t.Fatalf("store the claim of %s: %v", runs, err)
	}
	testwait.Eventually(t, "the claim to reach the registry's view", func() bool {
		held, err := rig.deps.registry.RolesHeldBy(runs)
		return err == nil && slices.Equal(held, []string{"reviewer"})
	})

	rig.requireListed(t, "while each agent runs", caller, "", runs, listless, registered, marked, stale, hidden)
	rows := map[string]listenerwire.SessionInfo{}
	for _, row := range rig.listedRows(t, caller, "") {
		rows[row.SessionID] = row
	}
	want := listenerwire.SessionInfo{
		SessionID: runs, State: session.Live, MachineID: "machine-a", Host: "host-a", MachineLabel: "label-a", Dir: "/work/a", Title: "builds the list",
		TmuxPlace:    &listenerwire.TmuxPlace{Socket: "/run/tmux", ServerPID: "12", SessionName: "main", WindowID: "@1", WindowIndex: 1, WindowName: "work", PaneID: "%2", PaneIndex: 2},
		Capabilities: []string{"steer"}, SelfSubscribed: true, Topics: []string{}, Roles: []string{"reviewer"},
		UpdatedAt: rows[runs].UpdatedAt, LastSeen: rows[runs].UpdatedAt, Plugin: "test-plugin", PluginVersion: "1.2.3", Delivery: session.DeliveryConsumer, ClientInstanceID: "process-1",
	}
	if age := time.Since(time.UnixMilli(want.UpdatedAt)).Abs(); age > session.LiveWindow {
		t.Errorf("the list says that %s was last seen %s ago, want the time of its presence", runs, age)
	}
	if got := rows[runs]; !reflect.DeepEqual(got, want) {
		t.Errorf("the list shows %s as\n%+v, want\n%+v", runs, got, want)
	}
	answer := rig.lookUp(t, caller, runs, "")
	requireStatus(t, answer, http.StatusOK, "the lookup of "+runs)
	want.Topics = []string{topic}
	if got := decodeSessionInfo(t, answer); !reflect.DeepEqual(got, want) {
		t.Errorf("the lookup shows %s as\n%+v, want\n%+v", runs, got, want)
	}
	for sessionID, title := range map[string]string{registered: "registered", marked: "signed", stale: "signed"} {
		answer := rig.lookUp(t, caller, sessionID, "")
		requireStatus(t, answer, http.StatusOK, "the lookup of "+sessionID)
		if got := decodeSessionInfo(t, answer).Title; got != title || rows[sessionID].Title != title {
			t.Errorf("%s has the title %q in the lookup and %q in the list, want %q", sessionID, got, rows[sessionID].Title, title)
		}
	}
	for query, ids := range map[string][]string{
		"?title=builds": {runs}, "?dir=/work/a": {runs}, "?machine=host-a": {runs}, "?exclude_ids=" + runs + "&dir=/work/a": {},
		"?ids=" + strings.Join([]string{runs, signless, registered, noTarget}, ","): {runs, registered},
	} {
		rig.requireListed(t, "while each agent runs", caller, query, ids...)
	}

	rig.requireLookedUp(t, "while nobody knows whether the read service runs", caller, signless, "", http.StatusServiceUnavailable)
	now := time.Now()
	serves, err := native.EncodeReadServiceRecord(native.ReadServiceRecord{Since: now.Add(-time.Hour), Previous: now.Add(-time.Second)})
	if err != nil {
		t.Fatal(err)
	}
	rig.putReadServiceRecord(t, serves)
	rig.requireLookedUp(t, "while the read service runs", caller, signless, "", http.StatusNotFound)

	rig.makePrivate(t, "PRIV")
	outsider := rig.namedToken(privIntruder, "INFRA")
	rig.requireListed(t, "to a caller who may not see PRIV", outsider, "", runs, registered, marked, stale)
	rig.requireListed(t, "to a caller who may see PRIV", caller, "", runs, listless, registered, marked, stale, hidden)
	rig.requireLookedUp(t, "to a caller who may see PRIV", caller, hidden, "", http.StatusOK)
	rig.requireToldAsUnknown(t, "while each store can be read", outsider, http.StatusNotFound, http.StatusOK, hidden, listless)

	later.advance(session.LiveWindow + time.Minute)
	rig.requireListed(t, "once the signs are old", caller, "", registered)
	rig.requireListed(t, "once the signs are old", caller, unresponsive, runs, listless, registered, marked, stale, hidden)
	for _, query := range []string{"", unresponsive} {
		rig.requireLookedUp(t, "once its sign and the read service's record are old", caller, runs, query, http.StatusServiceUnavailable)
	}
	rig.requireLookedUp(t, "once the sign of an agent without a list is old", caller, listless, unresponsive, http.StatusOK)
	later.advance(session.GoneHorizon)
	rig.requireListed(t, "once the signs have run out", caller, unresponsive, registered, stale)
	rig.requireLookedUp(t, "once its sign has run out", caller, listless, unresponsive, http.StatusNotFound)
	rig.requireLookedUp(t, "once the sign beside it has run out", caller, registered, "", http.StatusOK)
}

func TestAListenerWithoutTheRightToListTheSignsAnswersFromTheRegistrationsAndSaysSoOnce(t *testing.T) {
	t.Parallel()
	const registered, runs = "ses_right_registered", "ses_right_sign"
	server := testnats.StartGrantedAnonymously(t, testnats.Grant{
		Publish:   testnats.GrantRules{Allow: []string{">"}, Deny: []string{"$JS.API.DIRECT.GET.KV_" + native.PresenceBucket}},
		Subscribe: testnats.GrantRules{Allow: []string{">"}},
	})
	rig := newPrivateRigWith(t, privateRigOptions{url: server.URL()})
	logs := &logtest.Buffer{}
	later := rig.showsSignsOfLife(t, logs)
	caller := rig.personToken(privIntruder, "INFRA")
	rig.putRegistration(t, registered, "INFRA")
	rig.putSign(t, native.Presence{SessionID: runs, MachineID: "machine-a", Host: "host-a", Dir: "/work/a", Title: "signed"})

	rig.requireListed(t, "at the first refusal", caller, "", registered)
	rig.requireListed(t, "right after it", caller, "", registered)
	later.advance(signsRefusedBackoff + time.Second)
	rig.requireListed(t, "at the next refusal", caller, "", registered)
	if lines := strings.Count(logs.Lines(`"level":"ERROR"`), "listener may not read the sessions' presence records"); lines != 1 {
		t.Errorf("the listener wrote %d ERROR lines about the refused right, want 1:\n%s", lines, logs.String())
	}
	rig.requireListed(t, "by the right that the listener has", caller, "?ids="+runs, runs)
	rig.requireLookedUp(t, "by the right that the listener has", caller, runs, "", http.StatusOK)
}

func TestSignsOfLifeThatCannotBeReadAnswer503(t *testing.T) {
	t.Parallel()
	const registered = "ses_unread_registered"
	rig := newPrivateRig(t)
	rig.showsSignsOfLife(t, io.Discard)
	caller := rig.personToken(privIntruder, "INFRA")
	rig.putRegistration(t, registered, "INFRA")
	rig.requireListed(t, "while the signs can be read", caller, "", registered)
	rig.loseSigns(t)
	answer := rig.call(t, http.MethodGet, caller, "/v1/sessions", "")
	if answer.Code != http.StatusServiceUnavailable || answer.Header().Get("Retry-After") == "" {
		t.Errorf("the list without the signs is answered %d %s, want 503 and a Retry-After", answer.Code, answer.Body.String())
	}
	rig.requireLookedUp(t, "while the signs cannot be read", caller, noTarget, "", http.StatusServiceUnavailable)
	rig.requireLookedUp(t, "while the signs cannot be read", caller, registered, "", http.StatusOK)
	rig.requireListed(t, "for sessions that are all registered", caller, "?ids="+registered, registered)
}

func TestAHiddenRegistrationIsToldAsAnUnknownSessionWhileTheSignsCannotBeRead(t *testing.T) {
	t.Parallel()
	const shown, hidden = "ses_lost_shown", "ses_lost_hidden"
	rig := newPrivateRig(t)
	rig.showsSignsOfLife(t, io.Discard)
	rig.putRegistration(t, shown, "INFRA")
	rig.putRegistration(t, hidden, "PRIV")
	rig.makePrivate(t, "PRIV")
	outsider := rig.namedToken(privIntruder, "INFRA")

	rig.requireToldAsUnknown(t, "while the signs can be read", outsider, http.StatusNotFound, http.StatusOK, hidden)
	rig.loseSigns(t)
	rig.requireToldAsUnknown(t, "while the signs cannot be read", outsider, http.StatusServiceUnavailable, http.StatusServiceUnavailable, hidden)
	rig.requireLookedUp(t, "while the signs cannot be read", outsider, shown, "", http.StatusOK)
	rig.requireListed(t, "while the signs cannot be read", outsider, "?ids="+shown, shown)
}

func TestNoAnswerTellsOfAHiddenAgentWhileTheListsOfTheAgentsCannotBeRead(t *testing.T) {
	t.Parallel()
	const registered, runs = "ses_unplaced_registered", "ses_unplaced_runs"
	server := testnats.StartGrantedAnonymously(t, testnats.Grant{
		Publish:   testnats.GrantRules{Allow: []string{">"}, Deny: []string{"$JS.API.STREAM.MSG.GET." + bus.Stream}},
		Subscribe: testnats.GrantRules{Allow: []string{">"}},
	})
	rig := newPrivateRigWith(t, privateRigOptions{url: server.URL()})
	rig.showsSignsOfLife(t, io.Discard)
	rig.putRegistration(t, registered, "PRIV")
	rig.putSign(t, native.Presence{SessionID: runs, MachineID: "machine-a", Host: "host-a", Dir: "/secret/dir", Title: "secret plan"})
	rig.putListEntry(t, runs, "PRIV", nil)
	rig.makePrivate(t, "PRIV")
	outsider := rig.namedToken(privIntruder, "INFRA")

	rig.requireToldAsUnknown(t, "while no list can be read", outsider, http.StatusServiceUnavailable, http.StatusServiceUnavailable, registered, runs)
	for _, query := range []string{"?title=secret", "?title=public", "?dir=/secret", "?dir=/public", "?machine=host-a", "?machine=host-b"} {
		answer := rig.call(t, http.MethodGet, outsider, "/v1/sessions"+query, "")
		requireStatus(t, answer, http.StatusServiceUnavailable, "while no list can be read, GET /v1/sessions"+query)
	}
}

func TestAnAgentWhoseOwnListCannotBeReadIsHiddenAndKeepsNoOtherFromTheList(t *testing.T) {
	t.Parallel()
	const damaged, runs = "ses_damaged_list", "ses_whole_list"
	reads := bustest.StartUnreadableReads(t, testnats.URL(t))
	rig := newPrivateRigWith(t, privateRigOptions{url: reads.URL()})
	rig.showsSignsOfLife(t, io.Discard)
	for _, sessionID := range []string{damaged, runs} {
		rig.putSign(t, native.Presence{SessionID: sessionID, MachineID: "machine-a", Host: "host-a", Dir: "/work/a", Title: "signed"})
		rig.putListEntry(t, sessionID, "INFRA", nil)
	}
	rig.makePrivate(t, "PRIV")
	outsider, insider := rig.namedToken(privIntruder, "INFRA"), rig.personToken(privIntruder, "INFRA", "PRIV")
	rig.requireListed(t, "while each list can be read", outsider, "", damaged, runs)

	reads.Fail(bustest.LastRead, native.SessionListPrefix+damaged, -1)
	rig.requireListed(t, "to a caller who may not see PRIV", outsider, "", runs)
	rig.requireToldAsUnknown(t, "while one list cannot be read", outsider, http.StatusNotFound, http.StatusOK, damaged)
	rig.requireListed(t, "to a caller who may see PRIV", insider, "", damaged, runs)
	rig.requireLookedUp(t, "to a caller who may see PRIV", insider, damaged, "", http.StatusOK)
}

func TestASessionThatStoppedCleanlyIsGoneBesideTheSignOfAKilledProcess(t *testing.T) {
	t.Parallel()
	const sessionID, killed, last = "ses_killed_then_stopped", "process-killed", "process-last"
	rig := newPrivateRig(t)
	rig.showsSignsOfLife(t, io.Discard)
	rig.deps.presence = &presenceWriter{client: rig.harness.client, clock: clock.Real(), logger: rig.harness.config.logger, writes: newPresenceWrites(metrics.New())}
	caller := rig.personToken(privIntruder, "INFRA")
	for _, instance := range []string{killed, last} {
		requireStatus(t, rig.callShared(t, http.MethodPost, "/v1/interests/subscribe", instanceRegistration(t, sessionID, "epoch-1", instance)), http.StatusOK, "the registration of "+instance)
	}
	rig.requireLookedUp(t, "while its last process runs", caller, sessionID, "", http.StatusOK)
	rig.requireListed(t, "while its last process runs", caller, "", sessionID)
	registered := time.Now().UnixMilli()
	testwait.Eventually(t, "the clock to pass the killed process's sign", func() bool { return time.Now().UnixMilli() > registered })
	rig.harness.sessionClock.Advance(time.Minute)

	requireStatus(t, rig.callShared(t, http.MethodDelete, "/v1/sessions/"+sessionID+"?client_instance_id="+last, ""), http.StatusOK, "the clean stop")
	js, err := jetstream.New(rig.harness.client.Connection())
	if err != nil {
		t.Fatal(err)
	}
	if held, err := presence.ReadSession(testwait.Context(t), js, sessionID); err != nil || len(held.Entries) != 1 || held.Entries[0].ClientInstanceID != killed {
		t.Fatalf("after the clean stop the bucket holds %+v (%v), want the sign of %s alone", held.Entries, err, killed)
	}
	rig.requireLookedUp(t, "after the clean stop", caller, sessionID, "", http.StatusNotFound)
	rig.requireListed(t, "after the clean stop", caller, "")
	answer := rig.lookUp(t, caller, sessionID, "?include=unresponsive,stopped")
	requireStatus(t, answer, http.StatusOK, "the lookup of a stopped session")
	if state := string(decodeSessionInfo(t, answer).State); state != sessionStateStopped {
		t.Errorf("after the clean stop the lookup says %q, want %q", state, sessionStateStopped)
	}

	rig.putSign(t, native.Presence{SessionID: sessionID, MachineID: "machine-a", Host: "host-a", Dir: "/work/a", Title: "signed"})
	rig.requireLookedUp(t, "once it runs on the native path", caller, sessionID, "", http.StatusOK)
	rig.requireListed(t, "once it runs on the native path", caller, "", sessionID)
}

func TestAPublishCountsAnAgentWithOnlyASignOfLifeAsRunningUntilTheSignIsOld(t *testing.T) {
	t.Parallel()
	const topic, moved, registered, stopped = "notifications.team.moved-agents", "ses_count_moved", "ses_count_registered", "ses_count_stopped"
	rig := newRecipientRig(t)
	later := rig.showsSignsOfLife(t, io.Discard)
	rig.register(t, registered, []string{topic})
	recordKnown(t, rig.known, session.KnownSession{SessionID: moved, Topics: []string{topic}})
	rig.putSign(t, native.Presence{SessionID: stopped, MachineID: "machine-a", Host: "host-a", Dir: "/work/a", Title: "stopped since"})
	rig.clock.Advance(time.Minute)
	recordKnown(t, rig.known, session.KnownSession{SessionID: stopped, Topics: []string{topic}})
	testwait.Eventually(t, "the listener to know the topic's three followers", func() bool {
		return slices.Equal(knownMatchedIDs(rig.known, topic), []string{moved, registered, stopped})
	})
	rig.putSign(t, native.Presence{SessionID: moved, MachineID: "machine-a", Host: "host-a", Dir: "/work/a", Title: "moved"})

	assertCounts(t, rig.publish(t, topic, "while its sign is new"), 3, 2)
	later.advance(session.LiveWindow + time.Minute)
	assertCounts(t, rig.publish(t, topic, "once its sign is old"), 3, 1)
	rig.loseSigns(t)
	assertRecipientsAlone(t, rig.publish(t, topic, "while no sign can be read"), 3)
}

func TestTheListenerProgramShowsAnAgentWithOnlyASignOfLife(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_sign_program"
	url := testnats.URL(t)
	conn := testnats.Connect(t, url)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	(&presenceRecords{js: js}).makeBucket(t)
	sign := native.Presence{SessionID: sessionID, ClientInstanceID: "process-1", MachineID: "machine-a", Host: "host-a", Dir: "/work/a", Title: "signed"}
	if _, err := presence.Write(testwait.Context(t), conn, sessionID, sign); err != nil {
		t.Fatalf("write the presence of %s: %v", sessionID, err)
	}
	listener := startListenerProcess(t, heldRequestWaitListenerBinary(t), url, "sign-program")
	listener.WaitForOutput(t, readyLine)
	for _, path := range []string{"/v1/sessions", "/v1/registry/" + sessionID} {
		status, body := callListener(t, listener.port, http.MethodGet, path, "")
		requireAnswer(t, "GET "+path, status, body, http.StatusOK, `"session_id":"`+sessionID+`"`)
	}
}
