package main

import (
	"net/http"
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/presence"
)

func (rig *sessionConsumerRig) putPresence(t *testing.T, sessionID string, mail *native.PresenceMail) {
	t.Helper()
	record := native.Presence{SessionID: sessionID, ClientInstanceID: "process-1", Mail: mail}
	if _, err := presence.Write(testwait.Context(t), rig.harness.client.Conn, sessionID, record); err != nil {
		t.Fatalf("write the presence of %s: %v", sessionID, err)
	}
}

func (rig *sessionConsumerRig) lookIsDue(sessionID string) {
	looks := &rig.deps.consumers.newPath
	looks.mu.Lock()
	defer looks.mu.Unlock()
	if look, looked := looks.last[sessionID]; looked {
		look.at = look.at.Add(-newPathLookEvery)
		looks.last[sessionID] = look
	}
}

func TestASessionThatBeganOnTheNewPathIsNotServedForARequestWithoutAPath(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerRig(t)
	records := followMoves(t, rig)
	rig.readsListEntries(t)
	stands := func(t *testing.T, sessionID string) { rig.putListEntry(t, sessionID, "INFRA", nil) }
	ended := func(t *testing.T, sessionID string) {
		came, left := uint64(1), uint64(2)
		rig.putListEntry(t, sessionID, "INFRA", func(list *listentry.List) { list.Ended, list.CameBy, list.LeftBy = "move", &came, &left })
	}
	for _, c := range []struct {
		session string
		there   func(t *testing.T, sessionID string)
		record  func(*native.Transfer)
		refused string
	}{
		{"ses_there_list", stands, nil, "path_elsewhere"},
		{"ses_there_list_no_change", stands, func(r *native.Transfer) {
			moveEnded(native.SideLegacy, true)(r)
			r.Change = nil
		}, "path_elsewhere"},
		{"ses_there_mail_alone", func(t *testing.T, sessionID string) {
			rig.putPresence(t, sessionID, &native.PresenceMail{})
		}, nil, "path_elsewhere"},
		{"ses_there_unreadable", func(t *testing.T, sessionID string) {
			rig.putRawListEntry(t, sessionID, natsgo.Header{}, []byte("{"))
		}, nil, "path_unknown"},
		{"ses_there_came_back", stands, moveEnded(native.SideLegacy, true), ""},
		{"ses_there_list_ended", func(t *testing.T, sessionID string) {
			ended(t, sessionID)
			rig.putPresence(t, sessionID, &native.PresenceMail{})
		}, nil, ""},
		{"ses_there_no_mail", func(t *testing.T, sessionID string) { rig.putPresence(t, sessionID, nil) }, nil, ""},
		{"ses_there_nothing", func(*testing.T, string) {}, nil, ""},
	} {
		t.Run(c.session, func(t *testing.T) {
			c.there(t, c.session)
			if c.record != nil {
				records.put(t, c.session, c.record)
			}
			if c.refused == "" {
				rig.subscribe(t, consumerRegistration(c.session, "epoch-1"))
				rig.requireConsumer(t, c.session)
				return
			}
			for range 2 {
				rig.refusedSubscribe(t, consumerRegistration(c.session, "epoch-1")).requireRefused(t, http.StatusServiceUnavailable, c.refused)
			}
			rig.requireNoConsumer(t, c.session)
			rig.requireNothingWritten(t, c.session)
		})
	}
}

func TestASessionThatSignsInOnTheNewPathAfterItRegisteredIsServedThereAlone(t *testing.T) {
	t.Parallel()
	const session, unread = "ses_signs_in_later", "ses_signs_in_unread"
	rig := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
	followMoves(t, rig.sessionConsumerRig).look(t)
	rig.readsListEntries(t)
	rig.serve(openKnownSessionsOn(t, rig.harness.client.Conn, time.Now))
	rig.relays.setOwned(endlessTerm())
	standIn := startSessionStandIn(t, rig.url, session, answerDone)
	for _, sessionID := range []string{session, unread} {
		rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	}
	served, _ := rig.storeEvent(t, contracts.LegacyAgentSubject(session))
	standIn.noneBefore(t, served)
	created := rig.created(t, unread)

	rig.putListEntry(t, session, "INFRA", nil)
	rig.putRawListEntry(t, unread, natsgo.Header{}, []byte("{"))
	for _, sessionID := range []string{session, unread} {
		rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
		rig.lookIsDue(sessionID)
	}

	rig.refusedSubscribe(t, consumerRegistration(session, "epoch-1")).requireRefused(t, http.StatusServiceUnavailable, "path_elsewhere")
	stopped, _ := relayHandOverLines(relayCancelPathElsewhere)
	waitFor(t, "the relay of the session on the new path to stop", func() bool {
		return len(linesIn(rig.harness.logs.String(), stopped, map[string]any{"session_id": session, "reason": relayCancelPathElsewhere.String()})) > 0
	})
	waitFor(t, "the mark that stops the other listeners", func() bool { return rig.entry(t, session).ServedElsewhere() })
	rig.storeEvent(t, contracts.LegacyAgentSubject(session))
	rig.refusedSubscribe(t, consumerRegistration(session, "epoch-1")).requireRefused(t, http.StatusServiceUnavailable, "path_elsewhere")
	if waiting := len(standIn.frames); waiting != 0 {
		t.Fatalf("%d frames reached a session that the new path serves, want none", waiting)
	}

	looks := func() int {
		return len(linesIn(rig.harness.logs.String(), "the listener could not read whether the new path serves a session that names no path",
			map[string]any{"session_id": unread}))
	}
	waitFor(t, "a heartbeat that leaves its look out after one that had no answer", func() bool {
		before := looks()
		rig.subscribe(t, consumerRegistration(unread, "epoch-1"))
		return before > 0 && looks() == before
	})
	filters := rig.filters(t, unread)
	rig.refusedSubscribe(t, consumerRegistration(unread, "epoch-1", otherTopic)).requireRefused(t, http.StatusServiceUnavailable, "path_unknown")
	rig.requireSameConsumer(t, unread, created)
	if now := rig.filters(t, unread); !slices.Equal(now, filters) {
		t.Errorf("the consumer of a session whose list cannot be read filters %v after a refused registration, want %v", now, filters)
	}
}
