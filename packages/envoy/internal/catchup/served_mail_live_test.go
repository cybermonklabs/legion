//go:build natslive

package catchup_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/stores"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

type fed struct {
	h         *hub
	session   string
	contextID string
	replies   string
	answers   chan *natsgo.Msg
	row       native.FanoutRow
}

func (h *hub) feed(t *testing.T, session string) *fed {
	t.Helper()
	h.follow(t, session, "", 0)
	f := &fed{h: h, session: session, answers: make(chan *natsgo.Msg, 8)}
	stored, err := h.js.Stream(testnats.Context(t), "KV_"+native.FanoutBucket)
	require.NoError(t, err)
	row, err := stored.GetLastMsgForSubject(testnats.Context(t), rowKey(t, session))
	require.NoError(t, err)
	f.row, err = native.DecodeFanoutRow(row.Data)
	require.NoError(t, err)
	f.contextID, err = followerScope.ContextID(session)
	require.NoError(t, err)
	record, err := stores.EncodeSession(stores.Session{
		MailboxID: mailName, LogID: logName, RecordsID: recordsID, FanoutID: fanoutID, StatedRecordsID: recordsID, ContextID: f.contextID,
	})
	require.NoError(t, err)
	h.put(t, recordsKey+"session."+session, record)
	f.replies, err = native.SessionServiceReplyPrefix(session, f.contextID)
	require.NoError(t, err)
	_, err = h.admin.ChanSubscribe(f.replies+".>", f.answers)
	require.NoError(t, err)
	return f
}

func (f *fed) gets(t *testing.T, text string, stoodFor time.Duration) (native.SessionPlace, string) {
	t.Helper()
	subject := contracts.LegacyAgentSubject(f.session)
	envelope := fmt.Sprintf(`{"event_id":"event-1","source":"agent","source_event_id":"s-1","topic":%q,"dedupe_key":"key-1","issued_at":1798387100000,"payload_summary":"a summary","payload":%q,"trace_id":"trace-1","sender":{"session_id":"ses_sender","title":""}}`, subject, text)
	logged, err := f.h.js.Publish(testnats.Context(t), subject, []byte(envelope))
	require.NoError(t, err)
	now := time.Now()
	body, err := native.CopyBody{
		FirstAt: uint64(now.UnixMilli()), PublicationDigest: strings.Repeat("b", 64), Publisher: native.CopyPublisherAgent,
		MentionDedupeKeys: map[string]string{}, OriginSubject: subject, Body: envelope,
	}.Encode(native.SessionMailCopyKindMessage)
	require.NoError(t, err)
	header, err := native.CopyHeader{
		MailboxID: mailName, MailboxBefore: f.row.Copy, LogID: logName, LogSeq: logged.Sequence, ListSeq: f.row.List.LogSeq,
		MessageID: strings.Repeat("a", 64), Kind: native.SessionMailCopyKindMessage, LogTime: now.Add(-stoodFor).UnixNano(),
	}.Encode()
	require.NoError(t, err)
	box, err := native.SessionMailboxSubject(f.session, f.contextID)
	require.NoError(t, err)
	stored, err := f.h.js.PublishMsg(testnats.Context(t), &natsgo.Msg{Subject: box, Header: header, Data: body})
	require.NoError(t, err)
	require.Equal(t, native.MailboxStream, stored.Stream)
	f.row.Steps = append([]uint64{f.row.Copy}, f.row.Steps...)
	f.row.Copy, f.row.MailboxID, f.row.MessageID, f.row.StoredAt = stored.Sequence, mailName, strings.Repeat("a", 64), now.UnixNano()
	f.row.LogSeq, f.row.LogTime = logged.Sequence, now.UnixNano()
	f.h.putFanout(t, rowKey(t, f.session), f.row.Encode)
	f.h.fanoutPasses(t, logged.Sequence)
	return native.SessionPlace{Seq: stored.Sequence, LogID: logName, LogSeq: logged.Sequence}, envelope
}

func called[Result any](t *testing.T, f *fed, verb, id string, body []byte, err error, decode func([]byte) (native.SessionCallAnswer[Result], error)) Result {
	t.Helper()
	require.NoError(t, err)
	postCall(t, f.h.admin, followerScope, verb, f.session, body)
	msg := testwait.Receive(t, "the answer to "+verb, f.answers)
	require.Equal(t, f.replies+"."+id, msg.Subject)
	answer, err := decode(msg.Data)
	require.NoError(t, err)
	require.Nil(t, answer.Refusal, verb)
	return *answer.Result
}

func (f *fed) mail(t *testing.T, after map[string]uint64) native.SessionMailPage {
	t.Helper()
	request := native.SessionMailRequest{RequestID: newRequestID(), After: after}
	if after != nil {
		request.MailboxID = mailName
	}
	body, err := native.EncodeSessionMailRequest(request)
	return called(t, f, native.SessionCallVerbMail, request.RequestID, body, err, native.DecodeSessionMailAnswer)
}

func bodiesOf(page native.SessionMailPage) (bodies []string) {
	for _, copied := range page.Copies {
		bodies = append(bodies, copied.Body)
	}
	return bodies
}

func TestASessionReadsConfirmsAndRefusesItsMail(t *testing.T) {
	t.Parallel()
	h, auth := startHubWithAuth(t, natsgrant.MailLoginLife)
	mailStores(t, h, h)
	f := h.feed(t, "ses_reads")
	first, firstText := f.gets(t, "the first", time.Hour)
	second, secondText := f.gets(t, "the second", 0)
	r := startWithoutDuties(t, h.url)
	h.store.AwaitInterest(t, callSubject(t, f))

	page := f.mail(t, nil)
	require.Equal(t, []string{firstText, secondText}, bodiesOf(page), "%s", r.logs)
	require.Equal(t, map[string]native.SessionPlace{f.session: second}, page.Through)
	require.Zero(t, page.RetryAfterMs)

	receipt := native.SessionReceiptRequest{RequestID: newRequestID(), MailboxID: mailName, LogID: logName, Places: map[string]native.SessionPlace{f.session: first}}
	body, err := native.EncodeSessionReceiptRequest(receipt)
	places := called(t, f, native.SessionCallVerbReceipt, receipt.RequestID, body, err, native.DecodeSessionReceiptAnswer)
	require.Equal(t, map[string]native.SessionPlace{f.session: first}, places.Places)

	require.Equal(t, []string{secondText}, bodiesOf(f.mail(t, nil)))
	require.Equal(t, []string{firstText, secondText}, bodiesOf(f.mail(t, map[string]uint64{f.session: 0})))

	refusal := native.SessionRefuseRequest{RequestID: newRequestID(), MailboxID: mailName, Session: f.session, Seq: second.Seq, Reason: native.SessionRefuseReason{DeadLetterReason: native.DeadLetterReason{Kind: native.RefuseKindHostRefused}}}
	body, err = native.EncodeSessionRefuseRequest(refusal)
	refused := called(t, f, native.SessionCallVerbRefuse, refusal.RequestID, body, err, native.DecodeSessionRefuseAnswer)
	require.Equal(t, native.SessionRefuseStatusRefused, refused.Status)
	notice, err := native.NoticeSubject(contracts.NoProject, "ses_sender")
	require.NoError(t, err)
	log, err := h.js.Stream(testnats.Context(t), bus.Stream)
	require.NoError(t, err)
	_, err = log.GetLastMsgForSubject(testnats.Context(t), notice)
	require.NoError(t, err, "the sender hears of the refusal")
	require.Empty(t, f.mail(t, nil).Copies)

	for series, want := range map[string]float64{
		calledWith(native.SessionCallVerbMail, "page"):         4,
		calledWith(native.SessionCallVerbMail, "no_known_end"): 0,
		calledWith(native.SessionCallVerbReceipt, "stored"):    1,
		calledWith(native.SessionCallVerbRefuse, "refused"):    1,
		`envoy_catchup_copies_total{what="confirmed"}`:         1,
		`envoy_catchup_copies_total{what="repeated"}`:          1,
		`envoy_catchup_copies_total{what="refused"}`:           1,
		"envoy_catchup_answers_refused_total":                  0,
	} {
		require.Equal(t, want, r.metric(t, series), series)
	}
	require.GreaterOrEqual(t, r.metric(t, `envoy_catchup_copies_total{what="read_later"}`), 2.0, "two pages read the first")
	require.Equal(t, 1, auth.logins(natsgrant.KindCatchupAnswer))
	require.NotContains(t, r.logs.String(), "the first")
}

func callSubject(t *testing.T, f *fed) string {
	t.Helper()
	subject, err := native.SessionServiceSubject(native.SessionCallVerbMail, f.session, f.contextID)
	require.NoError(t, err)
	return subject
}
