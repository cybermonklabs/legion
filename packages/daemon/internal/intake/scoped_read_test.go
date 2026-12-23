package intake

import (
	"errors"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/testnatsinprocess"

	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testnkeys"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestScopedReadFindsFirstStoredMessageAfterBoundary(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	const logical = "legion-go-ACME-wake-project"
	const filter = "private.ACME.notifications.legion.acme.wake"
	const foreign = "private.PEER.notifications.legion.peer.wake"
	const probe = "ENVOY_NOTIFICATIONS.legion-go-ACME-wake-project-probe"
	probeSeed, probeKey := testnkeys.User(t)
	adminSeed, adminKey := testnkeys.User(t)
	// Allow the three probe requests and nothing else: a whole-stream read, pull on the
	// real durable, or create with a different name or filter cannot answer.
	_, url := testnats.StartNkeyAuthorizedUsersInProcess(t,
		testnats.NkeyUser{Public: probeKey, Permissions: `{publish: {allow: [
			"$JS.API.CONSUMER.CREATE.` + probe + `.` + filter + `",
			"$JS.API.CONSUMER.MSG.NEXT.` + probe + `",
			"$JS.API.CONSUMER.DELETE.` + probe + `"
		]}, subscribe: {allow: ["_INBOX.>"]}}`},
		testnats.NkeyUser{Public: adminKey})
	admin := jetStreamAs(t, url, adminSeed, "store fixture")
	scoped := jetStreamAs(t, url, probeSeed, "scoped probe")
	stream := testnats.CreateStream(t, admin, jetstream.StreamConfig{
		Name: notificationStream, Subjects: []string{"private.*.notifications.legion.*.wake"},
	})
	consumer, err := stream.CreateConsumer(ctx, jetstream.ConsumerConfig{
		Durable: consumernames.FreshName(logical), FilterSubject: filter, AckPolicy: jetstream.AckExplicitPolicy,
	})
	if err != nil {
		t.Fatalf("create the real durable: %v", err)
	}
	info := consumer.CachedInfo()
	for _, subject := range []string{filter, foreign, filter, filter, foreign} {
		if _, err := admin.Publish(ctx, subject, []byte("only the store keeps this payload")); err != nil {
			t.Fatalf("publish %s: %v", subject, err)
		}
	}

	var reads scopedReads
	for _, tc := range []struct {
		name        string
		after, want uint64
	}{
		{name: "first-not-latest", after: 1, want: 3},
		{name: "same-boundary-again", after: 1, want: 3},
		{name: "strictly-after-new-boundary", after: 3, want: 4},
		{name: "only-foreign-message-after-boundary", after: 4},
		{name: "boundary-beyond-end", after: 10},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := reads.firstStoredAfter(ctx, scoped, info, tc.after)
			if err != nil {
				t.Fatalf("read after %d: %v", tc.after, err)
			}
			if tc.want == 0 {
				if got != nil {
					t.Fatalf("read after %d: got %+v, want no message", tc.after, got)
				}
			} else {
				stored, err := stream.GetMsg(ctx, tc.want)
				if err != nil {
					t.Fatalf("read fixture message %d: %v", tc.want, err)
				}
				if got == nil || got.Sequence != tc.want || !got.Time.Equal(stored.Time) || len(got.Data) != 0 {
					t.Fatalf("read after %d: got %+v, want sequence %d stored at %s and no payload", tc.after, got, tc.want, stored.Time)
				}
			}
		})
	}
	testwait.Until(t, "the last ephemeral read probe to expire", func() (error, bool) {
		_, err := stream.Consumer(ctx, logical+"-probe")
		return err, errors.Is(err, jetstream.ErrConsumerNotFound)
	})
}

func TestScopedReadConfirmsAbsenceAtTheStreamLeader(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	cluster := testnatsinprocess.StartCluster(t, 3)
	conn, err := nats.Connect(cluster.URL())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	const subject = "notifications.github.acme.widget.pr.42"
	testnats.CreateStream(t, js, jetstream.StreamConfig{
		Name: notificationStream, Subjects: []string{"notifications.github.>"}, Replicas: 3,
	})
	ack := publish(t, js, subject, []byte("retained GitHub fact"))
	info := &jetstream.ConsumerInfo{
		Stream: notificationStream,
		Config: jetstream.ConsumerConfig{FilterSubject: "notifications.github.>"},
	}
	if err := confirmScopedEmpty(ctx, js, info, "legion-go-ACME-github-probe-leader", ack.Sequence-1); err == nil ||
		!strings.Contains(err.Error(), "the stream leader did not confirm") {
		t.Fatalf("the leader reported an empty read before the stored message: %v", err)
	}
	if err := confirmScopedEmpty(ctx, js, info, "legion-go-ACME-github-probe-leader", ack.Sequence); err != nil {
		t.Fatalf("the leader did not confirm an empty read after the only message: %v", err)
	}
}
