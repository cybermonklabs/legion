package bus

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

type automaticCopyRig struct {
	client   *Client
	epoch    atomic.Uint64
	finished chan DeliveryPermitResult
}

func startAutomaticCopyRig(t *testing.T) *automaticCopyRig {
	t.Helper()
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
	rig := &automaticCopyRig{client: client, finished: make(chan DeliveryPermitResult, 64)}
	rig.epoch.Store(1)
	_, err = client.ServeControllerDelivery(ctx, func(_ context.Context, operation string, request []byte) ControllerDeliveryAnswer {
		var value any = struct{}{}
		switch operation {
		case ControllerDeliveryStateOperation:
			value = listenerwire.ControllerDeliveryState{Epoch: rig.epoch.Load()}
		case ControllerDeliveryReserveOperation, ControllerDeliveryBatchFinishOperation:
		case ControllerDeliveryFinishOperation:
			var finish ControllerDeliveryFinishRequest
			if err := json.Unmarshal(request, &finish); err != nil {
				return ControllerDeliveryAnswer{Error: err.Error()}
			}
			select {
			case rig.finished <- finish.Result:
			default:
			}
		case ControllerDeliveryBatchReserveOperation:
			var reserve ControllerDeliveryBatchReserveRequest
			if err := json.Unmarshal(request, &reserve); err != nil {
				return ControllerDeliveryAnswer{Error: err.Error()}
			}
			admissions := make([]ControllerDeliveryBatchAdmission, len(reserve.Reservations))
			for i := range admissions {
				admissions[i].Epoch = rig.epoch.Load()
			}
			value = admissions
		default:
			return ControllerDeliveryAnswer{Error: "unexpected operation"}
		}
		encoded, err := json.Marshal(value)
		if err != nil {
			return ControllerDeliveryAnswer{Error: err.Error()}
		}
		return ControllerDeliveryAnswer{Value: encoded}
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := client.Connection().FlushTimeout(PublishBound); err != nil {
		t.Fatal(err)
	}
	return rig
}

func automaticCopyEnvelope(topic, payload string) contracts.Envelope {
	item := sizeEnvelope(topic, payload)
	item.ControllerDelivery = ControllerDeliveryRoutine
	return item
}

func lastAutomaticCopy(t *testing.T, client *Client, subject string) (StoredMessage, int) {
	t.Helper()
	stored, err := client.LastStoredMessage(testwait.Context(t), subject)
	if err != nil {
		t.Fatalf("read the copy on %s: %v", subject, err)
	}
	header, err := nats.DecodeHeadersMsg(stored.HeaderBlock)
	if err != nil {
		t.Fatalf("decode the headers of the copy on %s: %v", subject, err)
	}
	return stored, MessageBytes(&nats.Msg{Header: header, Data: stored.Data})
}

// TestAnAutomaticCopyForASessionLeavesRoomForTheOriginHeader holds an admitted copy for a session,
// alone or in an automatic batch, to the room a window's send for a session leaves free: a copy
// that leaves exactly native.OriginHeaderRoomBytes free is stored, and one that leaves one byte less
// is refused as too large, naming that room. A copy of one that the stream holds already, a
// forward that names its origin, or a single copy that is neither Dispatch's nor marked with a
// role, such as Envoy's dead letter to a sender, may use that room, as FirstCopyTooLarge lets it.
func TestAnAutomaticCopyForASessionLeavesRoomForTheOriginHeader(t *testing.T) {
	t.Parallel()
	rig := startAutomaticCopyRig(t)
	limit := int(rig.client.PayloadLimit())
	for _, path := range []struct {
		name, session, origin, source string
		form, keptAt, batch           bool
		room                          int
	}{
		{name: "a copy on the agent subject", session: "ses_room_agent", room: native.OriginHeaderRoomBytes},
		{name: "a copy on Dispatch's form", session: "ses_room_form", form: true, room: native.OriginHeaderRoomBytes},
		{name: "a batch's copy on the agent subject", session: "ses_room_batch", batch: true, room: native.OriginHeaderRoomBytes},
		{name: "a batch's copy on Dispatch's form", session: "ses_room_batch_form", form: true, batch: true, room: native.OriginHeaderRoomBytes},
		{name: "control: a copy of one that the stream holds already", session: "ses_room_kept", keptAt: true},
		{name: "control: a batch's copy of one that the stream holds already", session: "ses_room_batch_kept", keptAt: true, batch: true},
		{name: "control: a forward that names its origin", session: "ses_room_origin", origin: contracts.PrivatePrefix + "notifications.dispatch.CORE.issue"},
		{name: "control: Envoy's copy, neither Dispatch's nor a role's", session: "ses_room_envoy", source: "envoy"},
	} {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			subject := contracts.LegacyAgentSubject(path.session)
			topic := subject
			if path.form {
				var err error
				if subject, topic, err = contracts.DispatchSessionCopyNames("CORE", path.session); err != nil {
					t.Fatal(err)
				}
			}
			keptAt := int64(1_800_000_000_000)
			send := func(bytes int, id string) error {
				item := automaticCopyEnvelope(topic, strings.Repeat("p", bytes))
				if path.source != "" {
					item.Source = path.source
				}
				if path.keptAt {
					item.KeptAt = &keptAt
				}
				if !path.batch {
					_, err := rig.client.PublishAutomaticEnvelope(ctx, path.session, subject, item, id, ForwardKeep(path.origin, Keep{}))
					return err
				}
				sends := rig.client.PublishAutomaticBatchUntil(ctx, []AutomaticDeliveryBatchItem{{SessionID: path.session, Subject: subject, Envelope: item, MessageID: id}}, nil)
				err := testwait.Receive(t, "the batch's answer", sends.Answers[0])
				if stopped := (*BatchStopError)(nil); errors.As(err, &stopped) {
					return stopped.Cause
				}
				return err
			}
			const calibration = 1_000
			if err := send(calibration, "a:"+path.session); err != nil {
				t.Fatalf("the calibration copy: %v", err)
			}
			_, measured := lastAutomaticCopy(t, rig.client, subject)
			atRoom := calibration + limit - path.room - measured
			if err := send(atRoom, "b:"+path.session); err != nil {
				t.Fatalf("a copy that leaves exactly %d bytes free: %v, want it stored", path.room, err)
			}
			whole, size := lastAutomaticCopy(t, rig.client, subject)
			if size+path.room != limit {
				t.Fatalf("UNKNOWN: the copy takes %d bytes, which leaves %d of %d free, want %d", size, limit-size, limit, path.room)
			}
			if header, _ := nats.DecodeHeadersMsg(whole.HeaderBlock); header.Get(native.HeaderOriginSubject) != path.origin {
				t.Fatalf("the copy names the origin %q, want %q", header.Get(native.HeaderOriginSubject), path.origin)
			}
			err := send(atRoom+1, "c:"+path.session)
			var large *MessageTooLargeError
			if !errors.Is(err, ErrTooLarge) || !errors.As(err, &large) || int(large.Room) != path.room {
				t.Fatalf("a copy that leaves one byte less than %d free: %v, want ErrTooLarge that names that room", path.room, err)
			}
			if last, _ := lastAutomaticCopy(t, rig.client, subject); last.Sequence != whole.Sequence {
				t.Fatalf("the last copy on %s is at %d, want the whole one at %d: the refused copy was stored", subject, last.Sequence, whole.Sequence)
			}
		})
	}
}

// TestAnAutomaticCopyAdmittedOnTheSessionsOtherFormIsADuplicate holds that an admitted copy whose
// message ID the stream holds for the same session's copy on its other form, which the same
// epoch admitted, is answered as a duplicate of that copy, as a plain publish's duplicate is: the
// stream stores nothing again, and the copy's permit is canceled.
func TestAnAutomaticCopyAdmittedOnTheSessionsOtherFormIsADuplicate(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		dispatchFirst bool
	}{
		{name: "stored on the agent subject, sent again on Dispatch's form"},
		{name: "stored on Dispatch's form, sent again on the agent subject", dispatchFirst: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			rig := startAutomaticCopyRig(t)
			const session, messageID = "ses_both_forms", "dispatch-both-forms"
			agent := contracts.LegacyAgentSubject(session)
			form, topic, err := contracts.DispatchSessionCopyNames("CORE", session)
			if err != nil {
				t.Fatal(err)
			}
			first, firstTopic, second, secondTopic := agent, agent, form, topic
			if tc.dispatchFirst {
				first, firstTopic, second, secondTopic = form, topic, agent, agent
			}
			held, err := rig.client.PublishAutomaticEnvelope(ctx, session, first, automaticCopyEnvelope(firstTopic, "comment"), messageID, Keep{})
			if err != nil || held.Duplicate {
				t.Fatalf("store the first copy on %s: %+v, %v", first, held, err)
			}
			if result := testwait.Receive(t, "the first copy's permit result", rig.finished); result != DeliveryPermitCommitted {
				t.Fatalf("the first copy's permit was settled %q, want %q", result, DeliveryPermitCommitted)
			}
			ack, err := rig.client.PublishAutomaticEnvelope(ctx, session, second, automaticCopyEnvelope(secondTopic, "comment"), messageID, Keep{})
			if err != nil || !ack.Duplicate || ack.Sequence != held.Sequence {
				t.Fatalf("the copy on %s whose message ID %q the stream holds on %s at %d was answered %+v, %v; want a duplicate of that copy",
					second, messageID, first, held.Sequence, ack, err)
			}
			if stored, err := rig.client.LastStoredMessage(ctx, second); !errors.Is(err, nats.ErrMsgNotFound) {
				t.Fatalf("%s holds %+v, %v; want no copy", second, stored, err)
			}
			if result := testwait.Receive(t, "the second copy's permit result", rig.finished); result != DeliveryPermitCanceled {
				t.Fatalf("the second copy's permit was settled %q, want %q: it stored nothing", result, DeliveryPermitCanceled)
			}
		})
	}
}

// TestAnAutomaticCopyIsNoDuplicateOfACopyThatIsNotItsOwn holds that an admitted copy is answered as
// a duplicate of the copy on its session's other form only where that copy is its own: a copy that
// an earlier epoch admitted, or one for another session under the same message ID, leaves the copy
// refused, with a StoredOnAnotherSubjectError that names the held copy, and stores nothing, and a
// copy on the other form under another message ID does not stop this copy from being stored.
func TestAnAutomaticCopyIsNoDuplicateOfACopyThatIsNotItsOwn(t *testing.T) {
	t.Parallel()
	const session = "ses_own_copy"
	agent := contracts.LegacyAgentSubject(session)
	for _, tc := range []struct {
		name, holder, heldID string
		laterEpoch           bool
		stored               bool
	}{
		{name: "a copy on the other form that an earlier epoch admitted", holder: session, heldID: "dispatch-own", laterEpoch: true},
		{name: "a copy on another session's Dispatch form", holder: "ses_not_own_copy", heldID: "dispatch-own"},
		{name: "a copy on the other form under another message ID", holder: session, heldID: "dispatch-not-own", stored: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			rig := startAutomaticCopyRig(t)
			form, topic, err := contracts.DispatchSessionCopyNames("CORE", tc.holder)
			if err != nil {
				t.Fatal(err)
			}
			held, err := rig.client.PublishAutomaticEnvelope(ctx, tc.holder, form, automaticCopyEnvelope(topic, "comment"), tc.heldID, Keep{})
			if err != nil || held.Duplicate {
				t.Fatalf("store the copy on %s: %+v, %v", form, held, err)
			}
			if tc.laterEpoch {
				rig.epoch.Add(1)
			}
			ack, err := rig.client.PublishAutomaticEnvelope(ctx, session, agent, automaticCopyEnvelope(agent, "comment"), "dispatch-own", Keep{})
			if tc.stored {
				if err != nil || ack.Duplicate || ack.Sequence <= held.Sequence {
					t.Fatalf("the copy on %s was answered %+v, %v; want it stored after the copy on %s at %d", agent, ack, err, form, held.Sequence)
				}
				if last, err := rig.client.LastStoredMessage(ctx, agent); err != nil || last.Sequence != ack.Sequence {
					t.Fatalf("%s holds %+v, %v; want the copy at %d", agent, last, err, ack.Sequence)
				}
				return
			}
			if !storedByAnotherWrite(err) || ack != (StoredAck{}) {
				t.Fatalf("the copy on %s whose message ID the stream holds on %s at %d was answered %+v, %v; want the stream's refusal of a duplicate message ID",
					agent, form, held.Sequence, ack, err)
			}
			var elsewhere *StoredOnAnotherSubjectError
			if !errors.As(err, &elsewhere) || elsewhere.Sequence != held.Sequence || elsewhere.Subject != form {
				t.Fatalf("the refusal of the copy on %s, %v, names the held copy as %+v; want the copy on %s at %d",
					agent, err, elsewhere, form, held.Sequence)
			}
			if stored, err := rig.client.LastStoredMessage(ctx, agent); !errors.Is(err, nats.ErrMsgNotFound) {
				t.Fatalf("%s holds %+v, %v; want no copy", agent, stored, err)
			}
			if last, err := rig.client.LastStoredMessage(ctx, form); err != nil || last.Sequence != held.Sequence {
				t.Fatalf("%s holds %+v, %v; want only the copy at %d", form, last, err, held.Sequence)
			}
		})
	}
}

// TestAStoredDuplicateOnAnotherSubjectNamesThatCopy holds the answer to the stream's refusal of
// an admitted copy whose message ID it holds already. Where the held copy lies on another subject
// and is not this copy on its session's other form, the refusal stays, and a
// StoredOnAnotherSubjectError names the held copy's sequence and subject. A plain copy on the same
// subject is still a duplicate, and neither a copy on the same subject that another epoch admitted
// nor an ID that the stream does not hold is named as held on another subject.
func TestAStoredDuplicateOnAnotherSubjectNamesThatCopy(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	rig := startAutomaticCopyRig(t)
	refusal := &nats.APIError{Code: 400, ErrorCode: jsAtomicPublishContainsDuplicateMessage, Description: "atomic publish batch contains duplicate message id"}
	names := func(t *testing.T, session string) (string, string, string) {
		t.Helper()
		form, topic, err := contracts.DispatchSessionCopyNames("CORE", session)
		if err != nil {
			t.Fatal(err)
		}
		return contracts.LegacyAgentSubject(session), form, topic
	}
	hold := func(t *testing.T, session, subject, topic, messageID string) uint64 {
		t.Helper()
		held, err := rig.client.PublishAutomaticEnvelope(ctx, session, subject, automaticCopyEnvelope(topic, "comment"), messageID, Keep{})
		if err != nil || held.Duplicate {
			t.Fatalf("store the copy on %s: %+v, %v", subject, held, err)
		}
		return held.Sequence
	}
	laterEpoch := func(subject, messageID string) nats.Msg {
		header := nats.Header{}
		header.Set(nats.MsgIdHdr, messageID)
		header.Set(ControllerDeliveryEpochHeader, "2")
		return nats.Msg{Subject: subject, Header: header}
	}
	t.Run("a copy on the session's other form", func(t *testing.T) {
		const session, messageID = "ses_held_on_the_form", "dispatch-held-on-the-form"
		agent, form, topic := names(t, session)
		held := hold(t, session, form, topic, messageID)
		ack, err := rig.client.readStoredDuplicate(ctx, session, laterEpoch(agent, messageID), refusal)
		var elsewhere *StoredOnAnotherSubjectError
		if ack != (StoredAck{}) || !errors.Is(err, refusal) || !errors.As(err, &elsewhere) || elsewhere.Sequence != held || elsewhere.Subject != form {
			t.Fatalf("the copy on %s whose message ID the stream holds on %s at %d was answered %+v, %v, naming %+v; want the refusal and that copy",
				agent, form, held, ack, err, elsewhere)
		}
	})
	t.Run("control: a plain copy on the same subject", func(t *testing.T) {
		const session = "ses_held_plainly"
		agent, _, _ := names(t, session)
		key := contracts.AgentSendDedupeKey(session, "c1:role:reviewer:steer")
		messageID := ForwardMsgID(key, agent)
		deliberate := contracts.Envelope{Topic: agent, Source: "dispatch", SourceEventID: "53", DedupeKey: key, EventID: "dispatch-53", Payload: "comment", IssuedAt: 1}
		deliberate.ControllerDelivery = contracts.ControllerDeliveryDeliberate
		if err := rig.client.PublishStoredAs(ctx, agent, deliberate, messageID); err != nil {
			t.Fatal(err)
		}
		held, err := rig.client.LastStoredMessage(ctx, agent)
		if err != nil {
			t.Fatal(err)
		}
		ack, err := rig.client.readStoredDuplicate(ctx, session, laterEpoch(agent, messageID), refusal)
		if err != nil || ack != (StoredAck{Sequence: held.Sequence, Duplicate: true}) {
			t.Fatalf("the copy on %s whose message ID the stream holds plainly at %d was answered %+v, %v; want a duplicate of that copy",
				agent, held.Sequence, ack, err)
		}
	})
	t.Run("control: a copy on the same subject that another epoch admitted", func(t *testing.T) {
		const session, messageID = "ses_held_by_an_epoch", "dispatch-held-by-an-epoch"
		agent, _, _ := names(t, session)
		held := hold(t, session, agent, agent, messageID)
		ack, err := rig.client.readStoredDuplicate(ctx, session, laterEpoch(agent, messageID), refusal)
		var elsewhere *StoredOnAnotherSubjectError
		if ack != (StoredAck{}) || !errors.Is(err, refusal) || errors.As(err, &elsewhere) {
			t.Fatalf("the copy on %s whose message ID an earlier epoch's copy holds there at %d was answered %+v, %v, naming %+v; want the refusal alone",
				agent, held, ack, err, elsewhere)
		}
	})
	t.Run("control: an ID that the stream does not hold", func(t *testing.T) {
		agent, _, _ := names(t, "ses_held_nowhere")
		ack, err := rig.client.readStoredDuplicate(ctx, "ses_held_nowhere", laterEpoch(agent, "dispatch-held-nowhere"), refusal)
		var elsewhere *StoredOnAnotherSubjectError
		if ack != (StoredAck{}) || !errors.Is(err, refusal) || errors.As(err, &elsewhere) {
			t.Fatalf("the copy on %s whose message ID the stream does not hold was answered %+v, %v, naming %+v; want the refusal with no held copy",
				agent, ack, err, elsewhere)
		}
	})
}
