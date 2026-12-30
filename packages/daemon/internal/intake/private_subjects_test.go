package intake

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/consumernames"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func privateSubjectStream(t *testing.T) (jetstream.JetStream, jetstream.Stream) {
	t.Helper()
	js := testnats.JetStream(t)
	return js, testnats.CreateStream(t, js, jetstream.StreamConfig{
		Name: notificationStream, Subjects: []string{"notifications.>", "private.>"},
		Metadata: map[string]string{consumernames.StreamIdentityMetadataKey: consumernames.FreshName("stream")},
	})
}

func roleWakeEnvelope(t *testing.T, eventID string) []byte {
	t.Helper()
	return envelopeJSON(t, eventID, "envoy", `{"kind":"role_message","role":"legion-capture-capture-208-implementer","at":1793610000000}`)
}

func waitFactsApplied(t *testing.T, handler *factsHandler, count int) []Fact {
	t.Helper()
	var facts []Fact
	testwait.Eventually(t, fmt.Sprintf("%d facts applied", count), func() bool {
		_, facts = handler.handed()
		return len(facts) >= count
	})
	return facts
}

func TestAProjectsPrivateSubjectsApplyAsTheirPublicFormsDoOnceEach(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	js, stream := privateSubjectStream(t)
	spec := consumerSpec(&lockedBuffer{})
	spec.AckWait = testwait.Remaining(t)
	const access = `{"id":207,"project":"CAPTURE","seq":7,"type":"project.access_changed","payload":{"project":"CAPTURE","change":"visibility","rank_revision":4}}`
	const update = `{"id":206,"project":"CAPTURE","seq":6,"type":"project.updated","payload":{"key":"CAPTURE","rank_revision":3}}`
	spec.ReadDispatchProjectEvent = func(_ context.Context, project string, id int64) (json.RawMessage, bool, error) {
		if id == 207 {
			return json.RawMessage(access), project == "CAPTURE", nil
		}
		return json.RawMessage(update), project == "CAPTURE" && id == 206, nil
	}
	event, found, err := readCapturedEvent(context.Background(), "CAPTURE-3", 15)
	if err != nil || !found {
		t.Fatalf("read event 15 of CAPTURE-3 (found %t): %v", found, err)
	}
	issue, _, err := DecodeDispatchEvent("CAPTURE", "CAPTURE-3", event)
	if err != nil {
		t.Fatalf("decode event 15 of CAPTURE-3: %v", err)
	}
	updated, changed := int64(3), int64(4)
	at := time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC)
	millis := strconv.FormatInt(at.UnixMilli(), 10)
	const role = "legion-capture-capture-208-implementer"
	messages := []struct {
		public, source, processed string
		envelope                  []byte
		want                      Fact
	}{
		{"notifications.dispatch.issue.CAPTURE.CAPTURE-3.issue.updated", "dispatch", "dispatch-15", capturedIssueUpdatedEnvelope(t), issue},
		{"notifications.dispatch.project.CAPTURE.project.updated", "dispatch", "rank:CAPTURE:dispatch-206", envelopeJSON(t, "dispatch-206", "dispatch", update),
			ProjectUpdated{Project: "CAPTURE", Seq: 6, RankRevision: &updated}},
		{"notifications.dispatch.project.CAPTURE.project.access_changed", "dispatch", "rank:CAPTURE:dispatch-207", envelopeJSON(t, "dispatch-207", "dispatch", access),
			ProjectUpdated{Project: "CAPTURE", Seq: 7, RankRevision: &changed}},
		{"notifications.legion.wake", "envoy", "wake-followed",
			envelopeJSON(t, "wake-followed", "envoy", `{"kind":"followed_topic","session":"session-1","topic":"notifications.team.x","at":`+millis+`}`),
			ListenerWake{Kind: ListenerWakeFollowed, Session: "session-1", Topic: "notifications.team.x", At: at, Report: "wake-followed"}},
		{"notifications.legion.wake", "envoy", "wake-role",
			envelopeJSON(t, "wake-role", "envoy", `{"kind":"role_message","role":"`+role+`","at":`+millis+`}`),
			ListenerWake{Kind: ListenerWakeRole, Role: role, At: at, Report: "wake-role"}},
	}
	handler := &factsHandler{}
	stop := startConsume(t, js, spec, pool, handler)
	defer stop()

	for _, message := range messages {
		publish(t, js, "private.CAPTURE."+message.public, message.envelope)
	}
	waitFactsApplied(t, handler, len(messages))
	last := map[string]uint64{}
	for _, message := range messages {
		consumer := dispatchConsumerName(spec.Project)
		if message.source == "envoy" {
			consumer = WakeConsumerName(spec.Project)
		}
		last[consumer] = publish(t, js, message.public, message.envelope).Sequence
	}
	for consumer, sequence := range last {
		waitAcknowledged(t, stream, consumer, sequence)
	}

	_, facts := handler.handed()
	if len(facts) != len(messages) {
		t.Errorf("the handler applied %+v, want each private message once and nothing for its public copy", facts)
	}
	for _, message := range messages {
		if !slices.ContainsFunc(facts, func(fact Fact) bool { return reflect.DeepEqual(fact, message.want) }) {
			t.Errorf("the handler applied %+v, want %+v among them for private.CAPTURE.%s", facts, message.want, message.public)
		}
		if all, these := processedFacts(t, pool, message.source, message.processed); all != len(messages) || these != 1 {
			t.Errorf("processed_events holds %d facts, %d of them %s/%s, want %d and that one once", all, these, message.source, message.processed, len(messages))
		}
	}
}

func TestAStartOverTheConsumersOfAReleaseWithoutPrivateFiltersKeepsTheirPlace(t *testing.T) {
	t.Parallel()
	for _, mode := range []consumernames.Mode{consumernames.ModeFixed, consumernames.ModeFresh} {
		t.Run(string(mode), func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			pool := migratedPool(t)
			js, stream := privateSubjectStream(t)
			spec := consumerSpec(&lockedBuffer{})
			if mode == consumernames.ModeFresh {
				cutover(t, pool, consumernames.CutoverDone)
				spec = freshSpec(t, &lockedBuffer{}, js)
			}
			feed := capturedFeed(t)
			spec.AckWait, spec.ReadDispatchEvent = testwait.Remaining(t), feed.read

			created := func(config jetstream.ConsumerConfig, readSubject string, read []byte, waitingSubject string, waiting []byte) *jetstream.ConsumerInfo {
				t.Helper()
				logical := config.Durable
				if mode == consumernames.ModeFresh {
					config.Durable = consumernames.FreshName(logical)
					config.Metadata = map[string]string{consumernames.LogicalMetadataKey: logical}
					putRecord(t, pool, logical, consumernames.Record{Current: config.Durable, Start: 1})
				}
				config.DeliverPolicy, config.AckPolicy, config.AckWait = jetstream.DeliverNewPolicy, jetstream.AckExplicitPolicy, spec.AckWait
				consumer, err := stream.CreateConsumer(ctx, config)
				if err != nil {
					t.Fatalf("create %s as the earlier release did: %v", config.Durable, err)
				}
				publish(t, js, readSubject, read)
				batch, err := consumer.Fetch(1, jetstream.FetchMaxWait(testwait.Remaining(t)))
				if err != nil {
					t.Fatalf("fetch the message %s read before the start: %v", config.Durable, err)
				}
				message := testwait.Receive(t, "the message read before the start", batch.Messages())
				if message == nil {
					t.Fatalf("%s's fetch returned no message: %v", config.Durable, batch.Error())
				}
				if err := message.DoubleAck(ctx); err != nil {
					t.Fatalf("acknowledge the message read before the start: %v", err)
				}
				publish(t, js, waitingSubject, waiting)
				info := consumerInfo(t, stream, config.Durable)
				if info.AckFloor.Consumer != 1 || info.NumPending != 1 {
					t.Fatalf("%s has acknowledged %d messages with %d pending, want one read and one waiting", config.Durable, info.AckFloor.Consumer, info.NumPending)
				}
				return info
			}
			dispatch, wake := dispatchConsumerName(spec.Project), WakeConsumerName(spec.Project)
			before := map[string]*jetstream.ConsumerInfo{
				dispatch: created(jetstream.ConsumerConfig{Durable: dispatch, FilterSubjects: []string{
					"notifications.dispatch.issue.>", "notifications.dispatch.project.CAPTURE.project.updated", "notifications.dispatch.project.CAPTURE.project.access_changed",
				}}, "notifications.dispatch.issue.CAPTURE-3.issue.updated", capturedIssueUpdatedEnvelope(t),
					"notifications.dispatch.issue.CAPTURE-4.issue.created", capturedIssueCreatedEnvelope(t)),
				wake: created(jetstream.ConsumerConfig{Durable: wake, FilterSubject: legionWakeSubject},
					legionWakeSubject, roleWakeEnvelope(t, "wake-read"), legionWakeSubject, roleWakeEnvelope(t, "wake-waiting")),
			}

			consumers := openIntake(t, js, pool, spec)
			for logical, old := range before {
				if mode == consumernames.ModeFresh {
					if current := currentName(t, pool, logical); current != old.Name {
						t.Fatalf("the start selected %s for %s, want %s kept", current, logical, old.Name)
					}
				}
				now := consumerInfo(t, stream, old.Name)
				if !now.Created.Equal(old.Created) || now.Delivered.Stream != old.Delivered.Stream || now.AckFloor.Stream != old.AckFloor.Stream || now.NumPending != 1 {
					t.Fatalf("%s after the start: created %s, delivered through %d, acknowledged through %d, %d pending; want created %s, %d, %d and the one waiting",
						old.Name, now.Created, now.Delivered.Stream, now.AckFloor.Stream, now.NumPending, old.Created, old.Delivered.Stream, old.AckFloor.Stream)
				}
			}

			handler := &factsHandler{}
			stop := runConsumers(t, consumers, handler)
			defer stop()
			waitFactsApplied(t, handler, 2)
			lastIssue := publish(t, js, "private.CAPTURE.notifications.dispatch.issue.CAPTURE.CAPTURE-3.issue.updated", feed.renumbered(t, capturedIssueUpdatedEnvelope(t), 115))
			lastWake := publish(t, js, "private.CAPTURE.notifications.legion.wake", roleWakeEnvelope(t, "wake-private"))
			waitFactsApplied(t, handler, 4)
			waitAcknowledged(t, stream, before[dispatch].Name, lastIssue.Sequence)
			waitAcknowledged(t, stream, before[wake].Name, lastWake.Sequence)
			for _, applied := range []struct{ source, eventID string }{
				{"dispatch", "dispatch-24"}, {"envoy", "wake-waiting"}, {"dispatch", "dispatch-115"}, {"envoy", "wake-private"},
			} {
				if all, these := processedFacts(t, pool, applied.source, applied.eventID); all != 4 || these != 1 {
					t.Errorf("processed_events holds %d facts, %d of them %s/%s, want the two that waited and the two private ones, once each", all, these, applied.source, applied.eventID)
				}
			}
		})
	}
}

func TestAPrivateIssueEventStillArrivesAfterSetRankProjects(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	js, _ := privateSubjectStream(t)
	spec := consumerSpec(&lockedBuffer{})
	spec.AckWait = testwait.Remaining(t)
	consumers := openIntake(t, js, pool, spec)
	if err := consumers.SetRankProjects(testwait.Context(t), []string{"OTHER"}); err != nil {
		t.Fatalf("SetRankProjects: %v", err)
	}
	handler := &factsHandler{}
	stop := runConsumers(t, consumers, handler)
	defer stop()

	publish(t, js, "private.CAPTURE.notifications.dispatch.issue.CAPTURE.CAPTURE-3.issue.updated", capturedIssueUpdatedEnvelope(t))
	facts := waitFactsApplied(t, handler, 1)
	if issue, ok := facts[0].(DispatchIssue); !ok || issue.Key != "CAPTURE-3" {
		t.Fatalf("the handler applied %+v, want the private event of CAPTURE-3", facts)
	}
}

func TestAPrivateMessagesGiveUpKeepsItsSubjectAndItsReplayAppliesIt(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	js, _ := privateSubjectStream(t)
	spec := boundSpec(&lockedBuffer{}, 1, time.Nanosecond)
	spec.AckWait = testwait.Remaining(t)
	told := make(chan string, 1)
	spec.DispatchGivenUp = func(issue string) { told <- issue }
	consumers := openIntake(t, js, pool, spec)
	var fixed atomic.Bool
	var applied atomic.Int32
	handler := handlerFunc(func(context.Context, pgx.Tx, Fact) (Result, error) {
		if !fixed.Load() {
			return Result{}, errAlwaysFails
		}
		applied.Add(1)
		return Result{}, nil
	})
	stop := runConsumers(t, consumers, handler)
	const subject = "private.CAPTURE.notifications.dispatch.issue.CAPTURE.CAPTURE-3.issue.updated"
	sent := publish(t, js, subject, capturedIssueUpdatedEnvelope(t))
	dispatch := dispatchConsumerName(spec.Project)
	given := waitGivenUp(t, pool, dispatch, sent.Sequence)
	stop()
	if given.Subject != subject || given.EventID != "dispatch-15" {
		t.Fatalf("the give-up record = %+v, want dispatch-15 on the subject it came on, %s", given, subject)
	}
	if issue := testwait.Receive(t, "the issue reconcile told of the give-up", told); issue != "CAPTURE-3" {
		t.Fatalf("the give-up told the issue reconcile %q, want CAPTURE-3", issue)
	}

	fixed.Store(true)
	giveUps, err := NewGiveUps(consumers.Records(), handler)
	if err != nil {
		t.Fatalf("NewGiveUps: %v", err)
	}
	answer, err := giveUps.Replay(context.Background(), record.IntakeSelector{ID: given.ID}, "operator")
	if err != nil {
		t.Fatalf("replay give-up %d: %v", given.ID, err)
	}
	want := []ReplayedGiveUp{{ID: given.ID, Consumer: dispatch, StreamSeq: sent.Sequence, Outcome: ReplayApplied}}
	if !slices.Equal(answer.Replayed, want) || answer.Remaining != 0 {
		t.Fatalf("the replay answered %+v, want %+v and none remaining", answer, want)
	}
	if calls := applied.Load(); calls != 1 {
		t.Errorf("the handler applied the fact %d times, want once", calls)
	}
	if all, these := processedFacts(t, pool, "dispatch", "dispatch-15"); all != 1 || these != 1 {
		t.Errorf("processed_events holds %d facts, %d of them dispatch-15, want that one fact once", all, these)
	}
}

func TestAnotherProjectsPrivateSubjectsAreNeverDelivered(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	js, stream := privateSubjectStream(t)
	spec := consumerSpec(&lockedBuffer{})
	spec.AckWait = testwait.Remaining(t)
	handler := &factsHandler{}
	stop := startConsume(t, js, spec, pool, handler)
	defer stop()

	publish(t, js, "private.OTHER.notifications.dispatch.issue.OTHER.OTHER-4.issue.created", capturedIssueCreatedEnvelope(t))
	publish(t, js, "private.OTHER.notifications.legion.wake", roleWakeEnvelope(t, "wake-other"))
	lastIssue := publish(t, js, "private.CAPTURE.notifications.dispatch.issue.CAPTURE.CAPTURE-3.issue.updated", capturedIssueUpdatedEnvelope(t))
	lastWake := publish(t, js, "private.CAPTURE.notifications.legion.wake", roleWakeEnvelope(t, "wake-own"))
	for consumer, sequence := range map[string]uint64{dispatchConsumerName(spec.Project): lastIssue.Sequence, WakeConsumerName(spec.Project): lastWake.Sequence} {
		waitAcknowledged(t, stream, consumer, sequence)
		if delivered := consumerInfo(t, stream, consumer).Delivered.Consumer; delivered != 1 {
			t.Errorf("%s was delivered %d messages, want its own project's one", consumer, delivered)
		}
	}
	if _, facts := handler.handed(); len(facts) != 2 {
		t.Errorf("the handler applied %+v, want the project's own issue event and wake alone", facts)
	}
}

func TestASubjectUnderAnotherProjectsPrivateFrontIsUnsupported(t *testing.T) {
	t.Parallel()
	for _, subject := range []string{
		"private.OTHER.notifications.dispatch.issue.CAPTURE-3.issue.updated",
		"private.CAPTUREX.notifications.dispatch.issue.CAPTURE-3.issue.updated",
		"private.OTHER.notifications.legion.wake",
	} {
		_, err := decodeMessage(subject, "CAPTURE", capturedRepositories, nil, capturedIssueUpdatedEnvelope(t), nil)
		if want := fmt.Sprintf("unsupported durable subject %q", subject); err == nil || err.Error() != want {
			t.Errorf("decode %s = %v, want %s", subject, err, want)
		}
	}
}
