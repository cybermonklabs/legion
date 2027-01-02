//go:build natslive

package catchup_test

import (
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/internal/sessionmail"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
)

func TestAnOperatorSeesAndRepairsTheMailOfASession(t *testing.T) {
	const session, replaced, other = "ses_a", "ses_b", "ses_c"
	h := startMailHubWith(t, natsgrant.CatchupStore(), []string{operatorUser()}, everyone)
	h.private("ALPHA", "PRIV")
	r, l, ctx := h.run(runsAs{old: h.box}), h.login(everyone), testwait.Context(t)
	wide := fullScope
	wide.Projects = []string{"ALPHA", "PRIV"}
	s := l.of(session).with(wide)
	for _, each := range []*mailSession{s, l.of(replaced), l.of(other)} {
		each.signIn(ownTopic)
		h.fanoutReads(each.id)
	}
	h.handsOver(replaced, other)
	h.keeps(session, issueEvent("PRIV", `{"title":"a project that the session loses"}`))
	handled := h.fills(session, 9)
	last := handled[len(handled)-1]
	s.confirms(s.upTo(last))
	stood := h.lastEntry(session)
	s = l.of(session)
	s.insists(native.SessionListStatusStored, startOn(&native.SessionListBase{LogID: h.logName(), ListSeq: stood.seq, Write: stood.Write}), r)
	h.fanoutReads(session)
	waits := h.holds(session)

	operator := h.operator()
	reports := func(session string) sessionmail.Report {
		t.Helper()
		report, err := operator.Report(ctx, session)
		require.NoError(t, err)
		return report
	}
	report := reports(session)
	require.Len(t, report.Mailboxes, 1)
	require.EqualValues(t, []uint64{last.Seq, 1, waits.Seq}, []uint64{uint64(*report.Mailboxes[0].Place.Seq), uint64(*report.Mailboxes[0].Waiting), uint64(*report.Mailboxes[0].Oldest.Value.Seq)})
	report = reports(replaced)
	require.EqualValues(t, []string{"replaced", other}, []string{string(report.Reasons[0].Code), string(report.Reasons[0].By)})
	report = reports("ses_never")
	require.EqualValues(t, "report", report.Status, "nobody can say yet that the session is away")
	require.Equal(t, []sessionmail.Word{"presence"}, report.Unread)
	h.putRecord(t, native.ReadServiceRecord{Since: time.Now().Add(-time.Hour), Previous: time.Now().Add(-time.Second)})
	require.EqualValues(t, "not_known_here", reports("ses_never").Status)

	refused := make(chan error, 1)
	agent := connectAs(t, h.url, natsgo.UserInfo(everyone, "session"), natsgo.ErrorHandler(func(_ *natsgo.Conn, _ *natsgo.Subscription, err error) { refused <- err }))
	require.NoError(t, agent.Publish(native.CatchupOperatorReportSubject, nil))
	require.ErrorIs(t, testwait.Receive(t, "an agent's call to be refused", refused), natsgo.ErrPermissionViolation)

	wish := sessionmail.GiveRequest{RequestID: newRequestID(), Session: session, Since: uint64(r.clock.Now().Add(-time.Hour).UnixMilli())}
	marked, err := operator.GiveAgain(ctx, wish)
	require.NoError(t, err)
	require.EqualValues(t, "marked", marked.Mark.Status)
	page := s.hearsOfGaps(r)
	require.Equal(t, []uint64{waits.Seq}, numbersOf(page))
	receipt, again := s.upTo(waits), []uint64(nil)
	for _, copied := range page.GivenAgain {
		require.EqualValues(t, *marked.Mark.GivenAt, copied.GivenAt)
		again = append(again, copied.Seq)
		receipt.GivenAgain = append(receipt.GivenAgain, native.SessionGivenID{Session: session, Seq: copied.Seq, GivenAt: copied.GivenAt})
	}
	require.Equal(t, seqsOf(handled), again, "all but the one of the lost project")
	require.Equal(t, last.Seq, h.recordOf(session).Place.Seq)
	s.confirms(receipt)
	repeated, err := operator.GiveAgain(ctx, wish)
	require.NoError(t, err)
	require.Equal(t, marked.Mark, repeated.Mark)
	require.Empty(t, s.hearsOfGaps(r).GivenAgain, "no copy comes twice for one request")

	above := h.holds(other)
	h.changeRecord(session, func(record *stores.Session) { record.Place = stores.CopyPosition{Seq: above.Seq, LogSeq: above.LogSeq} })
	var codes []string
	for _, reason := range reports(session).Reasons {
		codes = append(codes, string(reason.Code))
	}
	require.Contains(t, codes, "place_wrong")
	set, err := operator.SetPlace(ctx, newRequestID(), session)
	require.NoError(t, err)
	require.EqualValues(t, "set", set.Status)
	page = s.hearsOfGaps(r)
	require.Equal(t, append(seqsOf(handled), waits.Seq), numbersOf(page))
	require.Len(t, page.Gaps, 1)
}

// TestAnOperatorSeesTheMailOfASessionThatIsAway asks for the report of a session that has stopped, while fan-out's own loop copies its mail.
// For a session whose list lacks the topic of these messages nothing waits, and nothing comes.
func TestAnOperatorSeesTheMailOfASessionThatIsAway(t *testing.T) {
	const session, another = "ses_a", "ses_b"
	h := startFullHubWith(t, []string{operatorUser()}, session, another)
	h.follows(session, another)
	h.session(session).comesToStand(h.service)
	h.leaves(session)
	h.forgetsThePresenceOf(session)
	said := []string{"text " + newRequestID()}
	first := h.logs(eventOf("ALPHA", h.issues[session], `{"title":"`+said[0]+`"}`))
	for range 9 {
		said = append(said, h.tells(h.issues[session]))
	}
	h.passesAll()

	operator := h.operator()
	report, err := operator.Report(testwait.Context(t), session)
	require.NoError(t, err)
	require.Empty(t, report.Unread)
	require.Equal(t, []sessionmail.Reason{{Code: "away"}}, report.Reasons)
	require.Len(t, report.Mailboxes, 1)
	waits := report.Mailboxes[0]
	require.EqualValues(t, len(said), *waits.Waiting)
	require.False(t, *waits.WaitingIsLeast)
	require.EqualValues(t, first, *waits.Oldest.Value.LogSeq)
	require.EqualValues(t, h.storedAt(first).UnixMilli(), *waits.Oldest.Value.FirstAt)
	report, err = operator.Report(testwait.Context(t), another)
	require.NoError(t, err)
	require.Empty(t, report.Unread)
	require.Len(t, report.Mailboxes, 1)
	require.Zero(t, *report.Mailboxes[0].Waiting)
	require.Equal(t, sessionmail.Nullable[sessionmail.Copy]{Present: true}, report.Mailboxes[0].Oldest)

	h.comesBack(session)
	require.Equal(t, said, textsOf(h.hears(session).copies[session]))
	require.Empty(t, h.hears(another).copies)
}

func operatorUser() string {
	return userEntry("operator", "operator", natsgrant.Operator(natsgrant.OperatorPhaseReleased))
}

func (h *mailHub) operator() *sessionmail.Client {
	h.t.Helper()
	return operatorOver(connectAs(h.t, h.url, natsgo.UserInfo("operator", "operator"), natsgo.CustomInboxPrefix(natsgrant.CatchupOperatorInbox)))
}

func (h *mailHub) forgetsThePresenceOf(session string) {
	h.t.Helper()
	key, err := native.PresenceKeySubject(session, "instance-"+session)
	require.NoError(h.t, err)
	require.NoError(h.t, h.stored.PurgeStream(presenceStream, &natsgo.StreamPurgeRequest{Subject: key}))
	h.store.AwaitReplicated(h.t, presenceStream)
}
