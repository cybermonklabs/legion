//go:build natslive

package catchup_test

import (
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/kvpublish"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/visible"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
)

func startHubWithDaemons(t *testing.T, twoSets bool) *mailHub {
	t.Helper()
	var daemons []string
	for token, project := range map[string]string{"acme": "ACME", "peer": "PEER"} {
		grant, err := natsgrant.WithinProjects(natsgrant.Daemon(), []string{project}, "system:serviceaccount:example:daemon-"+token)
		require.NoError(t, err)
		daemons = append(daemons, userEntry("daemon-"+token, "daemon", grant))
	}
	users := mailUsers(natsgrant.CatchupStore(), daemons, everyone)
	log := startHubFor(t, users)
	if !twoSets {
		return mailHubOn(t, log)
	}
	mail := testnats.StartClusterConfig(t, 3, users)
	return mailHubOver(t, log, hubWithoutPresences(t, mail, testnats.Connect(t, mail.URL())))
}

func (h *mailHub) daemon(token string) *legionDaemon {
	h.t.Helper()
	conn := connectAs(h.t, h.log.url, natsgo.UserInfo("daemon-"+token, "daemon"))
	d := daemonOn(h.t, conn, token)
	h.log.store.AwaitInterest(h.t, d.replies+".x")
	for _, verb := range []string{native.DaemonSessionReadVerb, native.DaemonSessionStopVerb} {
		subject, err := native.DaemonSessionSubject(verb, token)
		require.NoError(h.t, err)
		h.log.store.AwaitInterest(h.t, subject)
	}
	return d
}

func (h *mailHub) signsInFor(l *login, session string, projects ...string) *mailSession {
	h.t.Helper()
	scope := fullScope
	scope.Projects = projects
	s := l.of(session).with(scope)
	s.signIn(ownTopic)
	return s
}

func TestADaemonReadsAndStopsASessionWhereTheLogStands(t *testing.T) {
	t.Parallel()
	for name, twoSets := range map[string]bool{"one set of servers": false, "two sets of servers": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			const session = "ses_works"
			h := startHubWithDaemons(t, twoSets)
			r := h.run(runsAs{old: h.box})
			h.signsInFor(h.login(everyone), session, "ACME")
			acme := h.daemon("acme")
			if twoSets {
				subject, err := native.DaemonSessionSubject(native.DaemonSessionReadVerb, "acme")
				require.NoError(t, err)
				require.Len(t, h.store.WithoutInterest(subject), len(h.store.Servers), "the service hears the daemon where the mail stands")
				require.Len(t, h.log.store.WithoutInterest(heartbeatSubject(t, session)), len(h.log.store.Servers), "the service hears a session where the log stands")
			}

			found := acme.finds(session)
			require.Len(t, found, 1)
			entry := found["instance-"+session]
			require.NotZero(t, entry.Revision)
			require.False(t, entry.Gone)
			require.Equal(t, native.DaemonStopRegisteredAfter, acme.stops(session, entry, entry.StoredAt.Add(-time.Second)).Reason)
			require.Equal(t, []string{"instance-" + session}, h.log.instances(t, session))

			require.False(t, acme.reads(session).Result.AbsenceKnown, "the service knows of an absence before its own record stands")
			now := r.clock.Now()
			h.log.putRecord(t, native.ReadServiceRecord{Since: now.Add(-time.Hour), Previous: now.Add(-time.Second)})
			require.True(t, acme.reads(session).Result.AbsenceKnown)
			r.clock.Advance(time.Hour)
			entry.Gone = true
			h.comesInSteps(time.Minute, "the silent process to count as gone", r, func() bool { return acme.finds(session)[entry.ClientInstanceID].Gone })
			require.False(t, acme.reads(session).Result.AbsenceKnown, "the service knows of an absence by a record that is an hour old")
			require.Equal(t, entry, acme.finds(session)[entry.ClientInstanceID])

			require.Equal(t, native.DaemonSessionStop{Status: native.DaemonStopStopped}, acme.stops(session, entry, entry.StoredAt.Add(time.Millisecond)))
			require.Empty(t, h.log.instances(t, session))
			require.Empty(t, acme.finds(session))
			require.NoError(t, r.stop(t))
		})
	}
}

func TestADaemonHearsOfNoSessionThatItMayNotSee(t *testing.T) {
	t.Parallel()
	h := startHubWithDaemons(t, false)
	h.private("ACME", "PEER")
	r := h.run(runsAs{old: h.box})
	r.knowsList(t, visible.ListWhole, "ACME", "PEER")
	l := h.login(everyone)
	const private, shared, open, moved = "ses_private", "ses_shared", "ses_open", "ses_moved"
	const ended, replaced, broken = "ses_ended", "ses_replaced", "ses_broken"
	h.signsInFor(l, private, "PEER")
	h.signsInFor(l, shared, "ALPHA", "PEER")
	h.signsInFor(l, open)
	h.signsInFor(l, moved, "ACME")
	left := h.lastEntry(moved).List
	left.Topics, left.Ended, left.LeftBy, left.ListID = []string{}, "move", new(uint64(7)), newRequestID()
	h.plants(moved, left)
	require.Equal(t, listentry.MoveEnd, h.lastEntry(moved).Kind())
	for _, session := range []string{ended, replaced, broken} {
		h.signsInFor(l, session, "ACME")
	}
	over := h.lastEntry(ended).List
	over.Topics, over.Ended, over.ListID = []string{}, "session", newRequestID()
	h.plants(ended, over)
	require.Equal(t, listentry.OwnEnd, h.lastEntry(ended).Kind())
	handed := h.lastEntry(replaced).List
	handed.ListID, handed.Handover = newRequestID(), &listentry.HandoverTo{To: open, Since: 1, OfList: 1, OfWrite: newRequestID()}
	h.plants(replaced, handed)
	require.Equal(t, listentry.Handover, h.lastEntry(replaced).Kind())
	_, err := h.log.stored.PublishMsg(&natsgo.Msg{Subject: native.SessionListPrefix + broken, Data: []byte("no list")})
	require.NoError(t, err)

	acme, peer := h.daemon("acme"), h.daemon("peer")
	entry := peer.finds(private)["instance-"+private]
	require.NotZero(t, entry.Revision, "its own daemon finds the session")
	endedAt := entry.StoredAt.Add(time.Millisecond)
	for _, session := range []string{private, moved, "ses_unknown"} {
		require.Equal(t, &native.DaemonSessionState{Status: native.DaemonSessionNotHere}, acme.reads(session).Result, session)
		require.Equal(t, native.DaemonSessionStop{Status: native.DaemonSessionNotHere}, acme.stops(session, entry, endedAt), session)
	}
	require.Equal(t, []string{"instance-" + private}, h.log.instances(t, private), "the daemon of another project stopped a private session")
	for _, session := range []string{shared, open, ended, replaced} {
		require.Len(t, acme.finds(session), 1, session)
	}
	old := acme.finds(replaced)["instance-"+replaced]
	require.Equal(t, native.DaemonSessionStop{Status: native.DaemonStopStopped}, acme.stops(replaced, old, old.StoredAt.Add(time.Millisecond)))
	require.Empty(t, h.log.instances(t, replaced), "the process of a replaced session outlived its stop")
	require.Equal(t, native.SessionCallRefusalUnavailable, acme.reads(broken).Refusal.Code)
	require.Equal(t, native.SessionCallRefusalUnavailable, acme.asksToStop(broken, entry, endedAt).Refusal.Code)

	synced := testnats.LastSequence(t, h.log.admin, bus.PrivateProjectsBucket, bus.PrivateProjectsSyncedKey)
	require.NoError(t, kvpublish.Delete(testnats.Context(t), h.log.admin, privateKeys+bus.PrivateProjectsSyncedKey, synced))
	r.knowsList(t, visible.ListPartial)
	for _, session := range []string{private, shared} {
		require.Equal(t, native.SessionCallRefusalUnavailable, acme.reads(session).Refusal.Code, session)
		require.Equal(t, native.SessionCallRefusalUnavailable, acme.asksToStop(session, entry, endedAt).Refusal.Code, session)
	}
	require.Equal(t, []string{"instance-" + private}, h.log.instances(t, private), "a stop went by a list that cannot be read")
	require.Equal(t, entry, peer.finds(private)[entry.ClientInstanceID], "a daemon needs no list for a session of its own project")
}
