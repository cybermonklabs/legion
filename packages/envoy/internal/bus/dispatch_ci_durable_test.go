package bus

import (
	"bytes"
	"errors"
	"math"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/cievidence"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestCIDurableDifferencesNamesEachSettingButTheStart(t *testing.T) {
	t.Parallel()
	want := DispatchCIDurableConfig()
	same := want
	same.FilterSubjects = slices.Clone(want.FilterSubjects)
	slices.Reverse(same.FilterSubjects)
	same.DeliverPolicy, same.OptStartSeq = nats.DeliverByStartSequencePolicy, 42
	same.Replicas, same.MaxWaiting, same.Metadata = 3, 512, map[string]string{"_nats.ver": "2.15.4"}
	if differs := CIDurableDifferences(same, want); len(differs) != 0 {
		t.Fatalf("a durable that differs only in its start, its filters' order and the server's own settings differs in %v", differs)
	}
	deployed := nats.ConsumerConfig{
		Durable: DispatchCIDurable, FilterSubject: want.FilterSubjects[0], DeliverSubject: "push.here",
		AckPolicy: nats.AckAllPolicy, ReplayPolicy: nats.ReplayOriginalPolicy, MaxDeliver: 5, MaxAckPending: 10,
		AckWait: time.Second, BackOff: []time.Duration{time.Second}, InactiveThreshold: time.Hour,
	}
	wantDiffers := []string{"filter_subjects", "deliver_subject", "ack_policy", "replay_policy", "max_deliver",
		"max_ack_pending", "ack_wait", "backoff", "inactive_threshold"}
	if differs := CIDurableDifferences(deployed, want); !slices.Equal(differs, wantDiffers) {
		t.Fatalf("a durable differing in every setting differs in %v, want %v", differs, wantDiffers)
	}
}

func TestTheDispatchCIDurableIsDeclaredWithNoDeliveryLimitAndNoInactivityThreshold(t *testing.T) {
	t.Parallel()
	got := DispatchCIDurableConfig()
	if got.Durable != "dispatch-ci" || !slices.Equal(got.FilterSubjects, contracts.DispatchCIFilterSubjects()) || got.FilterSubject != "" ||
		got.AckPolicy != nats.AckExplicitPolicy || got.DeliverPolicy != nats.DeliverNewPolicy || got.ReplayPolicy != nats.ReplayInstantPolicy ||
		got.MaxDeliver != -1 || got.MaxAckPending != 1000 || got.AckWait != 2*time.Minute || len(got.BackOff) != 0 ||
		got.InactiveThreshold != 0 || got.DeliverSubject != "" || got.Replicas != 0 {
		t.Fatalf("DispatchCIDurableConfig() = %+v", got)
	}
}

func TestACIDurableCreateMakesTheDeclaredDurableAndChangesNoOtherOne(t *testing.T) {
	t.Parallel()
	client := ciPullClient(t, false)
	want := DispatchCIDurableConfig()
	if err := client.CreateCIDurable(rowWait(t), want); err != nil {
		t.Fatalf("create %s: %v", want.Durable, err)
	}
	state, err := client.CIConsumerInfo(rowWait(t), want.Durable)
	if err != nil || !state.Exists {
		t.Fatalf("the durable after its create = %+v, %v", state, err)
	}
	if differs := CIDurableDifferences(state.Config, want); len(differs) != 0 || state.Config.DeliverPolicy != nats.DeliverNewPolicy {
		t.Fatalf("the created durable differs in %v, delivers %v; want the declaration, from the next message", differs, state.Config.DeliverPolicy)
	}
	if err := client.CreateCIDurable(rowWait(t), want); err != nil {
		t.Fatalf("the same create again: %v", err)
	}
	other := want
	other.AckWait = time.Minute
	if err := client.CreateCIDurable(rowWait(t), other); !errors.Is(err, ErrDurableExists) {
		t.Fatalf("a create of another configuration = %v, want ErrDurableExists", err)
	}
	if state, err := client.CIConsumerInfo(rowWait(t), want.Durable); err != nil || state.Config.AckWait != want.AckWait || state.Created == 0 {
		t.Fatalf("the durable after a refused create = %+v, %v; want its ack wait %s kept", state, err, want.AckWait)
	}
	if err := client.JS().DeleteStream(Stream); err != nil {
		t.Fatalf("delete %s: %v", Stream, err)
	}
	if err := client.CreateCIDurable(rowWait(t), want); !errors.Is(err, ErrStreamAbsent) {
		t.Fatalf("a create with no stream = %v, want ErrStreamAbsent", err)
	}
}

func TestNotificationStreamInfoReadsTheServersClock(t *testing.T) {
	t.Parallel()
	client := ciPullClient(t, false)
	seqs := publishCIRuns(t, client, 2)
	before := time.Now()
	state, err := client.NotificationStreamInfo(rowWait(t))
	if err != nil {
		t.Fatalf("read %s: %v", Stream, err)
	}
	if state.FirstSeq != seqs[0] || state.LastSeq != seqs[1] || state.Epoch == 0 || state.LastTime.IsZero() || state.Replicas != 1 ||
		state.Now.Before(before.Add(-5*time.Second)) || state.Now.After(time.Now().Add(5*time.Second)) {
		t.Fatalf("the stream's state = %+v; want sequences %d to %d, an epoch, one copy, and the server's clock within 5 s of this one", state, seqs[0], seqs[1])
	}
}

func TestMessageStoredAtReadsTheTimeOfOneMessage(t *testing.T) {
	t.Parallel()
	client := ciPullClient(t, false)
	for _, seq := range publishCIRuns(t, client, 2) {
		msg, err := client.JS().GetMsg(Stream, seq)
		if err != nil {
			t.Fatalf("read %d: %v", seq, err)
		}
		if got, err := client.MessageStoredAt(rowWait(t), seq); err != nil || !got.Equal(msg.Time) {
			t.Errorf("message %d reads stored at %s (%v), want %s", seq, got, err, msg.Time)
		}
		if got, err := client.MessageStoredAt(rowWait(t), seq+2); err != nil || !got.IsZero() {
			t.Errorf("message %d, which the stream does not hold, reads stored at %s (%v), want the zero time", seq+2, got, err)
		}
	}
}

func TestFirstStoredAfterAnswersTheEarliestMessageUnderItsFilters(t *testing.T) {
	t.Parallel()
	client := ciPullClient(t, false)
	publish := func(topic, delivery string) uint64 {
		ack, err := client.PublishAckWithin(rowWait(t), contracts.Envelope{
			EventID: "event-" + delivery, Source: "github", SourceEventID: delivery, Topic: topic,
			DedupeKey: "github." + delivery, IssuedAt: 1, PayloadSummary: topic, Payload: `{}`, TraceID: "trace",
		})
		if err != nil {
			t.Fatalf("publish %s: %v", topic, err)
		}
		return ack.Sequence
	}
	job := publish("notifications.github.octo-org.octo-repo.ci.workflow_job.queued", "job-1")
	publish("notifications.github.octo-org.octo-repo.pr.7.opened", "pr-1")
	run := publish("notifications.github.octo-org.octo-repo.ci.check_run.completed", "run-1")
	laterJob := publish("notifications.github.octo-org.octo-repo.ci.workflow_job.completed", "job-2")
	timeOf := func(seq uint64) time.Time {
		msg, err := client.JS().GetMsg(Stream, seq)
		if err != nil {
			t.Fatalf("read %d: %v", seq, err)
		}
		return msg.Time
	}
	filters := []string{"notifications.github.*.*.ci.workflow_job.>", "notifications.github.*.*.ci.check_run.>"}
	for _, row := range []struct {
		above uint64
		want  uint64
	}{{0, job}, {job, run}, {run, laterJob}} {
		got, found, err := client.FirstStoredAfter(rowWait(t), row.above, filters)
		if err != nil || !found || !got.Equal(timeOf(row.want)) {
			t.Errorf("the first message above %d = %s (found %t, %v), want %d's publish time %s", row.above, got, found, err, row.want, timeOf(row.want))
		}
	}
	if got, found, err := client.FirstStoredAfter(rowWait(t), laterJob, filters); err != nil || found {
		t.Errorf("the first message above the last copy = %s (found %t, %v), want none", got, found, err)
	}
	relay := testnats.StartPublishRewriteRelayOn(t, testnats.URL(t), jsAPI("STREAM.MSG.GET", Stream), func(request []byte) ([]byte, error) {
		return bytes.Replace(request, []byte("workflow_job"), []byte("check_run"), 1), nil
	})
	if got, found, err := serverClient(t, relay.URL()).FirstStoredAfter(rowWait(t), 0, filters[:1]); !errors.Is(err, ErrOtherAnswer) {
		t.Errorf("the first message under %s, answered with one of %s, = %s (found %t, %v), want ErrOtherAnswer", filters[0], filters[1], got, found, err)
	}
}

func TestAPurgeTakesNoAnswerAboutAnotherStream(t *testing.T) {
	t.Parallel()
	const other, message = "OTHER", "test.message-of-another-stream"
	uri := testnats.URL(t)
	conn := testnats.Connect(t, uri)
	testnats.CreateStreamOn(t, conn, nats.StreamConfig{Name: cievidence.CopiesStream, Subjects: []string{cievidence.CopiesSubjects}})
	testnats.CreateStreamOn(t, conn, nats.StreamConfig{Name: other, Subjects: []string{"other"}})
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.AddConsumer(cievidence.CopiesStream, &nats.ConsumerConfig{
		Durable: cievidence.CopiesDurable, AckPolicy: nats.AckExplicitPolicy, FilterSubject: cievidence.CopiesSubjects,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := js.Publish("envoy.ci.copies.o.r.workflow_job.completed", []byte("copy")); err != nil {
		t.Fatal(err)
	}
	testnats.RespondOn(t, conn, message, `{"message":{"subject":"other","seq":1,"time":"2026-12-28T21:36:48Z"}}`)
	for api, answerer := range map[string]string{"STREAM.INFO": jsAPI("STREAM.INFO", other), "STREAM.MSG.GET": message} {
		relay := testnats.StartUnansweredRelayOn(t, uri, jsAPI(api, cievidence.CopiesStream))
		operator, err := ConnectCIPurgeOperator([]string{relay.URL()}, "unused on this server", "_INBOX.operator")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(operator.Close)
		if plan, err := operator.InspectCIPurge(testwait.Context(t), 0); err != nil || plan.Gap == nil {
			t.Fatalf("control: the plan for one unread copy = %+v, %v", plan, err)
		}
		relay.Misdirect(0, math.MaxInt, answerer)
		if plan, err := operator.InspectCIPurge(testwait.Context(t), 0); !errors.Is(err, ErrOtherAnswer) {
			t.Errorf("%s answered by another stream: the plan = %+v, %v; want ErrOtherAnswer", api, plan, err)
		}
	}
}
