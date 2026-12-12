package bus

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// frozenGeneration is the generation a hub move's freeze stamps on the stream it narrows, above
// every build's, so that no owning client widens the stream again (ensureStreamWithConfig leaves
// a stream of a higher generation as it is).
const frozenGeneration = "1000000000"

// narrowStreamAsTheQuiesce narrows the deployed stream through js as a hub move's quiesce does
// (narrowedAsTheQuiesce, stamped frozenGeneration), and returns the configuration it replaced, for
// the restore.
func narrowStreamAsTheQuiesce(t *testing.T, js nats.JetStreamContext) nats.StreamConfig {
	t.Helper()
	before := deployedStream(t, js).Config
	narrowed := before
	narrowed.Subjects = narrowedAsTheQuiesce(before.Subjects)
	narrowed.Metadata = map[string]string{}
	for key, value := range before.Metadata {
		narrowed.Metadata[key] = value
	}
	narrowed.Metadata[generationKey] = frozenGeneration
	if _, err := js.UpdateStream(&narrowed); err != nil {
		t.Fatalf("narrow the stream as the quiesce does: %v", err)
	}
	return before
}

// awaitDeployedCapture waits until client's last read of the deployed subjects answers captures
// for topic: the control that a publish after it is judged on the list the test just deployed, and
// not on the one the client held before.
func awaitDeployedCapture(t *testing.T, client *Client, topic string, captures bool) {
	t.Helper()
	testwait.Until(t, "the client to read a deployed list where "+topic+" is captured="+strconv.FormatBool(captures),
		func() (bool, bool) {
			read := client.DeployedStreamCaptures(topic)
			return read, read == captures
		})
}

// A topic this build stores, which the deployed stream does not capture, is sent nowhere: each of
// Publish, PublishWithin, PublishReportingDuplicate, PublishReportingDuplicateWithin and
// PublishAckWithin, which the other four go through, PublishRetained, which the listener hands a
// stopped Legion agent's message to its daemon with, PublishStoredAck, which the listener keeps a
// role message on its role's kept lane with, and PublishStoredAs, which goes through
// PublishStoredAck and sends a dropped copy's dead letter, returns an error wrapping
// ErrSubjectNotDeployed that names the stream and the topic, and neither a core subscriber of the
// topic nor the stream receives anything. A role's kept lane is among the topics. Before the
// refusal each of the first five went out over core NATS, the subscriber was handed it, nothing
// stored it, and the publish answered nil: the send route's 200 for a message nobody received.
// PublishRetained judged a topic by the subjects this build compiles, and PublishStoredAck and
// PublishStoredAs judged no capture at all, so each sent its publish over JetStream: the
// subscriber was handed the publish's request, no stream stored or answered it, and once its 5 s
// bound ran out it failed as one the stream may hold (ErrUnacknowledged).
//
// The subscriber holds notifications.>, so it receives a core publish of any of these topics and
// the request of a JetStream publish too. The first message it receives must be a control sent
// after the refusals.
//
// The client's clock (WithClock) and its refresh's clock (WithStreamSubjectsRefreshClock) are one
// clocktest.Fake the row moves. The period of its read of the deployed subjects every
// streamSubjectsRefresh is armed there (followDeployedSubjects), so the row reads the narrowed
// list, and later the restored one, at a refresh it brings itself: once the narrowing or the
// restore has landed, it waits until the next period is armed on the fake and moves the fake there
// (refreshDeployedSubjects). The same fake holds the bound of each core publish
// (publishBound, PublishCoreContext), the step-3 controls' on notifications.lxspec.probe.all and
// on a role lane among them, which the row wants: nothing moves the fake while a control publish
// waits, so a control a loaded machine answers late still passes, and one never answered ends at
// the test's give-up (movedAtTheGiveUp) rather than at 5 s of wall time.
func TestNothingIsSentForATopicThisBuildStoresWhileTheDeployedStreamLacksIt(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	start := time.Now()
	fake := movedAtTheGiveUp(t, clocktest.New(start))
	client, err := ConnectOwningStream([]string{uri}, answered(t, WithClock(fake), WithStreamSubjectsRefreshClock(fake))...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	js := rawJetStream(t, uri)
	const session = "ses_a"
	agentTopic := contracts.AgentTopicPrefix + session
	handoffTopic := "notifications.legion.infra.agents." + session
	keptLane := KeptRoleSubject("reviewer")

	// period is the client's next read of the deployed subjects on fake: the first is a
	// streamSubjectsRefresh after it connected, and each read arms the next one that much after it.
	period := start.Add(streamSubjectsRefresh)
	refreshDeployedSubjects := func(what string) {
		t.Helper()
		fake.AwaitArmedAt(t, "the client's read of the deployed subjects "+what, period)
		fake.Set(period)
		period = period.Add(streamSubjectsRefresh)
	}

	original := narrowStreamAsTheQuiesce(t, js)
	refreshDeployedSubjects("after the narrowing")
	awaitDeployedCapture(t, client, agentTopic, false)

	subscriber := testnats.Connect(t, uri)
	t.Cleanup(subscriber.Close)
	received, err := subscriber.SubscribeSync(NotificationTopicPrefix + ">")
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	if err := subscriber.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the subscription: %v", err)
	}
	before := deployedStream(t, js).State.LastSeq

	envelope := func(topic, id string) contracts.Envelope {
		return contracts.Envelope{
			EventID:        "evt-" + id,
			Source:         "agent",
			SourceEventID:  "source-" + id,
			Topic:          topic,
			DedupeKey:      "publish." + id,
			IssuedAt:       contracts.NowMillis(),
			PayloadSummary: "a message the narrowed stream cannot store",
			TraceID:        "trace-" + id,
		}
	}
	publishes := []struct {
		name    string
		publish func(contracts.Envelope) error
	}{
		{"Publish", client.Publish},
		{"PublishWithin", func(item contracts.Envelope) error { return client.PublishWithin(context.Background(), item) }},
		{"PublishReportingDuplicate", func(item contracts.Envelope) error {
			_, err := client.PublishReportingDuplicate(item)
			return err
		}},
		{"PublishReportingDuplicateWithin", func(item contracts.Envelope) error {
			_, err := client.PublishReportingDuplicateWithin(context.Background(), item)
			return err
		}},
		{"PublishAckWithin", func(item contracts.Envelope) error {
			_, err := client.PublishAckWithin(context.Background(), item)
			return err
		}},
		{"PublishRetained", func(item contracts.Envelope) error {
			_, err := client.PublishRetained(context.Background(), item.Topic, []byte(`{}`), item.DedupeKey)
			return err
		}},
		{"PublishStoredAck", func(item contracts.Envelope) error {
			_, err := client.PublishStoredAck(context.Background(), item.Topic, item, item.DedupeKey)
			return err
		}},
		{"PublishStoredAs", func(item contracts.Envelope) error {
			return client.PublishStoredAs(context.Background(), item.Topic, item, item.DedupeKey)
		}},
	}
	// Step 1: every publish function refuses every topic this build stores. The refusals run at
	// once, one goroutine for each publish function and topic. Each waits for a read of the
	// deployed subjects that started after its publish asked (undeployedOnFreshRead,
	// subjectsReadSince), and refusals asked before a read started share that read, as judgements
	// under SubjectsAsk.Uncaptured do. Later asks wait for streamSubjectsRereadGap on the
	// client's fake behind the last read. Step 1 moves only witnessed gap timers, not the
	// periodic refresh or a publish's bound.
	var refusals sync.WaitGroup
	for _, publish := range publishes {
		for _, topic := range []string{agentTopic, "notifications.team.t", ExceptionTopicPrefix + agentTopic, handoffTopic, keptLane} {
			refusals.Go(func() {
				err := publish.publish(envelope(topic, publish.name+"-"+topic))
				if !errors.Is(err, ErrSubjectNotDeployed) {
					t.Errorf("%s of %s: %v, want ErrSubjectNotDeployed", publish.name, topic, err)
					return
				}
				for _, other := range []error{ErrRefused, ErrUnacknowledged, ErrUnavailable, ErrStreamFull, ErrPublishDenied} {
					if errors.Is(err, other) {
						t.Errorf("%s of %s: %v also matches %v", publish.name, topic, err, other)
					}
				}
				for _, part := range []string{Stream, topic, "nothing was sent"} {
					if !strings.Contains(err.Error(), part) {
						t.Errorf("%s of %s: %q does not name %q", publish.name, topic, err, part)
					}
				}
			})
		}
	}
	refused := make(chan struct{})
	go func() {
		refusals.Wait()
		close(refused)
	}()
	testwait.Until(t, "every publish to finish its fresh-read refusal", func() ([]time.Time, bool) {
		select {
		case <-refused:
			return nil, true
		default:
		}
		_, ended := lastReread(client)
		gapEnd := ended.Add(streamSubjectsRereadGap)
		armed := fake.Armed()
		for _, at := range armed {
			if at.Equal(gapEnd) {
				fake.Set(at)
				break
			}
		}
		return armed, false
	})

	// Step 2: flush any accidental write before checking that the stream stored nothing.
	if err := client.Connection().FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the publisher: %v", err)
	}
	if after := deployedStream(t, js).State.LastSeq; after != before {
		t.Fatalf("the stream's last sequence moved from %d to %d; a refused publish stores nothing", before, after)
	}

	// Step 3: the first core control publish follows any accidental writes on the same connection,
	// so if one reached the subscriber, it would be read before the control.
	for _, topic := range []string{"notifications.lxspec.probe.all", contracts.RoleTopicPrefix + "reviewer"} {
		if _, err := client.PublishAckWithin(context.Background(), envelope(topic, "control-"+topic)); err != nil {
			t.Fatalf("the control publish of %s: %v", topic, err)
		}
		msg, err := received.NextMsgWithContext(testwait.Context(t))
		if err != nil {
			t.Fatalf("the subscriber received nothing of the control publish of %s: %v", topic, err)
		}
		if msg.Subject != topic {
			t.Fatalf("the subscriber received %s (reply %q), want the control publish of %s", msg.Subject, msg.Reply, topic)
		}
	}

	// Step 4: once the stream captures the topics again and the client has read that, a publish of
	// the agent topic is stored, once, and so is a hand-off's (PublishRetained) and a keep's on the
	// kept lane (PublishStoredAck).
	original.Metadata = deployedStream(t, js).Config.Metadata
	if _, err := js.UpdateStream(&original); err != nil {
		t.Fatalf("restore the stream's subjects: %v", err)
	}
	refreshDeployedSubjects("after the restore")
	awaitDeployedCapture(t, client, agentTopic, true)
	awaitDeployedCapture(t, client, handoffTopic, true)
	awaitDeployedCapture(t, client, keptLane, true)
	storedOnce := func(topic string) {
		t.Helper()
		info, err := js.StreamInfo(Stream, &nats.StreamInfoRequest{SubjectsFilter: topic})
		if err != nil {
			t.Fatalf("read the stream: %v", err)
		}
		if got := info.State.Subjects[topic]; got != 1 {
			t.Fatalf("the stream holds %d messages on %s after the restore, want 1", got, topic)
		}
	}
	if _, err := client.PublishAckWithin(context.Background(), envelope(agentTopic, "restored")); err != nil {
		t.Fatalf("publish of %s after the restore: %v", agentTopic, err)
	}
	storedOnce(agentTopic)
	if _, err := client.PublishRetained(context.Background(), handoffTopic, []byte(`{}`), "handoff.restored"); err != nil {
		t.Fatalf("PublishRetained of %s after the restore: %v", handoffTopic, err)
	}
	storedOnce(handoffTopic)
	kept := envelope(contracts.RoleTopicPrefix+"reviewer", "kept-restored")
	if _, err := client.PublishStoredAck(context.Background(), keptLane, kept, KeptMsgID(kept.DedupeKey, "reviewer")); err != nil {
		t.Fatalf("PublishStoredAck of %s after the restore: %v", keptLane, err)
	}
	storedOnce(keptLane)
}
