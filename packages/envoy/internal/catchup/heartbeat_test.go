package catchup_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/calls"
	"github.com/sjawhar/envoy/internal/catchup/lists"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	programname "github.com/sjawhar/envoy/program"
)

func TestTheWaitOfARefusalIsDrawnAtRandomBetweenOneAndFiveSeconds(t *testing.T) {
	t.Parallel()
	drawn := map[uint64]int{}
	for range 1000 {
		wait := catchup.Unavailable("a-request").Refusal.RetryAfterMs
		require.GreaterOrEqual(t, wait, uint64(1000))
		require.LessOrEqual(t, wait, uint64(5000))
		drawn[wait/1000]++
	}
	for second := uint64(1); second <= 4; second++ {
		require.Greater(t, drawn[second], 100, "waits of %d seconds of 1000: %v", second, drawn)
	}
}

func TestTheMomentOfARenewalIsDrawnAtRandomBetweenSixAndEightMinutesBeforeTheEnd(t *testing.T) {
	t.Parallel()
	drawn := map[int]int{}
	for range 1000 {
		before := catchup.RenewBefore()
		require.GreaterOrEqual(t, before, 6*time.Minute)
		require.LessOrEqual(t, before, 8*time.Minute)
		drawn[int((before-6*time.Minute)/(30*time.Second))]++
	}
	for half := range 4 {
		require.Greater(t, drawn[half], 100, "renewals of 1000 by half minute: %v", drawn)
	}
}

func (b *bench) beat(t *testing.T, instance string, mail *native.HeartbeatMailRequest) native.HeartbeatAnswer {
	t.Helper()
	id := b.postBeat(t, instance, mail)
	answer, err := native.DecodeHeartbeatAnswer(b.answer(t, id))
	require.NoError(t, err)
	require.Empty(t, answer.MailFault)
	require.Equal(t, id, answer.RequestID)
	return answer
}

func (b *bench) postBeat(t *testing.T, instance string, mail *native.HeartbeatMailRequest) (id string) {
	t.Helper()
	id = benchID()
	body, err := native.EncodeHeartbeatRequest(native.HeartbeatRequest{
		RequestID: id, Presence: &native.Presence{SessionID: benchSession, ClientInstanceID: instance, Host: "devbox"}, Mail: mail,
	})
	require.NoError(t, err)
	require.NoError(t, b.conn.Publish(b.subject(t, native.HeartbeatVerb), body))
	return id
}

func requireUnknownMail(t *testing.T, answer native.HeartbeatAnswer, least, most time.Duration) {
	t.Helper()
	require.Nil(t, answer.Refusal)
	require.Equal(t, native.HeartbeatPresenceStands, answer.Presence)
	require.NotNil(t, answer.Mail)
	require.Equal(t, native.HeartbeatMailStateUnknown, answer.Mail.State)
	requireWait(t, answer.Mail.RetryAfterMs, least, most)
}

func TestTheMailOfAHeartbeatStandsInItsPresence(t *testing.T) {
	t.Parallel()
	seq := uint64(7)
	known := native.HeartbeatMail{
		State: native.HeartbeatMailStateKnown, MailboxID: "m1", LogID: "l1", ListSeq: &seq, ListWrite: strings.Repeat("a", 32), ListRead: true,
		Newest: map[string]uint64{benchSession: 9}, TakenOff: map[string][]string{}, Gaps: true,
	}
	asked, goOn := make(chan string, 1), make(chan struct{})
	b := startBench(t, benchWith{calls: &fakeCalls{stands: func(session string) (native.HeartbeatMail, error) {
		asked <- session
		<-goOn
		return known, nil
	}}})
	id := b.postBeat(t, "c1", &native.HeartbeatMailRequest{MailboxID: "m1", AtHost: map[string]uint64{benchSession: 5}})
	require.Equal(t, benchSession, testwait.Receive(t, "the mail part to begin", asked))
	stored := b.presence(t, "c1").Mail
	close(goOn)
	require.Equal(t, &native.PresenceMail{MailboxID: "m1", AtHost: map[string]uint64{benchSession: 5}}, stored)
	answer, err := native.DecodeHeartbeatAnswer(b.answer(t, id))
	require.NoError(t, err)
	require.Equal(t, native.HeartbeatPresenceStands, answer.Presence)
	require.Equal(t, &known, answer.Mail)
	b.awaitMetric(t, `envoy_catchup_heartbeats_total{outcome="stands"}`, 1)
	require.EqualValues(t, 1, b.metric(t, `envoy_catchup_heartbeat_mail_total{outcome="known"}`))
}

// A replica asks for the list of private projects by itself once it has signed in, so the test listens only after that
// question has its answer. It listens to requests alone, since the NATS server also publishes below $JS for each of them.
func TestAHeartbeatWithoutMailIsAnsweredByItsOneWrite(t *testing.T) {
	t.Parallel()
	b := startBench(t, benchWith{})
	b.service.PrivateList(t.Context())
	sent := make(chan *natsgo.Msg, 64)
	for _, subjects := range []string{"$KV.>", "$JS.API.>"} {
		_, err := b.conn.ChanSubscribe(subjects, sent)
		require.NoError(t, err)
	}
	id := b.postBeat(t, "c1", nil)
	require.Equal(t, `{"request_id":"`+id+`","result":{"presence":"stands"}}`, string(b.answer(t, id)))
	write, err := native.PresenceKeySubject(benchSession, "c1")
	require.NoError(t, err)
	require.Len(t, sent, 1)
	written := <-sent
	require.Equal(t, write, written.Subject)
	plain, err := native.EncodePresence(native.Presence{SessionID: benchSession, ClientInstanceID: "c1", Host: "devbox"})
	require.NoError(t, err)
	require.Equal(t, string(plain), string(written.Data))
	require.Zero(t, b.calls.asked.Load())
	for _, outcome := range []string{"known", "unknown", "bad_mail", "no_place"} {
		require.Zero(t, b.metric(t, fmt.Sprintf("envoy_catchup_heartbeat_mail_total{outcome=%q}", outcome)), outcome)
	}
}

func TestAMailPartHoldsNoPlaceOfAPresence(t *testing.T) {
	t.Parallel()
	entered, hung := make(chan struct{}), make(chan struct{})
	b := startBench(t, benchWith{calls: &fakeCalls{stands: func(string) (native.HeartbeatMail, error) {
		close(entered)
		<-hung
		return native.HeartbeatMail{}, errors.New("a fault")
	}}})
	id := b.postBeat(t, "c1", &native.HeartbeatMailRequest{})
	testwait.Receive(t, "the mail part to begin", entered)
	underWay, settled := b.metric(t, "envoy_catchup_writes_under_way"), b.service.Settled()
	close(hung)
	require.Zero(t, underWay, "the mail part holds a place of the writes")
	require.True(t, settled, "the mail part holds a place of the heartbeats")
	answer, err := native.DecodeHeartbeatAnswer(b.answer(t, id))
	require.NoError(t, err)
	requireUnknownMail(t, answer, calls.RetryMin, calls.RetryMax)
}

func TestAHeartbeatDoesNotWaitForTheLook(t *testing.T) {
	t.Parallel()
	looks, found := make(chan []map[string]uint64, 1), make(chan *calls.Owed)
	b := startBench(t, benchWith{calls: &fakeCalls{
		stands: func(string) (native.HeartbeatMail, error) {
			return native.HeartbeatMail{
				State: native.HeartbeatMailStateKnown, MailboxID: "m1", LogID: "l1", Newest: map[string]uint64{benchSession: 9}, TakenOff: map[string][]string{},
			}, nil
		},
		owed: func(session string, programs []map[string]uint64) (*calls.Owed, error) {
			require.Equal(t, benchSession, session)
			looks <- programs
			return <-found, nil
		},
	}})
	defer close(found)
	mail := &native.HeartbeatMailRequest{MailboxID: "m1", AtHost: map[string]uint64{benchSession: 5}}
	b.beat(t, "c1", mail)
	b.beat(t, "c2", nil)
	b.awaitMetric(t, `envoy_catchup_heartbeats_total{outcome="stands"}`, 2)
	b.clock.Advance(time.Minute)
	b.beat(t, "c1", mail)
	require.Equal(t, []map[string]uint64{{benchSession: 5}}, testwait.Receive(t, "the look to begin", looks), "a program that reads no mail has a say")
	b.beat(t, "c1", mail)
	b.awaitMetric(t, `envoy_catchup_heartbeats_total{outcome="stands"}`, 4)
	require.Zero(t, b.metric(t, "envoy_catchup_oldest_owed_seconds"))
	require.True(t, b.service.Settled(), "a look holds a place of the heartbeats")
	found <- &calls.Owed{Mailbox: benchSession, Behind: 5, Seq: 6, StoredAt: b.clock.Now().Add(-time.Minute)}
	b.awaitMetric(t, "envoy_catchup_oldest_owed_seconds", 60)
}

func TestAMailPartThatHangsIsAnsweredInTime(t *testing.T) {
	t.Parallel()
	hung := make(chan struct{})
	b := startBench(t, benchWith{calls: &fakeCalls{stands: func(string) (native.HeartbeatMail, error) {
		<-hung
		return native.HeartbeatMail{}, errors.New("a fault")
	}}})
	defer close(hung)
	until := b.clock.Now().Add(mailLimit)
	id := b.postBeat(t, "c1", &native.HeartbeatMailRequest{})
	b.clock.AwaitArmedAt(t, "the limit of the mail part", until)
	b.clock.Advance(mailLimit)
	answer, err := native.DecodeHeartbeatAnswer(b.answer(t, id))
	require.NoError(t, err)
	requireUnknownMail(t, answer, calls.RetryMin, calls.RetryMax)
	require.NoError(t, b.service.Failure(), "a fault of the mail counts as a presence that was not written")
}

func TestAHeartbeatDoesNotWaitForItsNames(t *testing.T) {
	t.Parallel()
	entered, held := make(chan struct{}, 2), make(chan struct{})
	seq := uint64(7)
	known := native.HeartbeatMail{
		State: native.HeartbeatMailStateKnown, MailboxID: "m1", LogID: "l1", ListSeq: &seq, ListWrite: strings.Repeat("a", 32), ListRead: true,
		Newest: map[string]uint64{benchSession: 9}, TakenOff: map[string][]string{},
	}
	b := startBench(t, benchWith{calls: &fakeCalls{
		stands: func(string) (native.HeartbeatMail, error) { return known, nil },
		follows: func() {
			entered <- struct{}{}
			<-held
		},
	}})
	defer close(held)
	for range 2 {
		id := b.postBeat(t, "c1", &native.HeartbeatMailRequest{})
		answer, err := native.DecodeHeartbeatAnswer(b.answer(t, id))
		require.NoError(t, err)
		require.Equal(t, native.HeartbeatPresenceStands, answer.Presence)
		require.NotNil(t, answer.Mail)
		require.Equal(t, native.HeartbeatMailStateKnown, answer.Mail.State)
		testwait.Receive(t, "the look at the names to begin", entered)
	}
	require.True(t, b.service.Settled(), "the look at the names holds a place of the heartbeats")
}

func TestALookAtAProgramsRightsThatFailsIsCounted(t *testing.T) {
	t.Parallel()
	name, err := programname.Name("https://cluster.example", "system:serviceaccount:billing:watch")
	require.NoError(t, err)
	contextID, err := benchScope.ContextID(name)
	require.NoError(t, err)
	subject, err := native.SessionServiceSubject(native.HeartbeatVerb, name, contextID)
	require.NoError(t, err)
	replies, err := native.SessionServiceReplyPrefix(name, contextID)
	require.NoError(t, err)
	looks := make(chan error, 1)
	b := startBench(t, benchWith{calls: &fakeCalls{takeOff: func(session string) error {
		if session != name {
			return fmt.Errorf("a look at %s", session)
		}
		return <-looks
	}}})
	answers := make(chan *natsgo.Msg, 1)
	_, err = b.conn.ChanSubscribe(replies+".>", answers)
	require.NoError(t, err)
	beat := func(request native.HeartbeatRequest, want string) {
		t.Helper()
		request.RequestID = benchID()
		body, err := native.EncodeHeartbeatRequest(request)
		require.NoError(t, err)
		require.NoError(t, b.conn.Publish(subject, body))
		answer, err := native.DecodeHeartbeatAnswer(testwait.Receive(t, "the answer to a program's heartbeat", answers).Data)
		require.NoError(t, err)
		require.Equal(t, want, string(answer.Presence))
	}
	stands := native.HeartbeatRequest{Presence: &native.Presence{SessionID: name, ClientInstanceID: "c1", Host: "devbox"}}
	const failed = "envoy_catchup_take_offs_failed_total"

	looks <- nil
	beat(stands, string(native.HeartbeatPresenceStands))
	looks <- errors.New("a test")
	beat(stands, string(native.HeartbeatPresenceStands))
	b.awaitMetric(t, failed, 1)
	looks <- errors.New("a test")
	beat(native.HeartbeatRequest{End: "c1"}, string(native.HeartbeatPresenceEnded))
	b.awaitMetric(t, failed, 2)
	release := b.service.FillMailParts()
	beat(stands, string(native.HeartbeatPresenceStands))
	b.awaitMetric(t, failed, 3)
	release()
	require.NoError(t, b.stop())
	require.Equal(t, 3.0, b.metric(t, failed), "a look that did not fail is counted")
}

func TestAFaultOfTheMailLeavesThePresence(t *testing.T) {
	t.Parallel()
	next := make(chan func() (native.HeartbeatMail, error), 1)
	b := startBench(t, benchWith{calls: &fakeCalls{stands: func(string) (native.HeartbeatMail, error) { return (<-next)() }}})
	mail := &native.HeartbeatMailRequest{MailboxID: "m1", AtHost: map[string]uint64{benchSession: 5}}

	next <- func() (native.HeartbeatMail, error) {
		return native.HeartbeatMail{}, &lists.TryAgain{Why: "a test"}
	}
	requireUnknownMail(t, b.beat(t, "c1", mail), calls.RetryMin, calls.RetryMax)

	next <- func() (native.HeartbeatMail, error) {
		return native.HeartbeatMail{State: native.HeartbeatMailStateKnown, MailboxID: "no id"}, nil
	}
	requireUnknownMail(t, b.beat(t, "c1", mail), calls.RetryMin, calls.RetryMax)
	b.awaitMetric(t, `envoy_catchup_heartbeat_mail_total{outcome="unknown"}`, 2)

	release := b.service.FillMailParts()
	requireUnknownMail(t, b.beat(t, "c1", mail), calls.RetryMin, calls.RetryMax)
	release()
	b.awaitMetric(t, `envoy_catchup_heartbeat_mail_total{outcome="no_place"}`, 1)
	require.NotNil(t, b.presence(t, "c1").Mail)

	id := benchID()
	require.NoError(t, b.conn.Publish(b.subject(t, native.HeartbeatVerb), fmt.Appendf(nil,
		`{"request_id":%q,"presence":%s,"mail":{"mailbox_id":5}}`, id, presenceText(t, native.Presence{SessionID: benchSession, ClientInstanceID: "c2"}))))
	bad, err := native.DecodeHeartbeatAnswer(b.answer(t, id))
	require.NoError(t, err)
	requireUnknownMail(t, bad, time.Minute, time.Minute)
	require.Nil(t, b.presence(t, "c2").Mail)
	b.awaitMetric(t, `envoy_catchup_heartbeat_mail_total{outcome="bad_mail"}`, 1)

	b.awaitMetric(t, `envoy_catchup_heartbeats_total{outcome="stands"}`, 4)
	require.NoError(t, b.service.Failure(), "a fault of the mail counts as a presence that was not written")
	require.EqualValues(t, 2, b.calls.asked.Load())
}

func presenceText(t *testing.T, record native.Presence) string {
	t.Helper()
	text, err := native.EncodePresence(record)
	require.NoError(t, err)
	return string(text)
}
