//go:build natslive

package calls

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/forms"
	"github.com/sjawhar/envoy/internal/catchup/lists"
	"github.com/sjawhar/envoy/internal/catchup/mailrules"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

type letter struct {
	subject, id string
	body        []byte
}

func (s *stocked) letters() (found []letter) {
	s.t.Helper()
	stored, err := testnats.StoredMessages(s.js, bus.Stream)
	require.NoError(s.t, err)
	for _, message := range stored {
		if strings.HasPrefix(message.Subject, native.DeadLetterPrefix) || strings.HasPrefix(message.Subject, native.NoticePrefix) {
			found = append(found, letter{message.Subject, message.Header.Get(nats.MsgIdHdr), message.Data})
		}
	}
	return found
}

func (s *stocked) refusalOf(p *replica, session string, scope native.CanonicalScope, mailbox string, seq uint64) (string, error) {
	s.t.Helper()
	return s.refusalWithin(s.context(), p, session, scope, mailbox, seq)
}

func (s *stocked) refusalWithin(ctx context.Context, p *replica, session string, scope native.CanonicalScope, mailbox string, seq uint64) (string, error) {
	s.t.Helper()
	got, err := p.calls.Refuse(ctx, p.conn, callerOf(s.t, session, scope), native.SessionRefuseRequest{
		MailboxID: mailIdentity, Session: mailbox, Seq: seq,
		Reason: native.SessionRefuseReason{DeadLetterReason: native.DeadLetterReason{Kind: native.RefuseKindUnreadable}},
	})
	return got.Status, err
}

func (s *stocked) refused(session string) []mailrules.RefusalReservation {
	s.t.Helper()
	numbers, err := forms.Numbers(session, s.record(session))
	require.NoError(s.t, err)
	return numbers.Refused
}

func TestARefusalWritesItsThreeStepsInOrder(t *testing.T) {
	r := startRig(t)
	s := stock(r)
	const session = "ses_a"
	s.signIn(session, ownTopic)
	copied := s.holds(session, nil)
	caller := callerOf(t, session, fullScope)
	record, err := native.DeadLetterSubject(session, caller.ContextID)
	require.NoError(t, err)
	notice, err := native.NoticeSubject(contracts.NoProject, sentFrom)
	require.NoError(t, err)
	stopsAt := func(subject string) (string, error) {
		t.Helper()
		stopped := s.losing(subject)
		ctx, cancel := context.WithTimeout(s.context(), 6*time.Second)
		defer cancel()
		return s.refusalWithin(ctx, stopped, session, fullScope, session, copied.Seq)
	}
	var again *lists.TryAgain

	_, err = stopsAt(recordsBucket + "session." + session)
	require.ErrorAs(t, err, &again)
	require.Empty(t, s.refused(session))
	require.Empty(t, s.letters(), "without the word in the record a repeat could not know it")

	_, err = stopsAt(record)
	require.ErrorAs(t, err, &again)
	reserved := s.refused(session)
	require.Len(t, reserved, 1)
	word := reserved[0].Notice
	require.Regexp(t, "^[0-9a-f]{32}$", word)
	require.Equal(t, copied.Seq, reserved[0].Seq)
	require.False(t, reserved[0].Told)
	require.Empty(t, s.letters())

	_, err = stopsAt(notice)
	require.ErrorAs(t, err, &again)
	require.Equal(t, reserved, s.refused(session))
	first := s.letters()
	require.Len(t, first, 1)
	require.Equal(t, record, first[0].subject)
	require.Equal(t, "refusal.catchup."+word, first[0].id)

	_, err = stopsAt(recordsBucket + "session." + session)
	require.ErrorAs(t, err, &again, "both writes stand, but a page would still bring the copy")
	require.Equal(t, reserved, s.refused(session))
	both := s.letters()
	require.Len(t, both, 2)
	require.Equal(t, first[0], both[0])
	require.Equal(t, notice, both[1].subject)
	require.Equal(t, "notice.catchup."+word, both[1].id)
	var told contracts.Envelope
	require.NoError(t, json.Unmarshal(both[1].body, &told))
	require.Equal(t, word, told.EventID)
	require.Zero(t, s.fate(Rejected))

	status, err := s.refusalOf(s.replica, session, fullScope, session, copied.Seq)
	require.NoError(t, err)
	require.Equal(t, native.SessionRefuseStatusRefused, status)
	require.Equal(t, both, s.letters(), "the sender hears once")
	reserved[0].Told = true
	require.Equal(t, reserved, s.refused(session))
	require.Equal(t, 1, s.fate(Rejected))

	records, log := s.last(recordsStream), s.last(bus.Stream)
	status, err = s.refusalOf(s.replica, session, fullScope, session, copied.Seq)
	require.NoError(t, err)
	require.Equal(t, native.SessionRefuseStatusRefused, status)
	require.Equal(t, records, s.last(recordsStream))
	require.Equal(t, log, s.last(bus.Stream))
	require.Equal(t, 1, s.fate(Rejected))
}

func TestARefusalReadsNothingItNeedNotRead(t *testing.T) {
	r := startRig(t)
	s := stock(r)
	const session, another = "ses_a", "ses_x"
	s.listsPrivate("BETA")
	s.signIn(session, ownTopic)
	first := s.holds(session, nil)
	foreign := s.holds(another, nil)
	second := s.holds(session, nil)
	relay := testnats.StartUnansweredRelayOn(t, s.cluster.URLs()[0], "$JS.API.STREAM.MSG.GET."+native.MailboxStream)
	counted := s.equips(s.startReplica(relay.URL()))
	refuses := func(scope native.CanonicalScope, seq uint64, read bool) (string, error) {
		t.Helper()
		relay.Arm(0)
		status, err := s.refusalOf(counted, session, scope, session, seq)
		require.Equal(t, read, relay.Sent() != 0, "whether the copy was read")
		return status, err
	}
	var again *lists.TryAgain

	s.changeRecord(session, func(record *stores.Session) { record.Place = stores.CopyPosition{Seq: first.Seq, LogSeq: first.LogSeq} })
	status, err := refuses(fullScope, first.Seq, false)
	require.NoError(t, err)
	require.Equal(t, native.SessionRefuseStatusNotHere, status)
	_, err = refuses(fullScope, second.Seq+1, false)
	require.ErrorAs(t, err, &again)
	require.ErrorIs(t, err, ErrPlaceTooHigh)

	full := make([]stores.Numbered, 256)
	for i := range full {
		full[i] = stores.Numbered{Seq: second.Seq + 1000 + uint64(i), Notice: newID(), Told: true}
	}
	body, err := stores.EncodeNumbered(full)
	require.NoError(t, err)
	s.changeRecord(session, func(record *stores.Session) { record.Refused = body })
	_, err = refuses(fullScope, second.Seq, false)
	require.ErrorAs(t, err, &again)
	require.Equal(t, "the record has no room for one more refused number", again.Why)
	require.Len(t, s.refused(session), len(full))
	s.changeRecord(session, func(record *stores.Session) { record.Refused = nil })

	reserved := []mailrules.RefusalReservation{{Seq: second.Seq, Notice: newID()}}
	s.changeRecord(session, func(record *stores.Session) {
		record.Fields["later"] = json.RawMessage(`""`)
		taken := *record
		require.NoError(t, putRefused(session, &taken, reserved))
		body, err := stores.EncodeSession(taken)
		require.NoError(t, err)
		record.Fields["later"] = json.RawMessage(`"` + strings.Repeat("x", 344_064-len(body)) + `"`)
	})
	for _, saved := range [][]mailrules.RefusalReservation{nil, reserved} {
		s.changeRecord(session, func(record *stores.Session) { require.NoError(t, putRefused(session, record, saved)) })
		_, err = refuses(fullScope, second.Seq, true)
		require.ErrorAs(t, err, &again)
		require.ErrorIs(t, err, stores.ErrRecordTooLarge)
		require.Len(t, s.refused(session), len(saved), "the number has room, and the word that its sender was told has none")
		require.Empty(t, s.letters(), "nobody is told, neither at the first call nor at a repeat")
	}
	s.changeRecord(session, func(record *stores.Session) { record.Refused = nil; delete(record.Fields, "later") })

	status, err = refuses(fullScope, foreign.Seq, true)
	require.NoError(t, err)
	require.Equal(t, native.SessionRefuseStatusNotHere, status, "the number is another session's copy")

	hidden, shown := s.holdsEvent(session, "BETA").Seq, s.holdsEvent(session, "ALPHA").Seq
	wider := fullScope
	wider.Projects = []string{"ALPHA", "BETA"}
	status, err = refuses(wider, hidden, true)
	require.NoError(t, err)
	require.Equal(t, native.SessionRefuseStatusNotHere, status, "the session's list was judged without the project")
	require.Empty(t, s.refused(session))
	require.Empty(t, s.letters(), "nobody is told")
	status, err = refuses(wider, shown, true)
	require.NoError(t, err)
	require.Equal(t, native.SessionRefuseStatusRefused, status)
	told := s.letters()
	require.Len(t, told, 2)
	require.Equal(t, native.NoticePrefix+"ALPHA."+sentFrom, told[1].subject)
	status, err = refuses(wider, shown, false)
	require.NoError(t, err)
	require.Equal(t, native.SessionRefuseStatusRefused, status, "its sender has been told")

	_, err = s.calls.Refuse(s.context(), s.conn, callerOf(t, session, fullScope), native.SessionRefuseRequest{MailboxID: "mail-x." + lossValue, Session: session, Seq: shown})
	var refused *Refused
	require.ErrorAs(t, err, &refused)
	require.Equal(t, Refused{Code: native.SessionCallRefusalOtherMailbox, MailboxID: mailIdentity}, *refused)
}

func TestARefusalGoesByTheListOfItsAnswer(t *testing.T) {
	r := startRig(t)
	s := stock(r)
	const session = "ses_a"
	s.listsPrivate()
	s.signIn(session, ownTopic)
	open, waits := s.holdsEvent(session, "ALPHA").Seq, s.holdsEvent(session, "ALPHA").Seq
	status, err := s.refusalOf(s.replica, session, fullScope, session, open)
	require.NoError(t, err)
	require.Equal(t, native.SessionRefuseStatusRefused, status, "an event of the session's own project")
	told, refused := s.letters(), s.refused(session)

	relay := testnats.StartUnansweredRelayOn(t, s.cluster.URLs()[0], valueRead+native.MailboxStream)
	slow := s.equips(s.startReplica(relay.URL()))
	release, ctx := make(chan struct{}), s.context()
	relay.HoldNext(release)
	answers := make(chan error, 1)
	go func() {
		_, err := s.refusalWithin(ctx, slow, session, fullScope, session, waits)
		answers <- err
	}()
	testwait.Until(t, "the get of the copy", func() (int, bool) { return relay.Sent(), relay.Sent() != 0 })
	s.unfinishesList()
	close(release)
	var again *lists.TryAgain
	require.ErrorAs(t, testwait.Receive(t, "the refusal", answers), &again)
	require.Equal(t, told, s.letters(), "nobody is told")
	require.Equal(t, refused, s.refused(session))
}

func TestTheSenderOfAnUnreadableCopyHearsOfIt(t *testing.T) {
	r := startRig(t)
	s := stock(r)
	const session = "ses_a"
	s.signIn(session, ownTopic)
	laterKind := func(copied *nats.Msg) { copied.Header[native.HeaderKind] = []string{"later_kind"} }
	noBody := func(copied *nats.Msg) { copied.Data = []byte("no body") }
	tooLarge := func(copied *nats.Msg, seq uint64) {
		copied.Header[native.HeaderKind] = []string{native.SessionMailCopyKindTooLarge}
		copied.Header[native.HeaderLogSeq] = []string{native.FormatSequence(seq)}
	}
	deletionInLog := func(copied *nats.Msg) {
		subject := contracts.LegacyAgentSubject(session)
		stored, err := s.js.PublishMsg(&nats.Msg{Subject: subject, Header: nats.Header{"KV-Operation": {"DEL"}}, Data: []byte(envelopeOn(subject, sentFrom))})
		require.NoError(t, err)
		tooLarge(copied, stored.Sequence)
	}
	var broken uint64
	brokenInLog := func(copied *nats.Msg) {
		subject := contracts.LegacyAgentSubject(session)
		broken = s.putBrokenHeader(subject, envelopeOn(subject, sentFrom))
		tooLarge(copied, broken)
	}
	for _, row := range []struct {
		name    string
		change  func(*nats.Msg)
		told    bool
		project string
	}{
		{"a later kind", laterKind, true, contracts.NoProject},
		{"a damaged body", noBody, true, contracts.NoProject},
		{"a damaged body of a message to a project's role", func(copied *nats.Msg) {
			noBody(copied)
			copied.Header.Set(native.HeaderFirstSubject, contracts.RoleTopicPrefix+"ALPHA.reviewer")
		}, true, "ALPHA"},
		{"a damaged body of a message whose first subject is not known", func(copied *nats.Msg) {
			noBody(copied)
			copied.Header.Set(native.HeaderFirstSubject, native.FirstSubjectUnknown)
		}, true, contracts.NoProject},
		{"a number in a log that is gone", func(copied *nats.Msg) {
			laterKind(copied)
			copied.Header[native.HeaderLogID] = []string{"log-before." + lossValue}
		}, false, ""},
		{"a copy that came as too large, whose message has the header of a deleted key in the log", deletionInLog, true, contracts.NoProject},
		{"a copy that came as too large, whose message has a broken header in the log", brokenInLog, true, contracts.NoProject},
	} {
		before := len(s.letters())
		copied := s.holds(session, row.change)
		status, err := s.refusalOf(s.replica, session, fullScope, session, copied.Seq)
		require.NoError(t, err, row.name)
		require.Equal(t, native.SessionRefuseStatusRefused, status, row.name)
		if broken != 0 {
			require.NoError(t, s.js.DeleteMsg(bus.Stream, broken), "nats.go does not read this message back to letters")
		}
		found := s.letters()[before:]
		require.Len(t, found, map[bool]int{true: 2, false: 1}[row.told], row.name)
		stored, err := native.DecodeDeadLetter(found[0].body)
		require.NoError(t, err, row.name)
		require.Equal(t, copied.Seq, stored.Identity.MailboxSeq, row.name)
		require.Equal(t, "mail-a", stored.MailboxStreamID, row.name)
		if !row.told {
			require.Zero(t, stored.SenderRouting, "%s: the number there is of another message now", row.name)
			continue
		}
		require.Equal(t, native.NoticePrefix+row.project+"."+sentFrom, found[1].subject, row.name)
		require.Equal(t, native.DeadLetterSenderRouting{SessionID: sentFrom, Subject: found[1].subject}, stored.SenderRouting, row.name)
		require.Contains(t, string(found[1].body), contracts.LegacyAgentSubject(session), "%s: the topic is the log's", row.name)
	}
}

func TestTheSenderHearsOfAnUnreadableCopyOfTheLogBeforeThePresentOne(t *testing.T) {
	r := startRig(t)
	s := stock(r)
	const session = "ses_a"
	s.signIn(session, ownTopic)
	laterKind := func(copied *nats.Msg) { copied.Header[native.HeaderKind] = []string{"later_kind"} }
	shared, above := s.holds(session, laterKind), s.holds(session, laterKind)
	s.loses(native.FanoutLossStoreLog, native.FanoutLoss{Value: strings.Repeat("9", 32), Before: lossValue, Through: shared.LogSeq, At: 1, StreamID: "log-a"})

	lettersFor := func(copied native.SessionPlace) int {
		t.Helper()
		before := len(s.letters())
		status, err := s.refusalOf(s.replica, session, fullScope, session, copied.Seq)
		require.NoError(t, err)
		require.Equal(t, native.SessionRefuseStatusRefused, status)
		return len(s.letters()) - before
	}
	require.Equal(t, 2, lettersFor(shared), "the record of the refusal and the notice to the sender")
	require.Equal(t, 1, lettersFor(above), "the number there can be of another message now")
}

func TestARefusalInAReplacedMailboxGoesIntoItsRecord(t *testing.T) {
	r := startRig(t)
	s := stock(r)
	const session, replaced, woken, moved = "ses_a", "ses_b", "ses_c", "ses_d"
	s.signIn(session, ownTopic)
	s.replaces(session, replaced, woken)
	s.plant(moved, s.handover(moved, session, 7))
	s.changeRecord(session, func(record *stores.Session) { record.Unfinished = append(record.Unfinished, moved) })
	passed, open, asleep := s.holds(replaced, nil), s.holds(replaced, nil), s.holds(woken, nil)
	beforeMove := s.holds(moved, nil)
	s.wakes(woken)
	s.changeRecord(replaced, func(record *stores.Session) { record.OthersPlace = json.RawMessage(`{"seq":1,"log_seq":1}`) })
	require.Equal(t, uint64(1), passed.Seq)
	for _, row := range []struct {
		mailbox string
		seq     uint64
		status  string
	}{
		{replaced, passed.Seq, native.SessionRefuseStatusNotHere},
		{woken, asleep.Seq, native.SessionRefuseStatusNotHere},
		{moved, beforeMove.Seq, native.SessionRefuseStatusNotHere},
		{"ses_stranger", open.Seq, native.SessionRefuseStatusNotHere},
		{replaced, open.Seq, native.SessionRefuseStatusRefused},
	} {
		require.Empty(t, s.letters())
		status, err := s.refusalOf(s.replica, session, fullScope, row.mailbox, row.seq)
		require.NoError(t, err)
		require.Equal(t, row.status, status, "%s at %d", row.mailbox, row.seq)
	}
	require.Empty(t, s.refused(session))
	require.Empty(t, s.refused(woken))
	reserved := s.refused(replaced)
	require.Len(t, reserved, 1)
	require.Equal(t, open.Seq, reserved[0].Seq)
	require.True(t, reserved[0].Told)
	stored, err := native.DecodeDeadLetter(s.letters()[0].body)
	require.NoError(t, err)
	require.Equal(t, native.DeadLetterFormInherited, stored.Form)
	require.Equal(t, session, stored.Recipient.SessionID)
}
