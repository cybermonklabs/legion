//go:build natslive

package catchup_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func TestASignInThatWaitsForItsGroupHoldsUpNoOther(t *testing.T) {
	const waits, comes, changes, ends = "ses_a", "ses_b", "ses_c", "ses_d"
	h := startMailHub(t, waits, comes, changes, ends)
	before := h.run(runsAs{})
	lists := map[string]*native.SessionList{}
	for _, session := range []string{waits, changes, ends} {
		lists[session] = h.session(session).signIn(ownTopic)
	}
	require.NoError(t, before.service.LeaveQueues())
	network := testnats.StartProxy(t, h.store.URLs()[0])
	r := h.run(runsAs{url: network.URL(), prepare: func(s *catchup.Service) {
		s.LimitSignIns(catchup.ListRoom{AtOnce: 1, Calls: 8, Bytes: 1 << 20})
	}})
	held := network.Withhold(valueRead+bus.Stream, `"seq":1000`)
	waiting := h.session(waits)
	again := startOn(&lists[waits].SessionListBase)
	answer := waiting.send(again, fullScope)
	testwait.Receive(t, "the replica to read the group of the first sign-in", held.Held())
	testwait.Until(t, "the sign-in to give its place back", func() (int, bool) {
		signIns, _ := r.service.ListPlaces()
		return signIns, signIns == 0
	})
	h.session(comes).signIn(ownTopic)
	h.session(changes).ask(native.SessionListStatusStored, follows(&lists[changes].SessionListBase, otherTopic))
	h.session(ends).ask(native.SessionListStatusEnded, native.SessionListRequest{End: lists[ends].ListID})
	held.Release()
	if answer().Refusal != nil {
		waiting.rests(again, r)
	}
	require.Equal(t, []string{ownTopic}, h.lastEntry(waits).List.Topics)
}

func TestTwoTriesOfAnEndUnderTwoContextsWriteOneEntry(t *testing.T) {
	const session = "ses_a"
	h := startMailHub(t, session)
	network := testnats.StartProxy(t, h.store.URLs()[0])
	r := h.run(runsAs{url: network.URL()})
	program := h.session(session)
	end := native.SessionListRequest{End: program.signIn(ownTopic).ListID}
	wider := fullScope
	wider.Projects = []string{"ALPHA", "BETA"}
	held := network.Withhold(native.SessionListPrefix+session, "")
	first := program.send(end, fullScope)
	testwait.Receive(t, "the first try to send its entry", held.Held())
	joins := program.with(wider)
	id, second := joins.sends(end, wider)
	testwait.UntilBeforeAnswer(t, "the second try to reach the replica beside the first", "the second try", second, func() (int, bool) {
		calls, _ := r.service.ListsHeld()
		return calls, calls == 2
	})
	held.Release()
	for _, got := range []listed{first(), joins.reads(id, testwait.Receive(t, "the answer to the second try", second))} {
		require.Nil(t, got.Refusal, "%+v", got.Refusal)
		require.Equal(t, native.SessionListStatusEnded, got.Result.Status)
	}
	require.Equal(t, 1, held.Requests())
	require.Len(t, h.entries(session), 2)
}
