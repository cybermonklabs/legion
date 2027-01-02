package main

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

func (rig *wakeCopiesRig) storeWakesBeside(private *privateProjects) {
	rig.deps.delivery.private = private
	rig.deps.wakes.store = rig.deps.delivery.wakeStore()
}

func requireOwnWakeAlone(t *testing.T, what string, copies map[string][]wakeCopy, own string) wakeCopy {
	t.Helper()
	if len(copies) != 1 || len(copies[own]) != 1 {
		t.Fatalf("%s: the stream holds %v, want one copy, on %s", what, copies, own)
	}
	held := copies[own][0]
	if held.item.Topic != own || held.msgID != bus.ForwardMsgID(held.item.DedupeKey, own) || held.item.EventID != held.item.DedupeKey {
		t.Errorf("%s: the copy %v carries topic %s and event %s; want the topic, the msg id and the event id that the project's copy of a public project has",
			what, held, held.item.Topic, held.item.EventID)
	}
	return held
}

func TestEachWakeOfAPrivateProjectReachesItsOwnDaemonAlone(t *testing.T) {
	t.Parallel()
	rig := newWakeCopiesRig(t)
	rig.storeWakesBeside(privateList(rig.harness, "ACME"))
	client := rig.harness.client
	const ownDaemon, otherDaemon = "daemon-of-acme", "daemon-of-another-project"
	own := wakeSubjectConsumer(t, client, ownDaemon, wakeRowProjectSubject)
	wakeSubjectConsumer(t, client, otherDaemon, bus.LegionWakeTopic)
	producers := wakeProducers()
	raised := make([]wakeRaised, len(producers))
	for i, producer := range producers {
		raised[i] = producer.raise(t, rig, wakeRowProject)
		requireOwnWakeAlone(t, producer.site, storedWakeCopies(t, client, raised[i].kind, raised[i].name), wakeRowProjectSubject)
	}
	read := consumedWakes(t, client, own, ownDaemon, len(producers))
	for i, producer := range producers {
		if !slices.ContainsFunc(read, func(copy wakeCopy) bool { return wakeNamed(copy.report, raised[i].kind, raised[i].name) }) {
			t.Errorf("%s: the private project's daemon read %v, want the wake among them", producer.site, read)
		}
	}
	requireConsumerHoldsNothing(t, client, otherDaemon)

	for _, producer := range producers {
		public := producer.raise(t, rig, "other")
		requireOneWakeOnEachSubject(t, producer.site+", of a public project", storedWakeCopies(t, client, public.kind, public.name), public, wakeRowOtherSubject)
	}
}

func TestAWakeThatNamesAPrivateProjectStaysOffTheSharedSubject(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	const vault = "notifications.legion.vault.wake"
	shared, both := []string{bus.LegionWakeTopic}, []string{bus.LegionWakeTopic, wakeRowProjectSubject}
	listed, unread := privateList(harness, "VAULT"), unreadPrivateList(harness)
	public, noRole := wakeProject{token: wakeRowProject}, wakeProject{cause: wakeCauseNotALegionRole}
	for _, row := range []struct {
		name    string
		store   wakeStore
		project wakeProject
		role    string
		want    []string
		err     error
	}{
		{name: "the session's project is private", store: wakeStore{private: listed}, project: wakeProject{token: "vault"}, want: []string{vault}},
		{name: "a host's listener too", store: wakeStore{sharedOnly: true, private: listed}, project: wakeProject{token: "vault"}, want: []string{vault}},
		{name: "a role of a private project that is no Legion role", store: wakeStore{private: listed}, project: noRole, role: "VAULT.lead", want: []string{vault}},
		{name: "a role of no project", store: wakeStore{private: unread}, project: noRole, role: "lead", want: shared},
		{name: "the session's project is public", store: wakeStore{private: listed}, project: public, want: both},
		{name: "the session's project is unknown", store: wakeStore{private: listed}, project: wakeProject{cause: wakeCauseUnread}, want: shared},
		{name: "listener_ready", store: wakeStore{private: unread}, want: shared},
		{name: "no list read yet", store: wakeStore{private: unread}, project: public, want: []string{wakeRowProjectSubject}, err: errPrivateProjectsUnknown},
		{name: "no list read yet, and a role of a project that is no Legion role", store: wakeStore{private: unread}, project: noRole, role: "VAULT.lead", err: errPrivateProjectsUnknown},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got, err := row.store.subjects(row.project, row.role); !slices.Equal(got, row.want) || !errors.Is(err, row.err) {
				t.Errorf("the wake goes on %v (error %v), want %v (error %v)", got, err, row.want, row.err)
			}
		})
	}
}

func TestAWakeRaisedBeforeTheListIsReadWaitsForItOffTheSharedSubject(t *testing.T) {
	t.Parallel()
	rig := newWakeCopiesRig(t)
	client := rig.harness.client
	for _, row := range []struct {
		name    string
		private []string
		shared  int
	}{
		{"the project is private", []string{"ACME"}, 0},
		{"the project is public", nil, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			private := unreadPrivateList(rig.harness)
			role := rig.role(wakeRowProject)
			report := wakeReport{Kind: wakeKindRole, Role: role, At: private.now().UnixMilli()}
			raise := func() error {
				return wakeStore{private: private}.storeKeyedWake(testwait.Context(t), rig.deps.clock, client, rig.deps.delivery.logger, report,
					sweptRoleWakeID(role, private.now()), roleWakeProject(role))
			}
			if err := raise(); !errors.Is(err, errPrivateProjectsUnknown) {
				t.Fatalf("the wake raised before the list was read ended with %v, want %v, so that it is raised again", err, errPrivateProjectsUnknown)
			}
			requireOwnWakeAlone(t, "before the list is read", storedWakeCopies(t, client, wakeKindRole, role), wakeRowProjectSubject)
			private.recordRead(row.private, "", private.now())
			if err := raise(); err != nil {
				t.Fatalf("the wake raised again once the list was read: %v", err)
			}
			copies := storedWakeCopies(t, client, wakeKindRole, role)
			if len(copies[bus.LegionWakeTopic]) != row.shared || len(copies[wakeRowProjectSubject]) != 1 {
				t.Errorf("once the list is read the stream holds %v, want %d shared copies and the project's one", copies, row.shared)
			}
		})
	}
}

func TestAWakeNamesATopicOnlyOfAPublicProjectOrItsOwnWhileAProjectIsPrivate(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	const (
		ofAcme  = "notifications.dispatch.issue.ACME.ACME-1.issue.updated"
		ofInfra = "notifications.dispatch.issue.INFRA.INFRA-1.issue.updated"
		ofVault = "notifications.dispatch.issue.VAULT.VAULT-1.issue.updated"
		github  = "notifications.github.acme.vault-secrets.pr.1"
		team    = "notifications.team.planning"
	)
	every := []string{ofAcme, ofInfra, ofVault, github, team}
	for _, row := range []struct {
		name    string
		private *privateProjects
		project string
		shown   []string
	}{
		{"a wake of a public project", privateList(harness, "VAULT"), "acme", []string{ofAcme, ofInfra}},
		{"a wake of the private project", privateList(harness, "VAULT"), "vault", []string{ofAcme, ofInfra, ofVault}},
		{"a wake of no known project", privateList(harness, "VAULT"), "", []string{ofAcme, ofInfra}},
		{"no list read yet", unreadPrivateList(harness), "acme", []string{ofAcme}},
		{"no list read yet, and no known project", unreadPrivateList(harness), "", nil},
		{"no project is private", privateList(harness), "", every},
		{"a listener that reads no list", nil, "acme", every},
	} {
		t.Run(row.name, func(t *testing.T) {
			var shown []string
			for _, topic := range every {
				if got := (wakeStore{private: row.private}).shownTopic(wakeProject{token: row.project}, topic); got == topic {
					shown = append(shown, topic)
				} else if got != "" {
					t.Errorf("the wake names the topic %q of a message on %s, want it or none", got, topic)
				}
			}
			if !slices.Equal(shown, row.shown) {
				t.Errorf("the wake names the topics %v, want %v", shown, row.shown)
			}
		})
	}
}

func TestNoStoredWakeNamesAPrivateProjectToAnotherProjectsDaemon(t *testing.T) {
	t.Parallel()
	rig := newWakeCopiesRig(t)
	rig.storeWakesBeside(privateList(rig.harness, "VAULT"))
	client := rig.harness.client
	for _, producer := range wakeProducers() {
		producer.raise(t, rig, "vault")
	}
	const ofAcme, ofNone = "ses_wake_bytes_acme", "ses_wake_bytes_none"
	projects := map[string]wakeProject{ofAcme: {token: wakeRowProject}, ofNone: {cause: wakeCauseNoEntry}}
	rig.agentOf(t, ofAcme, wakeRowProject)
	rig.deps.delivery.known = rig.known
	registerScoped(t, rig.known, "person:ada@example.com", []string{"VAULT"}, ofAcme, ofNone)
	for session := range projects {
		putWakeFollower(t, rig.harness, session, "notifications.>", true)
	}
	followed := []string{"notifications.dispatch.issue.VAULT.VAULT-1.issue.updated", "notifications.github.acme.vault-secrets.pr.1"}
	for _, topic := range followed {
		handFollowedMessage(t, client, durableTestHandler(t, rig.cfg()), rig.store(t, listenerTestEnvelope(topic, "wake-bytes-"+topic)))
	}
	senders := []string{"legion-task-waiting/VAULT-1/7", "0a1b:role:VAULT.lead:0"}
	for session, project := range projects {
		for _, sender := range senders {
			key := bus.MsgIDKey(contracts.Envelope{DedupeKey: sender})
			if err := rig.cfg().wakeStore().storeAgentWake(rig.deps.clock, client, rig.deps.delivery.logger, session, key, project); err != nil {
				t.Fatalf("store the wake of %s for the key %s: %v", session, sender, err)
			}
			rig.deps.wakes.report(rig.deps.delivery.logger, wakeReport{Kind: wakeKindAgent, Session: session}, agentWakeID(session, key)+"/reported",
				func(context.Context, clock.Clock) wakeProject { return project }, nil)
		}
	}
	awaitNoWakeInFlight(t, rig.deps.wakes)
	counts := map[string]map[string]int{ofAcme: {}, ofNone: {}}
	for _, copy := range storedWakeReports(t, client) {
		if copy.subject == contracts.LegionWakeSubject("vault") {
			continue
		}
		if stored := strings.ToLower(copy.msgID + " " + string(copy.data)); strings.Contains(stored, "vault") {
			t.Errorf("%s holds a wake that names the private project: msg id %s, %s", copy.subject, copy.msgID, copy.data)
		}
		if held := counts[copy.report.Session]; held != nil {
			held[copy.subject]++
		}
	}
	each := len(followed) + 2*len(senders)
	if want := (map[string]int{bus.LegionWakeTopic: each, wakeRowProjectSubject: each}); !maps.Equal(counts[ofAcme], want) {
		t.Errorf("the public project's session has the wakes %v by subject, want %v", counts[ofAcme], want)
	}
	if want := (map[string]int{bus.LegionWakeTopic: each}); !maps.Equal(counts[ofNone], want) {
		t.Errorf("the session of no known project has the wakes %v by subject, want %v", counts[ofNone], want)
	}
}
