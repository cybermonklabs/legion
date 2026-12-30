//go:build natslive

package calls

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/privacyentry"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func (r *rig) asks(session, member, status string, request native.SessionListRequest) native.SessionListResult {
	r.t.Helper()
	scope := fullScope
	scope.Member = member
	got, err := r.calls.List(r.context(), r.conn, callerOf(r.t, session, scope), request, noPresence)
	require.NoError(r.t, err)
	require.Equal(r.t, status, got.Status)
	return got
}

func TestThePageShowsWhatTheWordOpens(t *testing.T) {
	r := startRig(t)
	s := stock(r)
	const session, push = "ses_a", "notifications.github.acme.web.push"
	s.listsPrivate("SECRET")
	list := s.signIn(session, ownTopic)
	direct, own, public := s.holds(session, nil).Seq, s.holdsIssue(session, "ALPHA"), s.holdsIssue(session, "BETA")
	s.holdsIssue(session, "SECRET")
	event := s.holdsOf(session, push, "", envelopeOn(push, ""), nil).Seq
	word := fullScope
	for member, want := range map[string][]uint64{
		"":                        {direct, own},
		native.TokenMemberLimited: {direct, own},
		native.TokenMemberFull:    {direct, own, public, event},
	} {
		word.Member = member
		page, err := s.calls.Mail(s.context(), s.conn, callerOf(t, session, word), native.SessionMailRequest{RequestID: gapID})
		require.NoError(t, err)
		require.Equal(t, map[string][]uint64{session: want}, seqsOf(page), "member %q", member)
	}

	word.Member = native.TokenMemberFull
	status, err := s.refusalOf(s.replica, session, word, session, public)
	require.NoError(t, err)
	require.Equal(t, native.SessionRefuseStatusNotHere, status, "the session's list was judged without the word")
	s.asks(session, native.TokenMemberFull, native.SessionListStatusStored, startOn(&list.SessionListBase))
	status, err = s.refusalOf(s.replica, session, word, session, public)
	require.NoError(t, err)
	require.Equal(t, native.SessionRefuseStatusRefused, status)
}

func TestASessionThatBecomesLimitedLosesWhatOnlyAFullMemberMayFollow(t *testing.T) {
	r := startRig(t)
	const (
		session      = "ses_a"
		repository   = "notifications.github.acme.web.>"
		ownChannel   = "notifications.slack.T1.C0123456789.>"
		otherChannel = "notifications.slack.T1.C9876543210.>"
	)
	r.put("$KV."+bus.PrivateProjectsBucket+".ALPHA", privacyentry.Encode(privacyentry.Entry{Revision: 124, State: privacyentry.Committed, SlackChannels: []string{"C0123456789"}}))
	r.listsPrivate()
	full, limited := native.TokenMemberFull, native.TokenMemberLimited
	followed := []string{ownTopic, publicTopic, repository, ownChannel, otherChannel}
	none := r.asks(session, full, native.SessionListStatusNoList, startOn(nil))
	first := r.asks(session, full, native.SessionListStatusStored, wholeAfter(none, nil, followed...)).List
	require.Equal(t, followed, first.Topics)
	require.Empty(t, r.stands(session).TakenOff)

	narrow := r.asks(session, limited, native.SessionListStatusStored, startOn(&first.SessionListBase)).List
	lacking := &native.SessionListLacks{Others: true}
	late := native.SessionListRequest{Base: &first.SessionListBase}
	require.Equal(t, lacking, r.asks(session, full, native.SessionListStatusChanged, late).Lacks)
	require.Nil(t, r.asks(session, limited, native.SessionListStatusChanged, late).Lacks)

	takenOff := map[string][]string{native.SessionTopicReasonLimitedMember: {repository, otherChannel}}
	stands := r.stands(session)
	require.Equal(t, takenOff, stands.TakenOff)
	require.Greater(t, *stands.ListSeq, narrow.ListSeq)
	_, entry := r.entry(session)
	require.Equal(t, []string{ownTopic, publicTopic, ownChannel}, entry.List.Topics)

	base := &native.SessionListBase{LogID: stands.LogID, ListSeq: *stands.ListSeq, Write: stands.ListWrite}
	back := r.asks(session, full, native.SessionListStatusStored, startOn(base)).List
	require.Equal(t, []string{ownTopic, publicTopic, ownChannel}, back.Topics, "only the session adds a topic")
	require.Equal(t, takenOff, back.TakenOff)
	require.Equal(t, lacking, r.asks(session, full, native.SessionListStatusChanged, late).Lacks, "a list between the two was a limited member's")
}
