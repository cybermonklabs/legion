package bus

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
)

// Each setting the intake binds by is compared, whichever field holds the filters and in any order,
// and the start a create set is not: a durable created again at a sequence reads as the declaration.
// Mutant: the filters compared in order (a reordered list reads as differing; fails).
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

// The declaration is W1-C's row for dispatch-ci over the filters contracts names, with no delivery
// limit and no inactivity threshold, so no message leaves the pending set but by leaving the stream.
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

// A create on a real server makes the durable as declared, several filters and all; the same create
// again answers with it; a create of another configuration changes nothing and answers
// ErrDurableExists; with no stream it answers ErrStreamAbsent. Mutant: the create sent without the
// action create (the third create updates the durable; fails).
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

// The stream's info carries the server's clock, the one MaxAge removes a message by.
func TestNotificationStreamInfoReadsTheServersClock(t *testing.T) {
	t.Parallel()
	client := ciPullClient(t, false)
	seqs := publishCIRuns(t, client, 2)
	before := time.Now()
	state, err := client.NotificationStreamInfo(rowWait(t))
	if err != nil {
		t.Fatalf("read %s: %v", Stream, err)
	}
	if state.FirstSeq != seqs[0] || state.LastSeq != seqs[1] || state.Epoch == 0 || state.LastTime.IsZero() ||
		state.Now.Before(before.Add(-5*time.Second)) || state.Now.After(time.Now().Add(5*time.Second)) {
		t.Fatalf("the stream's state = %+v; want sequences %d to %d, an epoch, and the server's clock within 5 s of this one", state, seqs[0], seqs[1])
	}
}

// The first stored message under any of several filters above a sequence is the earliest of the
// first under each; a message under none of them is passed over; above the last such message there
// is none. Mutant: the first filter's answer taken alone (the check_run copy is missed; fails).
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
}
