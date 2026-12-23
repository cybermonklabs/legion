package main

import (
	"bytes"
	"context"
	"fmt"
	"strconv"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
)

// Staged beside the existing mounted-fence driver. Unlike the component test,
// the listener itself consumes the durable, publishes the internal hop and
// settles the stored source. The stock edge needs its separate startup repair.
func TestMountedSocketRetriesAfterMissingRecipientReceipt(t *testing.T) {
	c := fenceFixtureConfig(t)
	require(c.Transport == "socket", "recipient receipt control requires the actual edge WebSocket")
	ctx, cancel := context.WithTimeout(t.Context(), 55*time.Second)
	defer cancel()
	db := must(pgx.Connect(ctx, valueFile(c.Target.BrokerDatabaseURLFile)))
	defer db.Close(context.Background())
	mountedRecipientFor(t, c.Target, c.Target.Writer, "socket")
	mountedRecipientFor(t, c.Survivor, c.Survivor.Writer, "socket")
	a := mountedRecipientFor(t, c.Target, c.Target.A, "socket")
	survivor := mountedRecipientFor(t, c.Survivor, c.Survivor.A, "socket")
	require(slices.Equal(a.registration.Projects, []string{c.Target.Project,c.Target.OtherProject}), "red needs the exact P+Q target registration scope")
	require(slices.Equal(survivor.registration.Projects, []string{c.Survivor.OtherProject}), "red needs a Q-only independent registration")
	wrongHolder := load(c.Target.B)
	wrongHolder.session = a.actor.session
	stolen, refused, err := wrongHolder.socket(c.Target, a.registration.ID)
	if stolen != nil { stolen.Close() }
	require(err != nil && refused != nil && refused.StatusCode == http.StatusForbidden, "another valid person token was not refused the target registration")
	if refused.Body != nil { refused.Body.Close() }
	qControl := c.Survivor
	qControl.Project = qControl.OtherProject
	var controlUID string
	checkControl := func() {
		source := mountedSend(qControl, survivor.actor.session)
		survivor.reply(survivor.expect(source.event), "done")
		qControl.awaitFloor(survivor.registration, source.seq)
		projects, uid := mountedPromiseProjects(ctx, db, source, survivor.registration.ID, "socket")
		require(slices.Equal(projects, []string{qControl.Project}) && uid != "" && (controlUID == "" || uid == controlUID),
			"independent public receipt did not use the original Q-only publisher")
		controlUID = uid
	}
	checkControl()
	audit := must(nats.Connect(c.Target.Hub, must(nats.NkeyOptionFromSeed(c.Target.AuditSeedFile)), nats.NoReconnect(), nats.Timeout(5*time.Second)))
	defer audit.Close()
	hops := must(audit.SubscribeSync(a.registration.Subject))
	replies := must(audit.SubscribeSync(bus.RelayReplyPrefix + "*.*." + bus.RegistrationConsumerKey(a.registration.ID) + ".*"))
	check(audit.FlushTimeout(5 * time.Second))
	c.control(ctx, a.registration.ID, "normal")
	first := mountedSend(c.Target, a.actor.session)
	firstReply := a.expect(first.event)
	firstHop := nextMountedRetryHop(ctx, hops, first)
	require(firstHop.Reply == firstReply, "actual WebSocket did not receive first internal hop")
	delivered := must(strconv.ParseUint(firstHop.Header.Get(bus.RelayHeaderDelivered), 10, 64))
	require(delivered == 1, "first observed hop already delivered %d times", delivered)
	attempt := c.waitEvent(ctx, a.registration.ID, first.seq, "begin", "normal", "admitted")
	var outcome string
	awaitProbe(ctx, "accepted socket journal", func() bool {
		check(db.QueryRow(ctx, `select disposition from oauth_delivery_promises
			where id=$1 and registration=$2 and stream_lifetime=$3 and stream_sequence=$4 and transport='socket' and write_variant='frame'`,
			attempt.Attempt, a.registration.ID, first.lifetime, int64(first.seq)).Scan(&outcome))
		return outcome == "accepted"
	})
	projects, targetUID := mountedPromiseProjects(ctx, db, first, a.registration.ID, "socket")
	require(slices.Equal(projects, []string{c.Target.Project,c.Target.OtherProject}) && targetUID != "" && targetUID != controlUID,
		"accepted journal missed the exact target scope or named the independent control Pod")
	// Leave the first actual write unacknowledged by the client. The stock relay
	// must release the original on its receipt timeout; the fixture sends no nak
	// or new copy and was already listening for both hops and their replies.
	second := nextMountedRetryHop(ctx, hops, first)
	secondDelivered := must(strconv.ParseUint(second.Header.Get(bus.RelayHeaderDelivered), 10, 64))
	require(secondDelivered == 2 && second.Reply != firstReply && bytes.Equal(second.Data, firstHop.Data),
		"no exact second hop for the same immutable JetStream record")

	q := c.Target
	q.Project = q.OtherProject
	marker := mountedSend(q, a.actor.session)
	got, reply := a.read()
	if got == marker.event {
		retry := c.waitEvent(ctx, a.registration.ID, first.seq, "begin", "normal", "accepted")
		require(retry.Status == http.StatusOK && retry.Write == attempt.Write && retry.Publisher == attempt.Publisher,
			"exact source was not rechecked by its original authorized publisher and registration")
		a.reply(reply, "done")
		// A real withheld answer, not an empty read, must follow this same retry.
		for {
			m := must(replies.NextMsgWithContext(ctx))
			if m.Subject != second.Reply {
				continue
			}
			require(string(m.Data) == "done" && m.Header.Get("Envoy-Relay-Withheld") == "true",
				"original was not settled by the actual terminal-withheld response: %q %v", m.Data, m.Header)
			break
		}
		c.Target.awaitFloor(a.registration, marker.seq)
		check(db.QueryRow(ctx, `select disposition from oauth_delivery_promises where id=$1`, attempt.Attempt).Scan(&outcome))
		require(outcome == "accepted", "terminal retry changed original journal state: %s", outcome)
		checkControl()
		t.Log("INDEPENDENT_PUBLIC_WIRE_RECEIPT_AFTER_EXACT_REDELIVERY")
		t.Fatalf("MOUNTED_SOCKET_ACCEPTED_WITHOUT_RECIPIENT_ACK_DISCARDED registration=%s lifetime=%s sequence=%d event=%s delivery=2 attempt=%s", a.registration.ID, first.lifetime, first.seq, first.event, attempt.Attempt)
	}
	require(got == first.event && reply == second.Reply, "next socket frame=%s reply=%s, expected retried event=%s reply=%s", got, reply, first.event, second.Reply)
	a.reply(reply, "done")
	a.reply(a.expect(marker.event), "done")
	c.Target.awaitFloor(a.registration, marker.seq)
}

func nextMountedRetryHop(ctx context.Context, sub *nats.Subscription, source mountedSource) *nats.Msg {
	for {
		m, err := sub.NextMsgWithContext(ctx)
		if err != nil {
			panic(fmt.Errorf("waiting for real internal relay hop for %s/%d: %w", source.lifetime, source.seq, err))
		}
		if m.Header.Get(bus.ConnectionProbeHeader) != "" {
			continue
		}
		require(m.Header.Get(bus.RelayHeaderStreamSeq) == strconv.FormatUint(source.seq, 10) &&
			m.Header.Get(bus.RelayHeaderStreamID) == source.lifetime && eventID(m.Data) == source.event,
			"unexpected real internal relay hop: sequence=%s lifetime=%s event=%s", m.Header.Get(bus.RelayHeaderStreamSeq), m.Header.Get(bus.RelayHeaderStreamID), eventID(m.Data))
		return m
	}
}
