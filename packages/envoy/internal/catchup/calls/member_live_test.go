//go:build natslive

package calls

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func (r *rig) asks(session, member, status string, request native.SessionListRequest) native.SessionListResult {
	r.t.Helper()
	scope := fullScope
	scope.Member = member
	got, err := r.tryAs(session, scope, request)
	require.NoError(r.t, err)
	require.Equal(r.t, status, got.Status)
	return got
}

func TestASessionThatBecomesLimitedLosesWhatOnlyAFullMemberMayFollow(t *testing.T) {
	r := startRig(t)
	const session, full, limited = "ses_a", native.TokenMemberFull, native.TokenMemberLimited
	onlyFull := []string{"notifications.github.acme.web.>", "notifications.slack.T1.C1.>", "notifications.team.standup"}
	followed := append([]string{ownTopic, publicTopic}, onlyFull...)
	r.listsPrivate()
	request := wholeAfter(r.asks(session, full, native.SessionListStatusNoList, startOn(nil)), nil, followed...)
	request.NewSession = true
	first := r.asks(session, full, native.SessionListStatusStored, request).List
	require.Equal(t, followed, first.Topics)
	require.Empty(t, r.stands(session).TakenOff)

	narrow := r.asks(session, limited, native.SessionListStatusStored, startOn(&first.SessionListBase)).List
	lacking := &native.SessionListLacks{Others: true}
	late := native.SessionListRequest{Base: &first.SessionListBase}
	require.Equal(t, lacking, r.asks(session, full, native.SessionListStatusChanged, late).Lacks)
	require.Nil(t, r.asks(session, limited, native.SessionListStatusChanged, late).Lacks)

	takenOff := map[string][]string{native.SessionTopicReasonLimitedMember: onlyFull}
	stands := r.stands(session)
	require.Equal(t, takenOff, stands.TakenOff)
	require.Greater(t, *stands.ListSeq, narrow.ListSeq)
	_, entry := r.entry(session)
	require.Equal(t, []string{ownTopic, publicTopic}, entry.List.Topics)

	base := &native.SessionListBase{LogID: stands.LogID, ListSeq: *stands.ListSeq, Write: stands.ListWrite}
	back := r.asks(session, full, native.SessionListStatusStored, startOn(base)).List
	require.Equal(t, []string{ownTopic, publicTopic}, back.Topics, "only the session adds a topic")
	require.Equal(t, takenOff, back.TakenOff)
	require.Equal(t, lacking, r.asks(session, full, native.SessionListStatusChanged, late).Lacks, "a list between the two was a limited member's")
}
