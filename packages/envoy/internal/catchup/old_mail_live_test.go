//go:build natslive

package catchup_test

import (
	"net/http"
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

func (h *mailHub) declaresTheReader() {
	h.t.Helper()
	config := topology.CatchupOldMail().Config
	_, err := h.stored.AddConsumer(native.MailboxStream, &config)
	require.NoError(h.t, err)
}

func (h *mailHub) buries(n int) {
	h.t.Helper()
	js, err := h.admin.JetStream(testnats.MaxWait(h.t), natsgo.PublishAsyncMaxPending(4096), natsgo.PublishAsyncErrHandler(func(_ natsgo.JetStream, _ *natsgo.Msg, err error) {
		h.t.Errorf("a copy between was not stored: %v", err)
	}))
	require.NoError(h.t, err)
	context, err := native.ContextID("ses_between", fullScope.Authority())
	require.NoError(h.t, err)
	subject, err := native.SessionMailboxSubject("ses_between", context)
	require.NoError(h.t, err)
	for range n {
		_, err := js.PublishAsync(subject, []byte("x"), natsgo.StallWait(time.Minute))
		require.NoError(h.t, err)
	}
	testwait.Receive(h.t, "the copies between to be stored", js.PublishAsyncComplete())
	require.False(h.t, h.t.Failed())
}

func (h *mailHub) standsOnlyOn(whole int, last uint64, numbers ...uint64) {
	h.t.Helper()
	var bodies [][]byte
	for _, seq := range numbers {
		stored, err := h.stored.GetMsg(native.MailboxStream, seq)
		require.NoError(h.t, err)
		bodies = append(bodies, stored.Data)
	}
	servers := len(h.store.Servers)
	for i, server := range h.store.Servers {
		if i == whole {
			continue
		}
		h.store.AwaitStreamStored(h.t, "$G", native.MailboxStream, servers, last)
		server.FlipStored(h.t, native.MailboxStream, bodies...)
		h.store.AwaitReady(h.t)
	}
	h.store.AwaitStreamStored(h.t, "$G", native.MailboxStream, servers, last)
	h.store.MoveStreamLeader(h.t, native.MailboxStream, (whole+1)%servers)
	h.members[whole] = testnats.Connect(h.t, h.store.URLs()[whole])
	h.staysOn(whole)
}

func TestOldMailComesFromTheReplicaThatMayReadIt(t *testing.T) {
	t.Parallel()
	const session = "ses_a"
	h := mailHubOn(t, startHubOnDisk(t, mailUsers(natsgrant.CatchupStore(), nil, session)))
	h.declaresTheReader()
	first := h.run(runsAs{})
	h.session(session).signIn(ownTopic)
	h.fanoutReads(session)
	old := seqsOf(h.fills(session, native.SessionMailPageMaxCopies+20))
	require.NoError(t, first.stop(t))
	h.standsOnlyOn(2, old[len(old)-1], old[7])
	h.loses(session, old[4])
	h.buries(100_000)
	newest := seqsOf(h.fills(session, 3))

	other := h.run(runsAs{duties: true, noOldMail: true})
	h.comes("the replica without memory for old mail to hold the other duties", other, func() bool { return other.holds(t, "renewal") && other.holds(t, "lists") })
	p := h.session(session).program(other)
	for range 3 {
		page, answered := p.asksOnce(0)
		require.True(t, answered)
		require.Empty(t, page.Copies)
		require.Empty(t, page.Gaps)
		require.GreaterOrEqual(t, page.RetryAfterMs, uint64(5000), "no replica reads old mail")
	}
	require.NotZero(t, other.metric(t, readerSilent))

	reads := h.run(runsAs{duties: true})
	reads.keepsItsLogins(t)
	h.comes("the replica to hold the right to read", reads, func() bool { return reads.holds(t, "backlog") })
	require.NoError(t, reads.service.LeaveQueues())
	p = h.session(session).program(other)
	began := reads.clock.Now()
	p.reads()
	require.Less(t, reads.clock.Now().Sub(began), 10*time.Minute, "all three servers have shown what they lack")
	require.Equal(t, slices.Concat(old[:4], old[5:], newest), p.got[session])
	require.Len(t, p.told, 1)
	for _, gap := range p.told {
		require.Equal(t, old[4], gap.LastLost)
	}
	require.NotZero(t, other.metric(t, `envoy_catchup_calls_total{call="mail",outcome="handed_on"}`))
	require.Zero(t, reads.metric(t, `envoy_catchup_calls_total{call="mail",outcome="page"}`), "no session asked it")
	p.handles()
	require.Empty(t, h.gaps(session))
}

func TestASessionThatLacksMoreThanItsRowNamesGetsAllOnceAndInOrder(t *testing.T) {
	t.Parallel()
	const session = "ses_a"
	h := mailHubOn(t, startHubOnDisk(t, mailUsers(natsgrant.CatchupStore(), nil, session)))
	h.declaresTheReader()
	without := h.run(runsAs{noOldMail: true})
	h.session(session).signIn(ownTopic)
	h.fanoutReads(session)
	mail := seqsOf(h.fills(session, 200))
	h.buries(100_000)
	mail = append(mail, seqsOf(h.fills(session, 103))...)
	row := h.rows[session]
	require.Equal(t, mail[len(mail)-1], row.Copy)
	require.Len(t, row.Steps, native.FanoutStepsMax)
	require.Greater(t, slices.Min(row.Steps), mail[0], "the row does not reach down to the first one")

	p := h.session(session).program(without)
	for range 3 {
		page, answered := p.asksOnce(0)
		require.True(t, answered)
		require.Empty(t, page.Copies, "not even the newest one comes")
		require.Empty(t, page.Gaps)
		require.GreaterOrEqual(t, page.RetryAfterMs, uint64(5000))
	}
	require.NoError(t, without.stop(t))

	r := h.run(runsAs{duties: true})
	network := testnats.StartProxy(t, h.store.URLs()[0])
	h.url = network.URL()
	var got []uint64
	handlesAPage := func() {
		t.Helper()
		p = h.session(session).program(r)
		testwait.Until(t, "a page with copies", func() (uint64, bool) {
			page, _ := p.asksOnce(0)
			p.waitsFor(page.RetryAfterMs)
			return page.RetryAfterMs, len(page.Copies) != 0
		})
		got = append(got, p.got[session]...)
		require.Empty(t, p.told)
		p.handles()
	}
	handlesAPage()
	asks := func() (answered <-chan []byte) {
		t.Helper()
		request := native.SessionMailRequest{RequestID: newRequestID(), MailboxID: h.mailName(), After: p.after}
		body, err := native.EncodeSessionMailRequest(request)
		require.NoError(t, err)
		return p.publishes(native.SessionCallVerbMail, request.RequestID, body, p.scope)
	}
	second, answered := network.WithholdDelivery("", `"copies":[{`), asks()
	testwait.Until(t, "the second page to be on its way", func() (held, there bool) {
		select {
		case <-second.Held():
			return true, true
		case <-answered:
			r.clock.Advance(time.Second)
			answered = asks()
		default:
		}
		return false, false
	})
	network.Cut()
	second.Drop()
	network.Restore()
	handlesAPage()

	startsAgain := h.stops(t)
	r.awaitReady(t, http.StatusServiceUnavailable)
	h.hub = hubOf(t, h.store, startsAgain())
	h.log = h.hub
	r.awaitReady(t, http.StatusOK)
	h.awaitCallsHeard()
	p = h.session(session).program(r)
	p.reads()
	require.NotEmpty(t, p.got[session], "copies waited while the servers were away")
	require.Equal(t, mail, append(got, p.got[session]...))
	require.Empty(t, p.told)
	p.handles()
	p.connects()
	p.reads()
	require.Empty(t, p.got[session])
}

func TestAReaderWithoutItsConsumerIsAnAlarmAndLosesNothing(t *testing.T) {
	const session, other = "ses_a", "ses_b"
	h := startMailHub(t, session, other)
	first := h.run(runsAs{})
	for _, each := range []string{session, other} {
		h.session(each).signIn(ownTopic)
	}
	h.fanoutReads(session, other)
	mail := seqsOf(h.fills(session, 5))
	last := seqsOf(h.fills(other, 2))[1]
	require.NoError(t, first.stop(t))
	h.standsOnlyOn(2, last, mail[2])

	r := h.run(runsAs{duties: true})
	h.comes("the case of a consumer that is not there", r, func() bool { return r.metric(t, readerSilent) != 0 })
	require.Contains(t, r.logs.String(), `"case":"reader_silent"`)

	h.session(other).program(r).reads()
	p := h.session(session).program(r)
	for range 3 {
		p.asksOnce(0)
	}
	require.Empty(t, p.told)
	require.NotContains(t, p.got[session], mail[2])
	h.declaresTheReader()
	p.reads()
	require.Equal(t, mail, p.got[session])
	require.Empty(t, p.told)
}
