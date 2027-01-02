//go:build natslive

package catchup_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvpublish"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

const owedSeries = "envoy_catchup_oldest_owed_seconds"

func (f *fed) beats(t *testing.T, r *replica, program string, has uint64) {
	t.Helper()
	record := presenceOf(sessionID(f.session), program)
	request := native.HeartbeatRequest{RequestID: newRequestID(), Presence: &record, Mail: &native.HeartbeatMailRequest{}}
	if has != 0 {
		request.Mail.MailboxID, request.Mail.AtHost = mailName, map[string]uint64{f.session: has}
	}
	body, err := native.EncodeHeartbeatRequest(request)
	require.NoError(t, err)
	postCall(t, f.h.admin, followerScope, native.HeartbeatVerb, f.session, body)
	msg := testwait.Receive(t, "the answer to a heartbeat of "+f.session, f.answers)
	for msg.Subject != f.replies+"."+request.RequestID {
		msg = testwait.Receive(t, "the answer to a heartbeat of "+f.session, f.answers)
	}
	answer, err := native.DecodeHeartbeatAnswer(msg.Data)
	require.NoError(t, err)
	require.Equal(t, native.HeartbeatMailStateKnown, answer.Mail.State)
	testwait.Until(t, "the heartbeat's look to end", func() (string, bool) {
		stands, known := r.metric(t, `envoy_catchup_heartbeats_total{outcome="stands"}`), r.metric(t, `envoy_catchup_heartbeat_mail_total{outcome="known"}`)
		looks := r.service.Looks()
		return fmt.Sprintf("%g heartbeats stand, %g know their mail, %d looks", stands, known, looks), stands == known && looks == 0
	})
}

func TestTheOldestOwedCopy(t *testing.T) {
	t.Parallel()
	h, _ := startHubWithAuth(t, natsgrant.MailLoginLife)
	mailStores(t, h, h)
	synced := testnats.LastSequence(t, h.admin, bus.PrivateProjectsBucket, bus.PrivateProjectsSyncedKey)
	require.NoError(t, kvpublish.Delete(testnats.Context(t), h.admin, privateKeys+bus.PrivateProjectsSyncedKey, synced))
	event := issueEvent("ALPHA", `{"title":"open"}`)
	logged := time.Now().Add(-20 * time.Minute)
	works, shares, held := h.feed(t, "ses_works"), h.feed(t, "ses_shares"), h.feed(t, "ses_held")
	atWork, _ := works.getsEvent(t, event, logged, 0)
	shared, _ := shares.getsEvent(t, event, logged, 0)
	held.getsEvent(t, event, logged, 0)
	r := startWithoutDuties(t, h.url)
	h.store.AwaitInterest(t, callSubject(t, held))

	page := held.mail(t, nil)
	require.Empty(t, page.Copies, "a copy goes out although nobody knows whether its project is private")
	require.NotZero(t, page.RetryAfterMs)

	works.beats(t, r, "c1", atWork.Seq)
	shares.beats(t, r, "c1", shared.Seq)
	shares.beats(t, r, "c2", 0)
	held.beats(t, r, "c1", 0)
	require.Zero(t, r.metric(t, owedSeries))

	r.advance(t, time.Minute)
	works.beats(t, r, "c1", atWork.Seq)
	shares.beats(t, r, "c2", 0)
	require.Zero(t, r.metric(t, owedSeries), "%s", r.logs)
	require.NotContains(t, r.logs.String(), "session's mail")
	held.beats(t, r, "c1", 0)
	require.InDelta(t, r.clock.Now().Sub(logged).Seconds(), r.metric(t, owedSeries), 0.001)
	r.awaitLine(t, "the session whose mail waits", "a session's mail waits although its host could take it", `"session":"ses_held"`)
}
