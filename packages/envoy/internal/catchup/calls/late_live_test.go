//go:build natslive

package calls

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/chains"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func (s *stocked) asksNow() (numbers []uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, wanted := range s.asked {
		for _, each := range wanted {
			numbers = append(numbers, each.Seq)
		}
	}
	s.asked = nil
	slices.Sort(numbers)
	return numbers
}

func (s *stocked) losesAtTheLeader(session string) (lost uint64, behind []uint64, entry chains.Single) {
	s.t.Helper()
	lost = s.holds(session, nil).Seq
	entry = chains.Single{Entry: s.entryAt(lost), Found: chains.Here}
	behind = []uint64{s.holds(session, nil).Seq, s.holds(session, nil).Seq}
	require.NoError(s.t, s.js.DeleteMsg(native.MailboxStream, lost))
	s.oldSays(session, chains.Lost{Gone: lost, First: 1}, behind...)
	return lost, behind, entry
}

func (s *stocked) beats(session string, most int) (pages []native.SessionMailPage) {
	s.t.Helper()
	for range most {
		s.advance(contracts.SessionHeartbeat)
		if s.stands(session).GivenAgain {
			page := s.mail(session, nil)
			if pages = append(pages, page); Gives(page) {
				break
			}
		}
	}
	return pages
}

func (s *stocked) hearsAtABeat(session string) native.SessionMailPage {
	s.t.Helper()
	pages := s.beats(session, 20)
	require.NotEmpty(s.t, pages)
	last := pages[len(pages)-1]
	require.True(s.t, Gives(last), "no heartbeat led to a page with anything")
	return last
}

func TestACopyComesLateOnceItsServerIsBack(t *testing.T) {
	r := startRig(t)
	s := stock(r)
	const session, replaced = "ses_a", "ses_b"
	s.signIn(session, ownTopic)
	s.replaces(session, replaced)
	both := []string{replaced, session}
	lost, entries := map[string]uint64{}, map[string]chains.Single{}
	behind := map[string][]uint64{}
	for _, name := range both {
		lost[name], behind[name], entries[name] = s.losesAtTheLeader(name)
	}
	numbers := []uint64{lost[replaced], lost[session]}

	require.NotZero(t, s.mail(session, nil).RetryAfterMs)
	for _, name := range both {
		s.advance(waitsAtMost)
		page := s.mail(session, nil)
		require.Equal(t, map[string][]uint64{name: behind[name]}, seqsOf(page))
		s.tellsOf(page, name, lost[name])
		s.saves(session, page)
	}

	s.asksNow()
	s.advance(lateEvery)
	s.tellsNothing(session)
	require.Equal(t, numbers, s.asksNow())
	s.tellsNothing(session)
	require.Empty(t, s.asksNow(), "once a minute for each session")
	s.advance(lateEvery)
	s.stands(session)
	require.Empty(t, s.asksNow(), "a heartbeat waits for no other server")
	for _, name := range both {
		require.Len(t, s.numbersIn(name).MustAsk, 1, "the server that is silent can still have it")
	}

	for _, name := range both {
		s.serversSay(lost[name], entries[name])
	}
	from := s.clock.Now().UnixMilli()
	s.tellsNothing(session)
	require.Equal(t, numbers, s.asksNow())
	page := s.mail(session, nil)
	require.Empty(t, page.Copies)
	require.Empty(t, page.Gaps)
	require.Len(t, page.GivenAgain, len(both))
	for i, name := range both {
		record := s.numbersIn(name)
		require.Empty(t, record.MustAsk)
		require.Equal(t, []uint64{lost[name]}, lateIn(record))
		require.GreaterOrEqual(t, record.Late[0].GivenAt, from)
		require.Equal(t, lost[name], page.GivenAgain[i].Seq)
		require.EqualValues(t, record.Late[0].GivenAt, page.GivenAgain[i].GivenAt)
	}
	s.saves(session, page)
	for _, name := range both {
		require.Empty(t, s.numbersIn(name).Late)
	}
	s.tellsNothing(session)
}

func TestAQuietSessionGetsTheCopyThatAServerBringsBack(t *testing.T) {
	t.Parallel()
	const session = "ses_a"
	for _, mailbox := range []string{session, "ses_b"} {
		t.Run(mailbox, func(t *testing.T) {
			r := startRig(t)
			s := stock(r)
			s.signIn(session, ownTopic)
			if mailbox != session {
				s.replaces(session, mailbox)
			}
			lost, _, entry := s.losesAtTheLeader(mailbox)
			require.NotZero(t, s.mail(session, nil).RetryAfterMs)
			s.advance(waitsAtMost)
			page := s.mail(session, nil)
			s.tellsOf(page, mailbox, lost)
			s.saves(session, page)
			s.asksNow()

			empty := s.beats(session, 14)
			require.InDelta(t, 2, len(empty), 1, "about once in ten minutes")
			require.Equal(t, slices.Repeat([]uint64{lost}, len(empty)), s.asksNow(), "each of these calls asks the servers, and none has a copy")

			s.serversSay(lost, entry)
			page = s.hearsAtABeat(session)
			require.Len(t, page.GivenAgain, 1)
			require.Equal(t, mailbox, page.GivenAgain[0].Session)
			require.Equal(t, lost, page.GivenAgain[0].Seq)
			s.saves(session, page)
			require.Empty(t, s.beats(session, 8), "nothing is left to ask for")
		})
	}
}

func TestACopyThatNoServerHasIsToldWithoutAWait(t *testing.T) {
	r := startRig(t)
	s := stock(r)
	const session = "ses_a"
	s.signIn(session, ownTopic)
	lost, behind, _ := s.losesAtTheLeader(session)
	require.NotZero(t, s.mail(session, nil).RetryAfterMs)
	require.Len(t, s.numbersIn(session).MustAsk, 1)

	s.serversSay(lost, chains.Single{Found: chains.Nowhere})
	page := s.mail(session, nil)
	require.Equal(t, map[string][]uint64{session: behind}, seqsOf(page))
	s.tellsOf(page, session, lost)
	s.saves(session, page)
	s.advance(lateEvery)
	s.tellsNothing(session)
	require.Empty(t, s.numbersIn(session).MustAsk, "none of the three can bring it any more")
	require.Empty(t, s.numbersIn(session).Late)
	s.asksNow()
	s.advance(lateEvery)
	s.tellsNothing(session)
	require.Empty(t, s.asksNow())
}
