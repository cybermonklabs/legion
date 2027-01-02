//go:build natslive

package catchup_test

import (
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/catchup/calls"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
)

func (h *mailHub) fillsEach(programs []*mailSession, n int) {
	h.t.Helper()
	js, err := h.admin.JetStream(testnats.MaxWait(h.t), natsgo.PublishAsyncMaxPending(4096))
	require.NoError(h.t, err)
	info, err := h.stored.StreamInfo(native.MailboxStream)
	require.NoError(h.t, err)
	first := info.State.LastSeq + 1
	var stored []natsgo.PubAckFuture
	for range n {
		entry, text := h.copyFrom(issueEvent("ALPHA", `{"title":"open"}`))
		for _, program := range programs {
			entry.Header.ListSeq = h.rows[program.id].List.LogSeq
			ack, err := js.PublishMsgAsync(h.addresses(program.id, &entry, text), natsgo.StallWait(time.Minute))
			require.NoError(h.t, err)
			h.box.adds(entry, first+uint64(len(stored)))
			stored = append(stored, ack)
		}
	}
	testwait.Receive(h.t, "the copies to be stored", js.PublishAsyncComplete())
	for i, each := range stored {
		select {
		case ack := <-each.Ok():
			require.Equal(h.t, first+uint64(i), ack.Sequence)
		case err := <-each.Err():
			require.NoError(h.t, err)
		}
	}
	for _, program := range programs {
		h.rowNamesAll(program.id)
	}
	h.fanoutPassesAll()
}

type question struct {
	sends    func() (answered <-chan []byte)
	takes    func(answer []byte) (retryAfterMs uint64, done bool)
	answered <-chan []byte
	asked    time.Time
	next     time.Time
	done     bool
}

func (q *question) goesOn(now time.Time) {
	const withoutAnswer = 5 * time.Second
	select {
	case answer := <-q.answered:
		again, done := q.takes(answer)
		q.answered, q.next, q.done = nil, now.Add(time.Duration(again)*time.Millisecond), done
	default:
	}
	if !q.done && !now.Before(q.next) {
		q.asked, q.next = now, now.Add(withoutAnswer)
		q.answered = q.sends()
	}
}

func pass(t *testing.T, span time.Duration, replicas ...*replica) {
	t.Helper()
	for _, r := range replicas {
		r.clock.Advance(span)
	}
	testwait.Span(t, 5*time.Millisecond, "a replica acts on the time that its clock has reached")
}

func (p *program) asksForAll(gave func(asked time.Time)) *question {
	t, q := p.h.t, &question{}
	q.sends = func() <-chan []byte {
		request := native.SessionMailRequest{RequestID: newRequestID(), After: p.after}
		if p.after != nil {
			request.MailboxID = p.h.mailName()
		}
		body, err := native.EncodeSessionMailRequest(request)
		require.NoError(t, err)
		return p.publishes(native.SessionCallVerbMail, request.RequestID, body, p.scope)
	}
	q.takes = func(answer []byte) (uint64, bool) {
		got, err := native.DecodeSessionMailAnswer(answer)
		require.NoError(t, err)
		if got.Refusal != nil {
			require.Equal(t, native.SessionCallRefusalUnavailable, got.Refusal.Code)
			return got.Refusal.RetryAfterMs, false
		}
		page := *got.Result
		p.takes(0, page)
		if len(page.Copies) != 0 {
			gave(q.asked)
		}
		return page.RetryAfterMs, !page.More && page.RetryAfterMs == 0
	}
	return q
}

func (s *mailSession) asksToSignIn(signedIn func()) *question {
	t, request := s.h.t, startOn(nil)
	return &question{
		sends: func() <-chan []byte {
			_, answered := s.sends(request, s.scope)
			return answered
		},
		takes: func(answer []byte) (uint64, bool) {
			got, err := native.DecodeSessionListAnswer(answer)
			require.NoError(t, err)
			if got.Refusal != nil {
				require.Equal(t, native.SessionCallRefusalUnavailable, got.Refusal.Code)
				return got.Refusal.RetryAfterMs, false
			}
			if got.Result.Status == native.SessionListStatusNoList {
				request = wholeAfter(*got.Result, nil, ownTopic)
				request.NewSession = true
				return 0, false
			}
			require.Equal(t, native.SessionListStatusStored, got.Result.Status)
			signedIn()
			return 0, true
		},
	}
}

// The clocks of the replicas run on with the real one, and time jumps only while no session waits for an answer. The
// killed replica has lost its connections before it is told to end, so it gives no right back.
func TestEachSessionGetsItsOldMailThoughTheReaderIsKilled(t *testing.T) {
	t.Parallel()
	const (
		sessions = 200
		old      = 60
		limit    = 15 * time.Second
	)
	h := mailHubOn(t, startHubOnDisk(t, mailUsers(natsgrant.CatchupStore(), nil, everyone)))
	h.declaresTheReader()
	network := testnats.StartProxy(t, h.store.URLs()[0])
	reader := h.run(runsAs{url: network.URL(), duties: true})
	h.comes("the first replica to hold the right to read old mail", reader, func() bool { return reader.holds(t, "backlog") })
	others := []*replica{h.run(runsAs{duties: true}), h.run(runsAs{duties: true})}
	l := h.login(everyone)
	programs := l.ofMany(sessions)
	for some := range slices.Chunk(programs, sessions/2) {
		for i, list := range signInAll(t, some) {
			h.rows[some[i].id] = h.rowWith(list)
		}
	}
	h.fillsEach(programs, old)
	h.buries(100_000)

	var killed, firstPage, signedIn time.Time
	now := func() time.Time { return others[0].clock.Now() }
	readers, questions := make([]*program, sessions), make([]*question, sessions)
	for i, each := range programs {
		readers[i] = each.program()
		questions[i] = readers[i].asksForAll(func(asked time.Time) {
			if firstPage.IsZero() && !killed.IsZero() && !asked.Before(killed) {
				firstPage = now()
			}
		})
	}
	goOn := func(jump time.Duration, replicas ...*replica) {
		t.Helper()
		at := now()
		for _, q := range questions {
			q.goesOn(at)
			if q.answered != nil && !q.asked.Before(killed) {
				jump = 0
			}
		}
		for ; jump > time.Second; jump -= time.Second {
			pass(t, time.Second, replicas...)
		}
		pass(t, jump, replicas...)
	}
	begun := func() (sessions int) {
		for _, p := range readers {
			if len(p.got[p.id]) != 0 {
				sessions++
			}
		}
		return sessions
	}
	for begun() < sessions/2 {
		goOn(100*time.Millisecond, others[0], others[1], reader)
	}

	killed = now()
	network.Cut()
	reader.end()
	questions = append(questions, l.of("ses_new").asksToSignIn(func() { signedIn = now() }))
	for firstPage.IsZero() || signedIn.IsZero() {
		goOn(100*time.Millisecond, others...)
		require.LessOrEqual(t, now().Sub(killed), limit, "a page of old mail came after the kill: %t, and the new session is signed in: %t", !firstPage.IsZero(), !signedIn.IsZero())
	}
	t.Logf("after the kill the first page of old mail came after %s and the new session's list after %s", firstPage.Sub(killed), signedIn.Sub(killed))
	for slices.ContainsFunc(questions, func(q *question) bool { return !q.done }) {
		goOn(calls.RetryMax, others...)
	}
	for _, p := range readers {
		require.Equal(t, h.box.numbers(p.id), p.got[p.id])
		require.Empty(t, p.told)
	}
}
