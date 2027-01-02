package catchup_test

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/calls"
	"github.com/sjawhar/envoy/internal/catchup/duties"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/rolecaller"
)

const (
	handedOnFor  = 5 * time.Second
	handsOnFor   = 4300 * time.Millisecond
	headerLeft   = "Envoy-Catchup-Left-Ms"
	readerSilent = `envoy_catchup_cases_total{case="reader_silent"}`
)

var benchWaits = native.SessionMailPage{MailboxID: benchMailbox, LogID: benchLog, Through: benchThrough, RetryAfterMs: 8000}

func givesPage(page native.SessionMailPage, err error) *fakeCalls {
	gives := givesMail()
	gives.mail = func(calls.Caller, native.SessionMailRequest) (native.SessionMailPage, error) { return page, err }
	return gives
}

func needsAnother() *fakeCalls { return givesPage(benchWaits, calls.ErrElsewhere) }

func (b *bench) readsOldMail(t *testing.T, says func(asked *natsgo.Msg)) {
	t.Helper()
	_, err := b.conn.Subscribe(natsgrant.CatchupOldMail, says)
	require.NoError(t, err)
	require.NoError(t, b.conn.FlushWithContext(testnats.Context(t)))
}

func pageText(t *testing.T, id string, page native.SessionMailPage) []byte {
	t.Helper()
	text, err := native.EncodeSessionMailAnswer(native.SessionCallAnswer[native.SessionMailPage]{RequestID: id, Result: &page})
	require.NoError(t, err)
	return text
}

func requireWaiting(t *testing.T, answer native.SessionCallAnswer[native.SessionMailPage], ms uint64) {
	t.Helper()
	want := benchWaits
	want.RetryAfterMs = ms
	require.Nil(t, answer.Refusal)
	require.Equal(t, string(pageText(t, answer.RequestID, want)), string(pageText(t, answer.RequestID, *answer.Result)))
}

func TestThePageOfAnotherReplicaIsTheOnlyAnswer(t *testing.T) {
	t.Parallel()
	b := startBench(t, benchWith{calls: needsAnother()})
	asked := make(chan *natsgo.Msg, 1)
	b.readsOldMail(t, func(msg *natsgo.Msg) { asked <- msg })
	id := b.call(t, native.SessionCallVerbMail, benchSession)
	question := testwait.Receive(t, "the question to the reader", asked)
	require.Equal(t, "envoy.catchup.v1.old_mail.service."+benchSession+"."+b.contextID, question.Subject)
	require.Equal(t, []string{stating(t, native.RoleRequestAuthority{Scope: &benchScope})}, question.Header.Values(rolecaller.AuthorityHeader))
	require.Equal(t, string(bodyOf(t, native.SessionCallVerbMail, benchSession, id)), string(question.Data))

	require.NoError(t, b.conn.Publish(b.replies+"."+id, pageText(t, id, benchPage)))
	require.NoError(t, question.Respond([]byte("answered")))
	b.awaitMetric(t, calledWith(native.SessionCallVerbMail, "handed_on"), 1)
	requireText(t, hear(t, b, id, native.DecodeSessionMailAnswer))
	require.NoError(t, b.service.AnsweringLogin().FlushWithContext(testnats.Context(t)))
	require.NoError(t, b.conn.FlushWithContext(testnats.Context(t)))
	require.Empty(t, b.answers, "the replica that was asked answers too")
	require.Zero(t, b.metric(t, readerSilent))
}

func TestAWordThatIsNoAnswerLeavesThePageAsItStands(t *testing.T) {
	t.Parallel()
	b := startBench(t, benchWith{calls: needsAnother()})
	requireWaiting(t, b.mail(t), benchWaits.RetryAfterMs)
	require.EqualValues(t, 1, b.metric(t, readerSilent), "no replica reads old mail")

	words := make(chan string, 1)
	b.readsOldMail(t, func(msg *natsgo.Msg) { _ = msg.Respond([]byte(<-words)) })
	silent := 1.0
	for _, row := range []struct {
		word string
		wait uint64
	}{
		{"7000", 7000}, {"", benchWaits.RetryAfterMs}, {"0", benchWaits.RetryAfterMs}, {"-7000", benchWaits.RetryAfterMs},
		{"answered.", benchWaits.RetryAfterMs}, {string(pageText(t, benchID(), benchPage)), benchWaits.RetryAfterMs},
	} {
		words <- row.word
		requireWaiting(t, b.mail(t), row.wait)
		if row.wait == benchWaits.RetryAfterMs {
			silent++
		}
		require.Equal(t, silent, b.metric(t, readerSilent), "after the word %q", row.word)
	}
	require.EqualValues(t, 7, b.metric(t, calledWith(native.SessionCallVerbMail, "page_waits_for_old")))
}

func TestAReaderThatAnswersLateIsNotWaitedFor(t *testing.T) {
	t.Parallel()
	b := startBench(t, benchWith{calls: needsAnother()})
	asked := make(chan *natsgo.Msg, 1)
	b.readsOldMail(t, func(msg *natsgo.Msg) { asked <- msg })
	until := b.clock.Now().Add(handsOnFor)
	require.Less(t, handsOnFor, mailWithin)
	id := b.call(t, native.SessionCallVerbMail, benchSession)
	question := testwait.Receive(t, "the question to the reader", asked)
	b.clock.AwaitArmedAt(t, "the end of the wait for the reader", until)
	b.clock.Advance(handsOnFor)
	requireWait(t, hear(t, b, id, native.DecodeSessionMailAnswer).Result.RetryAfterMs, soonMin, soonMax)
	require.EqualValues(t, 1, b.metric(t, readerSilent))
	require.NoError(t, b.conn.Publish(b.replies+"."+id, pageText(t, id, benchPage)))
	require.NoError(t, question.Respond([]byte("answered")))
	requireText(t, hear(t, b, id, native.DecodeSessionMailAnswer))
	require.NotNil(t, b.receipt(t).Result)
	require.Zero(t, b.metric(t, calledWith(native.SessionCallVerbMail, "handed_on")))
}

func TestTheReaderHearsHowMuchTimeIsLeftAndIsNotAskedWithoutEnough(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		late time.Duration
		asks bool
	}{{time.Second, true}, {3 * time.Second, false}} {
		b := startBench(t, benchWith{calls: needsAnother(), late: row.late})
		asked := make(chan *natsgo.Msg, 1)
		b.readsOldMail(t, func(msg *natsgo.Msg) {
			asked <- msg
			_ = msg.Respond([]byte("7000"))
		})
		answer := b.mail(t)
		if row.asks {
			requireWaiting(t, answer, 7000)
			left, err := strconv.Atoi(testwait.Receive(t, "the question to the reader", asked).Header.Get(headerLeft))
			require.NoError(t, err)
			require.Less(t, left, int((handsOnFor - row.late).Milliseconds()))
			continue
		}
		require.NotNil(t, answer.Result)
		requireWait(t, answer.Result.RetryAfterMs, soonMin, soonMax)
		require.Empty(t, asked)
		require.Zero(t, b.metric(t, readerSilent))
	}
}

func TestTheReaderOfOldMailKeepsToTheTimeThatIsLeft(t *testing.T) {
	t.Parallel()
	judging, judged := make(chan struct{}, 2), make(chan struct{}, 1)
	with := givesMail()
	with.mail = func(calls.Caller, native.SessionMailRequest) (native.SessionMailPage, error) {
		judging <- struct{}{}
		<-judged
		return benchPage, nil
	}
	right := newRight()
	b := startBench(t, benchWith{calls: with, prepare: right.on})
	defer close(judged)
	other := b.otherReplica(t)
	right.given(t)
	judged <- struct{}{}
	id, _ := heardBy(t, other)
	requireText(t, hear(t, b, id, native.DecodeSessionMailAnswer))
	<-judging
	for _, row := range []struct {
		left string
		ends time.Duration
	}{{"3000", 3 * time.Second}, {"", handedOnFor}} {
		question := handedOnQuestion(t, b.contextID, string(bodyOf(t, native.SessionCallVerbMail, benchSession, benchID())))
		question.Reply = b.replies + ".word"
		if row.left != "" {
			question.Header.Set(headerLeft, row.left)
		}
		now := b.clock.Now()
		require.NoError(t, b.conn.PublishMsg(question))
		testwait.Receive(t, "the page to be judged", judging)
		b.clock.AwaitArmedAt(t, "the end of the time that is left", now.Add(row.ends))
		b.clock.Advance(row.ends)
		ms, err := strconv.ParseUint(string(b.answer(t, "word")), 10, 32)
		require.NoError(t, err)
		requireWait(t, ms, soonMin, soonMax)
	}
}

func TestAHubWithoutTheRightToAskKeepsAllOtherMail(t *testing.T) {
	t.Parallel()
	older := natsgrant.CatchupAnswer()
	isNew := func(subject string) bool { return subject == natsgrant.CatchupOldMail }
	older.Publish, older.Subscribe = slices.DeleteFunc(older.Publish, isNew), slices.DeleteFunc(older.Subscribe, isNew)
	page, needs := benchWaits, calls.ErrElsewhere
	with := givesMail()
	with.mail = func(calls.Caller, native.SessionMailRequest) (native.SessionMailPage, error) { return page, needs }
	right := newRight()
	b := startBench(t, benchWith{calls: with, grant: &older, prepare: right.on})
	b.readsOldMail(t, func(*natsgo.Msg) { t.Error("a question came past the server's refusal") })

	until := b.clock.Now().Add(handsOnFor)
	id := b.call(t, native.SessionCallVerbMail, benchSession)
	testwait.Eventually(t, "the refusal to be said", func() bool {
		return strings.Contains(b.logs.String(), "the NATS server refuses catch-up the questions for old mail between its replicas")
	})
	b.clock.AwaitArmedAt(t, "the end of the wait for the reader", until)
	b.clock.Advance(handsOnFor)
	requireWaiting(t, hear(t, b, id, native.DecodeSessionMailAnswer), benchWaits.RetryAfterMs)
	requireWaiting(t, b.mail(t), benchWaits.RetryAfterMs)
	require.Zero(t, b.metric(t, "envoy_catchup_answers_refused_total"))

	right.given(t)
	page, needs = benchPage, nil
	requireText(t, b.mail(t))
	require.NotNil(t, b.receipt(t).Result)
	require.Equal(t, native.HeartbeatPresenceStands, b.beat(t, "c1", nil).Presence)
}

type right struct {
	gives chan context.Context
	ended chan struct{}
}

func newRight() *right {
	return &right{gives: make(chan context.Context, 1), ended: make(chan struct{}, 1)}
}

func (r *right) on(s *catchup.Service) {
	s.KeepDutiesBy(func(ctx context.Context, _ duties.Settings, name string, work duties.Work) {
		for {
			gives := r.gives
			if name != "backlog" {
				gives = nil
			}
			select {
			case <-ctx.Done():
				return
			case held := <-gives:
				both, end := context.WithCancel(ctx)
				stops := context.AfterFunc(held, end)
				_ = work(both, nil, nil)
				stops()
				end()
				r.ended <- struct{}{}
			}
		}
	})
}

func (r *right) given(t *testing.T) (taken func()) {
	t.Helper()
	held, end := context.WithCancel(t.Context())
	r.gives <- held
	return func() {
		t.Helper()
		end()
		testwait.Receive(t, "the reading to end", r.ended)
	}
}

type asker struct {
	b    *bench
	conn *natsgo.Conn
}

func (b *bench) otherReplica(t *testing.T) asker {
	t.Helper()
	conn := testnats.Connect(t, b.conn.ConnectedUrl(), natsgo.CustomInboxPrefix(natsgrant.CatchupAnswerInbox))
	t.Cleanup(conn.Close)
	return asker{b, conn}
}

func handedOnQuestion(t *testing.T, contextID, body string) *natsgo.Msg {
	t.Helper()
	return &natsgo.Msg{
		Subject: strings.TrimSuffix(natsgrant.CatchupOldMail, "*.*") + benchSession + "." + contextID, Data: []byte(body),
		Header: natsgo.Header{rolecaller.AuthorityHeader: {stating(t, native.RoleRequestAuthority{Scope: &benchScope})}},
	}
}

func (a asker) sends(t *testing.T, contextID, body string) (word string, err error) {
	t.Helper()
	answer, err := a.conn.RequestMsgWithContext(testnats.Context(t), handedOnQuestion(t, contextID, body))
	if err != nil {
		return "", err
	}
	require.NoError(t, a.b.conn.FlushWithContext(testnats.Context(t)))
	return string(answer.Data), nil
}

func (a asker) asks(t *testing.T) (id, word string, err error) {
	t.Helper()
	id = benchID()
	word, err = a.sends(t, a.b.contextID, string(bodyOf(t, native.SessionCallVerbMail, benchSession, id)))
	return id, word, err
}

func TestTheReaderOfOldMailAnswersTheSessionItself(t *testing.T) {
	t.Parallel()
	whole := benchPage
	whole.Copies = nil
	for _, row := range []struct {
		name  string
		page  native.SessionMailPage
		err   error
		sends bool
	}{
		{"a_page_with_mail", benchPage, nil, true},
		{"a_page_without_any", whole, nil, true},
		{"a_page_that_waits", benchWaits, nil, false},
		{"a_page_that_yet_another_replica_reads", benchWaits, calls.ErrElsewhere, false},
		{"a_fault", native.SessionMailPage{}, errors.New("a fault"), false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			right := newRight()
			b := startBench(t, benchWith{calls: givesPage(row.page, row.err), prepare: right.on})
			other := b.otherReplica(t)
			right.given(t)
			id, word := heardBy(t, other)
			if !row.sends {
				ms, err := strconv.ParseUint(word, 10, 32)
				require.NoError(t, err, "the word %q", word)
				requireWait(t, ms, calls.RetryMin, calls.RetryMax)
				require.Empty(t, b.answers)
				return
			}
			require.Equal(t, "answered", word)
			require.Equal(t, string(pageText(t, id, row.page)), string(b.answer(t, id)))
			require.Zero(t, b.metric(t, calledWith(native.SessionCallVerbMail, "page")), "the call is counted where the session asked")
		})
	}
}

func heardBy(t *testing.T, other asker) (id, word string) {
	t.Helper()
	testwait.Until(t, "the reader to hear questions", func() (error, bool) {
		var err error
		id, word, err = other.asks(t)
		return err, err == nil
	})
	return id, word
}

func TestTheReaderOfOldMailSendsNoPageOnceALoginWasReplaced(t *testing.T) {
	t.Parallel()
	judging, judged := make(chan struct{}, 1), make(chan struct{}, 1)
	with := givesMail()
	with.mail = func(calls.Caller, native.SessionMailRequest) (native.SessionMailPage, error) {
		judging <- struct{}{}
		<-judged
		return benchPage, nil
	}
	right := newRight()
	b := startBench(t, benchWith{calls: with, twoSets: true, prepare: right.on})
	other := b.otherReplica(t)
	right.given(t)
	judged <- struct{}{}
	id, _ := heardBy(t, other)
	requireText(t, hear(t, b, id, native.DecodeSessionMailAnswer))
	<-judging

	id = benchID()
	question := handedOnQuestion(t, b.contextID, string(bodyOf(t, native.SessionCallVerbMail, benchSession, id)))
	question.Reply = b.replies + ".word"
	require.NoError(t, b.conn.PublishMsg(question))
	testwait.Receive(t, "the page to be judged", judging)
	reconnect(t, nativeStorageLogin(b.service))
	judged <- struct{}{}
	ms, err := strconv.ParseUint(string(b.answer(t, "word")), 10, 32)
	require.NoError(t, err)
	requireWait(t, ms, soonMin, soonMax)
}

func TestTheReaderOfOldMailGoesByTheRightsOfTheSession(t *testing.T) {
	t.Parallel()
	right := newRight()
	b := startBench(t, benchWith{calls: givesMail(), prepare: right.on})
	other := b.otherReplica(t)
	right.given(t)
	id, _ := heardBy(t, other)
	requireText(t, hear(t, b, id, native.DecodeSessionMailAnswer))
	require.EqualValues(t, 1, b.calls.asked.Load())

	own := string(bodyOf(t, native.SessionCallVerbMail, benchSession, id))
	anotherScope := benchScope
	anotherScope.Projects = []string{"BETA"}
	anotherContext, err := anotherScope.ContextID(benchSession)
	require.NoError(t, err)
	for name, row := range map[string]struct{ contextID, body string }{
		"rights that do not give the context": {anotherContext, own},
		"a request of no valid form":          {b.contextID, `{"request_id":7}`},
		"no question at all":                  {b.contextID, "mail"},
	} {
		word, err := other.sends(t, row.contextID, row.body)
		require.NoError(t, err, name)
		ms, err := strconv.ParseUint(word, 10, 32)
		require.NoError(t, err, "%s: the word %q", name, word)
		requireWait(t, ms, calls.RetryMin, calls.RetryMax)
		require.Empty(t, b.answers, name)
		require.EqualValues(t, 1, b.calls.asked.Load(), name)
	}
	require.NoError(t, b.conn.PublishRequest("envoy.catchup.v1.old_mail.service."+benchSession+"."+b.contextID, b.replies+"."+id, []byte(own)))
	word := testwait.Receive(t, "the word for a question without rights", b.answers)
	require.NotContains(t, string(word.Data), benchText)
	require.EqualValues(t, 1, b.calls.asked.Load())
}

func TestOnlyTheHolderOfTheRightHearsQuestionsForOldMail(t *testing.T) {
	t.Parallel()
	right := newRight()
	b := startBench(t, benchWith{calls: needsAnother(), prepare: right.on})
	other := b.otherReplica(t)
	_, _, err := other.asks(t)
	require.ErrorIs(t, err, natsgo.ErrNoResponders, "before it holds the right")
	taken := right.given(t)
	heardBy(t, other)
	taken()
	require.NoError(t, b.service.AnsweringLogin().FlushWithContext(testnats.Context(t)))
	_, _, err = other.asks(t)
	require.ErrorIs(t, err, natsgo.ErrNoResponders, "after it has lost the right")
	asked := b.calls.asked.Load()
	requireWaiting(t, b.mail(t), benchWaits.RetryAfterMs)
	require.Equal(t, asked+1, b.calls.asked.Load(), "the page of the session's own call alone")
}
