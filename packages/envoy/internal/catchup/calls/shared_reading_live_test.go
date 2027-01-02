//go:build natslive

package calls

import (
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestHeartbeatsSpreadOverASecondShareWhatIsTheSameForAll(t *testing.T) {
	r := startRig(t)
	const session, heartbeats, sharedEvery = "ses_a", 200, 50 * time.Millisecond
	r.signIn(session, ownTopic)
	r.fanoutReads(session, copied(5, 0))
	require.True(t, r.stands(session).ListRead)
	questions := make(chan *nats.Msg, 64*heartbeats)
	_, err := r.admin.ChanSubscribe("$JS.API.STREAM.>", questions)
	require.NoError(t, err)
	require.NoError(t, r.admin.FlushWithContext(testnats.Context(t)))

	type stood struct {
		mail native.HeartbeatMail
		err  error
	}
	ended := make(chan stood, heartbeats)
	ctx := r.context()
	began := time.Now()
	beats := time.NewTicker(time.Second / heartbeats)
	defer beats.Stop()
	for range heartbeats {
		<-beats.C
		go func() {
			mail, _, err := r.calls.MailStands(ctx, r.conn, session)
			ended <- stood{mail, err}
		}()
	}
	for range heartbeats {
		got := testwait.Receive(t, "the mail part of a heartbeat", ended)
		require.NoError(t, got.err)
		require.True(t, got.mail.ListRead)
	}
	most := int(time.Since(began)/sharedEvery) + 1
	require.NoError(t, r.admin.FlushWithContext(testnats.Context(t)))

	own, shared := 0, map[string]int{}
	for len(questions) != 0 {
		msg := <-questions
		if question := msg.Subject + " " + string(msg.Data); strings.Contains(question, session) || strings.Contains(question, "envoy_fanout.place.") {
			own++
		} else {
			shared[question]++
		}
	}
	require.LessOrEqual(t, own, 4*heartbeats)
	require.Len(t, shared, 6)
	for question, times := range shared {
		require.LessOrEqual(t, times, most, question)
	}
	t.Logf("%d heartbeats asked %d questions of their own and shared %v", heartbeats, own, shared)
}
