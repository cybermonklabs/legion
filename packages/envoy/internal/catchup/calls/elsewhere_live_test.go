//go:build natslive

package calls

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/catchup/chains"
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

func TestWhatTheSessionHasNotConfirmedKeepsNoOldMailBack(t *testing.T) {
	r := startRig(t)
	s := stock(r)
	const session = "ses_a"
	s.signIn(session, ownTopic)
	lost, _, _ := s.losesAtTheLeader(session)
	require.NotZero(t, s.mail(session, nil).RetryAfterMs)
	s.advance(waitsAtMost)
	told := s.mail(session, nil)
	s.tellsOf(told, session, lost)
	through := told.Through[session]

	s.losesAtTheLeader(session)
	s.readsElsewhere(true)
	page, err := s.mailOf(s.context(), s.replica, session, map[string]uint64{session: through.Seq})
	require.ErrorIs(t, err, ErrElsewhere)
	require.Equal(t, told.Gaps, page.Gaps)
	require.NotZero(t, page.RetryAfterMs)

	s.saves(session, told)
	s.comesLate(session, through)
	page, err = s.mailOf(s.context(), s.replica, session, nil)
	require.ErrorIs(t, err, ErrElsewhere)
	require.Empty(t, page.Gaps)
	require.Len(t, page.GivenAgain, 1)
	require.NotZero(t, page.RetryAfterMs)
}

func TestANewLossAndTheOldMailComeInOneAnswer(t *testing.T) {
	r := startRig(t)
	s := stock(r)
	const session, replaced = "ses_a", "ses_b"
	s.signIn(session, ownTopic)
	s.replaces(session, replaced)
	lost := s.holdsGap(replaced, 7)
	old := []uint64{s.holds(session, nil).Seq, s.holds(session, nil).Seq, s.holds(session, nil).Seq}
	s.oldSays(session, chains.Lost{}, old...)
	require.NoError(t, s.js.DeleteMsg(native.MailboxStream, old[0]))

	s.readsElsewhere(true)
	found, err := s.mailOf(s.context(), s.replica, session, nil)
	require.ErrorIs(t, err, ErrElsewhere)
	require.Empty(t, found.Copies)
	require.Len(t, found.Gaps, 1)
	require.Equal(t, replaced, found.Gaps[0].Session)
	require.Equal(t, lost, found.Gaps[0].LastLost)

	s.readsElsewhere(false)
	page := s.mail(session, nil)
	require.Equal(t, map[string][]uint64{session: old}, seqsOf(page))
	require.Equal(t, found.Gaps, page.Gaps, "the loss that the first replica has found, told once")
	require.Equal(t, toldIn(page), s.gapIDs(replaced))
	s.saves(session, page)
	s.tellsNothing(session)
}
