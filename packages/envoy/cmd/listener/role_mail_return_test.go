//go:build testhooks

package main

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

const mailHidden = "copy-a"

func (r *holderRig) sees(t *testing.T, projects ...string) {
	t.Helper()
	r.storeProjects(t, mailHolder, projects...)
	testwait.Eventually(t, "the listener to ask in the session's new rights", func() bool {
		by, ours := roleMailHost{cfg: r.relays.cfg}.Caller(mailHolder)
		return ours && slices.Equal(by.Scope.Projects, projects)
	})
}

func (r *holderRig) readsTheMailbox(t *testing.T) {
	t.Helper()
	for range 2 {
		before := len(r.service.Asked())
		r.mail.reader.Push(r.word(7))
		testwait.Eventually(t, "the listener to read the role's mailbox", func() bool { return len(r.service.Asked()) > before })
	}
}

func (r *holderRig) restarts(t *testing.T) {
	t.Helper()
	r.mail.reader.Stop()
	r.relays.stop(testwait.Context(t))
	r.relayRig = startUnownedRelayRig(t, r.sessionConsumerRig, r.url, nil)
	r.mail = r.reads(t, r.relays)
}

func (r *holderRig) storedAt(t *testing.T, copyID string) []uint64 {
	t.Helper()
	info, err := r.harness.client.JS().StreamInfo(bus.Stream)
	require.NoError(t, err)
	var at []uint64
	for seq := info.State.FirstSeq; seq <= info.State.LastSeq; seq++ {
		stored, err := r.harness.client.JS().GetMsg(bus.Stream, seq)
		if err == nil && stored.Header.Get(bus.RoleCopyHeader) == copyID {
			at = append(at, seq)
		}
	}
	return at
}

func (r *holderRig) clientWithAnOlderMessage(t *testing.T, older string) (*sessionStandIn, chan relayedFrame) {
	t.Helper()
	held := make(chan relayedFrame, 16)
	return r.attach(t, func(frame relayedFrame) []string {
		if frame.item.EventID != older {
			return answerDone(frame)
		}
		held <- frame
		return []string{bus.RelayReplyReceived}
	}), held
}

func (r *holderRig) roleMessagesThroughMarker(t *testing.T, standIn *sessionStandIn, older string) []string {
	t.Helper()
	marker, _ := r.storeEvent(t, contracts.LegacyAgentSubject(mailHolder))
	events := []string{}
	for {
		switch event := standIn.receive(t, 1)[0].item.EventID; event {
		case marker.EventID:
			return events
		case older:
		default:
			events = append(events, event)
		}
	}
}

func TestASessionThatGetsAProjectBackGetsTheRoleMessageThatWaited(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name           string
		restart, twice bool
		unfinished     int
		stored         int
	}{
		{name: "the listener runs on", stored: 2},
		{name: "the listener restarts before the project comes back", restart: true, stored: 2},
		{name: "the project goes again before the message is given out", twice: true, stored: 3},
		{name: "the same after a restart", restart: true, twice: true, stored: 3},
		{name: "the client has not finished an older message", unfinished: 1, stored: 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newIdleHolderRig(t)
			rig.service.Does(func() { rig.service.Hidden = mailHidden })
			rig.sees(t, "ACME", "OTHER")
			older := ""
			if row.unfinished > 0 {
				item, _ := rig.storeEvent(t, contracts.LegacyAgentSubject(mailHolder))
				older = item.EventID
			}
			item := rig.keeps(t, 1, "a", "")
			rig.readsTheMailbox(t)
			require.Len(t, rig.storedAt(t, mailHidden), 1)

			rig.sees(t, "ACME")
			standIn, held := rig.clientWithAnOlderMessage(t, older)
			rig.relays.setOwned(endlessTerm())
			require.Empty(t, rig.roleMessagesThroughMarker(t, standIn, older), "the session reads a message of a project that it lost")
			awaitAckState(t, rig.consumers, mailHolder, row.unfinished, 0)
			if row.restart {
				rig.restarts(t)
				rig.relays.setOwned(endlessTerm())
			}
			if row.twice {
				rig.sees(t, "ACME", "OTHER")
				rig.service.Does(func() { rig.service.During = func() { rig.storeProjects(t, mailHolder, "ACME") } })
				rig.readsTheMailbox(t)
				require.Empty(t, rig.roleMessagesThroughMarker(t, standIn, older), "the session reads a message of a project that it lost again")
				awaitAckState(t, rig.consumers, mailHolder, row.unfinished, 0)
			}
			require.Empty(t, rig.service.Receipts())

			rig.sees(t, "ACME", "OTHER")
			rig.readsTheMailbox(t)
			if row.unfinished > 0 {
				standIn.reply(testwait.Receive(t, "the older message", held), bus.RelayReplyDone)
				awaitAckState(t, rig.consumers, mailHolder, 0, 1)
				rig.readsTheMailbox(t)
			}
			require.Equal(t, []string{item.EventID}, rig.roleMessagesThroughMarker(t, standIn, older))
			rig.awaitReceipts(t, mailHidden)
			rig.readsTheMailbox(t)
			require.Empty(t, rig.roleMessagesThroughMarker(t, standIn, older), "the session gets the message twice")
			require.Len(t, rig.storedAt(t, mailHidden), row.stored)
			require.Equal(t, []string{mailHidden}, slices.Compact(rig.service.Receipts()))
		})
	}
}

func TestAListenerThatRestartsStoresNoRoleMessageThatStillWaitsInTheLog(t *testing.T) {
	t.Parallel()
	rig := newHolderRig(t)
	item := rig.keeps(t, 1, "a", "")
	standIn := rig.attach(t, func(frame relayedFrame) []string {
		if frame.item.EventID == item.EventID {
			return []string{bus.RelayReplyReceived}
		}
		return answerDone(frame)
	})
	rig.noneThroughMarker(t, standIn, mailHolder)
	rig.readsTheMailbox(t)
	first := standIn.receive(t, 1)[0]
	require.Equal(t, item.EventID, first.item.EventID)
	require.Equal(t, []uint64{first.seq}, rig.storedAt(t, mailHidden))
	awaitAckState(t, rig.consumers, mailHolder, 1, first.seq-1)

	rig.restarts(t)
	rig.readsTheMailbox(t)
	require.Equal(t, []uint64{first.seq}, rig.storedAt(t, mailHidden), "the log holds the message twice, though the session still gets the first one")
	rig.relays.setOwned(endlessTerm())
	again := standIn.receive(t, 1)[0]
	require.Equal(t, first.seq, again.seq)
	standIn.reply(again, bus.RelayReplyDone)
	rig.awaitReceipts(t, mailHidden)
}
