package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestDispatchPublisherRejectsAnUnclassifiedSessionCopy(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	ctx := testwait.Context(t)
	client, err := ConnectOwningStream([]string{url}, answered(t)...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeClient(t, client) })
	const producer = "ses_new_dispatch_publisher"
	const event = "unclassified-source-event"
	subject := contracts.LegacyAgentSubject("ses_test_classification")
	item := contracts.Envelope{Topic: subject, Source: "dispatch", SourceSession: producer, EventID: event, DedupeKey: event}
	if err := client.PublishStoredAs(ctx, subject, item, "missing-classification"); err == nil ||
		!strings.Contains(err.Error(), producer) || !strings.Contains(err.Error(), event) {
		t.Errorf("the unclassified producer was not refused with its identity: %v", err)
	}
	data, err := json.Marshal(item)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.PublishRetained(ctx, subject, data, "raw-missing-classification"); err == nil ||
		!strings.Contains(err.Error(), producer) || !strings.Contains(err.Error(), event) {
		t.Errorf("the unclassified raw publisher was not refused with its identity: %v", err)
	}
	if _, err := client.LastStoredMessage(ctx, subject); !errors.Is(err, nats.ErrMsgNotFound) {
		t.Errorf("the broker sees a session copy before any classified publish: %v", err)
	}
	item.ControllerDelivery = contracts.ControllerDeliveryDeliberate
	if err := client.PublishStoredAs(ctx, subject, item, "explicit-deliberate"); err != nil {
		t.Fatal(err)
	}
	last, err := client.LastStoredMessage(ctx, subject)
	if err != nil {
		t.Fatal(err)
	}
	var stored contracts.Envelope
	if err := json.Unmarshal(last.Data, &stored); err != nil || stored.DispatchDeliveryClass() != contracts.ControllerDeliveryDeliberate ||
		!strings.Contains(string(last.Data), `"dispatch_deliberate":true`) || strings.Contains(string(last.Data), `"controller_delivery"`) {
		t.Fatalf("the deliberate publication lost its classification: %+v, %v", stored, err)
	}
	raw, err := json.Marshal(item.ForBroker())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.PublishRetained(ctx, subject, raw, "raw-deliberate"); err != nil {
		t.Fatalf("the positive raw deliberate marker was refused: %v", err)
	}
	bothClasses := strings.TrimSuffix(string(raw), "}") + `,"controller_delivery":"routine"}`
	if _, err := client.PublishRetained(ctx, subject, []byte(bothClasses), "raw-conflict"); err == nil {
		t.Fatal("the raw publisher accepted contradictory delivery classes")
	}
}

func gatedEnvironment(operatorMade bool) ConnectOption {
	return WithEnvironment(func(key string) (string, bool) {
		switch {
		case key == ControllerDeliveryGateEnvVar:
			return "on", true
		case key == StreamsOperatorMadeEnvVar && operatorMade:
			return "1", true
		}
		return "", false
	})
}

// TestAGatedStartTakesAStreamWithoutAtomicBatches holds that a start with the controller delivery
// gate on succeeds over a stream with allow_atomic off, whether the client makes the stream or an
// operator made it, and leaves allow_atomic off: the stream takes no atomic batches. The start of
// an operator-made stream writes nothing to it. An owner's updates through the legacy and the
// served writer keep allow_atomic off, and a permit commits its effect on the stream.
func TestAGatedStartTakesAStreamWithoutAtomicBatches(t *testing.T) {
	t.Parallel()
	for _, operatorMade := range []bool{false, true} {
		t.Run(fmt.Sprintf("operator made %t", operatorMade), func(t *testing.T) {
			t.Parallel()
			_, url := testnats.Start(t)
			ctx := testwait.Context(t)
			var writes *testnats.StreamWrites
			if operatorMade {
				maker, err := ConnectOwningStream([]string{url}, answered(t)...)
				if err != nil {
					t.Fatal(err)
				}
				closeClient(t, maker)
				writes = testnats.WatchStreamWrites(t, url)
			}
			owner, err := ConnectOwningStream([]string{url}, answered(t, gatedEnvironment(operatorMade))...)
			if err != nil {
				t.Fatalf("a gated start over a stream with allow_atomic off: %v", err)
			}
			t.Cleanup(func() { closeClient(t, owner) })
			if writes != nil {
				if written := writes.Take(t); len(written) != 0 {
					t.Fatalf("the gated start of an operator-made stream wrote it: %v", written)
				}
			}
			js, err := jetstream.New(owner.Connection())
			if err != nil {
				t.Fatal(err)
			}
			stream, err := js.Stream(ctx, Stream)
			if err != nil {
				t.Fatal(err)
			}
			info, err := stream.Info(ctx)
			if err != nil || info.Config.AllowAtomicPublish {
				t.Fatalf("after the gated start the stream serves allow_atomic %t, want it off: %v", info != nil && info.Config.AllowAtomicPublish, err)
			}
			if !operatorMade {
				legacy, err := owner.JS().StreamInfo(Stream)
				if err != nil {
					t.Fatal(err)
				}
				legacy.Config.MaxMsgs = 999
				if _, err := owner.JS().UpdateStream(&legacy.Config); err != nil {
					t.Fatalf("write another setting through the legacy owner: %v", err)
				}
				served, err := owner.servedJS().streamInfoServed(Stream, nats.Context(ctx))
				if err != nil {
					t.Fatal(err)
				}
				served.info.Config.MaxMsgs = 998
				if _, err := owner.servedJS().updateStreamServed(&served.info.Config, served.settings, nats.Context(ctx)); err != nil {
					t.Fatalf("update the stream with its served settings: %v", err)
				}
				info, err = stream.Info(ctx)
				if err != nil || info.Config.AllowAtomicPublish || info.Config.MaxMsgs != 998 {
					t.Fatalf("the owner's updates turned allow_atomic on or lost a setting: %+v, %v", info, err)
				}
			}
			permit, err := owner.PrepareDeliveryPermit(ctx, "gated-start")
			if err != nil {
				t.Fatal(err)
			}
			ack, err := owner.CommitDeliveryPermit(ctx, permit, nats.Msg{Subject: contracts.LegacyAgentSubject("ses_gated_start"), Data: []byte("owned write")})
			if err != nil || ack.Sequence <= permit.Sequence {
				t.Fatalf("commit a permit on the stream without atomic batches: %+v, %v", ack, err)
			}
			if result, err := owner.ResolveDeliveryPermit(ctx, permit); err != nil || result != DeliveryPermitCommitted {
				t.Fatalf("the committed permit resolves to %q, %v; want %q", result, err, DeliveryPermitCommitted)
			}
		})
	}
}

// TestAGatedStartStillRefusesAMissingOperatorMadeStream holds that the gated start still refuses
// what it refused for another reason: with the stream operator-made and absent, the start ends with
// ErrStreamNotMade, asks for no stream write and makes no stream.
func TestAGatedStartStillRefusesAMissingOperatorMadeStream(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	writes := testnats.WatchStreamWrites(t, url)
	_, err := ConnectOwningStream([]string{url}, answered(t, gatedEnvironment(true))...)
	if !errors.Is(err, ErrStreamNotMade) {
		t.Fatalf("the gated start over a missing operator-made stream = %v, want ErrStreamNotMade", err)
	}
	if written := writes.Take(t); len(written) != 0 {
		t.Fatalf("the refused start wrote a stream: %v", written)
	}
	admin := testnats.Connect(t, url)
	t.Cleanup(admin.Close)
	js, err := admin.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.StreamInfo(Stream); !errors.Is(err, nats.ErrStreamNotFound) {
		t.Fatalf("after the refused start the stream reads %v, want nats.ErrStreamNotFound", err)
	}
}

func TestGuardedDeliveryRetryNeedsTheSameStoredEffectAndEpoch(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	ctx := testwait.Context(t)
	client, err := ConnectOwningStream([]string{url}, answered(t, WithEnvironment(func(key string) (string, bool) {
		if key == ControllerDeliveryGateEnvVar {
			return "on", true
		}
		return "", false
	}))...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeClient(t, client) })
	var epoch atomic.Uint64
	epoch.Store(1)
	_, err = client.ServeControllerDelivery(ctx, func(_ context.Context, operation string, _ []byte) ControllerDeliveryAnswer {
		switch operation {
		case ControllerDeliveryStateOperation:
			encoded, _ := json.Marshal(listenerwire.ControllerDeliveryState{Epoch: epoch.Load()})
			return ControllerDeliveryAnswer{Value: encoded}
		case ControllerDeliveryReserveOperation, ControllerDeliveryFinishOperation:
			return ControllerDeliveryAnswer{Value: json.RawMessage(`{}`)}
		default:
			return ControllerDeliveryAnswer{Error: "unexpected operation"}
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := client.Connection().Flush(); err != nil {
		t.Fatal(err)
	}
	const recipient = "ses_guarded_retry"
	subject := contracts.LegacyAgentSubject(recipient)
	first := contracts.Envelope{Topic: subject, Source: "dispatch", SourceEventID: "47", DedupeKey: "d-47", EventID: "first", Payload: "original", IssuedAt: 1}
	first.ControllerDelivery = ControllerDeliveryRoutine
	write := func(item contracts.Envelope) (StoredAck, error) {
		return client.PublishAutomaticEnvelope(ctx, recipient, subject, item, "guarded-retry", Keep{})
	}
	ack, err := write(first)
	if err != nil || ack.Duplicate || ack.Sequence == 0 {
		t.Fatalf("initial guarded write: %+v, %v", ack, err)
	}
	retry := first
	retry.EventID, retry.IssuedAt = "retry", 2
	same, err := write(retry)
	if err != nil || !same.Duplicate || same.Sequence != ack.Sequence {
		t.Fatalf("retry did not prove the original sequence %d: %+v, %v", ack.Sequence, same, err)
	}
	retry.Payload = "different"
	if different, err := write(retry); different.Sequence != 0 || !errors.Is(err, ErrUnacknowledged) {
		t.Fatalf("different payload was accepted as the original: %+v, %v", different, err)
	}
	epoch.Store(2)
	if stale, err := write(first); stale.Sequence != 0 || err == nil {
		t.Fatalf("a broker duplicate without a receipt at the new epoch was accepted: %+v, %v", stale, err)
	}
	last, err := client.LastStoredMessage(ctx, subject)
	if err != nil || last.Sequence != ack.Sequence {
		t.Fatalf("guarded retry changed the last stored copy: %+v, %v", last, err)
	}
}

// TestAnAutomaticCopyTheStreamHoldsFromAPlainWriteIsADuplicate holds that an automatic copy whose
// message ID the stream already holds for a copy no admission stored - a deliberate copy of the
// same message to the same session, under the same key - is answered as a duplicate of that
// stored copy, as a plain publish's duplicate is: the stream stores nothing again, and the copy's
// permit is canceled, since it stored nothing.
func TestAnAutomaticCopyTheStreamHoldsFromAPlainWriteIsADuplicate(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	ctx := testwait.Context(t)
	client, err := ConnectOwningStream([]string{url}, answered(t, WithEnvironment(func(key string) (string, bool) {
		if key == ControllerDeliveryGateEnvVar {
			return "on", true
		}
		return "", false
	}))...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeClient(t, client) })
	finished := make(chan DeliveryPermitResult, 4)
	_, err = client.ServeControllerDelivery(ctx, func(_ context.Context, operation string, request []byte) ControllerDeliveryAnswer {
		switch operation {
		case ControllerDeliveryStateOperation:
			encoded, _ := json.Marshal(listenerwire.ControllerDeliveryState{Epoch: 1})
			return ControllerDeliveryAnswer{Value: encoded}
		case ControllerDeliveryReserveOperation:
			return ControllerDeliveryAnswer{Value: json.RawMessage(`{}`)}
		case ControllerDeliveryFinishOperation:
			var finish ControllerDeliveryFinishRequest
			if err := json.Unmarshal(request, &finish); err != nil {
				return ControllerDeliveryAnswer{Error: err.Error()}
			}
			finished <- finish.Result
			return ControllerDeliveryAnswer{Value: json.RawMessage(`{}`)}
		default:
			return ControllerDeliveryAnswer{Error: "unexpected operation"}
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := client.Connection().Flush(); err != nil {
		t.Fatal(err)
	}
	const recipient = "ses_holds_a_deliberate_copy"
	subject := contracts.LegacyAgentSubject(recipient)
	key := contracts.AgentSendDedupeKey(recipient, "c1:role:reviewer:steer")
	messageID := ForwardMsgID(key, subject)
	deliberate := contracts.Envelope{Topic: subject, Source: "dispatch", SourceEventID: "52", DedupeKey: key, EventID: "dispatch-52", Payload: "comment", IssuedAt: 1}
	deliberate.ControllerDelivery = contracts.ControllerDeliveryDeliberate
	if err := client.PublishStoredAs(ctx, subject, deliberate, messageID); err != nil {
		t.Fatal(err)
	}
	held, err := client.LastStoredMessage(ctx, subject)
	if err != nil {
		t.Fatal(err)
	}
	routine := deliberate
	routine.Topic, routine.ControllerDelivery = contracts.RoleTopicPrefix+"reviewer", ControllerDeliveryRoutine
	ack, err := client.PublishAutomaticEnvelope(ctx, recipient, subject, routine, messageID, Keep{})
	if err != nil || !ack.Duplicate || ack.Sequence != held.Sequence {
		t.Fatalf("the routine copy whose message ID %q the stream holds at %d was answered %+v, %v; want a duplicate of that copy",
			messageID, held.Sequence, ack, err)
	}
	if last, err := client.LastStoredMessage(ctx, subject); err != nil || last.Sequence != held.Sequence {
		t.Fatalf("the routine copy stored a second copy: the last is %+v, %v; want the deliberate copy at %d", last, err, held.Sequence)
	}
	if result := testwait.Receive(t, "the routine copy's permit result", finished); result != DeliveryPermitCanceled {
		t.Fatalf("the routine copy's permit was settled %q, want %q: it stored nothing", result, DeliveryPermitCanceled)
	}
}

// TestAnArchitectCopyIsReadOnEitherFormOfItsRecipientsCopy holds a guarded architect copy stored on
// its recipient's agent subject, or on Dispatch's form of the recipient's copy with the project's
// agent subject as its topic, to one reading: the automatic publish stores it, and a read of its
// coordinates returns the subject it lies on, its event and its epoch. A copy on the form whose
// topic is the agent subject is no architect copy, and another session's read of the form's copy
// is refused.
func TestAnArchitectCopyIsReadOnEitherFormOfItsRecipientsCopy(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	ctx := testwait.Context(t)
	client, err := ConnectOwningStream([]string{url}, answered(t, WithEnvironment(func(key string) (string, bool) {
		if key == ControllerDeliveryGateEnvVar {
			return "on", true
		}
		return "", false
	}))...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeClient(t, client) })
	_, err = client.ServeControllerDelivery(ctx, func(_ context.Context, operation string, _ []byte) ControllerDeliveryAnswer {
		switch operation {
		case ControllerDeliveryStateOperation:
			encoded, _ := json.Marshal(listenerwire.ControllerDeliveryState{Epoch: 1})
			return ControllerDeliveryAnswer{Value: encoded}
		case ControllerDeliveryReserveOperation, ControllerDeliveryFinishOperation:
			return ControllerDeliveryAnswer{Value: json.RawMessage(`{}`)}
		default:
			return ControllerDeliveryAnswer{Error: "unexpected operation"}
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := client.Connection().Flush(); err != nil {
		t.Fatal(err)
	}
	stream, err := client.StreamID(ctx)
	if err != nil {
		t.Fatal(err)
	}
	const recipient = "ses_architect_on_either_form"
	agent := contracts.LegacyAgentSubject(recipient)
	form, topic, err := contracts.DispatchSessionCopyNames("CORE", recipient)
	if err != nil {
		t.Fatal(err)
	}
	architect := func(topic, event string) contracts.Envelope {
		return contracts.Envelope{Topic: topic, Source: "dispatch", SourceEventID: event, DedupeKey: "d-" + event,
			EventID: "dispatch-" + event, Payload: "architect", IssuedAt: 1, ControllerDelivery: ControllerDeliveryArchitect}
	}
	var formSequence uint64
	for _, row := range []struct {
		subject, topic, event string
		eventID               int64
	}{
		{agent, agent, "41", 41},
		{form, topic, "42", 42},
	} {
		item := architect(row.topic, row.event)
		if eventID, guarded := ControllerArchitectEventID(row.subject, item); !guarded || eventID != row.eventID {
			t.Fatalf("on %s, the architect copy with topic %s reads as event %d, guarded %t; want event %d, guarded",
				row.subject, row.topic, eventID, guarded, row.eventID)
		}
		old := item
		old.Topic = agent
		ack, err := client.PublishAutomaticEnvelope(ctx, recipient, row.subject, item, StoredMsgID(old), Keep{})
		if err != nil || ack.Duplicate || ack.Sequence == 0 {
			t.Fatalf("store the architect copy on %s: %+v, %v", row.subject, ack, err)
		}
		read, err := client.ReadControllerArchitectCopy(ctx, ControllerArchitectReturnRequest{SessionID: recipient, StreamID: stream, Sequence: ack.Sequence})
		if err != nil || read.Subject != row.subject || read.EventID != row.eventID || read.Epoch != 1 {
			t.Errorf("the architect copy on %s at %d reads as %+v, %v; want event %d on %s at epoch 1",
				row.subject, ack.Sequence, read, err, row.eventID, row.subject)
		}
		if row.subject == form {
			formSequence = ack.Sequence
		}
	}
	if _, guarded := ControllerArchitectEventID(form, architect(agent, "43")); guarded {
		t.Errorf("control: a copy on %s whose topic is %s reads as a guarded architect copy", form, agent)
	}
	if read, err := client.ReadControllerArchitectCopy(ctx, ControllerArchitectReturnRequest{SessionID: "ses_other", StreamID: stream, Sequence: formSequence}); err == nil {
		t.Errorf("control: ses_other's read of %s's copy at %d returned %+v", recipient, formSequence, read)
	}
}

// TestTheControllerDeliveryStreamRepairReadsItsOwnStreamByName holds that the controller delivery
// repair turns on allow_atomic, with its metadata stamp, on a notification stream that lacks them.
// It also holds that the repair refuses stream information that names another stream, with an error
// that names both streams, and sends no update for it, while the same information naming the
// notification stream with allow_atomic and the stamp is accepted with no update.
func TestTheControllerDeliveryStreamRepairReadsItsOwnStreamByName(t *testing.T) {
	t.Parallel()
	t.Run("a stream without allow_atomic is repaired", func(t *testing.T) {
		t.Parallel()
		_, url := testnats.Start(t)
		ctx := testwait.Context(t)
		conn := testnats.Connect(t, url)
		js, err := jetstream.New(conn)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := js.CreateStream(ctx, jetstream.StreamConfig{
			Name: Stream, Subjects: []string{"controller-repair.>"}, Metadata: map[string]string{StreamIDMetadataKey: "stream-f5"},
		}); err != nil {
			t.Fatalf("create the notification stream without allow_atomic: %v", err)
		}
		if before := controllerDeliveryStreamConfig(t, ctx, conn); string(before["allow_atomic"]) == "true" {
			t.Fatalf("the stream reports allow_atomic before the repair: %s", before["allow_atomic"])
		}
		if err := (&Client{}).ensureControllerDeliveryStream(ctx, conn); err != nil {
			t.Fatalf("repair the notification stream: %v", err)
		}
		after := controllerDeliveryStreamConfig(t, ctx, conn)
		var metadata map[string]string
		if err := json.Unmarshal(after["metadata"], &metadata); err != nil || string(after["allow_atomic"]) != "true" ||
			metadata[controllerDeliveryAtomicMetadata] != "1" {
			t.Fatalf("after the repair the stream reports allow_atomic %s and metadata %s (%v), want true and %s=1",
				after["allow_atomic"], after["metadata"], err, controllerDeliveryAtomicMetadata)
		}
	})
	for _, row := range []struct {
		name, config string
		refused      bool
	}{
		{"stream information naming another stream is refused", `{"name":"ANOTHER_STREAM","allow_atomic":false}`, true},
		{"stream information naming the notification stream is accepted",
			`{"name":"` + Stream + `","allow_atomic":true,"metadata":{"` + controllerDeliveryAtomicMetadata + `":"1"}}`, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			server := testnats.NewPipeServer(func(subject string) (string, bool) {
				if subject == "$JS.API.STREAM.INFO."+Stream {
					return `{"config":` + row.config + `}`, true
				}
				return "", false
			})
			conn, err := nats.Connect(nats.DefaultURL, nats.InProcessServer(server), nats.NoReconnect(),
				nats.ErrorHandler(func(*nats.Conn, *nats.Subscription, error) {}))
			if err != nil {
				t.Fatalf("connect to the stand-in server: %v", err)
			}
			t.Cleanup(conn.Close)
			err = (&Client{}).ensureControllerDeliveryStream(testwait.Context(t), conn)
			switch {
			case row.refused && (err == nil || !strings.Contains(err.Error(), "ANOTHER_STREAM") || !strings.Contains(err.Error(), Stream)):
				t.Fatalf("the repair answered %v for information naming ANOTHER_STREAM, want an error naming it and %s", err, Stream)
			case !row.refused && err != nil:
				t.Fatalf("the repair refused information naming %s with allow_atomic and its stamp: %v", Stream, err)
			}
			sent := server.Sent()
			var read bool
			for _, line := range sent {
				read = read || strings.HasSuffix(line, "$JS.API.STREAM.INFO."+Stream)
				if strings.Contains(line, "STREAM.UPDATE") {
					t.Fatalf("the repair sent %q; want no update: %q", line, sent)
				}
			}
			if !read {
				t.Fatalf("the stand-in server saw no stream information request: %q", sent)
			}
		})
	}
}

func controllerDeliveryStreamConfig(t *testing.T, ctx context.Context, conn *nats.Conn) map[string]json.RawMessage {
	t.Helper()
	msg, err := conn.RequestWithContext(ctx, "$JS.API.STREAM.INFO."+Stream, nil)
	if err != nil {
		t.Fatalf("read the notification stream's information: %v", err)
	}
	var info struct {
		Config map[string]json.RawMessage `json:"config"`
	}
	if err := json.Unmarshal(msg.Data, &info); err != nil || info.Config == nil {
		t.Fatalf("decode the notification stream's information %s: %v", msg.Data, err)
	}
	return info.Config
}
