//go:build natslive

package calls

import (
	"strconv"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/mailrules"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/stores"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func TestTheOldestOwedCopy(t *testing.T) {
	r := startRig(t)
	s := stock(r)
	const quiet, one, busy, damaged, long, gap, successor, replaced = "ses_a", "ses_b", "ses_c", "ses_d", "ses_e", "ses_f", "ses_g", "ses_h"
	now := time.Unix(testwait.Now().Unix(), 0)
	gets := func(session string, minutes int) uint64 {
		t.Helper()
		at := strconv.FormatInt(now.Add(-time.Duration(minutes)*time.Minute).UnixNano(), 10)
		return s.holds(session, func(message *nats.Msg) { message.Header.Set(native.HeaderLogTime, at) }).Seq
	}
	type has = map[string]uint64
	looks := func(session string, programs ...has) *Owed {
		t.Helper()
		found, err := s.calls.OldestOwed(s.context(), s.conn, session, programs)
		require.NoError(t, err)
		return found
	}
	owes := func(mailbox string, behind, seq uint64, minutes int) *Owed {
		return &Owed{Mailbox: mailbox, Behind: behind, Seq: seq, StoredAt: now.Add(-time.Duration(minutes) * time.Minute)}
	}
	changes := func(session string, change func(*mailrules.MailboxNumbers)) {
		t.Helper()
		s.changeRecord(session, func(record *stores.Session) { require.NoError(t, changeNumbers(session, record, change)) })
	}
	handled := func(session string, seq uint64) {
		t.Helper()
		changes(session, func(numbers *mailrules.MailboxNumbers) {
			numbers.Place = mailrules.Position{Seq: seq, LogID: logIdentity, LogSeq: 1}
		})
	}

	require.Nil(t, looks(quiet, nil))

	s.signIn(one, ownTopic)
	only := gets(one, 20)
	took := s.watch()
	require.Equal(t, owes(one, 0, only, 20), looks(one, nil))
	require.Equal(t, asked{8, map[string]int{native.MailboxStream: 1}, 2}, took(), "the reads of a look that finds a copy")
	require.Nil(t, looks(one), "no program is there that could take it")
	require.Nil(t, looks(one, has{one: only}))
	require.Nil(t, looks(one, has{one: only}, nil), "one of two programs has it")
	require.Equal(t, owes(one, 0, only, 20), looks(one, has{quiet: only}))

	var of []uint64
	for i := range 17 {
		of = append(of, gets(busy, 40-i))
	}
	require.Equal(t, owes(busy, of[14], of[15], 25), looks(busy, has{busy: of[14]}))
	require.Nil(t, looks(busy, has{busy: of[15]}), "a library gives its host no more than 16")
	require.Nil(t, looks(busy, has{busy: of[15]}, has{busy: of[15]}))
	require.Equal(t, owes(busy, of[15], of[16], 24), looks(busy, has{busy: of[15]}, nil), "the other program could take it")
	handled(busy, of[0])
	require.Equal(t, owes(busy, of[15], of[16], 24), looks(busy, has{busy: of[15]}), "it has confirmed the first")
	handled(busy, of[15])
	require.Equal(t, owes(busy, of[15], of[16], 24), looks(busy, nil))

	refused, noted, lost, last := gets(damaged, 40), gets(damaged, 39), gets(damaged, 38), gets(damaged, 37)
	changes(damaged, func(numbers *mailrules.MailboxNumbers) {
		numbers.Refused = []mailrules.RefusalReservation{{Seq: refused, Notice: newID(), Told: true}}
		numbers.NotedLost = []mailrules.NumberRange{{From: noted, To: noted}}
	})
	require.Equal(t, owes(damaged, 0, lost, 38), looks(damaged, nil))
	require.NoError(t, s.js.DeleteMsg(native.MailboxStream, lost))
	require.Equal(t, owes(damaged, 0, last, 37), looks(damaged, nil))

	first, second, third := gets(long, 40), gets(long, 39), gets(long, 38)
	row := s.rowOf(long)
	row.Steps = []uint64{second}
	s.putRow(long, row)
	require.Equal(t, owes(long, 0, third, 38), looks(long, nil))
	require.Nil(t, looks(long, has{long: first}), "nobody knows how many it has below the row")
	handled(long, first)
	require.Equal(t, owes(long, first, third, 38), looks(long, has{long: first}))

	written := s.holdsGap(gap, 1)
	found := looks(gap, nil)
	require.Equal(t, written, found.Seq)
	require.WithinDuration(t, testwait.Now(), found.StoredAt, time.Minute, "a gap has no message in the log")

	own, inherited := gets(successor, 20), gets(replaced, 30)
	s.replaces(successor, replaced, busy)
	require.Nil(t, looks(replaced, nil), "its successor reads its mail")
	require.Equal(t, owes(busy, of[15], of[16], 24), looks(successor, has{replaced: inherited}))
	require.Equal(t, owes(replaced, 0, inherited, 30), looks(successor, nil))
	require.Equal(t, owes(successor, 0, own, 20), looks(successor, has{replaced: inherited, busy: of[16]}))
	changes(busy, func(numbers *mailrules.MailboxNumbers) { numbers.Place = mailrules.Position{} })
	require.Nil(t, looks(successor, has{replaced: inherited, busy: of[14]}), "it has 16 of two mailboxes")
	require.Equal(t, owes(replaced, 0, inherited, 30), looks(successor, has{busy: of[14]}))
}
