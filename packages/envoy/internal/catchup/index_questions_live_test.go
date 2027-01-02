//go:build natslive

package catchup_test

import (
	"bytes"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

type tally struct {
	reads   map[string]int
	indexes map[string]int
}

func (h *mailHub) countsUntil(wire <-chan *natsgo.Msg, what string, is func(*natsgo.Msg) bool) tally {
	h.t.Helper()
	asked := tally{map[string]int{}, map[string]int{}}
	for {
		msg := testwait.Receive(h.t, what, wire)
		if stream, reads := strings.CutPrefix(msg.Subject, valueRead); reads {
			asked.reads[stream]++
		}
		if stream, infos := strings.CutPrefix(msg.Subject, streamRead); infos && bytes.Contains(msg.Data, []byte("subjects_filter")) {
			asked.indexes[stream]++
		}
		if is(msg) {
			return asked
		}
	}
}

func (s *mailSession) marks(wire <-chan *natsgo.Msg, instance string) tally {
	t := s.h.t
	t.Helper()
	presence, id := presenceOf(sessionID(s.id), instance), newRequestID()
	body, err := native.EncodeHeartbeatRequest(native.HeartbeatRequest{RequestID: id, Presence: &presence})
	require.NoError(t, err)
	require.Equal(t, native.HeartbeatPresenceStands, s.beatsWith(id, body).Presence)
	return s.h.countsUntil(wire, "the presence of "+instance, func(msg *natsgo.Msg) bool {
		return strings.HasPrefix(msg.Subject, "$KV.") && bytes.Contains(msg.Data, []byte(instance))
	})
}

func TestACallAsksTheIndexAgainOnlyForTheSecondLook(t *testing.T) {
	const comes, idles = "ses_a", "ses_b"
	h := startMailHub(t, comes, idles)
	h.run(runsAs{})
	s, idle := h.session(comes), h.session(idles)
	wire := h.watchStorage(t)
	const transfers = "KV_" + native.TransfersBucket

	asked := map[string]map[string]int{}
	first := startOn(nil)
	first.Replaces = []string{}
	whole := wholeAfter(s.ask(native.SessionListStatusNoList, first), nil, ownTopic)
	whole.NewSession, whole.Replaces = true, []string{}
	list := s.ask(native.SessionListStatusStored, whole).List
	asked["a new session"] = s.marks(wire, "after-a-new-session").indexes

	idle.beats(native.HeartbeatMailRequest{})
	asked["a heartbeat without a list"] = idle.marks(wire, "after-a-heartbeat").indexes

	again := startOn(&list.SessionListBase)
	again.Replaces = []string{}
	require.Nil(t, s.call(again).Refusal)
	asked["a return"] = s.marks(wire, "after-a-return").indexes

	require.Equal(t, map[string]map[string]int{
		"a new session":              {recordsStream: 4, transfers: 2, fanoutStream: 2, bus.Stream: 1},
		"a heartbeat without a list": {recordsStream: 2, fanoutStream: 1},
		"a return":                   {recordsStream: 1, transfers: 1, fanoutStream: 1},
	}, asked)
}

func TestATryBehindItsGroupReadsItsCopyAlone(t *testing.T) {
	const session = "ses_a"
	h := startMailHub(t, session)
	before := h.run(runsAs{})
	again := startOn(&h.session(session).signIn(ownTopic).SessionListBase)
	require.NoError(t, before.service.LeaveQueues())
	network := testnats.StartProxy(t, h.store.URLs()[0])
	r := h.run(runsAs{url: network.URL()})
	held := network.Withhold(valueRead+bus.Stream, `"seq":1000`)
	defer held.Release()
	s, wire := h.session(session), h.watchStorage(t)
	for range 2 {
		answer := s.send(again, fullScope)
		asked := h.countsUntil(wire, "the read of the copy", func(msg *natsgo.Msg) bool { return msg.Subject == valueRead+recordsStream })
		testwait.Until(t, "the sign-in to give its place back", func() (int, bool) {
			signIns, _ := r.service.ListPlaces()
			return signIns, signIns == 0
		})
		testwait.Receive(t, "the read of its group to be held", held.Held())
		r.clock.Advance(signInWait)
		require.NotNil(t, answer().Refusal)
		later := s.marks(wire, "after-"+newRequestID())
		require.Empty(t, asked.indexes)
		require.Empty(t, later.indexes)
		require.Zero(t, later.reads[recordsStream])
	}
}
