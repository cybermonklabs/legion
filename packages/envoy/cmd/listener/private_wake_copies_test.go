package main

import (
	"bytes"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testwait"
)

func (rig *wakeCopiesRig) storeWakesBeside(private *privateProjects) {
	store := wakeStore{private: private}
	rig.deps.wakes.store = store
	rig.deps.delivery.wakeStore = store
}

func requireOwnWakeAlone(t *testing.T, what string, copies map[string][]wakeCopy, own string) wakeCopy {
	t.Helper()
	if len(copies) != 1 || len(copies[own]) != 1 {
		t.Fatalf("%s: the stream holds %v, want one copy, on %s", what, copies, own)
	}
	held := copies[own][0]
	if held.item.Topic != own || held.msgID != bus.ForwardMsgID(held.item.DedupeKey, own) || held.item.EventID != id.Keyed(held.item.DedupeKey) {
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
	const vault, vaultIssue = "notifications.legion.vault.wake", "notifications.dispatch.issue.VAULT.VAULT-1.issue.updated"
	shared, both := []string{bus.LegionWakeTopic}, []string{bus.LegionWakeTopic, wakeRowProjectSubject}
	listed, unread := privateList(harness, "VAULT"), unreadPrivateList(harness)
	public, noRole := wakeProject{token: wakeRowProject}, wakeProject{cause: wakeCauseNotALegionRole}
	for _, row := range []struct {
		name    string
		store   wakeStore
		project wakeProject
		report  wakeReport
		want    []string
		err     error
	}{
		{name: "the session's project is private", store: wakeStore{private: listed}, project: wakeProject{token: "vault"}, want: []string{vault}},
		{name: "a host's listener too", store: wakeStore{sharedOnly: true, private: listed}, project: wakeProject{token: "vault"}, want: []string{vault}},
		{
			name: "a session of a public project follows an issue of a private one", store: wakeStore{private: listed}, project: public,
			report: wakeReport{Topic: vaultIssue}, want: []string{wakeRowProjectSubject},
		},
		{name: "a role of a private project that is no Legion role", store: wakeStore{private: listed}, project: noRole, report: wakeReport{Role: "VAULT.lead"}, want: []string{vault}},
		{name: "a role of no project", store: wakeStore{private: unread}, project: noRole, report: wakeReport{Role: "lead"}, want: shared},
		{name: "the session's project is public", store: wakeStore{private: listed}, project: public, want: both},
		{name: "the session's project is unknown", store: wakeStore{private: listed}, project: wakeProject{cause: wakeCauseUnread}, want: shared},
		{name: "listener_ready", store: wakeStore{private: unread}, want: shared},
		{name: "no list read yet", store: wakeStore{private: unread}, project: public, want: []string{wakeRowProjectSubject}, err: errPrivateProjectsUnknown},
		{name: "no list read yet, and a role of a project that is no Legion role", store: wakeStore{private: unread}, project: noRole, report: wakeReport{Role: "VAULT.lead"}, err: errPrivateProjectsUnknown},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got, err := row.store.subjects(row.project, row.report); !slices.Equal(got, row.want) || !errors.Is(err, row.err) {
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
			report := wakeReport{Kind: wakeKindRole, Role: role}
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

func TestAWakeOfASessionOfNoKnownProjectNamesNoTopicWhileAProjectMayBePrivate(t *testing.T) {
	t.Parallel()
	rig := newWakeCopiesRig(t)
	client := rig.harness.client
	const topic = "notifications.dispatch.issue.VAULT.VAULT-1.issue.updated"
	for _, row := range []struct {
		name    string
		private *privateProjects
		hidden  bool
	}{
		{"a project is private", privateList(rig.harness, "VAULT"), true},
		{"no list read yet", unreadPrivateList(rig.harness), true},
		{"no project is private", privateList(rig.harness), false},
	} {
		t.Run(row.name, func(t *testing.T) {
			follower := "ses_wake_hidden_topic_" + id.New()
			key := followedWakeID(follower, topic, 0, time.Now())
			if err := (wakeStore{private: row.private}).storeKeyedWake(testwait.Context(t), rig.deps.clock, client, rig.deps.delivery.logger,
				wakeReport{Kind: wakeKindFollowed, Session: follower, Topic: topic, At: contracts.NowMillis()}, key, wakeProject{cause: wakeCauseNoEntry}); err != nil {
				t.Fatalf("store the followed-topic wake: %v", err)
			}
			shared := requireSharedWakeAlone(t, "the wake of "+follower, storedWakeCopies(t, client, wakeKindFollowed, follower))
			if named := bytes.Contains(shared.data, []byte("VAULT")) || strings.Contains(shared.msgID, "VAULT"); named == row.hidden {
				t.Errorf("the shared copy, msg id %s, names the topic: %t, want %t; it is %s", shared.msgID, named, !row.hidden, shared.data)
			}
			if shared.item.EventID != id.Keyed(key) {
				t.Errorf("the shared copy has event id %s, want %s, which every listener makes of the wake", shared.item.EventID, id.Keyed(key))
			}
		})
	}
}
