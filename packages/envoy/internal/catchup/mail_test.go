package catchup_test

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/calls"
	"github.com/sjawhar/envoy/internal/catchup/lists"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/rolecaller"
)

const (
	benchMailbox = "mail-a.1"
	benchLog     = "log-a.1"
	benchText    = "the text of a copy"
)

var (
	benchThrough = map[string]native.SessionPlace{benchSession: {Seq: 4, LogID: benchLog, LogSeq: 9}}
	benchPage    = native.SessionMailPage{MailboxID: benchMailbox, LogID: benchLog, Through: benchThrough, Copies: []native.SessionMailCopy{{
		Session: benchSession, Seq: 4, LogID: benchLog, LogSeq: 9, ListSeq: 1, MessageID: strings.Repeat("a", 64), Kind: native.SessionMailCopyKindMessage,
		HandledElsewhere: native.SessionHandledElsewhereNo, FirstAt: 1, PublicationDigest: strings.Repeat("b", 64), Publisher: "agent",
		MentionDedupeKeys: map[string]string{}, OriginSubject: "notifications.agent." + benchSession, Body: benchText,
	}}}
	benchPlaces  = native.SessionPlaces{MailboxID: benchMailbox, LogID: benchLog, Places: benchThrough}
	benchRefused = native.SessionRefuseResult{Status: native.SessionRefuseStatusRefused}
)

func askingForItsEnd() natsgrant.Permissions {
	grant := natsgrant.CatchupAnswer()
	grant.Publish = append(slices.Clone(grant.Publish), natsgrant.LoginSubject)
	return grant
}

func givesMail() *fakeCalls {
	return &fakeCalls{
		list: func(calls.Caller, native.SessionListRequest, func() error) (native.SessionListResult, error) {
			return listEnded, nil
		},
		mail: func(calls.Caller, native.SessionMailRequest) (native.SessionMailPage, error) { return benchPage, nil },
		receipt: func(calls.Caller, native.SessionReceiptRequest) (native.SessionPlaces, error) {
			return benchPlaces, nil
		},
		refuse: func(calls.Caller, native.SessionRefuseRequest) (native.SessionRefuseResult, error) {
			return benchRefused, nil
		},
		stands: func(string) (native.HeartbeatMail, error) { return native.HeartbeatMail{}, errors.New("a fault") },
	}
}

func bodyOf(t *testing.T, verb, session, id string) []byte {
	t.Helper()
	var body []byte
	var err error
	switch verb {
	case native.SessionCallVerbMail:
		body, err = native.EncodeSessionMailRequest(native.SessionMailRequest{RequestID: id})
	case native.SessionCallVerbReceipt:
		body, err = native.EncodeSessionReceiptRequest(native.SessionReceiptRequest{RequestID: id, MailboxID: benchMailbox, LogID: benchLog, Places: benchThrough})
	case native.SessionCallVerbRefuse:
		body, err = native.EncodeSessionRefuseRequest(native.SessionRefuseRequest{
			RequestID: id, MailboxID: benchMailbox, Session: session, Seq: 4, Reason: native.SessionRefuseReason{DeadLetterReason: native.DeadLetterReason{Kind: native.RefuseKindHostRefused}},
		})
	case native.SessionCallVerbRead:
		body, err = native.EncodeSessionReadRequest(native.SessionReadRequest{RequestID: id, Topic: "notifications.dispatch.issue.ALPHA.>", Limit: 50})
	default:
		t.Fatalf("no request of the verb %s", verb)
	}
	require.NoError(t, err)
	return body
}

func postCall(t *testing.T, conn *natsgo.Conn, scope native.CanonicalScope, verb, session string, body []byte) {
	t.Helper()
	contextID, err := scope.ContextID(session)
	require.NoError(t, err)
	subject, err := native.SessionServiceSubject(verb, session, contextID)
	require.NoError(t, err)
	require.NoError(t, conn.PublishMsg(&natsgo.Msg{
		Subject: subject, Data: body, Header: natsgo.Header{rolecaller.AuthorityHeader: {stating(t, native.RoleRequestAuthority{Scope: &scope})}},
	}))
}

func (b *bench) call(t *testing.T, verb, session string) (id string) {
	t.Helper()
	id = benchID()
	postCall(t, b.conn, benchScope, verb, session, bodyOf(t, verb, session, id))
	return id
}

func hear[Result any](t *testing.T, b *bench, id string, decode func([]byte) (native.SessionCallAnswer[Result], error)) native.SessionCallAnswer[Result] {
	t.Helper()
	answer, err := decode(b.answer(t, id))
	require.NoError(t, err)
	require.Equal(t, id, answer.RequestID)
	return answer
}

func (b *bench) mail(t *testing.T) native.SessionCallAnswer[native.SessionMailPage] {
	t.Helper()
	return hear(t, b, b.call(t, native.SessionCallVerbMail, benchSession), native.DecodeSessionMailAnswer)
}

func (b *bench) receipt(t *testing.T) native.SessionCallAnswer[native.SessionPlaces] {
	t.Helper()
	return hear(t, b, b.call(t, native.SessionCallVerbReceipt, benchSession), native.DecodeSessionReceiptAnswer)
}

func (b *bench) refuse(t *testing.T) native.SessionCallAnswer[native.SessionRefuseResult] {
	t.Helper()
	return hear(t, b, b.call(t, native.SessionCallVerbRefuse, benchSession), native.DecodeSessionRefuseAnswer)
}

func calledWith(verb, outcome string) string {
	return fmt.Sprintf("envoy_catchup_calls_total{call=%q,outcome=%q}", verb, outcome)
}

func requireText(t *testing.T, answer native.SessionCallAnswer[native.SessionMailPage]) {
	t.Helper()
	require.Nil(t, answer.Refusal)
	require.Len(t, answer.Result.Copies, 1)
	require.Equal(t, benchText, answer.Result.Copies[0].Body)
}

const (
	soonMin = time.Second
	soonMax = 2 * time.Second
)

func requireNoText(t *testing.T, answer native.SessionCallAnswer[native.SessionMailPage]) {
	t.Helper()
	requireNoTextFor(t, answer, calls.RetryMin, calls.RetryMax)
}

func requireNoTextFor(t *testing.T, answer native.SessionCallAnswer[native.SessionMailPage], least, most time.Duration) {
	t.Helper()
	require.Nil(t, answer.Result)
	require.Equal(t, native.SessionCallRefusalUnavailable, answer.Refusal.Code)
	requireWait(t, answer.Refusal.RetryAfterMs, least, most)
}

func reconnect(t *testing.T, conn *natsgo.Conn) {
	t.Helper()
	before := conn.Stats().Reconnects
	require.NoError(t, conn.ForceReconnect())
	testwait.Until(t, "the login to be back", func() (uint64, bool) {
		now := conn.Stats().Reconnects
		return now, now > before && conn.IsConnected()
	})
	require.NoError(t, conn.FlushWithContext(testnats.Context(t)))
}

var (
	answeringLogin     = (*catchup.Service).AnsweringLogin
	storageLogin       = (*catchup.Service).StorageLogin
	nativeStorageLogin = (*catchup.Service).NativeStorageLogin
)

func TestATextGoesOutOnlyOnItsConnection(t *testing.T) {
	t.Parallel()
	ends := func(_ *testing.T, conn *natsgo.Conn) { conn.Close() }
	staysAway := func(t *testing.T, conn *natsgo.Conn) { require.False(t, conn.IsConnected()) }
	type row struct {
		what        string
		login       func(*catchup.Service) *natsgo.Conn
		meets       func(*testing.T, *natsgo.Conn)
		least, most time.Duration
	}
	for name, servers := range map[string]struct {
		twoSets bool
		rows    []row
	}{
		"one set": {false, []row{
			{what: "nothing"},
			{"a reconnect of the answering login", answeringLogin, reconnect, soonMin, soonMax},
			{"a reconnect of the storage login", storageLogin, reconnect, soonMin, soonMax},
			{what: "nothing after both"},
			{"the end of the storage login", storageLogin, ends, soonMin, soonMax},
			{"a storage login that stays away", storageLogin, staysAway, calls.RetryMin, calls.RetryMax},
		}},
		"two sets": {true, []row{
			{what: "nothing"},
			{"a reconnect of the answering login", answeringLogin, reconnect, soonMin, soonMax},
			{"a reconnect of the storage login", storageLogin, reconnect, soonMin, soonMax},
			{"a reconnect of the native storage login", nativeStorageLogin, reconnect, soonMin, soonMax},
			{what: "nothing after all three"},
			{"the end of the storage login", storageLogin, ends, soonMin, soonMax},
			{"a storage login that stays away", storageLogin, staysAway, calls.RetryMin, calls.RetryMax},
		}},
		"two sets without the native storage login": {true, []row{
			{what: "nothing"},
			{"the end of the native storage login", nativeStorageLogin, ends, soonMin, soonMax},
			{"a native storage login that stays away", nativeStorageLogin, staysAway, calls.RetryMin, calls.RetryMax},
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			judging, judged := make(chan struct{}), make(chan struct{})
			with := givesMail()
			with.mail = func(calls.Caller, native.SessionMailRequest) (native.SessionMailPage, error) {
				judging <- struct{}{}
				<-judged
				return benchPage, nil
			}
			b := startBench(t, benchWith{calls: with, twoSets: servers.twoSets})
			pages, notSent := 0.0, 0.0
			for _, row := range servers.rows {
				id := b.call(t, native.SessionCallVerbMail, benchSession)
				testwait.Receive(t, "the page to be judged beside "+row.what, judging)
				if row.meets == nil {
					judged <- struct{}{}
					requireText(t, hear(t, b, id, native.DecodeSessionMailAnswer))
					pages++
				} else {
					row.meets(t, row.login(b.service))
					judged <- struct{}{}
					requireNoTextFor(t, hear(t, b, id, native.DecodeSessionMailAnswer), row.least, row.most)
					notSent++
				}
				b.awaitMetric(t, calledWith(native.SessionCallVerbMail, "page"), pages)
				b.awaitMetric(t, calledWith(native.SessionCallVerbMail, "not_sent"), notSent)
				require.NotNil(t, b.receipt(t).Result, "the receipt after "+row.what)
			}
		})
	}
}

func TestACallThatFailsUnderALostConnectionComesBackSoon(t *testing.T) {
	t.Parallel()
	var b *bench
	var fails error
	breaks := func() error {
		reconnect(t, b.service.StorageLogin())
		return fails
	}
	b = startBench(t, benchWith{calls: &fakeCalls{
		mail: func(calls.Caller, native.SessionMailRequest) (native.SessionMailPage, error) {
			return native.SessionMailPage{}, breaks()
		},
		list: func(calls.Caller, native.SessionListRequest, func() error) (native.SessionListResult, error) {
			return native.SessionListResult{}, breaks()
		},
		stands: func(string) (native.HeartbeatMail, error) { return native.HeartbeatMail{}, breaks() },
	}})
	own := stating(t, native.RoleRequestAuthority{Scope: &benchScope})
	asksFor := func(request native.SessionListRequest) func() uint64 {
		return func() uint64 { return b.list(t, request, own).Refusal.RetryAfterMs }
	}
	fault := errors.New("a fault")
	for _, row := range []struct {
		what        string
		err         error
		asks        func() (ms uint64)
		least, most time.Duration
	}{
		{"mail", fault, func() uint64 { return b.mail(t).Refusal.RetryAfterMs }, soonMin, soonMax},
		{"a change of the list", fault, asksFor(changesItsList), soonMin, soonMax},
		{"a change that found no place", fmt.Errorf("a test: %w", stores.ErrNoPlace), asksFor(changesItsList), calls.RetryMin, calls.RetryMax},
		{"a sign-in behind others", &lists.TryAgain{Why: "a test", Crowded: true}, asksFor(signsIn(benchSession)), calls.SignInRetryMin, calls.SignInRetryMax},
		{"the mail of a heartbeat", fault, func() uint64 { return b.beat(t, "c1", &native.HeartbeatMailRequest{}).Mail.RetryAfterMs }, calls.RetryMin, calls.RetryMax},
	} {
		t.Log(row.what)
		fails = row.err
		requireWait(t, row.asks(), row.least, row.most)
	}
}

func TestTheLoginThatEndsFirstSetsTheRenewalOfAllThree(t *testing.T) {
	t.Parallel()
	const later = 30 * time.Second
	b := startBench(t, benchWith{twoSets: true})
	logins := []func(*catchup.Service) *natsgo.Conn{answeringLogin, storageLogin, nativeStorageLogin}
	for oldest := range logins {
		renewsAt := b.service.RenewsAt()
		b.clock.Advance(later)
		for i, login := range logins {
			if i != oldest {
				reconnect(t, login(b.service))
			}
		}
		require.Equal(t, renewsAt, b.service.RenewsAt(), "login %d is the oldest", oldest)
		reconnect(t, logins[oldest](b.service))
		require.Equal(t, renewsAt.Add(later), b.service.RenewsAt(), "login %d has signed in again", oldest)
	}
}

func TestWithoutAKnownEndNoTextGoesOut(t *testing.T) {
	t.Parallel()
	refused, never := askingForItsEnd(), askingForItsEnd()
	refused.Publish = slices.DeleteFunc(refused.Publish, func(subject string) bool { return subject == natsgrant.LoginSubject })
	refused.Subscribe = slices.DeleteFunc(refused.Subscribe, func(subject string) bool { return subject == natsgrant.CatchupAnswerInbox+".>" })
	ends := func(left time.Duration, err error) func(*catchup.Service) {
		return func(s *catchup.Service) { s.EndsBy(func() (time.Duration, error) { return left, err }) }
	}
	for name, row := range map[string]struct {
		with        benchWith
		least, most time.Duration
	}{
		"the server refuses the question":       {benchWith{asksEnd: true, grant: &refused}, calls.RetryMin, calls.RetryMax},
		"the server never ends the connection":  {benchWith{asksEnd: true, grant: &never}, calls.RetryMin, calls.RetryMax},
		"the server gives no answer":            {benchWith{prepare: ends(0, errors.New("no answer"))}, soonMin, soonMax},
		"the end is later than the sign-in has": {benchWith{prepare: ends(natsgrant.MailLoginLife+11*time.Second, nil)}, calls.RetryMin, calls.RetryMax},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			row.with.calls = givesMail()
			b := startBench(t, row.with)
			requireNoTextFor(t, b.mail(t), row.least, row.most)
			requireNoTextFor(t, b.mail(t), row.least, row.most)
			require.Zero(t, b.calls.asked.Load(), "a page was read that cannot go out")
			require.Equal(t, benchPlaces, *b.receipt(t).Result)
			require.Equal(t, native.HeartbeatPresenceStands, b.beat(t, "c1", nil).Presence)
			b.awaitMetric(t, calledWith(native.SessionCallVerbMail, "no_known_end"), 2)
			require.Zero(t, b.metric(t, "envoy_catchup_answers_refused_total"))
			require.Equal(t, 1, strings.Count(b.logs.String(), "does not know when its answering connection ends"), "lines within one minute")
		})
	}
}

func TestAKnownEndIsThatOfOneConnection(t *testing.T) {
	t.Parallel()
	var silent atomic.Bool
	b := startBench(t, benchWith{calls: givesMail(), prepare: func(s *catchup.Service) {
		s.EndsBy(func() (time.Duration, error) {
			if silent.Load() {
				return 0, errors.New("no answer")
			}
			return natsgrant.MailLoginLife + 9*time.Second, nil
		})
	}})
	silent.Store(true)
	requireText(t, b.mail(t))
	reconnect(t, b.service.AnsweringLogin())
	requireNoText(t, b.mail(t))
	silent.Store(false)
	requireText(t, b.mail(t))
}

func TestEachVerbHasItsOwnBound(t *testing.T) {
	t.Parallel()
	hung := make(chan struct{})
	var mails, refusals atomic.Int64
	with := givesMail()
	with.mail = func(calls.Caller, native.SessionMailRequest) (native.SessionMailPage, error) {
		mails.Add(1)
		<-hung
		return benchPage, nil
	}
	with.refuse = func(calls.Caller, native.SessionRefuseRequest) (native.SessionRefuseResult, error) {
		refusals.Add(1)
		<-hung
		return benchRefused, nil
	}
	b := startBench(t, benchWith{calls: with})
	defer close(hung)
	for _, row := range []struct {
		verb  string
		bound int64
		taken *atomic.Int64
	}{{native.SessionCallVerbMail, turnsAtOnce, &mails}, {native.SessionCallVerbRefuse, 256, &refusals}} {
		for range row.bound + 8 {
			b.call(t, row.verb, "ses_hangs")
		}
		testwait.Until(t, fmt.Sprintf("%d calls of %s to hang", row.bound, row.verb), func() (int64, bool) {
			taken := row.taken.Load()
			return taken, taken >= row.bound
		})
	}
	require.NotNil(t, b.receipt(t).Result)
	require.Equal(t, &listEnded, b.list(t, endsItsList, stating(t, native.RoleRequestAuthority{Scope: &benchScope})).Result)
	requireUnknownMail(t, b.beat(t, "c1", &native.HeartbeatMailRequest{}), calls.RetryMin, calls.RetryMax)
	require.EqualValues(t, turnsAtOnce, mails.Load())
	require.EqualValues(t, 256, refusals.Load())
}

func takeNext[Result any](next <-chan any) (Result, error) {
	var none Result
	switch given := (<-next).(type) {
	case error:
		return none, given
	case Result:
		return given, nil
	default:
		return none, fmt.Errorf("a test gave %T", given)
	}
}

func TestEachOutcomeOfMailReceiptAndRefuseIsAnsweredAndCounted(t *testing.T) {
	t.Parallel()
	next := make(chan any, 1)
	b := startBench(t, benchWith{calls: &fakeCalls{
		mail: func(calls.Caller, native.SessionMailRequest) (native.SessionMailPage, error) {
			return takeNext[native.SessionMailPage](next)
		},
		receipt: func(calls.Caller, native.SessionReceiptRequest) (native.SessionPlaces, error) {
			return takeNext[native.SessionPlaces](next)
		},
		refuse: func(calls.Caller, native.SessionRefuseRequest) (native.SessionRefuseResult, error) {
			return takeNext[native.SessionRefuseResult](next)
		},
	}})
	ask := map[string]func() *native.SessionCallRefusal{
		native.SessionCallVerbMail:    func() *native.SessionCallRefusal { return b.mail(t).Refusal },
		native.SessionCallVerbReceipt: func() *native.SessionCallRefusal { return b.receipt(t).Refusal },
		native.SessionCallVerbRefuse:  func() *native.SessionCallRefusal { return b.refuse(t).Refusal },
	}
	waiting := func(after time.Duration, full bool) native.SessionMailPage {
		return native.SessionMailPage{MailboxID: benchMailbox, LogID: benchLog, RetryAfterMs: uint64(after.Milliseconds()), GapsFull: full}
	}
	full := &lists.TryAgain{Why: "a test", GapsFull: true}
	tooHigh := &lists.TryAgain{Why: "a test", Err: calls.ErrPlaceTooHigh}
	otherMailbox := &calls.Refused{Code: native.SessionCallRefusalOtherMailbox, MailboxID: "mail-b.2"}
	const answered = ""
	counted := map[string]float64{}
	for _, row := range []struct {
		verb, outcome string
		given         any
		code          string
		gapsFull      bool
	}{
		{native.SessionCallVerbMail, "page", benchPage, answered, false},
		{native.SessionCallVerbMail, "page_waits_for_row", waiting(2*time.Second, false), answered, false},
		{native.SessionCallVerbMail, "page_waits_for_old", waiting(5*time.Second, false), answered, false},
		{native.SessionCallVerbMail, "gaps_full", waiting(5*time.Second, true), answered, false},
		{native.SessionCallVerbMail, "unavailable", full, native.SessionCallRefusalUnavailable, true},
		{native.SessionCallVerbMail, "no_list", &calls.Refused{Code: native.SessionCallRefusalNoList}, native.SessionCallRefusalNoList, false},
		{native.SessionCallVerbMail, "other_mailbox", otherMailbox, native.SessionCallRefusalOtherMailbox, false},
		{native.SessionCallVerbMail, "unavailable", errors.New("a fault"), native.SessionCallRefusalUnavailable, false},
		{native.SessionCallVerbReceipt, "stored", benchPlaces, answered, false},
		{native.SessionCallVerbReceipt, "too_high", tooHigh, native.SessionCallRefusalUnavailable, false},
		{native.SessionCallVerbReceipt, "other_mailbox", otherMailbox, native.SessionCallRefusalOtherMailbox, false},
		{native.SessionCallVerbReceipt, "unavailable", errors.New("a fault"), native.SessionCallRefusalUnavailable, false},
		{native.SessionCallVerbRefuse, "refused", benchRefused, answered, false},
		{native.SessionCallVerbRefuse, "not_here", native.SessionRefuseResult{Status: native.SessionRefuseStatusNotHere}, answered, false},
		{native.SessionCallVerbRefuse, "too_high", tooHigh, native.SessionCallRefusalUnavailable, false},
		{native.SessionCallVerbRefuse, "other_mailbox", otherMailbox, native.SessionCallRefusalOtherMailbox, false},
		{native.SessionCallVerbRefuse, "unavailable", errors.New("a fault"), native.SessionCallRefusalUnavailable, false},
	} {
		next <- row.given
		refusal := ask[row.verb]()
		sample := calledWith(row.verb, row.outcome)
		counted[sample]++
		b.awaitMetric(t, sample, counted[sample])
		if row.code == answered {
			require.Nil(t, refusal, sample)
			continue
		}
		require.NotNil(t, refusal, sample)
		require.Equal(t, row.code, refusal.Code, sample)
		require.Equal(t, row.gapsFull, refusal.GapsFull, sample)
		if row.code == native.SessionCallRefusalUnavailable {
			requireWait(t, refusal.RetryAfterMs, calls.RetryMin, calls.RetryMax)
		}
		if row.code == native.SessionCallRefusalOtherMailbox {
			require.Equal(t, "mail-b.2", refusal.MailboxID)
		}
	}
}

func TestAWrongCallOfAnyVerbIsRefusedAndLoggedOnceAMinute(t *testing.T) {
	t.Parallel()
	b := startBench(t, benchWith{})
	own := natsgo.Header{rolecaller.AuthorityHeader: {stating(t, native.RoleRequestAuthority{Scope: &benchScope})}}
	refusals := map[string]func([]byte) (*native.SessionCallRefusal, error){
		native.SessionCallVerbMail: func(raw []byte) (*native.SessionCallRefusal, error) {
			answer, err := native.DecodeSessionMailAnswer(raw)
			return answer.Refusal, err
		},
		native.SessionCallVerbReceipt: func(raw []byte) (*native.SessionCallRefusal, error) {
			answer, err := native.DecodeSessionReceiptAnswer(raw)
			return answer.Refusal, err
		},
		native.SessionCallVerbRefuse: func(raw []byte) (*native.SessionCallRefusal, error) {
			answer, err := native.DecodeSessionRefuseAnswer(raw)
			return answer.Refusal, err
		},
		native.SessionCallVerbRead: func(raw []byte) (*native.SessionCallRefusal, error) {
			answer, err := native.DecodeSessionReadPageAnswer(raw)
			return answer.Refusal, err
		},
	}
	for verb, refusalIn := range refusals {
		subject := b.subject(t, verb)
		require.NoError(t, b.conn.PublishMsg(&natsgo.Msg{Subject: subject, Header: own, Data: []byte(`{}`)}))
		b.awaitMetric(t, calledWith(verb, "no_request_id"), 1)
		id := benchID()
		require.NoError(t, b.conn.PublishMsg(&natsgo.Msg{Subject: subject, Header: own, Data: fmt.Appendf(nil, `{"request_id":%q}`, id)}))
		refusal, err := refusalIn(b.answer(t, id))
		require.NoError(t, err)
		require.Equal(t, &native.SessionCallRefusal{Code: native.SessionCallRefusalBadRequest}, refusal, verb)
		b.awaitMetric(t, calledWith(verb, "bad_request"), 1)
		id = benchID()
		require.NoError(t, b.conn.Publish(subject, bodyOf(t, verb, benchSession, id)))
		refusal, err = refusalIn(b.answer(t, id))
		require.NoError(t, err)
		require.Equal(t, &native.SessionCallRefusal{Code: native.SessionCallRefusalUnavailable, RetryAfterMs: 60_000}, refusal, verb)
		b.awaitMetric(t, calledWith(verb, "unavailable"), 1)
	}
	require.Zero(t, b.calls.asked.Load())
	require.Empty(t, b.answers)
	require.Equal(t, 1, strings.Count(b.logs.String(), "catch-up refuses a call"), "lines within one minute")
	require.Equal(t, 1, strings.Count(b.logs.String(), "cannot go by the rights that a call states"), "lines within one minute")
}

func TestAPageOfNoValidFormIsAnsweredWithAWait(t *testing.T) {
	t.Parallel()
	with := givesMail()
	with.mail = func(calls.Caller, native.SessionMailRequest) (native.SessionMailPage, error) {
		return native.SessionMailPage{MailboxID: benchMailbox, LogID: benchLog, Copies: benchPage.Copies}, nil
	}
	b := startBench(t, benchWith{calls: with})
	requireNoText(t, b.mail(t))
	b.awaitMetric(t, calledWith(native.SessionCallVerbMail, "not_sent"), 1)
	logtest.AwaitLogged(t, b.logs, "the wrong answer to be logged", "an answer of no valid form")
	require.NotContains(t, b.logs.String(), benchText)
}

func TestAServerThatRefusesOneCallLeavesTheOthers(t *testing.T) {
	t.Parallel()
	grant := natsgrant.CatchupAnswer()
	grant.Subscribe = slices.DeleteFunc(slices.Clone(grant.Subscribe), func(subject string) bool { return strings.Contains(subject, ".mail.") })
	b := startBench(t, benchWith{calls: givesMail(), grant: &grant})
	require.NotNil(t, b.receipt(t).Result)
	require.NotNil(t, b.refuse(t).Result)
	require.Equal(t, native.HeartbeatPresenceStands, b.beat(t, "c1", nil).Presence)
	logtest.AwaitLogged(t, b.logs, "the refused subscription to be logged", "refuses catch-up the calls of mail")
}

func TestACallThatACrowdKeepsBackHearsToComeAgainSoon(t *testing.T) {
	t.Parallel()
	mail := []string{native.SessionCallVerbMail}
	both := append(mail, native.SessionCallVerbReceipt)
	nothing := func(*testing.T, *bench, string) (ends func()) { return func() {} }
	noTurn := func(_ *testing.T, b *bench, verb string) (ends func()) { return b.service.FillCalls(verb) }
	for _, row := range []struct {
		name  string
		verbs []string
		with  benchWith
		crowd func(t *testing.T, b *bench, verb string) (ends func())
		ends  time.Duration
		works bool
	}{
		{name: "the line is full", verbs: both, with: benchWith{calls: givesMail(), prepare: (*catchup.Service).FillLines}, crowd: nothing},
		{name: "its turn does not come", verbs: both, with: benchWith{calls: givesMail()}, crowd: noTurn, ends: turnWithin},
		{name: "its time ends while it is read", verbs: mail, crowd: nothing, ends: mailWithin, works: true},
		{name: "no time is left for the reader of old mail", verbs: mail, with: benchWith{calls: needsAnother(), late: 3 * time.Second}, crowd: nothing, works: true},
		{name: "the reader of old mail gives no word", verbs: mail, with: benchWith{calls: needsAnother()}, crowd: func(t *testing.T, b *bench, _ string) (ends func()) {
			b.readsOldMail(t, func(*natsgo.Msg) {})
			return func() {}
		}, ends: handsOnFor, works: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			read := make(chan struct{})
			if row.with.calls == nil {
				row.with.calls = givesMail()
				row.with.calls.mail = func(calls.Caller, native.SessionMailRequest) (native.SessionMailPage, error) {
					<-read
					return benchPage, nil
				}
			}
			b := startBench(t, row.with)
			defer close(read)
			for _, verb := range row.verbs {
				ends := row.crowd(t, b, verb)
				until := b.clock.Now().Add(row.ends)
				id := b.call(t, verb, benchSession)
				if row.ends != 0 {
					testwait.Eventually(t, "the "+verb+" to be read", func() bool { return b.calls.asked.Load() != 0 || !row.works })
					b.clock.AwaitArmedAt(t, "the end of the wait of a "+verb, until)
					b.clock.Advance(row.ends)
				}
				requireWait(t, waitOf(t, b, verb, id), soonMin, soonMax)
				ends()
			}
			require.Equal(t, row.works, b.calls.asked.Load() != 0, "it begins to read")
		})
	}
}

func waitOf(t *testing.T, b *bench, verb, id string) (ms uint64) {
	t.Helper()
	var refusal *native.SessionCallRefusal
	if verb == native.SessionCallVerbReceipt {
		refusal = hear(t, b, id, native.DecodeSessionReceiptAnswer).Refusal
	} else {
		answer := hear(t, b, id, native.DecodeSessionMailAnswer)
		if answer.Result != nil {
			return answer.Result.RetryAfterMs
		}
		refusal = answer.Refusal
	}
	require.NotNil(t, refusal)
	require.Equal(t, native.SessionCallRefusalUnavailable, refusal.Code)
	return refusal.RetryAfterMs
}
