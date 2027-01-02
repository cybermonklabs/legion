package intake

import (
	"errors"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/testnatsinprocess"

	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testnkeys"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestScopedReadFindsFirstStoredMessageAfterBoundary(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	const logical = "legion-go-ACME-private-wake"
	const filter = "private.ACME.notifications.legion.wake"
	const foreign = "private.PEER.notifications.legion.wake"
	const probe = "ENVOY_NOTIFICATIONS.legion-go-ACME-private-wake-probe"
	probeSeed, probeKey := testnkeys.User(t)
	adminSeed, adminKey := testnkeys.User(t)
	_, url := testnats.StartNkeyAuthorizedUsersInProcess(t,
		testnats.NkeyUser{Public: probeKey, Permissions: `{publish: {allow: [
			"$JS.API.CONSUMER.CREATE.` + probe + `.` + filter + `",
			"$JS.API.CONSUMER.MSG.NEXT.` + probe + `"
		]}, subscribe: {allow: ["_INBOX.>"]}}`},
		testnats.NkeyUser{Public: adminKey})
	admin := jetStreamAs(t, url, adminSeed, "store fixture")
	scoped := jetStreamAs(t, url, probeSeed, "scoped probe")
	stream := testnats.CreateStream(t, admin, jetstream.StreamConfig{
		Name: notificationStream, Subjects: []string{"private.*.notifications.legion.wake"},
	})
	consumer, err := stream.CreateConsumer(ctx, jetstream.ConsumerConfig{
		Durable: logical, FilterSubject: filter, AckPolicy: jetstream.AckExplicitPolicy,
	})
	if err != nil {
		t.Fatalf("create the real durable: %v", err)
	}
	info := consumer.CachedInfo()
	for i, subject := range []string{filter, foreign, filter, filter, foreign} {
		msg := &nats.Msg{Subject: subject, Data: []byte("only the store keeps this payload")}
		if i == 2 {
			msg.Header = nats.Header{"Status": {"503"}}
		}
		if _, err := admin.PublishMsg(ctx, msg); err != nil {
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
			if got != tc.want {
				t.Fatalf("read after %d: got sequence %d, want %d", tc.after, got, tc.want)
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

func TestSharedReadFindsTheLastMessageOnItsFilterAtTheStreamLeader(t *testing.T) {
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
	testnats.CreateStream(t, js, jetstream.StreamConfig{
		Name: notificationStream, Subjects: []string{"notifications.>", "private.*.notifications.>"}, Replicas: 3,
	})
	info := &jetstream.ConsumerInfo{
		Name: "legion-go-ACME-dispatch", Stream: notificationStream,
		Config: jetstream.ConsumerConfig{FilterSubject: "notifications.dispatch.issue.>"},
	}
	var reads scopedReads
	if last, err := reads.lastStoredOnFilters(ctx, js, info, true); err != nil || last != 0 {
		t.Fatalf("the last message of a filter with none stored = %d, %v; want none", last, err)
	}
	publish(t, js, "notifications.dispatch.issue.ACME-1.issue.updated", []byte("the project's own issue"))
	last := publish(t, js, "notifications.dispatch.issue.PEER-2.issue.updated", []byte("another project's public issue"))
	publish(t, js, "private.PEER.notifications.dispatch.issue.PEER-3.issue.updated", []byte("another project's private issue"))
	publish(t, js, "notifications.github.acme.widget.pr.42", []byte("another family's message"))
	if got, err := reads.lastStoredOnFilters(ctx, js, info, true); err != nil || got != last.Sequence {
		t.Fatalf("the filter's last message = %d, %v; want %d: the later messages are on other filters", got, err, last.Sequence)
	}
}

func TestScopedDispatchCutDoesNotWaitForAnotherMatch(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	spec := consumerSpec(&lockedBuffer{})
	spec.Scoped = true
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
	stream := testnats.CreateStream(t, js, jetstream.StreamConfig{
		Name: notificationStream, Subjects: []string{"notifications.>", "private.*.notifications.>"},
		Replicas: 3, Storage: jetstream.FileStorage,
	})
	const issue = "notifications.dispatch.issue.CAPTURE-3.issue.updated"
	consumers := &Consumers{spec: spec, js: js}
	for _, row := range []struct{ name, filter string }{
		{dispatchConsumerName(spec.Project), "notifications.dispatch.issue.>"},
		{"legion-go-CAPTURE-private-dispatch", "private.CAPTURE.notifications.dispatch.issue.>"},
		{"legion-go-CAPTURE-private-project", "private.CAPTURE.notifications.dispatch.project.CAPTURE.project.updated"},
	} {
		durable, err := stream.CreateConsumer(ctx, jetstream.ConsumerConfig{
			Durable: row.name, FilterSubject: row.filter, AckPolicy: jetstream.AckExplicitPolicy,
		})
		if err != nil {
			t.Fatal(err)
		}
		consumers.lanes = append(consumers.lanes, intakeLane{consumer: durable, progress: newConsumerProgress(row.name), dispatch: true})
	}
	decoy := func() *jetstream.PubAck {
		return publish(t, js, "private.PEER.notifications.dispatch.issue.PEER-3.issue.updated", []byte(`{}`))
	}
	reconcile := func(want *jetstream.PubAck, reached bool) RecoveryBarrier {
		t.Helper()
		target, position, err := consumers.ReconcileDispatch(ctx)
		if err != nil || target.sequence != int64(want.Sequence) || position.Reached(target) != reached {
			t.Fatalf("after publish %d: cut sequence %d, position %+v, error %v; want cut %d and reached %t",
				want.Sequence, target.sequence, position, err, want.Sequence, reached)
		}
		if target.String() != "stream cut" || target.LogValue().String() != "stream cut" {
			t.Fatal("formatting the barrier exposes its shared stream sequence")
		}
		return target
	}
	reconcile(decoy(), true)
	sent := publish(t, js, issue, []byte(`{}`))
	open := consumers.lanes[0].consumer
	msg, err := open.Next(jetstream.FetchContext(ctx))
	if err != nil {
		t.Fatal(err)
	}
	meta, err := msg.Metadata()
	if err != nil || meta.Sequence.Stream != sent.Sequence {
		t.Fatalf("in-flight delivery = %+v, %v; want %d", meta, err, sent.Sequence)
	}
	cut := reconcile(decoy(), false)
	publish(t, js, "private.CAPTURE."+issue, []byte(`{}`))
	foreign := decoy()
	if err := msg.DoubleAck(ctx); err != nil {
		t.Fatal(err)
	}
	if position, err := consumers.DispatchPosition(ctx, cut); err != nil || !position.Reached(cut) {
		t.Fatalf("a post-cut delivery holds the earlier cut: position %+v, error %v", position, err)
	}
	reconcile(foreign, false)
	private, err := consumers.lanes[1].consumer.Next(jetstream.FetchContext(ctx))
	if err != nil {
		t.Fatal(err)
	}
	if err := private.DoubleAck(ctx); err != nil {
		t.Fatal(err)
	}
	reconcile(foreign, true)
	if err := stream.DeleteMsg(ctx, foreign.Sequence); err != nil {
		t.Fatal(err)
	}
	reconcile(foreign, true)
}
