//go:build natslive

package catchup_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/listentry"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func TestSettingsCloseATopicAtTheNextHeartbeat(t *testing.T) {
	const session = "ses_a"
	h := startMailHub(t, session)
	before := h.run(runsAs{})
	program := h.session(session)
	list := program.signIn(ownTopic, publicTopic)
	h.fanoutReads(session)
	require.Empty(t, program.stands().TakenOff)
	first := h.says("notifications.dispatch.issue.BETA.7")
	require.NoError(t, before.stop(t))

	h.run(runsAs{mayFollow: []string{ownTopic}})
	closed := map[string][]string{native.SessionTopicReasonNoRight: {publicTopic}}
	told := program.stands()
	require.Equal(t, closed, told.TakenOff, "the program has asked for no change of its list")
	require.Greater(t, *told.ListSeq, list.ListSeq)
	entry := h.lastEntry(session)
	require.Equal(t, listentry.OwnList, entry.Kind())
	require.Equal(t, *told.ListSeq, entry.seq)
	require.Equal(t, []string{ownTopic}, entry.List.Topics)
	require.Equal(t, list.ListID, entry.List.ListID)
	require.False(t, told.ListRead, "fan-out has not read the list without the topic")
	h.fanoutReads(session)
	require.True(t, program.stands().ListRead)

	h.says("notifications.dispatch.issue.BETA.7")
	goesOn := h.says("notifications.dispatch.issue.ALPHA.7")
	require.Equal(t, []uint64{first, goesOn}, h.delivers(session))
	require.Equal(t, told.ListSeq, program.stands().ListSeq, "a topic is taken off once")

	saved := follows(&native.SessionListBase{LogID: told.LogID, ListSeq: *told.ListSeq, Write: told.ListWrite})
	saved.Saved = []string{publicTopic}
	require.Empty(t, program.ask(native.SessionListStatusStored, saved).List.TakenOff)
	again := program.ask(native.SessionListStatusStored, follows(&native.SessionListBase{LogID: h.logName(), ListSeq: h.lastEntry(session).seq, Write: h.lastEntry(session).Write}, publicTopic))
	require.Equal(t, []native.SessionTopicRefusal{{Topic: publicTopic, Reason: native.SessionTopicReasonNoRight}}, again.Refused)
	require.Equal(t, []string{ownTopic}, again.List.Topics)
}
