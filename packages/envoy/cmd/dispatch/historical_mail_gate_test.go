package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type historicalMailRun struct {
	code        int
	out, stderr string
}

func (rig historicalMailTestRig) run(t *testing.T, args ...string) historicalMailRun {
	t.Helper()
	env := bootEnvironment(map[string]string{
		"DATABASE_URL": rig.database.Pool.Config().ConnString(),
		"NATS_URLS":    rig.url,
	})
	var out, stderr bytes.Buffer
	code := runSubcommand(t.Context(), args, env, &out, &stderr)
	return historicalMailRun{code: code, out: out.String(), stderr: stderr.String()}
}

func historicalMailDeliverArgs(in store.HistoricalDispatchMailDelivery) []string {
	args := []string{"deliver-historical-mail", "--stream-id", in.StreamID,
		"--sequence", strconv.FormatUint(in.Sequence, 10), "--operator", in.Operator,
		"--authorization-kind", in.AuthorizationKind, "--authorization-ref", in.AuthorizationRef}
	if in.DestinationSessionID != "" {
		args = append(args, "--destination-session", in.DestinationSessionID)
	}
	return args
}

func (rig historicalMailTestRig) bindPermit(t *testing.T, in store.HistoricalDispatchMailDelivery, permit bus.DeliveryPermit) {
	t.Helper()
	ctx := t.Context()
	stream, err := rig.client.HistoricalMailStreamFromLeader(ctx)
	require.NoError(t, err)
	tag, err := rig.database.Pool.Exec(ctx, `
		update historical_dispatch_mail set authorization_kind = $1, authorization_ref = $2,
			authorized_by = $3, authorized_at = now(), destination_subject = subject,
			delivery_stream_id = $4, delivery_stream_epoch = $5, permit_id = $6, permit_sequence = $7
		where stream_id = $8 and stream_sequence = $9`,
		in.AuthorizationKind, in.AuthorizationRef, in.Operator, stream.ID, stream.Epoch, permit.ID, permit.Sequence,
		in.StreamID, in.Sequence)
	require.NoError(t, err)
	require.EqualValues(t, 1, tag.RowsAffected())
}

func (rig historicalMailTestRig) mailboxCopies(t *testing.T) uint64 {
	t.Helper()
	info, err := rig.stream.Info(t.Context(), jetstream.WithSubjectFilter(rig.stored.Subject))
	require.NoError(t, err)
	return info.State.Subjects[rig.stored.Subject]
}

func (rig historicalMailTestRig) gateRow() (row, authorized string) {
	in := rig.delivery()
	return fmt.Sprintf("%s/%d", rig.request.StreamID, rig.request.Sequence),
		fmt.Sprintf(" authorization %s|%s destination %s", in.AuthorizationKind, in.AuthorizationRef, rig.stored.Subject)
}

func requireGate(t *testing.T, run historicalMailRun, code int, prefix string) {
	t.Helper()
	require.Equal(t, code, run.code, "stdout %q, stderr %q", run.out, run.stderr)
	require.True(t, strings.HasPrefix(run.out, prefix), "stdout %q does not begin with %q", run.out, prefix)
}

// TestTheHistoricalMailGateCountsHeldAndBoundRows holds that historical-mail-gate counts only the
// open custody rows. An inventory-only row is not open and exits 0. A held row is one L3 line and
// exits 1. Once it is bound to a permit that is still pending, it is also one L4 held line with the
// permit, the authorization and the destination to repeat, both while the stream holds its original
// and after it is deleted: the stream copy of a held original proves no take. After the delivery both
// counts are 0, no L4 line is left, and the gate exits 0.
func TestTheHistoricalMailGateCountsHeldAndBoundRows(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := setupHistoricalMailTest(t, false)
	in := rig.delivery()
	row, authorized := rig.gateRow()
	_, err := rig.gate.RecordHistoricalDispatchMail(ctx, rig.client, rig.request)
	require.NoError(t, err)
	requireGate(t, rig.run(t, "historical-mail-gate"), 0, "held_open 0\nbound_open 0\nL5 recreated UNKNOWN: ")

	rig.quarantine(t, nil)
	requireGate(t, rig.run(t, "historical-mail-gate"), 1,
		"held_open 1\nbound_open 0\nL3 "+row+" "+rig.stored.Subject+" custody bytes kept\nL5 recreated UNKNOWN: ")

	permit, err := rig.client.PrepareDeliveryPermit(ctx, "historical-mail-gate-bound")
	require.NoError(t, err)
	rig.bindPermit(t, in, permit)
	held := "L4 held " + row + " permit " + permit.ID + " nats-msg-id original-transport-id" + authorized + " take unproven\n"
	requireGate(t, rig.run(t, "historical-mail-gate"), 1, "held_open 1\nbound_open 1\n"+
		"L3 "+row+" "+rig.stored.Subject+authorized+" custody bytes kept\n"+held+"L5 recreated UNKNOWN: ")

	require.NoError(t, rig.stream.DeleteMsg(ctx, rig.request.Sequence))
	requireGate(t, rig.run(t, "historical-mail-gate"), 1, "held_open 1\nbound_open 1\n"+
		"L3 "+row+" "+rig.stored.Subject+authorized+" custody bytes kept\n"+held+"L5 recreated UNKNOWN: ")

	result, err := rig.gate.DeliverHistoricalDispatchMail(ctx, rig.client, in)
	require.NoError(t, err)
	require.False(t, result.AlreadyDelivered)
	rig.requireDelivery(t, ctx, result, historicalTestSession)
	delivered := rig.run(t, "historical-mail-gate")
	requireGate(t, delivered, 0, "held_open 0\nbound_open 0\nL5 recreated UNKNOWN: ")
	require.NotContains(t, delivered.out, "L4 ")
	require.NotContains(t, delivered.out, "UNKNOWN "+row)
}

// TestTheHistoricalMailGateWritesTheReceiptOfACommittedBoundRow holds that a bound row whose
// replacement the broker committed, while the receipt write failed, is read as committed and not as
// open. The gate writes the receipt at the replacement's broker sequence, prints one L4 committed
// line, and exits 0. A repeat of deliver-historical-mail then reports the row already delivered at
// that sequence. While the session leaves the original unacknowledged, the row is one L5 direct
// line. After the acknowledgement it is no line. With no floor responder, its floor read is one
// UNKNOWN line and the gate exits 3. --after-stop reads no floor and exits 0.
func TestTheHistoricalMailGateWritesTheReceiptOfACommittedBoundRow(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := setupHistoricalMailTest(t, false)
	in := rig.delivery()
	row, authorized := rig.gateRow()
	rig.quarantine(t, nil)
	_, err := rig.database.Pool.Exec(ctx, `alter table historical_dispatch_mail add constraint refuse_receipt check (delivered_sequence is null) not valid`)
	require.NoError(t, err)
	_, err = rig.gate.DeliverHistoricalDispatchMail(ctx, rig.client, in)
	require.ErrorIs(t, err, store.ErrHistoricalDispatchMailUnknown)
	replacement, err := rig.client.LastStoredMessage(ctx, rig.stored.Subject)
	require.NoError(t, err)
	require.Greater(t, replacement.Sequence, rig.request.Sequence, "the broker must hold the committed replacement")
	_, err = rig.database.Pool.Exec(ctx, `alter table historical_dispatch_mail drop constraint refuse_receipt`)
	require.NoError(t, err)

	requireGate(t, rig.run(t, "historical-mail-gate"), 0, "held_open 0\nbound_open 0\n"+
		fmt.Sprintf("L4 committed %s at broker sequence %d receipt written%s\n", row, replacement.Sequence, authorized)+
		"L5 direct "+row+" session "+historicalTestSession+" nats-msg-id original-transport-id\nL5 recreated UNKNOWN: ")
	var delivered uint64
	require.NoError(t, rig.database.Pool.QueryRow(ctx, `select delivered_sequence from historical_dispatch_mail where stream_id = $1 and stream_sequence = $2`,
		rig.request.StreamID, rig.request.Sequence).Scan(&delivered))
	require.Equal(t, replacement.Sequence, delivered)

	repeat := rig.run(t, historicalMailDeliverArgs(in)...)
	require.Equal(t, 0, repeat.code, repeat.stderr)
	require.Contains(t, repeat.out, fmt.Sprintf("already delivered at broker sequence %d", replacement.Sequence))

	original, err := rig.consumer.Next(jetstream.FetchMaxWait(time.Second))
	require.NoError(t, err)
	metadata, err := original.Metadata()
	require.NoError(t, err)
	require.Equal(t, rig.request.Sequence, metadata.Sequence.Stream)
	require.NoError(t, original.DoubleAck(ctx))
	acknowledged := rig.run(t, "historical-mail-gate")
	requireGate(t, acknowledged, 0, "held_open 0\nbound_open 0\nL5 recreated UNKNOWN: ")
	require.NotContains(t, acknowledged.out, "L5 direct")
	require.NotContains(t, acknowledged.out, "UNKNOWN "+row)

	rig.stopFloor(t)
	unanswered := rig.run(t, "historical-mail-gate")
	requireGate(t, unanswered, 3, "held_open 0\nbound_open 0\n")
	require.Contains(t, unanswered.out, "UNKNOWN "+row+": read the floor of session "+historicalTestSession+": ")
	require.Contains(t, unanswered.out, bus.ErrHistoricalMailFloorUnanswered.Error())

	stopped := rig.run(t, "historical-mail-gate", "--after-stop")
	require.Equal(t, 0, stopped.code, stopped.stderr)
	require.Equal(t, "held_open 0\nbound_open 0\n", stopped.out)
}

// TestTheHistoricalMailGateListsAKeptOriginalItsCursorHasNotFinished holds that a delivered kept
// role copy whose kept cursor has not finished the original is one L5 kept line naming its role,
// and that the gate exits 0 for it. Once the cursor finishes the original, the row is no line and
// no UNKNOWN line.
func TestTheHistoricalMailGateListsAKeptOriginalItsCursorHasNotFinished(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := setupHistoricalMailTest(t, false)
	req := historicalKeptOriginal(t, rig)
	_, err := rig.gate.RecordHistoricalDispatchMail(ctx, rig.client, req)
	require.NoError(t, err)
	in := rig.delivery()
	in.Sequence = req.Sequence
	_, err = rig.gate.DeliverHistoricalDispatchMail(ctx, rig.client, in)
	require.NoError(t, err)
	row := fmt.Sprintf("%s/%d", req.StreamID, req.Sequence)

	pending := rig.run(t, "historical-mail-gate")
	requireGate(t, pending, 0, "held_open 0\nbound_open 0\nL5 kept "+row+" role "+historicalKeptRole+" nats-msg-id ")
	require.NotContains(t, pending.out, "UNKNOWN "+row)

	state, err := json.Marshal(bus.KeptRoleCursor{Kept: req.Sequence})
	require.NoError(t, err)
	_, err = rig.client.PublishCursorAt(ctx, bus.KeptRoleOrdinaryCursorSubject(historicalKeptRole), state, 0)
	require.NoError(t, err)
	finished := rig.run(t, "historical-mail-gate")
	requireGate(t, finished, 0, "held_open 0\nbound_open 0\nL5 recreated UNKNOWN: ")
	require.NotContains(t, finished.out, "L5 kept")
	require.NotContains(t, finished.out, "UNKNOWN "+row)
}

// TestTheHistoricalMailGateListsASessionConsumerMadeAfterTheLastStop holds that without
// --recreated-since the gate prints the fixed L5 recreated UNKNOWN line. With a time before the
// session consumer was created, it lists the held row as one L5 recreated line with the consumer's
// name, creation time in nanoseconds and start, and prints no fixed line. With a time after the
// creation, it lists nothing. Once the consumer no longer selects the row's subject, it lists nothing.
func TestTheHistoricalMailGateListsASessionConsumerMadeAfterTheLastStop(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := setupHistoricalMailTest(t, false)
	row, _ := rig.gateRow()
	rig.quarantine(t, nil)
	info, err := rig.consumer.Info(ctx)
	require.NoError(t, err)
	const unread = "L5 recreated UNKNOWN: a consumer a released listener makes again cannot be read before the last stop\n"

	plain := rig.run(t, "historical-mail-gate")
	require.Equal(t, 1, plain.code, plain.stderr)
	require.Contains(t, plain.out, unread)

	before := rig.run(t, "historical-mail-gate", "--recreated-since", info.Created.Add(-time.Second).Format(time.RFC3339Nano))
	require.Equal(t, 1, before.code, "stdout %q, stderr %q", before.out, before.stderr)
	require.Contains(t, before.out, fmt.Sprintf("L5 recreated %s session %s consumer %s created %s start 0\n",
		row, historicalTestSession, info.Name, info.Created.UTC().Format(time.RFC3339Nano)))
	require.NotContains(t, before.out, unread)
	require.NotContains(t, before.out, "UNKNOWN "+row)

	after := rig.run(t, "historical-mail-gate", "--recreated-since", info.Created.Add(time.Second).Format(time.RFC3339Nano))
	require.Equal(t, 1, after.code, "stdout %q, stderr %q", after.out, after.stderr)
	require.NotContains(t, after.out, "L5 recreated "+row)
	require.NotContains(t, after.out, unread)
	require.NotContains(t, after.out, "UNKNOWN "+row)

	moved := info.Config
	moved.FilterSubject, moved.FilterSubjects = "notifications.agent.ses_historical_elsewhere", nil
	_, err = rig.stream.UpdateConsumer(ctx, moved)
	require.NoError(t, err)
	elsewhere := rig.run(t, "historical-mail-gate", "--recreated-since", info.Created.Add(-time.Second).Format(time.RFC3339Nano))
	require.Equal(t, 1, elsewhere.code, "stdout %q, stderr %q", elsewhere.out, elsewhere.stderr)
	require.NotContains(t, elsewhere.out, "L5 recreated "+row)
	require.NotContains(t, elsewhere.out, "UNKNOWN "+row)
}

// TestTheHistoricalMailGateAfterTheStopListsAHeldRowAsLate holds that --after-stop exits 0 with the
// counts alone for an inventory-only row once no floor responder serves. While a listener of this
// release answers the floor probe, it reads nothing, prints one REFUSED line and exits 2. After the
// last floor responder stopped, it lists a held row as one L3 late line, prints no L5 line, and exits 0.
func TestTheHistoricalMailGateAfterTheStopListsAHeldRowAsLate(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := setupHistoricalMailTest(t, false)
	row, _ := rig.gateRow()
	_, err := rig.gate.RecordHistoricalDispatchMail(ctx, rig.client, rig.request)
	require.NoError(t, err)
	requireGate(t, rig.run(t, "historical-mail-gate"), 0, "held_open 0\nbound_open 0\n")
	rig.stopFloor(t)
	inventory := rig.run(t, "historical-mail-gate", "--after-stop")
	require.Equal(t, 0, inventory.code, inventory.stderr)
	require.Equal(t, "held_open 0\nbound_open 0\n", inventory.out)

	stopAgain := serveHistoricalMailFloor(t, rig.url)
	serving := rig.run(t, "historical-mail-gate", "--after-stop")
	require.Equal(t, 2, serving.code, "stdout %q, stderr %q", serving.out, serving.stderr)
	require.Equal(t, "REFUSED: the historical mail gate read nothing after the stop: "+store.ErrHistoricalMailListenerServes.Error()+"\n", serving.out)

	rig.quarantine(t, nil)
	stopAgain(t)
	late := rig.run(t, "historical-mail-gate", "--after-stop")
	require.Equal(t, 0, late.code, "stdout %q, stderr %q", late.out, late.stderr)
	require.Equal(t, "held_open 1\nbound_open 0\nL3 late "+row+" "+rig.stored.Subject+" custody bytes kept\n", late.out)
}

// TestTheHistoricalMailGateAfterTheStopWaitsForAQuarantineMarkInFlight holds that --after-stop reads
// no row while a quarantine mark holds store.HistoricalMailMarkFence, as a mark that proved a listener
// served and then paused before its commit does, even after the last floor responder stopped. It
// stays blocked past the probe's bound, and once the mark commits it lists the row as L3 late.
func TestTheHistoricalMailGateAfterTheStopWaitsForAQuarantineMarkInFlight(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := setupHistoricalMailTest(t, false)
	row, _ := rig.gateRow()
	_, err := rig.gate.RecordHistoricalDispatchMail(ctx, rig.client, rig.request)
	require.NoError(t, err)
	rig.stopFloor(t)
	mark, err := rig.database.Pool.Begin(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = mark.Rollback(context.Background()) })
	_, err = mark.Exec(ctx, `select pg_advisory_xact_lock_shared($1)`, store.HistoricalMailMarkFence)
	require.NoError(t, err)
	_, err = mark.Exec(ctx, `update historical_dispatch_mail set quarantined_at = now() where stream_id = $1 and stream_sequence = $2`,
		rig.request.StreamID, rig.request.Sequence)
	require.NoError(t, err)

	done := make(chan historicalMailRun, 1)
	go func() { done <- rig.run(t, "historical-mail-gate", "--after-stop") }()
	select {
	case early := <-done:
		t.Fatalf("the gate read after the stop while a quarantine mark was in flight: exit %d, stdout %q, stderr %q", early.code, early.out, early.stderr)
	case <-time.After(2*bus.PublishBound + 2*time.Second):
	}
	require.NoError(t, mark.Commit(ctx))
	late := <-done
	require.Equal(t, 0, late.code, "stdout %q, stderr %q", late.out, late.stderr)
	require.Equal(t, "held_open 1\nbound_open 0\nL3 late "+row+" "+rig.stored.Subject+" custody bytes kept\n", late.out)
}

// TestTheHistoricalMailGateAfterTheStopTakesOnlyNoRespondersAsProof holds that --after-stop reads
// nothing and exits 3 with one UNKNOWN line while a subscriber to the floor probe never answers, as a
// listener of this release whose answer a connection fault lost does: a probe that timed out proves
// no absence. Once that subscriber is gone, NATS answers no responders and the gate exits 0.
func TestTheHistoricalMailGateAfterTheStopTakesOnlyNoRespondersAsProof(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := setupHistoricalMailTest(t, false)
	_, err := rig.gate.RecordHistoricalDispatchMail(ctx, rig.client, rig.request)
	require.NoError(t, err)
	rig.stopFloor(t)
	unsubscribe := silentHistoricalMailFloor(t, rig.url)
	silent := rig.run(t, "historical-mail-gate", "--after-stop")
	require.Equal(t, 3, silent.code, "stdout %q, stderr %q", silent.out, silent.stderr)
	require.True(t, strings.HasPrefix(silent.out, "UNKNOWN: the historical mail gate could not read custody: probe the listeners' floor queue: only no responders proves"), silent.out)
	require.NotContains(t, silent.out, "held_open")
	unsubscribe(t)
	requireGate(t, rig.run(t, "historical-mail-gate", "--after-stop"), 0, "held_open 0\nbound_open 0\n")
}

// TestTheHistoricalMailGateAfterTheStopHoldsTheFenceThroughItsRead holds that --after-stop keeps
// store.HistoricalMailMarkFence through its read of the rows: while that read waits on a lock of the
// custody table, a quarantine mark cannot take the fence shared. Once the read ends, the gate exits 0.
func TestTheHistoricalMailGateAfterTheStopHoldsTheFenceThroughItsRead(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := setupHistoricalMailTest(t, false)
	_, err := rig.gate.RecordHistoricalDispatchMail(ctx, rig.client, rig.request)
	require.NoError(t, err)
	rig.stopFloor(t)
	block, err := rig.database.Pool.Begin(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = block.Rollback(context.Background()) })
	_, err = block.Exec(ctx, `lock table historical_dispatch_mail in access exclusive mode`)
	require.NoError(t, err)

	done := make(chan historicalMailRun, 1)
	go func() { done <- rig.run(t, "historical-mail-gate", "--after-stop") }()
	require.Eventually(t, func() bool {
		var waiting bool
		err := rig.database.Pool.QueryRow(ctx, `
			select exists (select 1 from pg_locks l join pg_class c on c.oid = l.relation
				where l.database = (select oid from pg_database where datname = current_database())
					and c.relname = 'historical_dispatch_mail' and not l.granted)`).Scan(&waiting)
		return err == nil && waiting
	}, 30*time.Second, 50*time.Millisecond, "the gate's read never waited on the custody table")
	mark, err := rig.database.Pool.Begin(ctx)
	require.NoError(t, err)
	var shared bool
	require.NoError(t, mark.QueryRow(ctx, `select pg_try_advisory_xact_lock_shared($1)`, store.HistoricalMailMarkFence).Scan(&shared))
	require.NoError(t, mark.Rollback(ctx))
	require.False(t, shared, "a quarantine mark took the fence while the gate read the rows after the stop")

	require.NoError(t, block.Rollback(ctx))
	late := <-done
	require.Equal(t, 0, late.code, "stdout %q, stderr %q", late.out, late.stderr)
	require.Equal(t, "held_open 0\nbound_open 0\n", late.out)
}

// TestAPassedBoundOriginalStaysOpenUntilADispositionCancelsItsPermit holds that a bound row that no
// listener of this release held, with its permit pending, is L4 present while its session consumer
// has not acknowledged the original, and one L4 passed line with its permit, the ACK floor and "take
// unproven" once the ACK floor passes it: an ACK can follow a drop, so it stays in bound_open and the
// gate exits 1. historical-mail-dispose with another permit exits 2 and changes nothing. With the
// row's permit it cancels that permit and exits 0, and a second run says the same. The gate then
// lists the row as L4 disposed in no count and exits 0; once the original is gone, a rerun of
// deliver-historical-mail exits 2 REFUSED and publishes nothing, and --after-stop lists it the same.
func TestAPassedBoundOriginalStaysOpenUntilADispositionCancelsItsPermit(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := setupHistoricalMailTest(t, false)
	in := rig.delivery()
	row, authorized := rig.gateRow()
	_, err := rig.gate.RecordHistoricalDispatchMail(ctx, rig.client, rig.request)
	require.NoError(t, err)
	permit, err := rig.client.PrepareDeliveryPermit(ctx, "historical-mail-gate-passed")
	require.NoError(t, err)
	rig.bindPermit(t, in, permit)
	present := "L4 present " + row + " nats-msg-id original-transport-id" + authorized + "\n"
	requireGate(t, rig.run(t, "historical-mail-gate"), 1, "held_open 0\nbound_open 1\n"+present)

	original, err := rig.consumer.Next(jetstream.FetchMaxWait(time.Second))
	require.NoError(t, err)
	metadata, err := original.Metadata()
	require.NoError(t, err)
	require.Equal(t, rig.request.Sequence, metadata.Sequence.Stream)
	require.NoError(t, original.DoubleAck(ctx))
	info, err := rig.consumer.Info(ctx)
	require.NoError(t, err)
	passed := rig.run(t, "historical-mail-gate")
	requireGate(t, passed, 1, "held_open 0\nbound_open 1\nL4 passed "+row+" permit "+permit.ID+
		" nats-msg-id original-transport-id"+authorized+" take unproven: the ACK floor ")
	require.Contains(t, passed.out, " of session "+historicalTestSession+" consumer "+info.Name+" passed it; an ACK can follow a drop\n")
	require.NotContains(t, passed.out, "L4 present")

	sequence := strconv.FormatUint(rig.request.Sequence, 10)
	other := rig.run(t, "historical-mail-dispose", "--stream-id", rig.request.StreamID, "--sequence", sequence, "--permit", "historical-mail-not-bound")
	require.Equal(t, 2, other.code, "stdout %q, stderr %q", other.out, other.stderr)
	require.True(t, strings.HasPrefix(other.out, "REFUSED "+row+": "), other.out)
	requireGate(t, rig.run(t, "historical-mail-gate"), 1, "held_open 0\nbound_open 1\nL4 passed ")

	dispose := []string{"historical-mail-dispose", "--stream-id", rig.request.StreamID, "--sequence", sequence, "--permit", permit.ID}
	disposed := rig.run(t, dispose...)
	require.Equal(t, 0, disposed.code, "stdout %q, stderr %q", disposed.out, disposed.stderr)
	canceled, err := rig.client.LastStoredMessage(ctx, bus.ControllerDeliveryPermits+permit.ID)
	require.NoError(t, err)
	require.Equal(t, string(bus.DeliveryPermitCanceled), string(canceled.Data))
	line := fmt.Sprintf("DISPOSED %s permit %s canceled at broker sequence %d\n", row, permit.ID, canceled.Sequence)
	require.Equal(t, line, disposed.out)
	again := rig.run(t, dispose...)
	require.Equal(t, 0, again.code, "stdout %q, stderr %q", again.out, again.stderr)
	require.Equal(t, line, again.out)
	closed := fmt.Sprintf("held_open 0\nbound_open 0\nL4 disposed %s permit %s canceled at broker sequence %d: never deliver again\n", row, permit.ID, canceled.Sequence)
	requireGate(t, rig.run(t, "historical-mail-gate"), 0, closed)

	require.NoError(t, rig.stream.DeleteMsg(ctx, rig.request.Sequence))
	copies := rig.mailboxCopies(t)
	rerun := rig.run(t, historicalMailDeliverArgs(in)...)
	require.Equal(t, 2, rerun.code, "stdout %q, stderr %q", rerun.out, rerun.stderr)
	require.True(t, strings.HasPrefix(rerun.out, "REFUSED: "+store.ErrHistoricalDispatchMailDisposed.Error()), rerun.out)
	require.Equal(t, copies, rig.mailboxCopies(t), "a rerun of a disposed row must publish nothing")

	rig.stopFloor(t)
	stopped := rig.run(t, "historical-mail-gate", "--after-stop")
	require.Equal(t, 0, stopped.code, "stdout %q, stderr %q", stopped.out, stopped.stderr)
	require.Equal(t, closed, stopped.out)
}

// TestTheHistoricalMailGateNeverCountsAnUnreadBoundRowAsZero holds that a bound row whose broker
// permit cannot be read is one UNKNOWN line in no count and with no L4 line, so the gate exits 3.
// The same row bound to a permit that the broker holds pending is counted in bound_open as L4
// present, and the gate exits 1.
func TestTheHistoricalMailGateNeverCountsAnUnreadBoundRowAsZero(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := setupHistoricalMailTest(t, false)
	in := rig.delivery()
	row, authorized := rig.gateRow()
	_, err := rig.gate.RecordHistoricalDispatchMail(ctx, rig.client, rig.request)
	require.NoError(t, err)
	rig.bindPermit(t, in, bus.DeliveryPermit{ID: "historical-mail-never-prepared", Sequence: rig.request.Sequence})
	unread := rig.run(t, "historical-mail-gate")
	requireGate(t, unread, 3, "held_open 0\nbound_open 0\n")
	require.Contains(t, unread.out, "UNKNOWN "+row+": read the bound permit: ")
	require.NotContains(t, unread.out, "L4 ")

	permit, err := rig.client.PrepareDeliveryPermit(ctx, "historical-mail-gate-read")
	require.NoError(t, err)
	rig.bindPermit(t, in, permit)
	requireGate(t, rig.run(t, "historical-mail-gate"), 1, "held_open 0\nbound_open 1\n"+
		"L4 present "+row+" nats-msg-id original-transport-id"+authorized+"\n")
}
