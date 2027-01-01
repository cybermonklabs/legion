package main

import (
	"bytes"
	"encoding/json"
	"strconv"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/roleframe"
)

const historicalKeptRole = "legion-retained-controller"

func TestHistoricalDispatchKeptMailClassification(t *testing.T) {
	t.Parallel()
	const body = `{"source":"dispatch","event_id":"historical-event","payload":"original"`
	subject := bus.KeptRoleSubject(historicalKeptRole)
	for _, test := range []struct {
		name, data string
		historical bool
	}{
		{"missing logical role", body + `}`, true},
		{"stale logical role", body + `,"topic":"notifications.role.legion-another-controller"}`, true},
		{"malformed logical role", body + `,"topic":false}`, true},
		{"malformed class", body + `,"dispatch_deliberate":"true"}`, true},
		{"unrecognized class", body + `,"controller_delivery":"retired"}`, true},
		{"marked deliberate", body + `,"dispatch_deliberate":true}`, false},
		{"marked routine", body + `,"controller_delivery":"routine"}`, false},
		{"canonical feed", `{"source":"dispatch","event_id":"dispatch-7","source_event_id":"7","issued_at":1,"topic":"notifications.role.legion-retained-controller","payload":"{\"id\":7,\"type\":\"controller.feed\",\"project\":\"RETAINED\",\"actor\":{\"kind\":\"system\",\"id\":\"controller-feed\"},\"payload\":{\"project\":\"RETAINED\"}}"}`, false},
		{"feed with noncanonical project spelling", `{"source":"dispatch","event_id":"dispatch-7","source_event_id":"7","issued_at":1,"topic":"notifications.role.legion-retained-controller","payload":"{\"id\":7,\"type\":\"controller.feed\",\"project\":\"retained\",\"actor\":{\"kind\":\"system\",\"id\":\"controller-feed\"},\"payload\":{\"project\":\"retained\"}}"}`, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, historical, err := bus.ReadHistoricalKeptDispatchMail(subject, []byte(test.data))
			require.NoError(t, err)
			require.Equal(t, test.historical, historical)
		})
	}
}

func TestHistoricalDispatchKeptMailPreservesReadableLegacyFields(t *testing.T) {
	t.Parallel()
	nested := bytes.Repeat([]byte{'['}, 10_001)
	nested = append(nested, bytes.Repeat([]byte{']'}, 10_001)...)
	data := []byte(`{"source":"dispatch","event_id":"historical-event","topic":false,"dispatch_deliberate":"true","payload":"original","extension":`)
	data = append(data, nested...)
	data = append(data, '}')
	subject := bus.KeptRoleOrdinarySubject(historicalKeptRole)
	item, historical, err := bus.ReadHistoricalKeptDispatchMail(subject, data)
	require.NoError(t, err)
	require.True(t, historical)
	require.Equal(t, "original", item.Envelope.Payload)
	effect, err := bus.HistoricalKeptMailReplacement(bus.StoredMessage{Subject: subject, Data: data})
	require.NoError(t, err)
	require.True(t, bytes.Contains(effect.Data, nested), "the stored replacement must carry the legacy extension")
	frame, err := roleframe.Read(effect.Data)
	require.NoError(t, err)
	require.Equal(t, historicalKeptRole, frame.Role)
	require.Equal(t, "original", frame.Envelope().Payload)
	require.Equal(t, "historical-event", frame.Envelope().EventID)
	require.Equal(t, contracts.ControllerDeliveryDeliberate, frame.Envelope().DispatchDeliveryClass())
}

func historicalKeptOriginal(t *testing.T, rig historicalMailTestRig) bus.ControllerHistoricalMailRequest {
	t.Helper()
	ctx := t.Context()
	claims, err := rig.js.CreateKeyValue(ctx, jetstream.KeyValueConfig{
		Bucket: bus.RoleClaimBucket, Storage: jetstream.MemoryStorage,
	})
	require.NoError(t, err)
	_, err = claims.Get(ctx, historicalKeptRole)
	require.ErrorIs(t, err, jetstream.ErrKeyNotFound)
	data := bytes.Replace([]byte(historicalTestBody), []byte(contracts.LegacyAgentSubject(historicalTestSession)),
		[]byte(contracts.RoleTopicPrefix+historicalKeptRole), 1)
	stored, err := rig.js.PublishMsg(ctx, &nats.Msg{
		Subject: bus.KeptRoleOrdinarySubject(historicalKeptRole),
		Data:    data,
		Header:  nats.Header{bus.KeptSinceHeader: {"1700000000000"}, "X-Historical": {"kept"}},
	})
	require.NoError(t, err)
	return bus.ControllerHistoricalMailRequest{Role: historicalKeptRole, StreamID: rig.request.StreamID, Sequence: stored.Sequence}
}

func TestHistoricalDispatchKeptMailOperator(t *testing.T) {
	t.Parallel()
	t.Run("unclaimed role keeps one deliberate replacement after a lost reply", func(t *testing.T) {
		ctx := t.Context()
		rig := setupHistoricalMailTest(t, true)
		req := historicalKeptOriginal(t, rig)
		original, err := rig.client.StoredCopyAt(ctx, req.Sequence)
		require.NoError(t, err)
		for _, invalid := range []bus.ControllerHistoricalMailRequest{
			{SessionID: historicalTestSession, Role: req.Role, StreamID: req.StreamID, Sequence: req.Sequence},
			{Role: req.Role, StreamID: req.StreamID, Sequence: req.Sequence, ConsumerSequence: 1},
			{Role: historicalTestRole, StreamID: req.StreamID, Sequence: req.Sequence},
		} {
			_, err := rig.gate.RecordHistoricalDispatchMail(ctx, rig.client, invalid)
			require.ErrorIs(t, err, bus.ErrHistoricalMailCoordinates)
		}
		answer, err := rig.gate.RecordHistoricalDispatchMail(ctx, rig.client, req)
		require.NoError(t, err)
		require.Equal(t, bus.ControllerHistoricalMailAnswer{Recorded: true, Created: true}, answer)
		stream, err := rig.client.HistoricalMailStreamFromLeader(ctx)
		require.NoError(t, err)
		listReq := bus.ControllerHistoricalMailListRequest{StreamID: stream.ID, StreamEpoch: stream.Epoch}
		listed, err := rig.gate.ListHistoricalMailCustody(ctx, rig.client, listReq)
		require.NoError(t, err)
		require.Equal(t, uint64(1), listed.Total)
		require.Equal(t, []bus.ControllerHistoricalMailListRow{
			{Sequence: req.Sequence, Subject: original.Subject, StoredAt: original.Time.UTC()},
		}, listed.Rows)
		otherData := []byte(`{"source":"agent","event_id":"unrelated","topic":"notifications.role.legion-retained-controller"}`)
		unrelated, err := rig.js.Publish(ctx, original.Subject, otherData)
		require.NoError(t, err)
		in := rig.delivery()
		in.Sequence = req.Sequence
		wrong := in
		wrong.DestinationSessionID = historicalTestSuccessor
		_, err = rig.gate.DeliverHistoricalDispatchMail(ctx, rig.client, wrong)
		require.ErrorIs(t, err, store.ErrHistoricalDispatchMailDenied)
		lost := rig.proxy.WithholdPublishAck(bus.Stream, unrelated.Sequence+3)
		defer lost.Drop()
		result, err := rig.gate.DeliverHistoricalDispatchMail(ctx, rig.client, in)
		require.NoError(t, err)
		select {
		case <-lost.Held():
		default:
			t.Fatal("the commit reply did not reach the fault injection")
		}
		require.Equal(t, unrelated.Sequence+3, result.Sequence)
		witness, err := rig.client.StoredCopyAt(ctx, result.Sequence-1)
		require.NoError(t, err)
		witnessHeaders, err := nats.DecodeHeadersMsg(witness.HeaderBlock)
		require.NoError(t, err)
		require.Equal(t, strconv.FormatUint(unrelated.Sequence+1, 10), witnessHeaders.Get(nats.ExpectedLastSeqHdr))
		replacement, err := rig.client.StoredCopyAt(ctx, result.Sequence)
		require.NoError(t, err)
		require.Equal(t, bus.KeptRoleSubject(historicalKeptRole), replacement.Subject)
		require.True(t, bus.IsHistoricalKeptReplacement(replacement))
		require.True(t, replacement.Keep.Since.IsZero())
		require.Equal(t, time.Duration(0), replacement.Keep.For)
		header, err := nats.DecodeHeadersMsg(replacement.HeaderBlock)
		require.NoError(t, err)
		require.Empty(t, header.Get(nats.ExpectedLastSeqHdr))
		require.Equal(t, "kept", header.Get("X-Historical"))
		require.Equal(t, "0", header.Get(jetstream.ExpectedLastSubjSeqHeader))
		require.Equal(t, bus.KeptRoleOrdinaryCursorSubject(historicalKeptRole), header.Get(jetstream.ExpectedLastSubjSeqSubjHeader))
		frame, err := roleframe.Read(replacement.Data)
		require.NoError(t, err)
		require.Equal(t, historicalKeptRole, frame.Role)
		item := frame.Envelope()
		require.Equal(t, contracts.RoleTopicPrefix+historicalKeptRole, item.Topic)
		require.Equal(t, "historical-event", item.EventID)
		require.Equal(t, contracts.ControllerDeliveryDeliberate, item.DispatchDeliveryClass())
		require.Contains(t, string(replacement.Data), `"dispatch_deliberate":true`)
		before, err := roleframe.Read(original.Data)
		require.NoError(t, err)
		require.Equal(t, before.Envelope().Payload, item.Payload)
		require.Equal(t, before.Envelope().DedupeKey, item.DedupeKey)
		require.Contains(t, string(replacement.Data), `"future_field":{"value":[0,"☃"]}`)
		stillThere, err := rig.client.StoredCopyAt(ctx, unrelated.Sequence)
		require.NoError(t, err)
		require.Equal(t, otherData, stillThere.Data)
		cursor, err := rig.client.ReadKeptRoleCursorAt(ctx, historicalKeptRole, bus.KeptRoleOrdinaryCursorSubject(historicalKeptRole))
		require.NoError(t, err)
		require.False(t, cursor.Cursor.Finished(unrelated.Sequence))
		retry, err := rig.gate.DeliverHistoricalDispatchMail(ctx, rig.client, in)
		require.NoError(t, err)
		require.True(t, retry.AlreadyDelivered)
		require.Equal(t, result.Sequence, retry.Sequence)
		answer, err = rig.gate.RecordHistoricalDispatchMail(ctx, rig.client, req)
		require.NoError(t, err)
		require.Equal(t, result.Sequence, answer.DeliveredSequence)
		listed, err = rig.gate.ListHistoricalMailCustody(ctx, rig.client, listReq)
		require.NoError(t, err)
		require.Zero(t, listed.Total)
		info, err := rig.stream.Info(ctx)
		require.NoError(t, err)
		require.Equal(t, result.Sequence, info.State.LastSeq)
	})

	t.Run("ordinary clearance cannot create a permit", func(t *testing.T) {
		ctx := t.Context()
		rig := setupHistoricalMailTest(t, false)
		req := historicalKeptOriginal(t, rig)
		_, err := rig.gate.RecordHistoricalDispatchMail(ctx, rig.client, req)
		require.NoError(t, err)
		state, err := json.Marshal(bus.KeptRoleCursor{Kept: req.Sequence})
		require.NoError(t, err)
		cleared, err := rig.client.PublishCursorAt(ctx, bus.KeptRoleOrdinaryCursorSubject(historicalKeptRole), state, 0)
		require.NoError(t, err)
		req.Quarantined = true
		answer, err := rig.gate.RecordHistoricalDispatchMail(ctx, rig.client, req)
		require.NoError(t, err)
		require.Equal(t, bus.ControllerHistoricalMailAnswer{Recorded: true, Settled: true}, answer)
		in := rig.delivery()
		in.Sequence = req.Sequence
		_, err = rig.gate.DeliverHistoricalDispatchMail(ctx, rig.client, in)
		require.ErrorIs(t, err, store.ErrHistoricalDispatchMailDenied)
		var permit bool
		require.NoError(t, rig.database.Pool.QueryRow(ctx, `select permit_id is not null from historical_dispatch_mail`).Scan(&permit))
		require.False(t, permit)
		info, err := rig.stream.Info(ctx)
		require.NoError(t, err)
		require.Equal(t, cleared, info.State.LastSeq)
	})

	t.Run("verified runtime quarantine survives the cursor advance and original removal", func(t *testing.T) {
		ctx := t.Context()
		rig := setupHistoricalMailTest(t, false)
		req := historicalKeptOriginal(t, rig)
		req.Quarantined = true
		answer, err := rig.gate.RecordHistoricalDispatchMail(ctx, rig.client, req)
		require.NoError(t, err)
		require.Equal(t, bus.ControllerHistoricalMailAnswer{Recorded: true, Created: true, Quarantined: true}, answer)
		state, err := json.Marshal(bus.KeptRoleCursor{Kept: req.Sequence})
		require.NoError(t, err)
		_, err = rig.client.PublishCursorAt(ctx, bus.KeptRoleOrdinaryCursorSubject(historicalKeptRole), state, 0)
		require.NoError(t, err)
		require.NoError(t, rig.stream.DeleteMsg(ctx, req.Sequence))
		in := rig.delivery()
		in.Sequence = req.Sequence
		result, err := rig.gate.DeliverHistoricalDispatchMail(ctx, rig.client, in)
		require.NoError(t, err)
		require.False(t, result.AlreadyDelivered)
	})

	t.Run("a cursor move rejects the atomic effect after the original proof", func(t *testing.T) {
		ctx := t.Context()
		rig := setupHistoricalMailTest(t, false)
		req := historicalKeptOriginal(t, rig)
		original, err := rig.client.ReadHistoricalMailCopy(ctx, req)
		require.NoError(t, err)
		cursor, err := rig.client.ReadHistoricalKeptMailCursor(ctx, original.Stream, original.Stored)
		require.NoError(t, err)
		require.True(t, cursor.Pending)
		permit, err := rig.client.PrepareDeliveryPermit(ctx, "historical-mail-cursor-control")
		require.NoError(t, err)
		state, err := json.Marshal(bus.KeptRoleCursor{Kept: req.Sequence})
		require.NoError(t, err)
		moved, err := rig.client.PublishCursorAt(ctx, cursor.Subject, state, cursor.Sequence)
		require.NoError(t, err)
		effect, err := bus.HistoricalKeptMailReplacement(original.Stored)
		require.NoError(t, err)
		err = rig.client.CommitHistoricalKeptMail(ctx, original.Stream, permit, effect, cursor)
		require.ErrorIs(t, err, bus.ErrDeliveryPermitLost)
		info, err := rig.stream.Info(ctx)
		require.NoError(t, err)
		require.Equal(t, moved, info.State.LastSeq)
	})

	for name, cursorOf := range map[string]func(uint64) bus.KeptRoleCursor{
		"claimed exact forward":     func(seq uint64) bus.KeptRoleCursor { return bus.KeptRoleCursor{Claiming: seq} },
		"unconfirmed exact forward": func(seq uint64) bus.KeptRoleCursor { return bus.KeptRoleCursor{ForwardUnconfirmed: seq} },
		"owed exact forward": func(seq uint64) bus.KeptRoleCursor {
			return bus.KeptRoleCursor{Progress: &bus.KeptRoleProgress{
				Through: seq, Owed: []bus.KeptRoleOwedCopy{{Sequence: seq, ForwardUnconfirmed: true}},
			}}
		},
	} {
		t.Run(name+" stays unknown", func(t *testing.T) {
			ctx := t.Context()
			rig := setupHistoricalMailTest(t, false)
			req := historicalKeptOriginal(t, rig)
			state, err := json.Marshal(cursorOf(req.Sequence))
			require.NoError(t, err)
			cursored, err := rig.client.PublishCursorAt(ctx, bus.KeptRoleOrdinaryCursorSubject(historicalKeptRole), state, 0)
			require.NoError(t, err)
			req.Quarantined = true
			answer, err := rig.gate.RecordHistoricalDispatchMail(ctx, rig.client, req)
			require.NoError(t, err)
			require.Equal(t, bus.ControllerHistoricalMailAnswer{Recorded: true, Created: true}, answer)
			in := rig.delivery()
			in.Sequence = req.Sequence
			_, err = rig.gate.DeliverHistoricalDispatchMail(ctx, rig.client, in)
			require.ErrorIs(t, err, store.ErrHistoricalDispatchMailUnknown)
			info, err := rig.stream.Info(ctx)
			require.NoError(t, err)
			require.Equal(t, cursored, info.State.LastSeq)
		})
	}
}

// TestAKeptQuarantineMarkWithNoListenerOfThisReleaseIsNotWritten holds that Dispatch writes no
// quarantine mark for a kept role copy while no listener of this release answers the floor probe,
// although the kept cursor proves the original pending without any floor: the answer is recorded and
// not quarantined, and quarantined_at stays null. Once a listener answers again, the same request
// writes the mark.
func TestAKeptQuarantineMarkWithNoListenerOfThisReleaseIsNotWritten(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := setupHistoricalMailTest(t, false)
	req := historicalKeptOriginal(t, rig)
	req.Quarantined = true
	rig.stopFloor(t)
	held := func() bool {
		t.Helper()
		var held bool
		require.NoError(t, rig.database.Pool.QueryRow(ctx, `select quarantined_at is not null from historical_dispatch_mail where stream_sequence = $1`, req.Sequence).Scan(&held))
		return held
	}

	unserved, err := rig.gate.RecordHistoricalDispatchMail(ctx, rig.client, req)
	require.NoError(t, err)
	require.True(t, unserved.Recorded)
	require.False(t, unserved.Quarantined, "with no listener of this release, the mark must not be written")
	require.False(t, held(), "with no listener of this release, quarantined_at must stay null")

	serveHistoricalMailFloor(t, rig.url)
	served, err := rig.gate.RecordHistoricalDispatchMail(ctx, rig.client, req)
	require.NoError(t, err)
	require.True(t, served.Quarantined, "with a listener of this release serving, the mark must be written")
	require.True(t, held())
}

// TestAKeptCustodyCopyWithNoFloorResponderExitsThree holds that deliver-historical-mail, for a kept
// role copy in custody that is inventory-only or held, exits 3 while no listener of this release
// answers the floor probe. Its line names no listener and the unanswered probe, it publishes
// nothing, and it binds no permit. Once a listener answers again, the same command delivers the copy.
func TestAKeptCustodyCopyWithNoFloorResponderExitsThree(t *testing.T) {
	t.Parallel()
	for name, held := range map[string]bool{"inventory only": false, "held": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			rig := setupHistoricalMailTest(t, false)
			req := historicalKeptOriginal(t, rig)
			req.Quarantined = held
			answer, err := rig.gate.RecordHistoricalDispatchMail(ctx, rig.client, req)
			require.NoError(t, err)
			require.True(t, answer.Recorded)
			require.Equal(t, held, answer.Quarantined)
			rig.stopFloor(t)
			before, err := rig.stream.Info(ctx)
			require.NoError(t, err)
			in := rig.delivery()
			in.Sequence = req.Sequence

			unanswered := rig.run(t, historicalMailDeliverArgs(in)...)
			require.Equal(t, 3, unanswered.code, "stdout %q, stderr %q", unanswered.out, unanswered.stderr)
			require.Contains(t, unanswered.stderr, store.ErrHistoricalMailNoListener.Error())
			require.Contains(t, unanswered.stderr, bus.ErrHistoricalMailFloorUnanswered.Error())
			require.Empty(t, unanswered.out)
			after, err := rig.stream.Info(ctx)
			require.NoError(t, err)
			require.Equal(t, before.State.LastSeq, after.State.LastSeq, "an UNKNOWN delivery must publish nothing")
			var bound bool
			require.NoError(t, rig.database.Pool.QueryRow(ctx, `select permit_id is not null or operator_quarantined_at is not null from historical_dispatch_mail`).Scan(&bound))
			require.False(t, bound, "an UNKNOWN delivery must bind no permit")

			serveHistoricalMailFloor(t, rig.url)
			delivered := rig.run(t, historicalMailDeliverArgs(in)...)
			require.Equal(t, 0, delivered.code, "stdout %q, stderr %q", delivered.out, delivered.stderr)
			require.Contains(t, delivered.out, "delivered at broker sequence")
		})
	}
}
