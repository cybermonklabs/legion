package catchup_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/calls"
	"github.com/sjawhar/envoy/internal/catchup/lists"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/sessionmail"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/presence"
)

func answersTheOperator() *fakeCalls {
	return &fakeCalls{
		report: func(session string, stopped lists.Case) (calls.Report, error) {
			report := calls.Report{Status: calls.StatusReport, Session: session, At: 1, Reasons: []calls.ReportReason{}, Unread: []string{}}
			if stopped != "" {
				report.Reasons = append(report.Reasons, calls.ReportReason{Code: string(stopped)})
			}
			return report, nil
		},
		again: func(request calls.GiveAgainRequest) (calls.Given, error) {
			if request.Mailbox != "" {
				return calls.Given{Status: "replaced", By: request.Mailbox}, nil
			}
			return calls.Given{Status: "marked", GivenAt: 1, From: 2, To: uint64(request.Since), EndsOpen: new(bool)}, nil
		},
		place: func(string) (calls.PlaceSet, error) {
			return calls.PlaceSet{Status: "set", Place: &calls.ReportPlace{Seq: 4}}, nil
		},
	}
}

func (b *bench) operator(t *testing.T) *sessionmail.Client {
	t.Helper()
	return operatorOver(testnats.Connect(t, b.conn.ConnectedUrl(), natsgo.CustomInboxPrefix(natsgrant.CatchupOperatorInbox)))
}

func operatorOver(conn *natsgo.Conn) *sessionmail.Client {
	return sessionmail.NewClient(func(ctx context.Context, subject string, raw []byte) ([]byte, error) {
		msg, err := conn.RequestWithContext(ctx, subject, raw)
		if err != nil {
			return nil, err
		}
		return msg.Data, nil
	})
}

func requireAskAgain(t *testing.T, err error) {
	t.Helper()
	var failure *sessionmail.Failure
	require.ErrorAs(t, err, &failure)
	require.Equal(t, sessionmail.Refusal, failure.Kind)
	require.EqualValues(t, native.SessionCallRefusalUnavailable, failure.Code)
	requireWait(t, uint64(*failure.RetryAfterMS), calls.RetryMin, calls.RetryMax)
}

func TestTheClientReadsEachAnswer(t *testing.T) {
	t.Parallel()
	b := startBench(t, benchWith{calls: answersTheOperator()})
	operator, ctx := b.operator(t), testwait.Context(t)

	report, err := operator.Report(ctx, benchSession)
	require.NoError(t, err)
	require.EqualValues(t, benchSession, report.Session)
	require.Empty(t, report.Reasons)
	outcome, err := operator.GiveAgain(ctx, sessionmail.GiveRequest{RequestID: benchID(), Session: benchSession, Since: 7})
	require.NoError(t, err)
	require.EqualValues(t, 7, *outcome.Mark.To)
	require.NoError(t, outcome.ReportErr)
	outcome, err = operator.GiveAgain(ctx, sessionmail.GiveRequest{RequestID: benchID(), Session: benchSession, Mailbox: "ses_old", Since: 7})
	require.NoError(t, err)
	require.EqualValues(t, "ses_old", outcome.Mark.By)
	set, err := operator.SetPlace(ctx, benchID(), benchSession)
	require.NoError(t, err)
	require.EqualValues(t, 4, *set.Place.Seq)
	for series, n := range map[string]float64{
		calledWith("report", "report"): 2, calledWith("give_again", "marked"): 1, calledWith("give_again", "replaced"): 1, calledWith("set_place", "set"): 1,
	} {
		b.awaitMetric(t, series, n)
	}

	b.calls.place = func(string) (calls.PlaceSet, error) { return calls.PlaceSet{}, errors.New("a fault") }
	_, err = operator.SetPlace(ctx, benchID(), benchSession)
	requireAskAgain(t, err)
	b.awaitMetric(t, calledWith("set_place", native.SessionCallRefusalUnavailable), 1)
}

func TestAnOperatorsCallOfAWrongFormIsNotCarriedOut(t *testing.T) {
	t.Parallel()
	b := startBench(t, benchWith{calls: answersTheOperator()})
	answers := make(chan *natsgo.Msg, 64)
	_, err := b.conn.ChanSubscribe(natsgrant.OperatorInbox+".>", answers)
	require.NoError(t, err)
	id := benchID()
	asks := func(subject, reply, request string) {
		t.Helper()
		require.NoError(t, b.conn.PublishMsg(&natsgo.Msg{Subject: subject, Reply: reply, Data: fmt.Appendf(nil, request, id)}))
	}
	const own = `{"request_id":"%s","session":"ses_c","since":7}`
	replies := natsgrant.CatchupOperatorInbox + "."
	for call, subject := range map[string]string{
		"report": native.CatchupOperatorReportSubject, "give_again": native.CatchupOperatorGiveAgainSubject, "set_place": native.CatchupOperatorSetPlaceSubject,
	} {
		for _, reply := range []string{"", natsgrant.OperatorInbox + ".elsewhere", b.replies + "." + id} {
			asks(subject, reply, own)
		}
		b.awaitMetric(t, calledWith(call, "no_reply_address"), 3)
		asks(subject, replies+"a", `{"session":"ses_c","since":7,"id":"%s"}`)
		b.awaitMetric(t, calledWith(call, "no_request_id"), 1)
		asks(subject, replies+call, `{"request_id":"%s","session":"ses.c","since":7}`)
		answer := testwait.Receive(t, "the first answer", answers)
		require.Equal(t, replies+call, answer.Subject)
		require.JSONEq(t, `{"request_id":"`+id+`","refusal":{"code":"bad_request"}}`, string(answer.Data))
	}
	for _, request := range []string{
		`{"request_id":"%s","session":"ses_c"}`, `{"request_id":"%s","session":"ses_c","since":9007199254740992}`,
		`{"request_id":"%s","session":"ses_c","since":"7"}`, `{"request_id":"%s","session":"ses_c","since":7,"mailbox":"a b"}`,
	} {
		asks(native.CatchupOperatorGiveAgainSubject, replies+"b", request)
		var answer struct{ Refusal struct{ Code string } }
		require.NoError(t, json.Unmarshal(testwait.Receive(t, "the refusal", answers).Data, &answer))
		require.Equal(t, native.SessionCallRefusalBadRequest, answer.Refusal.Code, request)
	}
	require.Empty(t, b.answers, "an answer to a session")
	require.Zero(t, b.calls.asked.Load())
}

func TestAReportSaysThatNoMailGoesOutWithoutAKnownEnd(t *testing.T) {
	t.Parallel()
	b := startBench(t, benchWith{calls: answersTheOperator(), prepare: func(s *catchup.Service) {
		s.EndsBy(func() (time.Duration, error) { return 0, errors.New("no answer") })
	}})
	report, err := b.operator(t).Report(testwait.Context(t), benchSession)
	require.NoError(t, err)
	require.Len(t, report.Reasons, 1)
	require.EqualValues(t, calls.NoConnectionEnd, report.Reasons[0].Code)
}

func TestAnOperatorHearsWithinTenSeconds(t *testing.T) {
	t.Parallel()
	entered, hung := make(chan struct{}), make(chan struct{})
	hangs := answersTheOperator()
	hangs.report = func(string, lists.Case) (calls.Report, error) {
		close(entered)
		<-hung
		return calls.Report{}, nil
	}
	b := startBench(t, benchWith{calls: hangs})
	defer close(hung)
	until := b.clock.Now().Add(callLimit)
	heard, operator := make(chan error, 1), b.operator(t)
	go func() {
		_, err := operator.Report(testwait.Context(t), benchSession)
		heard <- err
	}()
	testwait.Receive(t, "the report to be read", entered)
	b.clock.AwaitArmedAt(t, "the call's limit", until)
	b.clock.Advance(callLimit)
	requireAskAgain(t, testwait.Receive(t, "the answer", heard))
}

func TestACallThatFindsNoPlaceHearsWithinTenSeconds(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ verb, subject, replies, request string }{
		{"report", native.CatchupOperatorReportSubject, natsgrant.CatchupOperatorInbox + ".", `{"request_id":"%s","session":"ses_c"}`},
		{"set_place", native.CatchupOperatorSetPlaceSubject, natsgrant.CatchupOperatorInbox + ".", `{"request_id":"%s","session":"ses_c"}`},
		{"move_end", native.CatchupMoveEndPrefix + benchSession, natsgrant.CatchupSessionMoveInbox + ".", `{"request_id":"%s","move":7}`},
	} {
		t.Run(row.verb, func(t *testing.T) {
			t.Parallel()
			b := startBench(t, benchWith{calls: answersTheOperator()})
			defer b.service.FillCalls(row.verb)()
			answers := make(chan *natsgo.Msg, 2)
			_, err := b.conn.ChanSubscribe(row.replies+">", answers)
			require.NoError(t, err)
			until := b.clock.Now().Add(callLimit)
			for range 2 {
				id := benchID()
				require.NoError(t, b.conn.PublishMsg(&natsgo.Msg{Subject: row.subject, Reply: row.replies + id, Data: fmt.Appendf(nil, row.request, id)}))
			}
			b.clock.AwaitArmedCountAt(t, "the limit of each call", until, 2)
			b.clock.Advance(callLimit)
			for range 2 {
				var answer struct{ Refusal struct{ Code string } }
				require.NoError(t, json.Unmarshal(testwait.Receive(t, "the answer", answers).Data, &answer))
				require.Equal(t, native.SessionCallRefusalUnavailable, answer.Refusal.Code)
			}
			require.Zero(t, b.calls.asked.Load())
			b.awaitMetric(t, fmt.Sprintf(`envoy_catchup_calls_total{call=%q,outcome="unavailable",cause="no_turn"}`, row.verb), 2)
		})
	}
}

func TestAReportHearsOfEachProgram(t *testing.T) {
	t.Parallel()
	now := time.Now()
	entry := func(ago time.Duration, mail *native.PresenceMail) presence.PresenceEntry {
		return presence.PresenceEntry{StoredAt: now.Add(-ago), Record: &native.Presence{Mail: mail}}
	}
	seen := func(last time.Duration, entries ...presence.PresenceEntry) presence.Seen {
		return presence.Seen{SessionPresence: presence.SessionPresence{Entries: entries}, Last: now.Add(-last)}
	}
	reads := &native.PresenceMail{MailboxID: "m1", AtHost: map[string]uint64{benchSession: 9}}
	require.Equal(t, calls.Heard{AbsenceKnown: true}, catchup.ProgramsOf(presence.Seen{}, true, now))
	require.Equal(t, calls.Heard{Last: now.Add(-time.Second), Programs: []calls.Program{
		{ReadsMail: true, MailboxID: "m1", AtHost: reads.AtHost}, {}, {},
	}}, catchup.ProgramsOf(seen(time.Second,
		entry(time.Second, reads), entry(session.LiveWindow, nil), presence.PresenceEntry{StoredAt: now.Add(-time.Minute)}, entry(session.LiveWindow+time.Millisecond, reads),
	), false, now))
	require.Equal(t, calls.Heard{AbsenceKnown: true, Last: now.Add(-time.Minute), Stopped: true}, catchup.ProgramsOf(seen(time.Minute, entry(time.Hour/2, reads)), true, now),
		"one program ended by itself after another had crashed")
}
