//go:build natslive

package calls

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/chains"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/copies"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/lists"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/mailrules"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/stores"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

const (
	oneWish     = "11111111111111111111111111111111"
	anotherWish = "22222222222222222222222222222222"
)

func (s *stocked) givenAgain(p *replica, wish, session, mailbox string) (Given, error) {
	s.t.Helper()
	ctx, cancel := context.WithTimeout(s.context(), 4*time.Second)
	defer cancel()
	return p.calls.GiveAgain(ctx, p.conn, GiveAgainRequest{RequestID: wish, Session: session, Mailbox: mailbox, Since: s.tenHoursAgo()})
}

func (s *stocked) tenHoursAgo() int64 { return s.clock.Now().Add(-10 * time.Hour).UnixMilli() }

func (s *stocked) givesAgain(wish, session, mailbox string) Given {
	s.t.Helper()
	got, err := s.givenAgain(s.replica, wish, session, mailbox)
	require.NoError(s.t, err)
	return got
}

func (s *stocked) writesNothing(what string, does func()) {
	s.t.Helper()
	before := s.last(recordsStream)
	does()
	require.Equal(s.t, before, s.last(recordsStream), what)
}

func (s *stocked) hasHandled(session string, place native.SessionPlace) {
	s.t.Helper()
	s.changeRecord(session, func(record *stores.Session) { record.Place = stores.CopyPosition{Seq: place.Seq, LogSeq: place.LogSeq} })
}

func (s *stocked) isUnfinished(session, replaced string) {
	s.t.Helper()
	s.keepsNames(session, nil, replaced)
	s.replaces(session, replaced)
}

func TestMailIsMarkedWithoutBeingRead(t *testing.T) {
	r := startRig(t)
	s := stock(r)
	const session, reader, replaced = "ses_a", "ses_b", "ses_c"
	s.signIn(session, ownTopic)
	var last native.SessionPlace
	for range 400 {
		last = s.holds(session, nil)
	}
	s.hasHandled(session, last)
	showing := s.clock.Now().Add(time.Hour).UnixMilli()
	s.changeRecord(session, func(record *stores.Session) {
		record.GivenAgain = json.RawMessage(fmt.Sprintf(`{"mailbox_id":%q,"next":2,"to":5,"since":1,"given_at":%d}`, mailIdentity, showing))
	})
	s.fanoutPasses(s.lastNumber())

	asks, written := s.watch(), s.last(recordsStream)
	got := s.givesAgain(oneWish, session, "")
	require.NotContains(t, asks().numbers, native.MailboxStream)
	require.Equal(t, written+1, s.last(recordsStream))
	require.Equal(t, Given{Status: "marked", GivenAt: showing + 1, From: 1, To: last.Seq, EndsOpen: new(true)}, got, "later than each showing before")
	numbers := s.numbersIn(session)
	require.Equal(t, last.Seq, numbers.Place.Seq)
	require.Equal(t, &mailrules.ReplayStretch{Session: session, MailboxID: mailIdentity, Next: 1, To: last.Seq, Since: s.tenHoursAgo(), GivenAt: showing + 1}, numbers.GivenAgain)

	s.signIn(reader, ownTopic)
	s.isUnfinished(reader, replaced)
	own, second, third := s.holds(replaced, nil), s.holds(replaced, nil), s.holds(replaced, nil)
	waits := s.holds(replaced, nil)
	s.hasHandled(replaced, own)
	s.othersHave(replaced, third)
	s.changeRecord(replaced, func(record *stores.Session) {
		record.Late = lateAt(1)
		record.LastGivenAgain = json.RawMessage(fmt.Sprintf(`{"request_id":%q,"result":{"status":"marked","given_at":%d}}`, anotherWish, showing))
	})
	s.fanoutPasses(s.lastNumber())
	s.advance(2 * time.Minute)
	got = s.givesAgain(oneWish, reader, replaced)
	require.Equal(t, []uint64{second.Seq, third.Seq}, []uint64{got.From, got.To}, "what the replaced session handled itself does not come")
	require.False(t, *got.EndsOpen)
	require.Equal(t, showing+1, got.GivenAt, "later than the last one, whose stretch is done")
	page := s.mail(reader, nil)
	require.Equal(t, map[string][]uint64{replaced: {waits.Seq}}, seqsOf(page))
	require.Subset(t, givenOf(page), []string{fmt.Sprint(replaced, " ", second.Seq, " of ", got.GivenAt-givenFrom), fmt.Sprint(replaced, " ", third.Seq, " of ", got.GivenAt-givenFrom)})
}

type fromThePlace struct {
	*stocked
	asked atomic.Int64
}

func (o *fromThePlace) Run(ctx context.Context, q chains.Question) (chains.OldRun, error) {
	o.asked.Add(1)
	run, err := o.stocked.Run(ctx, q)
	run.Entries = slices.DeleteFunc(slices.Clone(run.Entries), func(entry copies.Entry) bool { return entry.Seq <= q.After })
	return run, err
}

func TestAStretchBelowFanoutsRowComesFromTheReaderOfOldCopies(t *testing.T) {
	const session, handled, reached = "ses_a", 300, 60
	s := stock(startRig(t))
	s.signIn(session, ownTopic)
	var last native.SessionPlace
	for range handled {
		last = s.holds(session, nil)
	}
	s.hasHandled(session, last)
	s.fanoutPasses(s.lastNumber())
	showing := uint64(s.givesAgain(oneWish, session, "").GivenAt)

	s.replica.calls.settings.Walker = &chains.Walker{Clock: s.clock}
	require.Empty(t, s.mail(session, nil).GivenAgain, "nobody brings the old copies")
	require.Equal(t, uint64(1), s.numbersIn(session).GivenAgain.Next)

	s.oldSays(session, chains.Lost{First: 1}, s.numbers[session][:reached]...)
	old := &fromThePlace{stocked: s}
	s.replica.calls.settings.Walker = &chains.Walker{Clock: s.clock, Old: old}
	for given := 0; given != handled; {
		page := s.mail(session, nil)
		var seqs []uint64
		for _, copied := range page.GivenAgain {
			require.Equal(t, showing, copied.GivenAt)
			seqs = append(seqs, copied.Seq)
		}
		next := min(given+native.SessionMailPageMaxGivenAgain, handled)
		require.Equal(t, s.numbers[session][given:next], seqs)
		given = next
		s.confirms(session, native.SessionReceiptRequest{GivenAgain: []native.SessionGivenID{{GivenAt: showing, Session: session, Seq: seqs[len(seqs)-1]}}}, only(session, last))
	}
	require.Nil(t, s.numbersIn(session).GivenAgain)
	require.Equal(t, int64(3), old.asked.Load(), "above that the row names each copy")
	require.Empty(t, s.mail(session, nil).GivenAgain)
}

func TestAFinishedMailboxIsOpenedAgain(t *testing.T) {
	t.Parallel()
	for _, call := range []struct {
		name string
		does func(s *stocked, p *replica, session, replaced string) (string, error)
	}{
		{"give_again", func(s *stocked, p *replica, session, replaced string) (string, error) {
			got, err := s.givenAgain(p, oneWish, session, replaced)
			return got.Status, err
		}},
		{"set_place", func(s *stocked, p *replica, _, replaced string) (string, error) {
			got, err := s.placeSet(p, replaced)
			return got.Status, err
		}},
	} {
		t.Run(call.name, func(t *testing.T) {
			r := startRig(t)
			s := stock(r)
			const session, looksAt, stopsBetween = "ses_a", "ses_b", "ses_c"
			finishes := func(replaced string) {
				t.Helper()
				s.isUnfinished(session, replaced)
				s.othersHave(replaced, s.holds(replaced, nil))
				s.fanoutPasses(s.lastNumber())
				if call.name == "set_place" {
					s.othersHave(replaced, s.holds("ses_foreign", nil))
				}
			}
			s.signIn(session, ownTopic)
			finishes(looksAt)
			s.stands(session)
			s.namesStand(session, []int{0}, looksAt)
			s.advance(time.Minute)

			network := testnats.StartProxy(t, s.cluster.URLs()[0])
			looks := s.equips(s.startReplica(network.URL()))
			held := network.Withhold(recordsBucket+"session."+session, "")
			followed := make(chan error, 1)
			go func() {
				_, read, err := looks.calls.MailStands(s.context(), looks.conn, session)
				_ = looks.calls.FollowUp(s.context(), looks.conn, read)
				followed <- err
			}()
			testwait.Receive(t, "the heartbeat to take the name out", held.Held())
			_, err := call.does(s, s.replica, session, looksAt)
			require.NoError(t, err)
			held.Release()
			require.NoError(t, testwait.Receive(t, "the heartbeat", followed))
			s.namesStand(session, nil, looksAt)

			s.changeRecord(session, func(record *stores.Session) { record.Unfinished = nil })
			finishes(stopsBetween)
			s.changeRecord(session, func(record *stores.Session) { record.Unfinished = nil })
			stopped := s.stopsAt(recordsBucket+"session."+session, 0)
			_, err = call.does(s, stopped, session, stopsBetween)
			require.Error(t, err)
			s.namesStand(session, nil)
			before := s.numbersIn(stopsBetween)
			if call.name == "give_again" {
				require.NotNil(t, before.GivenAgain, "the mark stands before the name")
			} else {
				require.Len(t, before.Gaps, 1)
			}
			word, err := call.does(s, s.replica, session, stopsBetween)
			require.NoError(t, err)
			require.Equal(t, map[string]string{"give_again": "marked", "set_place": "right"}[call.name], word)
			s.namesStand(session, nil, stopsBetween)
			require.Equal(t, before, s.numbersIn(stopsBetween), "a repeat marks nothing more")
		})
	}
}

func TestALookAtARecordFromBeforeTheStretchTakesNothingOut(t *testing.T) {
	r := startRig(t)
	s := stock(r)
	for _, looksBefore := range []bool{false, true} {
		session, replaced := fmt.Sprintf("ses_%t", looksBefore), fmt.Sprintf("ses_%t_old", looksBefore)
		s.signIn(session, ownTopic)
		s.isUnfinished(session, replaced)
		s.othersHave(replaced, s.holds(replaced, nil))
		s.fanoutPasses(s.lastNumber())
		if looksBefore {
			s.stands(session)
			s.namesStand(session, []int{0}, replaced)
		}
		value := func() []byte {
			at, _, err := s.store.ReadSession(s.context(), replaced)
			require.NoError(t, err)
			return at.Value.Data
		}
		before := value()
		s.givesAgain(oneWish, session, replaced)
		s.namesStand(session, nil, replaced)
		marked := value()

		s.put(recordsBucket+"session."+replaced, before)
		s.advance(time.Minute)
		s.stands(session)
		s.namesStand(session, []int{0}, replaced)
		s.put(recordsBucket+"session."+replaced, marked)
		s.advance(time.Minute)
		s.stands(session)
		s.namesStand(session, nil, replaced)
	}
}

func TestTheSameRequestBeginsNothing(t *testing.T) {
	r := startRig(t)
	s := stock(r)
	const session = "ses_a"
	s.signIn(session, ownTopic)
	handled := s.holds(session, nil)
	s.hasHandled(session, handled)
	s.fanoutPasses(s.lastNumber())
	repeats := func(wish string, want Given, when string) {
		t.Helper()
		s.advance(time.Second)
		s.writesNothing(when, func() { require.Equal(t, want, s.givesAgain(wish, session, ""), when) })
	}

	first := s.givesAgain(oneWish, session, "")
	repeats(oneWish, first, "while the stretch is open")
	s.confirms(session, native.SessionReceiptRequest{GivenAgain: []native.SessionGivenID{{GivenAt: uint64(first.GivenAt), Session: session, Seq: handled.Seq}}}, only(session, handled))
	require.Nil(t, s.numbersIn(session).GivenAgain)
	repeats(oneWish, first, "after its end")

	second := s.givesAgain(anotherWish, session, "")
	require.Greater(t, second.GivenAt, first.GivenAt)
	require.False(t, *second.EndsOpen)
	repeats(anotherWish, second, "the later wish")
	third := s.givesAgain(oneWish, session, "")
	require.Greater(t, third.GivenAt, second.GivenAt, "only the last request of a mailbox is known")
	require.True(t, *third.EndsOpen)
}

func TestAnOldMailboxIsCutFirst(t *testing.T) {
	r := startRig(t)
	s := stock(r)
	const session, replaced, full, passed = "ses_a", "ses_b", "ses_c", "ses_d"
	s.signIn(session, ownTopic)
	s.keepsNames(session, nil, replaced, full, passed)
	s.replaces(session, replaced, full, passed)
	for _, name := range []string{replaced, full, passed} {
		s.changeRecord(name, func(record *stores.Session) {
			record.Place = stores.CopyPosition{Seq: 2, LogSeq: 1}
			record.OthersPlace = json.RawMessage(`{"seq":9,"log_seq":2}`)
		})
	}
	s.changeRecord(passed, func(record *stores.Session) { record.Place = stores.CopyPosition{Seq: 7, LogSeq: 1} })
	s.notes(full, fullOfGaps(full)...)
	present := strings.Repeat("f", 32)
	s.loses(native.FanoutLossStoreMailboxes, native.FanoutLoss{Value: present, Before: lossValue, Through: 5, At: 1, StreamID: "mail-a"})
	_, err := s.calls.settings.Keeper.Settle(s.context(), s.store, session, lists.Ask{})
	require.NoError(t, err)

	written := s.last(recordsStream)
	got := s.givesAgain(oneWish, session, replaced)
	require.Equal(t, written+2, s.last(recordsStream), "the cut, its gap and the stretch are one write, and the name is the other")
	require.Equal(t, []uint64{3, 5}, []uint64{got.From, got.To})
	record := s.record(replaced)
	require.Equal(t, "mail-a."+present, record.MailboxID)
	require.Len(t, s.gaps(replaced), 1)
	require.Equal(t, uint64(5), s.numbersIn(replaced).GivenAgain.To)

	require.Equal(t, "marked", s.givesAgain(oneWish, session, full).Status)
	require.Len(t, s.gaps(full), native.SessionMailPageMaxGaps+1, "a loss always has room")
	require.Equal(t, Given{Status: "nothing"}, s.givesAgain(oneWish, session, passed), "the cut leaves nothing that others have handled")
	require.Nil(t, s.record(passed).LastGivenAgain)
}

func TestEachOtherWordOfGiveAgain(t *testing.T) {
	r := startRig(t)
	s := stock(r)
	const session, middle, end, quiet, foreign, turning = "ses_a", "ses_b", "ses_c", "ses_d", "ses_e", "ses_f"
	for _, name := range []string{session, end, quiet, foreign} {
		s.signIn(name, ownTopic)
	}
	s.plant(session, s.handover(session, middle, 0))
	s.plant(middle, s.handover(middle, end, 0))
	s.fanoutPasses(s.lastNumber())
	s.runs("ses_present")
	s.moved("ses_away", movedAway(7))
	s.spoilsTheMove("ses_unread")
	s.moved("ses_unsure", native.Transfer{State: native.TransferUnknown})
	s.cannotBeSeen("ses_unseen")
	for _, row := range []struct {
		name, session, mailbox string
		want                   Given
	}{
		{"nobody knows it", "ses_never", "", Given{Status: "not_known_here"}},
		{"its programs alone know it", "ses_present", "", Given{Status: "nothing"}},
		{"it has handled nothing", quiet, "", Given{Status: "nothing"}},
		{"another session has its mail", session, "", Given{Status: "replaced", By: end}},
		{"it is on the old path", "ses_away", "", Given{Status: "old_path"}},
		{"it is on the old path, whatever the mailbox", "ses_away", middle, Given{Status: "old_path"}},
		{"it did not replace that one", quiet, foreign, Given{Status: "not_replaced"}},
		{"that one's mail goes to another", quiet, session, Given{Status: "not_replaced"}},
		{"its own name", quiet, quiet, Given{Status: "nothing"}},
	} {
		s.writesNothing(row.name, func() { require.Equal(t, row.want, s.givesAgain(oneWish, row.session, row.mailbox), row.name) })
	}
	s.replaces(quiet, turning)
	s.othersHave(turning, s.holds(turning, nil))
	s.fanoutPasses(s.lastNumber())
	s.beginsToLead(turning, s.leadsNowhere(turning), false)
	for name, mailbox := range map[string]string{"ses_unread": "", "ses_unsure": "", "ses_unseen": "", quiet: turning} {
		s.writesNothing(name, func() {
			_, err := s.givenAgain(s.replica, oneWish, name, mailbox)
			var again *lists.TryAgain
			require.ErrorAs(t, err, &again, name)
		})
	}
}

func TestAnOperatorsCallHidesNoLossOfTheRecords(t *testing.T) {
	r := startRig(t)
	s := stock(r)
	for _, row := range []struct {
		name, first, again string
		does               func(session, replaced string) (string, error)
	}{
		{"give_again of its own mail", "nothing", "nothing", func(session, _ string) (string, error) {
			got, err := s.givenAgain(s.replica, oneWish, session, "")
			return got.Status, err
		}},
		{"give_again of a replaced session's mail", "marked", "marked", func(session, replaced string) (string, error) {
			got, err := s.givenAgain(s.replica, oneWish, session, replaced)
			return got.Status, err
		}},
		{"set_place of its own mailbox", "", "right", func(session, _ string) (string, error) {
			got, err := s.placeSet(s.replica, session)
			return got.Status, err
		}},
		{"set_place of a replaced session's mailbox", "", "right", func(_, replaced string) (string, error) {
			got, err := s.placeSet(s.replica, replaced)
			return got.Status, err
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			session, replaced := "ses_"+newID(), "ses_"+newID()
			s.signIn(session, ownTopic)
			s.isUnfinished(session, replaced)
			s.othersHave(replaced, s.holds(replaced, nil))
			if row.first == "" {
				s.othersHave(replaced, s.holds("ses_foreign", nil))
			}
			s.fanoutReads(session, s.rowOf(session))
			s.fanoutPasses(s.lastNumber())
			s.changeCopy(session, func(copied *stores.ListCopy) { copied.RecordsID = "records-before" })
			require.NoError(t, s.js.PurgeStream(recordsStream, &nats.StreamPurgeRequest{Subject: recordsBucket + "session." + session}))

			word, err := row.does(session, replaced)
			var again *lists.TryAgain
			require.Equal(t, row.first == "", errors.As(err, &again), "%v", err)
			require.Equal(t, row.first, word)
			page := s.mail(session, nil)
			gaps := s.gaps(session)
			require.Len(t, gaps, 1)
			require.Contains(t, toldIn(page), gaps[0].ID)

			word, err = row.does(session, replaced)
			require.NoError(t, err)
			require.Equal(t, row.again, word)
			require.Equal(t, gaps, s.gaps(session))
		})
	}
}
