package catchup_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	firstCopy  = "01942a53-6b1e-7c3d-8e5f-0123456789ab"
	secondCopy = "01942a53-6b1f-7c3d-8e5f-0123456789ab"
	thirdCopy  = "01942a53-6b20-7c3d-8e5f-0123456789ab"
	randomCopy = "ffffffff-6b20-4c3d-8e5f-0123456789ab"
)

func (b *bench) sends(t *testing.T, request native.HeartbeatRequest) native.HeartbeatAnswer {
	t.Helper()
	request.RequestID = benchID()
	body, err := native.EncodeHeartbeatRequest(request)
	require.NoError(t, err)
	require.NoError(t, b.conn.Publish(b.subject(t, native.HeartbeatVerb), body))
	own := b.replies + "." + request.RequestID
	msg := testwait.Receive(t, "the answer to the heartbeat", b.answers)
	for msg.Subject != own {
		msg = testwait.Receive(t, "the answer to this heartbeat after another one's second answer", b.answers)
	}
	answer, err := native.DecodeHeartbeatAnswer(msg.Data)
	require.NoError(t, err)
	require.Equal(t, request.RequestID, answer.RequestID)
	require.Nil(t, answer.Refusal)
	return answer
}

func copyOf(instance string) *native.Presence {
	return &native.Presence{SessionID: benchSession, ClientInstanceID: instance, Host: "devbox"}
}

func (b *bench) hears(t *testing.T, instance, newer string) {
	t.Helper()
	answer := b.sends(t, native.HeartbeatRequest{Presence: copyOf(instance), NewerWanted: true})
	isNewer := newer != ""
	require.Equal(t, native.HeartbeatAnswer{RequestID: answer.RequestID, Presence: native.HeartbeatPresenceStands, Newer: &isNewer, NewerID: newer}, answer)
}

func (b *bench) hearsNothing(t *testing.T, request native.HeartbeatRequest) {
	t.Helper()
	answer := b.sends(t, request)
	require.Equal(t, native.HeartbeatAnswer{RequestID: answer.RequestID, Presence: native.HeartbeatPresenceStands}, answer)
}

func TestTheOlderOfTwoCopiesHearsOfTheNewerWhileItIsThere(t *testing.T) {
	t.Parallel()
	b := startBench(t, benchWith{})
	b.hears(t, firstCopy, "")
	b.hears(t, secondCopy, "")
	b.hears(t, firstCopy, secondCopy)
	b.hears(t, thirdCopy, "")
	b.hears(t, firstCopy, thirdCopy)
	b.hears(t, secondCopy, thirdCopy)
	require.Equal(t, native.HeartbeatPresenceEnded, b.sends(t, native.HeartbeatRequest{End: thirdCopy}).Presence)
	b.hears(t, firstCopy, secondCopy)

	b.clock.Advance(270 * time.Second)
	b.hears(t, firstCopy, secondCopy)
	b.clock.Advance(90 * time.Second)
	b.hears(t, firstCopy, "")
}

func TestOnlyCopiesWhoseIDSaysWhenTheyStartedAreCompared(t *testing.T) {
	t.Parallel()
	b := startBench(t, benchWith{})
	b.hearsNothing(t, native.HeartbeatRequest{Presence: copyOf(randomCopy), NewerWanted: true})
	b.hearsNothing(t, native.HeartbeatRequest{Presence: copyOf(""), NewerWanted: true})
	b.hears(t, firstCopy, "")
	b.hearsNothing(t, native.HeartbeatRequest{Presence: copyOf(secondCopy)})
	b.hearsNothing(t, native.HeartbeatRequest{Presence: copyOf(firstCopy)})
	b.hears(t, firstCopy, secondCopy)
}

func TestTheWordOnANewerCopyStandsBesideTheMail(t *testing.T) {
	t.Parallel()
	known := native.HeartbeatMail{
		State: native.HeartbeatMailStateKnown, MailboxID: "m1", LogID: "l1", Newest: map[string]uint64{benchSession: 0}, TakenOff: map[string][]string{},
	}
	b := startBench(t, benchWith{calls: &fakeCalls{stands: func(string) (native.HeartbeatMail, error) { return known, nil }}})
	b.hears(t, secondCopy, "")
	answer := b.sends(t, native.HeartbeatRequest{Presence: copyOf(firstCopy), NewerWanted: true, Mail: &native.HeartbeatMailRequest{}})
	require.Equal(t, &known, answer.Mail)
	require.Equal(t, secondCopy, answer.NewerID)
}

func TestAPresenceStandsWhereTheOtherCopiesCannotBeRead(t *testing.T) {
	t.Parallel()
	b := startBench(t, benchWith{})
	b.hears(t, secondCopy, "")
	release := b.service.FillReads(t.Context(), stores.HeartbeatMail)
	b.hearsNothing(t, native.HeartbeatRequest{Presence: copyOf(firstCopy), NewerWanted: true})
	require.Equal(t, "devbox", b.presence(t, firstCopy).Host)
	release()
	b.hears(t, firstCopy, secondCopy)
}
