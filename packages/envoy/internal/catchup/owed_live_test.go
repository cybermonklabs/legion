//go:build natslive

package catchup_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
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
	mailStores(t, h)
	h.put(t, "$KV."+bus.PrivateProjectsBucket+".BETA", []byte("123 committed"))
	const slack = "notifications.slack.T1.C0123456789.message"
	logged := time.Now().Add(-20 * time.Minute)
	works, shares, held := h.feed(t, "ses_works"), h.feed(t, "ses_shares"), h.feed(t, "ses_held")
	atWork, _ := works.getsOn(t, slack, "in work", logged)
	shared, _ := shares.getsOn(t, slack, "in one program", logged)
	held.getsOn(t, slack, "of a channel whose projects are not known", logged)
	r := startWithoutDuties(t, h.url)
	h.store.AwaitInterest(t, callSubject(t, held))

	page := held.mail(t, nil)
	require.Empty(t, page.Copies, "a copy goes out although a right for it cannot be read")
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
