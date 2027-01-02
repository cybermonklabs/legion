package main

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	wakeMember   = "ses_stopped_member"
	wakeOutsider = "ses_stopped_outsider"
)

type followedWakeRig struct {
	harness listenerDeliveryHarness
	private *privateProjects
	handler durableHandler
	reports *natsgo.Subscription
}

func startFollowedWakeRig(t *testing.T, harness listenerDeliveryHarness, known *session.KnownSessions, private *privateProjects, configure ...func(*listenerDeliveryHandlerConfig)) followedWakeRig {
	t.Helper()
	cfg := harness.config
	at := time.Now()
	cfg.now = func() time.Time { return at }
	cfg.known, cfg.private = known, private
	for _, set := range configure {
		set(&cfg)
	}
	return followedWakeRig{
		harness: harness,
		private: private,
		handler: jetStreamDeliveryHandler(wireTestRoleForwarder(t, cfg)),
		reports: subscribeWakes(t, harness.client.Conn),
	}
}

// requireWoken wants the wakes to name subject only where no daemon could learn of a private project by
// it: the daemon that each of these sessions is of is unknown.
func (r followedWakeRig) requireWoken(t *testing.T, subject string, woken ...string) {
	t.Helper()
	shown := subject
	if r.private != nil {
		private, known := r.private.current()
		project, _, _ := contracts.SubjectProject(subject)
		if !known || len(private) != 0 && (project == "" || project == contracts.NoProject || slices.Contains(private, project)) {
			shown = ""
		}
	}
	requireFollowedWakes(t, heardFollowedWakes(t, r.harness.client.Conn, r.reports), shown, woken...)
}

func (r followedWakeRig) hand(t *testing.T, subject string, data []byte, woken ...string) {
	t.Helper()
	ack, err := r.harness.client.JS().Publish(subject, data)
	if err != nil {
		t.Fatalf("store a message on %s: %v", subject, err)
	}
	handFollowedMessage(t, r.harness.client, onItsTopic(t, uncancelled(r.handler)), ack.Sequence)
	r.requireWoken(t, subject, woken...)
}

func (r followedWakeRig) handEvent(t *testing.T, subject string, woken ...string) {
	t.Helper()
	r.hand(t, subject, marshalListenerEnvelope(t, listenerTestEnvelope(subject, "followed-wake-"+subject)), woken...)
}

func unreadPrivateList(harness listenerDeliveryHarness) *privateProjects {
	at := time.Now()
	private := newPrivateProjects(nil, harness.config.logger)
	private.now = func() time.Time { return at }
	return private
}

func privateList(harness listenerDeliveryHarness, projects ...string) *privateProjects {
	private := unreadPrivateList(harness)
	private.recordRead(projects, "", private.now())
	return private
}

func stoppedMemberAndOutsider(t *testing.T, harness listenerDeliveryHarness) *session.KnownSessions {
	t.Helper()
	known := openKnownSessionsOn(t, harness.client.Conn, time.Now)
	registerScoped(t, known, "person:ada@example.com", []string{"PRIV"}, wakeMember)
	registerScoped(t, known, "person:bob@example.com", []string{"INFRA"}, wakeOutsider)
	for _, id := range []string{wakeMember, wakeOutsider} {
		putWakeFollower(t, harness, id, "notifications.>", true)
	}
	return known
}

func TestAStoppedSessionIsWokenOnlyByAProjectItsLastCredentialNames(t *testing.T) {
	t.Parallel()
	for _, reaped := range []bool{false, true} {
		t.Run(fmt.Sprintf("row stopped %t", reaped), func(t *testing.T) {
			t.Parallel()
			at := time.Now()
			rig := newPrivateRigWith(t, privateRigOptions{now: func() time.Time { return at }})
			const (
				shared     = "ses_stopped_shared_key"
				tokenless  = "ses_stopped_tokenless"
				claimedIn  = "ses_claimed_into_priv"
				claimedOut = "ses_claimed_out_of_priv"
				tokenLast  = "ses_claimed_with_a_token"
				tokenKept  = "ses_claimed_with_the_shared_key"
			)
			requireStatus(t, rig.subscribe(t, rig.personToken(wakeMember, "INFRA", "PRIV"), wakeMember, issueWild), http.StatusOK, "the member's registration")
			requireStatus(t, rig.subscribe(t, rig.namedToken(wakeOutsider, "INFRA"), wakeOutsider, issueWild), http.StatusOK, "the outsider's registration")
			requireStatus(t, rig.callShared(t, http.MethodPost, "/v1/interests/subscribe", consumerRegistration(shared, "epoch-1", issueWild)), http.StatusOK, "the registration with the shared key")
			requireStatus(t, rig.services(t)["open loopback"](http.MethodPost, "/v1/interests/subscribe", consumerRegistration(tokenless, "epoch-1", issueWild)), http.StatusOK, "the registration with no token")
			requireStatus(t, rig.subscribe(t, rig.namedToken(claimedIn, "INFRA"), claimedIn, issueWild), http.StatusOK, "the registration before a claim that names PRIV")
			requireStatus(t, rig.claimAs(t, rig.personToken(claimedIn, "INFRA", "PRIV"), claimedIn, "lead-reviewer"), http.StatusOK, "the claim that names PRIV")
			requireStatus(t, rig.subscribe(t, rig.namedToken(claimedOut, "PRIV"), claimedOut, issueWild), http.StatusOK, "the registration before a claim that does not name PRIV")
			requireStatus(t, rig.claimAs(t, rig.personToken(claimedOut, "INFRA"), claimedOut, "free-reviewer"), http.StatusOK, "the claim that does not name PRIV")
			requireStatus(t, rig.callShared(t, http.MethodPost, "/v1/interests/subscribe", consumerRegistration(tokenLast, "epoch-1", issueWild)), http.StatusOK, "the registration with the shared key before a claim with a token")
			requireStatus(t, rig.claimAs(t, rig.personToken(tokenLast, "INFRA", "PRIV"), tokenLast, "token-reviewer"), http.StatusOK, "the claim with a token that names PRIV")
			requireStatus(t, rig.subscribe(t, rig.namedToken(tokenKept, "INFRA"), tokenKept, issueWild), http.StatusOK, "the registration with a token before a claim with the shared key")
			requireStatus(t, rig.callShared(t, http.MethodPost, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":"shared-reviewer"}`, tokenKept)), http.StatusOK, "the claim with the shared key")
			last := map[string][]string{
				wakeMember: {"INFRA", "PRIV"}, wakeOutsider: {"INFRA"}, shared: {}, tokenless: {},
				claimedIn: {"INFRA", "PRIV"}, claimedOut: {"INFRA"}, tokenLast: {"INFRA", "PRIV"}, tokenKept: {"INFRA"},
			}
			var ids []string
			for id, projects := range last {
				ids = append(ids, id)
				stopSession(t, rig.mux, id, "")
				testwait.Eventually(t, id+" to be gone with its last projects on its record", func() bool {
					_, state := rig.harness.sessions.Lookup(id)
					record, recorded := rig.deps.known.Get(id)
					return state == session.Gone && recorded && record.ScopeRecorded() && slices.Equal(record.ScopeProjects(), projects)
				})
			}
			awaitConsumerDeletes(t, rig.deps.consumers, "the wakes")
			if reaped {
				reapFollowedSession(t, rig.sessionConsumerRig, ids...)
			}
			rig.makePrivate(t, "PRIV")
			wakes := startFollowedWakeRig(t, rig.harness, rig.deps.known, rig.private)
			wakes.handEvent(t, privEvent, wakeMember, claimedIn, tokenLast)
			wakes.handEvent(t, infraEvent, ids...)
			subject, ofPub := undeliveredFrame(t, "INFRA", "INFRA", "PUB")
			wakes.hand(t, subject, ofPub, shared, tokenless)
			rig.makePublic(t, "PRIV")
			wakes.handEvent(t, privEvent, wakeOutsider, shared, tokenless, claimedOut, tokenKept)
		})
	}
}

func TestAFollowedWakeAsksWhichProjectTheWholeMessageIsOf(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	rig := startFollowedWakeRig(t, harness, stoppedMemberAndOutsider(t, harness), privateList(harness, "PRIV"))
	const onTeamTopic, unplaced = "notifications.team.private-event", "notifications.team.unplaced-event"
	rig.hand(t, onTeamTopic, dispatchComment(t, "PRIV", "private", onTeamTopic, ""), wakeMember)
	item := listenerTestEnvelope(unplaced, "a-dispatch-message-of-no-readable-project")
	item.Source = "dispatch"
	rig.hand(t, unplaced, marshalListenerEnvelope(t, item), wakeMember)
	quoting := contracts.DispatchIssueSubject("PUB", "PUB-1", "issue.updated")
	rig.hand(t, quoting, dispatchFrame(t, "issue.updated on PUB-1, blocked by PRIV-2 and PUB-3, under PRIV-9"), wakeMember, wakeOutsider)
	rig.handEvent(t, followedTeamTopic, wakeMember, wakeOutsider)
}

func TestAFollowedWakeAsksTheLoginOfTheStoppedSession(t *testing.T) {
	t.Parallel()
	for name, private := range map[string]func(listenerDeliveryHarness) *privateProjects{
		"no private list is read": func(listenerDeliveryHarness) *privateProjects { return nil },
		"no project is private":   func(harness listenerDeliveryHarness) *privateProjects { return privateList(harness) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			harness := newListenerDeliveryHarness(t)
			rig := startFollowedWakeRig(t, harness, stoppedMemberAndOutsider(t, harness), private(harness))
			for _, row := range []struct {
				topic, list string
				woken       []string
			}{
				{"notifications.team.asks-one-login", `["login:PRIV"]`, []string{wakeMember}},
				{"notifications.team.asks-either-login", `["login:INFRA,PRIV"]`, []string{wakeMember, wakeOutsider}},
				{"notifications.team.asks-another-login", `["login:CORE"]`, nil},
				{"notifications.team.asks-no-login", `["login:"]`, nil},
			} {
				rig.hand(t, row.topic, protectedBy(t, dispatchComment(t, "PUB", "public", row.topic, row.topic), row.list), row.woken...)
			}
		})
	}
}

func TestAnOldProjectCheckKeepsNoMembersWakeBack(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	checked := harness.sessionClock.Now().UnixMilli()
	for id, project := range map[string]string{wakeMember: "PRIV", wakeOutsider: "INFRA"} {
		if err := harness.sessions.Put(id, session.SessionEntry{MachineID: harness.config.machineID, Projects: []string{project}, BrokerToken: true, ProjectsCheckedAt: checked}); err != nil {
			t.Fatalf("register %s: %v", id, err)
		}
		putWakeFollower(t, harness, id, issueWild, false)
	}
	_, gone := harness.sessions.Windows()
	harness.sessionClock.Advance(gone + time.Second)
	entry, state := harness.sessions.Lookup(wakeMember)
	if state != session.Gone || mailScope(entry, harness.sessionClock.Now()).known {
		t.Fatalf("precondition: the member's entry reads %s with projects checked at %d; want it gone, and its check too old for a message", state, entry.ProjectsCheckedAt)
	}
	rig := startFollowedWakeRig(t, harness, openKnownSessionsOn(t, harness.client.Conn, time.Now), privateList(harness, "PRIV"))
	rig.handEvent(t, privEvent, wakeMember)
}

func TestAFollowedWakeWaitsForTheListOfPrivateProjects(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		private []string
		woken   []string
	}{
		{"the list names the project", []string{"PRIV"}, nil},
		{"the list does not name the project", nil, []string{wakeOutsider}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			harness := newListenerDeliveryHarness(t)
			private := unreadPrivateList(harness)
			rig := startFollowedWakeRig(t, harness, stoppedMemberAndOutsider(t, harness), private)
			acks := watchHarnessAcks(t)
			run := startEnvelopeDeliveryThrough(t, harness, rig.handler, wakeOutsider, listenerTestEnvelope(privEvent, "waits-for-the-list"))
			held := acks.answer(t, run.consumer, run.seq, 1)
			if !held.waited(durableRetryDelay) {
				t.Fatalf("with no list the handler sent %s, want a NAK asking the server to wait %s", held, durableRetryDelay)
			}
			rig.requireWoken(t, privEvent, wakeMember)
			private.recordRead(row.private, "", private.now())
			acks.redeliverNow(t, held)
			if answer := acks.answer(t, run.consumer, run.seq, 2); !answer.acknowledged() {
				t.Errorf("with the list the handler sent %s, want an acknowledgement", answer)
			}
			rig.requireWoken(t, privEvent, row.woken...)
		})
	}
}

func TestAMessageThatCannotBeCutIsNotHeldForAWake(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	known := openKnownSessionsOn(t, harness.client.Conn, time.Now)
	registerScoped(t, known, "person:bob@example.com", []string{"INFRA"}, wakeOutsider)
	putWakeFollower(t, harness, wakeOutsider, issueWild, true)
	rig := startFollowedWakeRig(t, harness, known, unreadPrivateList(harness))
	acks := watchHarnessAcks(t)
	item := listenerTestEnvelope(infraEvent, "cannot-be-cut")
	item.Source, item.Payload = "dispatch", `{"type":"comment.created","issue_key":"INFRA-1","actor":{"kind":"user","id":"alice"},"payload":{"x":1,"X":2}}`
	run := startEnvelopeDeliveryThrough(t, harness, rig.handler, wakeOutsider, item)
	if answer := acks.answer(t, run.consumer, run.seq, 1); !answer.acknowledged() {
		t.Errorf("with no list the handler sent %s, want an acknowledgement: no list makes the message one that can be cut", answer)
	}
	rig.requireWoken(t, infraEvent)
}

func TestTheLastDeliveryWithNoListWakesNoUnjudgedSessionAndSaysSo(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	rig := startFollowedWakeRig(t, harness, stoppedMemberAndOutsider(t, harness), unreadPrivateList(harness))
	rig.handEvent(t, privEvent, wakeMember)
	rig.handEvent(t, followedTeamTopic, wakeMember, wakeOutsider)
	lines := slices.Collect(strings.Lines(harness.logs.Lines("listener followed-topic wake not stored")))
	if len(lines) != 1 || !strings.Contains(lines[0], `"level":"WARN"`) || !strings.Contains(lines[0], wakeOutsider) || !strings.Contains(lines[0], errPrivateProjectsUnknown.Error()) {
		t.Errorf("the undecided wake logged %v, want one WARN that names %s and says %q", lines, wakeOutsider, errPrivateProjectsUnknown)
	}
}

func TestAFollowedWakeWaitsForTheRecordsOfStoppedSessions(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	putWakeFollower(t, harness, wakeMember, issueWild, true)
	rig := startFollowedWakeRig(t, harness, nil, privateList(harness, "PRIV"))
	acks := watchHarnessAcks(t)
	run := startEnvelopeDeliveryThrough(t, harness, rig.handler, wakeMember, listenerTestEnvelope(privEvent, "waits-for-the-record"))
	if held := acks.answer(t, run.consumer, run.seq, 1); !held.waited(durableRetryDelay) {
		t.Errorf("with no record to read the handler sent %s, want a NAK asking the server to wait %s", held, durableRetryDelay)
	}
	rig.requireWoken(t, privEvent)
	rig.handEvent(t, infraEvent, wakeMember)
}

func TestAFollowedWakeWaitsForTheDamagedRecordOfItsOwnSessionAlone(t *testing.T) {
	t.Parallel()
	const moved, person = "ses_stopped_record_unread", "person:ada@example.com"
	harness := newListenerDeliveryHarness(t)
	server, url := testnats.Start(t)
	lost := testnats.Connect(t, url)
	known := openKnownSessionsOn(t, lost, time.Now)
	replaceWatcher(t, known, "watcher", "known session store", unwrappedKV, kvwatch.WithScanIdleTimeout(time.Second))
	registerScoped(t, known, person, []string{"PRIV"}, moved, wakeMember)
	for _, id := range []string{moved, wakeMember} {
		putWakeFollower(t, harness, id, issueWild, true)
	}
	rig := startFollowedWakeRig(t, harness, known, privateList(harness, "PRIV"))
	damageMoveIntoPriv(t, server, lost, known, person, moved)()

	rig.handEvent(t, infraEvent, moved, wakeMember)
	acks := watchHarnessAcks(t)
	run := startEnvelopeDeliveryThrough(t, harness, rig.handler, moved, listenerTestEnvelope(privEvent, "waits-for-a-damaged-record"))
	if held := acks.answer(t, run.consumer, run.seq, 1); !held.waited(durableRetryDelay) {
		t.Errorf("with the record of %s damaged the handler sent %s, want a NAK asking the server to wait %s", moved, held, durableRetryDelay)
	}
	rig.requireWoken(t, privEvent, wakeMember)

	forNoLogin := contracts.DispatchIssueSubject("INFRA", "INFRA-2", "comment.created")
	rig.hand(t, forNoLogin, protectedBy(t, dispatchComment(t, "INFRA", "public", forNoLogin, "asks-no-login"), `["login:"]`))
	rig.handEvent(t, contracts.DispatchIssueSubject("PRIV", "PRIV-2", "comment.created"), wakeMember)
	lines := slices.Collect(strings.Lines(harness.logs.Lines(followedWakeNotStored)))
	if len(lines) != 1 || !strings.Contains(lines[0], moved) || !strings.Contains(lines[0], errRecordUnread.Error()) {
		t.Errorf("the last delivery logged %v, want one WARN that names %s and says %q", lines, moved, errRecordUnread)
	}
}

func TestAStoppedSessionWhoseProjectsNobodyRecordedIsWokenByPublicMessagesAlone(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	const unscoped, unheard = "ses_stopped_unscoped", "ses_stopped_unheard"
	known := openKnownSessionsOn(t, harness.client.Conn, time.Now)
	registerScoped(t, known, "person:ada@example.com", []string{"PRIV"}, unscoped)
	rewriteWithout(t, harness.client.JS(), bus.KnownSessionBucket, unscoped, "scope")
	testwait.Eventually(t, "the copy of the record an earlier build wrote", func() bool {
		record, recorded := known.Get(unscoped)
		return recorded && !record.ScopeRecorded()
	})
	for _, id := range []string{unscoped, unheard} {
		putWakeFollower(t, harness, id, issueWild, true)
	}
	rig := startFollowedWakeRig(t, harness, known, privateList(harness, "PRIV"))
	acks := watchHarnessAcks(t)
	run := startEnvelopeDeliveryThrough(t, harness, rig.handler, unscoped, listenerTestEnvelope(privEvent, "nobody-recorded-the-projects"))
	if answer := acks.answer(t, run.consumer, run.seq, 1); !answer.acknowledged() {
		t.Errorf("the handler sent %s, want an acknowledgement: no wait records the projects of a stopped session", answer)
	}
	rig.requireWoken(t, privEvent)
	rig.handEvent(t, infraEvent, unscoped, unheard)
}

func TestAStoppedAgentIsWokenByTheNoticesThatALiveOneGets(t *testing.T) {
	t.Parallel()
	const (
		shared, tokenless, identified = "ses_stopped_shared", "ses_stopped_tokenless", "ses_stopped_identified"
		named, narrow                 = "ses_stopped_named", "ses_stopped_narrow"
		unheard, earlier              = "ses_stopped_unheard", "ses_stopped_earlier"
		withToken, withoutToken       = "ses_stopped_with_token", "ses_stopped_without_token"
		unmarked                      = "ses_stopped_unmarked"
	)
	rig := newPrivateRig(t)
	requireStatus(t, rig.callShared(t, http.MethodPost, "/v1/interests/subscribe", consumerRegistration(shared, "epoch-1", issueWild)), http.StatusOK, "the registration with the shared key")
	requireStatus(t, rig.services(t)["open loopback"](http.MethodPost, "/v1/interests/subscribe", consumerRegistration(tokenless, "epoch-1", issueWild)), http.StatusOK, "the registration with no token")
	requireStatus(t, rig.subscribe(t, rig.personToken(named, "INFRA", "PUB"), named, issueWild), http.StatusOK, "the registration of a token that names PUB")
	requireStatus(t, rig.subscribe(t, rig.personToken(narrow, "INFRA"), narrow, issueWild), http.StatusOK, "the registration of a token that does not name PUB")
	rig.makePrivate(t, "PRIV")
	subject, public := undeliveredFrame(t, "INFRA", "INFRA", "PUB")
	_, private := undeliveredFrame(t, "INFRA", "INFRA", "PRIV")
	registered := map[string]frameAction{shared: framePass, tokenless: framePass, named: framePass, narrow: frameDrop}
	relays := &sessionRelays{sessions: rig.deps.sessions, private: rig.private}
	for id, want := range registered {
		if live := relays.privateWithholds(id, bus.SessionMessage{Subject: subject, Data: public}); live.action != want {
			t.Fatalf("the running %s: action %d (%q) for a notice of an event of a public project, want %d", id, live.action, live.reason, want)
		}
		stopSession(t, rig.mux, id, "")
		testwait.Eventually(t, id+" to be gone with its projects on its record", func() bool {
			_, state := rig.harness.sessions.Lookup(id)
			record, recorded := rig.deps.known.Get(id)
			return state == session.Gone && recorded && record.ScopeRecorded()
		})
	}
	awaitConsumerDeletes(t, rig.deps.consumers, "the wakes")
	registerScoped(t, rig.deps.known, ciphertoken.IdentityPrincipal("operator@example.com"), []string{}, identified)
	if err := rig.deps.sessions.Put(earlier, session.SessionEntry{MachineID: "test-machine", Projects: []string{"INFRA", "PRIV"}}); err != nil {
		t.Fatal(err)
	}
	const principal = "person:ada@example.com"
	projects := session.TokenProjects{Named: []string{"INFRA", "PRIV"}}
	registerScope(t, rig.deps.known, session.NewKnownScope(principal, projects).WithCredential(true), withToken)
	registerScope(t, rig.deps.known, session.NewKnownScope(principal, projects).WithCredential(false), withoutToken)
	registerScope(t, rig.deps.known, session.NewKnownScope(principal, projects), unmarked)
	for _, id := range []string{identified, unheard, earlier, withToken, withoutToken, unmarked} {
		putWakeFollower(t, rig.harness, id, issueWild, true)
	}
	wakes := startFollowedWakeRig(t, rig.harness, rig.deps.known, rig.private)
	wakes.hand(t, subject, private, withToken, unmarked)
	wakes.hand(t, subject, public, shared, tokenless, identified, named, unheard, earlier, withoutToken)
}

func TestTheListenerBesideDispatchLeavesTheFollowedWakesToTheOthers(t *testing.T) {
	t.Parallel()
	for name, list := range map[string]*privateProjects{
		"with no list of private projects": nil, "with a list that names PRIV": listedCopy("PRIV"),
		"with a list that it cannot read": newPrivateProjects(nil, logging.New("test")),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			harness := newListenerDeliveryHarness(t)
			rig := startFollowedWakeRig(t, harness, stoppedMemberAndOutsider(t, harness), list, func(cfg *listenerDeliveryHandlerConfig) {
				cfg.besideDispatch = true
			})
			acks := watchHarnessAcks(t)
			run := startEnvelopeDeliveryThrough(t, harness, rig.handler, wakeOutsider, listenerTestEnvelope(privEvent, "judged-by-another-listener"))
			if answer := acks.answer(t, run.consumer, run.seq, 1); !answer.acknowledged() {
				t.Errorf("the listener beside Dispatch sent %s, want an acknowledgement: another listener judges the wake", answer)
			}
			rig.requireWoken(t, privEvent)
			rig.handEvent(t, infraEvent)
			rig.handEvent(t, followedTeamTopic)
		})
	}
}
