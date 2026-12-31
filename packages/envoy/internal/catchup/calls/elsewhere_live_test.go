//go:build natslive

package calls

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/listenerwire/native"
)

func (s *stocked) readsElsewhere(elsewhere bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.elsewhere = elsewhere
}

func TestAPageThatAnotherReplicaCanFillIsSaid(t *testing.T) {
	r := startRig(t)
	s := stock(r)
	const session = "ses_a"
	s.signIn(session, ownTopic)
	lost, behind, _ := s.losesAtTheLeader(session)
	needs := func() native.SessionMailPage {
		t.Helper()
		page, err := s.mailOf(s.context(), s.replica, session, nil)
		require.ErrorIs(t, err, ErrElsewhere)
		require.False(t, Gives(page))
		return page
	}

	s.readsElsewhere(true)
	require.NotZero(t, needs().RetryAfterMs, "the page is right also where no other replica answers")
	s.readsElsewhere(false)
	require.NotZero(t, s.mail(session, nil).RetryAfterMs, "it waits, but not for another replica")
	s.advance(waitsAtMost)
	page := s.mail(session, nil)
	require.Equal(t, map[string][]uint64{session: behind}, seqsOf(page))
	s.tellsOf(page, session, lost)
	s.saves(session, page)
	s.tellsNothing(session)

	s.advance(lateEvery)
	s.readsElsewhere(true)
	more := s.holds(session, nil).Seq
	page = s.mail(session, nil)
	require.Equal(t, map[string][]uint64{session: {more}}, seqsOf(page), "mail that is here waits for no other replica")
	s.saves(session, page)
	require.Zero(t, needs().RetryAfterMs, "the copy that can come late is asked for once the session has all others")
	s.tellsNothing(session)
}
