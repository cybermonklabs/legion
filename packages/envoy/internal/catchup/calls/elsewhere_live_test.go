//go:build natslive

package calls

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/chains"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/stores"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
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

func TestACallHasTimeLeftForItsPageOnceItsReadingEnds(t *testing.T) {
	r := startRig(t)
	s := stock(r)
	const session = "ses_a"
	s.signIn(session, ownTopic)
	s.losesAtTheLeader(session)
	ctx, cancel := context.WithTimeout(s.context(), 3*time.Second)
	defer cancel()
	_, err := s.mailOf(ctx, s.replica, session, nil)
	require.NoError(t, err)
	ends, _ := ctx.Deadline()
	require.False(t, s.until.IsZero())
	require.False(t, s.until.After(ends.Add(-closesWithin)), "the last question for old mail may last until %s, and the call until %s", s.until, ends)
}

func TestALostNumberIsNotedAlsoOnceTheReadingHasEnded(t *testing.T) {
	r := startRig(t)
	s := stock(r)
	const reader, replaced = "ses_a", "ses_b"
	s.signIn(reader, ownTopic)
	s.replaces(reader, replaced)
	lost, _, _ := s.losesAtTheLeader(replaced)
	s.beforeRun = func() { s.advance(readsFor + time.Second) }
	require.NotZero(t, s.mail(reader, nil).RetryAfterMs)
	asked := s.numbersIn(replaced).MustAsk
	require.Len(t, asked, 1, "no later call would begin to count the ten minutes")
	require.Equal(t, lost, asked[0].Seq)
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

func TestACopyToGiveAgainThatAnotherReplicaReadsIsHandedOn(t *testing.T) {
	r := startRig(t)
	s := stock(r)
	const session = "ses_a"
	s.signIn(session, ownTopic)
	s.holds(session, nil)
	late, woken := s.holds(session, nil), s.holds(session, nil)
	s.holds(session, nil)
	s.saves(session, s.mail(session, nil))
	for _, place := range []native.SessionPlace{late, woken} {
		s.serversSay(place.Seq, chains.Single{Entry: s.entryAt(place.Seq), Found: chains.Here})
		require.NoError(t, s.js.DeleteMsg(native.MailboxStream, place.Seq))
	}
	comes := func(seq uint64) {
		t.Helper()
		s.readsElsewhere(true)
		page, err := s.mailOf(s.context(), s.replica, session, nil)
		require.ErrorIs(t, err, ErrElsewhere)
		require.False(t, Gives(page))
		require.Zero(t, page.RetryAfterMs)
		s.readsElsewhere(false)
		page = s.mail(session, nil)
		require.Len(t, page.GivenAgain, 1)
		require.Equal(t, seq, page.GivenAgain[0].Seq)
		s.saves(session, page)
	}

	s.comesLate(session, late)
	comes(late.Seq)
	s.changeRecord(session, func(record *stores.Session) {
		record.GivenAgain = json.RawMessage(fmt.Sprintf(`{"mailbox_id":%q,"next":%d,"to":%d,"since":1,"given_at":%d}`, mailIdentity, woken.Seq, woken.Seq, s.clock.Now().UnixMilli()))
	})
	comes(woken.Seq)
	s.tellsNothing(session)
}

func TestACopyToGiveAgainIsPassedOnlyWhereNoServerCanReadIt(t *testing.T) {
	r := startRig(t)
	s := stock(r)
	const session = "ses_a"
	s.signIn(session, ownTopic)
	first, broken := s.holds(session, nil).Seq, s.holds(session, damaged).Seq
	last := s.holds(session, nil).Seq
	whole := s.entryAt(first)
	whole.Seq, whole.Header.MailboxBefore = broken, first
	s.oldSays(session, chains.Lost{}, first, last)
	s.old[session] = chains.OldRun{Entries: slices.Insert(s.old[session].Entries, 1, whole)}
	page := s.mail(session, nil)
	require.Equal(t, map[string][]uint64{session: {first, broken, last}}, seqsOf(page))
	s.saves(session, page)
	givesAgain := func() {
		s.changeRecord(session, func(record *stores.Session) {
			record.GivenAgain = json.RawMessage(fmt.Sprintf(`{"mailbox_id":%q,"next":%d,"to":%d,"since":1,"given_at":%d}`, mailIdentity, broken, broken, s.clock.Now().UnixMilli()))
		})
	}
	waits := func() {
		t.Helper()
		open := s.numbersIn(session).GivenAgain
		require.NotNil(t, open)
		require.Equal(t, broken, open.Next)
	}

	givesAgain()
	s.readsElsewhere(true)
	page, err := s.mailOf(s.context(), s.replica, session, nil)
	require.ErrorIs(t, err, ErrElsewhere)
	require.False(t, Gives(page))
	waits()
	s.readsElsewhere(false)
	require.False(t, Gives(s.mail(session, nil)), "a server is silent")
	waits()
	s.serversSay(broken, chains.Single{Entry: whole, Found: chains.Here})
	page = s.mail(session, nil)
	require.Len(t, page.GivenAgain, 1)
	require.Equal(t, broken, page.GivenAgain[0].Seq)
	s.saves(session, page)
	require.Nil(t, s.numbersIn(session).GivenAgain)

	givesAgain()
	s.serversSay(broken, chains.Single{Found: chains.Unread})
	s.tellsNothing(session)
	require.Nil(t, s.numbersIn(session).GivenAgain)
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
