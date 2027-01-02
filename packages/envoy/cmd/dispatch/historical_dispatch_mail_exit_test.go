package main

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// TestDeliverHistoricalMailExitCodes holds that deliver-historical-mail gives each outcome its own
// exit code: 64 for invalid arguments, 4 for a copy absent from custody, 2 for a denied destination,
// 1 when the copy cannot be read, and 0 for a delivery and for its repeat. Exit 3 is held by
// TestDeliverHistoricalMailExitsThreeAtOnceWithNoFloorResponder.
func TestDeliverHistoricalMailExitCodes(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := setupHistoricalMailTest(t, false)
	in := rig.delivery()
	args := historicalMailDeliverArgs(in)

	invalid := rig.run(t, "deliver-historical-mail", "--stream-id", in.StreamID, "--sequence", strconv.FormatUint(in.Sequence, 10),
		"--authorization-kind", in.AuthorizationKind, "--authorization-ref", in.AuthorizationRef)
	require.Equal(t, 64, invalid.code, "stdout %q, stderr %q", invalid.out, invalid.stderr)
	require.Contains(t, invalid.stderr, "usage: envoy-dispatch deliver-historical-mail")

	absent := rig.run(t, args...)
	require.Equal(t, 4, absent.code, "stdout %q, stderr %q", absent.out, absent.stderr)
	require.Contains(t, absent.stderr, store.ErrHistoricalDispatchMailAbsent.Error())

	rig.quarantine(t, nil)
	redirected := in
	redirected.DestinationSessionID = historicalTestSuccessor
	denied := rig.run(t, historicalMailDeliverArgs(redirected)...)
	require.Equal(t, 2, denied.code, "stdout %q, stderr %q", denied.out, denied.stderr)
	require.Contains(t, denied.stderr, store.ErrHistoricalDispatchMailDenied.Error())

	_, err := rig.database.Pool.Exec(ctx, `alter table historical_dispatch_mail rename column destination_subject to destination_subject_hidden`)
	require.NoError(t, err)
	unread := rig.run(t, args...)
	require.Equal(t, 1, unread.code, "stdout %q, stderr %q", unread.out, unread.stderr)
	require.Contains(t, unread.stderr, "deliver-historical-mail could not read the copy or bind the authorization")
	_, err = rig.database.Pool.Exec(ctx, `alter table historical_dispatch_mail rename column destination_subject_hidden to destination_subject`)
	require.NoError(t, err)

	delivered := rig.run(t, args...)
	require.Equal(t, 0, delivered.code, "stdout %q, stderr %q", delivered.out, delivered.stderr)
	require.Contains(t, delivered.out, "delivered at broker sequence")
	require.NotContains(t, delivered.out, "already")
	repeated := rig.run(t, args...)
	require.Equal(t, 0, repeated.code, "stdout %q, stderr %q", repeated.out, repeated.stderr)
	require.Contains(t, repeated.out, "already delivered at broker sequence")
	require.EqualValues(t, 2, rig.mailboxCopies(t), "the mailbox must hold the original and one replacement")
}

// TestAHistoricalMailBindThatCannotCommitPublishesNothing holds that deliver-historical-mail
// publishes no replacement until the bind of its permit commits. A bind that waits on a locked
// custody row ends with nothing published and no permit bound. A bind whose write the database
// refuses ends UNKNOWN with no replacement in the mailbox. After the lock or the refusal ends, one
// delivery publishes one replacement, and its repeat publishes none.
func TestAHistoricalMailBindThatCannotCommitPublishesNothing(t *testing.T) {
	t.Parallel()
	t.Run("locked custody row", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		rig := setupHistoricalMailTest(t, false)
		rig.quarantine(t, nil)
		before, err := rig.stream.Info(ctx)
		require.NoError(t, err)
		lock, err := rig.database.Pool.Begin(ctx)
		require.NoError(t, err)
		t.Cleanup(func() { _ = lock.Rollback(context.Background()) })
		_, err = lock.Exec(ctx, `select 1 from historical_dispatch_mail where stream_id = $1 and stream_sequence = $2 for update`,
			rig.request.StreamID, rig.request.Sequence)
		require.NoError(t, err)
		waiting, cancel := context.WithTimeout(ctx, 3*time.Second)
		_, err = rig.gate.DeliverHistoricalDispatchMail(waiting, rig.client, rig.delivery())
		cancel()
		require.Error(t, err)
		after, err := rig.stream.Info(ctx)
		require.NoError(t, err)
		require.Equal(t, before.State.LastSeq, after.State.LastSeq, "a bind that waits on the row must publish nothing")
		var bound bool
		require.NoError(t, rig.database.Pool.QueryRow(ctx, `select permit_id is not null from historical_dispatch_mail`).Scan(&bound))
		require.False(t, bound)
		require.NoError(t, lock.Rollback(ctx))

		result, err := rig.gate.DeliverHistoricalDispatchMail(ctx, rig.client, rig.delivery())
		require.NoError(t, err)
		rig.requireDelivery(t, ctx, result, historicalTestSession)
		require.EqualValues(t, 2, rig.mailboxCopies(t))
	})
	t.Run("refused bind write", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		rig := setupHistoricalMailTest(t, false)
		rig.quarantine(t, nil)
		_, err := rig.database.Pool.Exec(ctx, `alter table historical_dispatch_mail add constraint refuse_bind check (permit_id is null) not valid`)
		require.NoError(t, err)
		_, err = rig.gate.DeliverHistoricalDispatchMail(ctx, rig.client, rig.delivery())
		require.ErrorIs(t, err, store.ErrHistoricalDispatchMailUnknown)
		require.EqualValues(t, 1, rig.mailboxCopies(t), "a bind that did not commit must publish no replacement")
		var bound bool
		require.NoError(t, rig.database.Pool.QueryRow(ctx, `select permit_id is not null from historical_dispatch_mail`).Scan(&bound))
		require.False(t, bound)
		_, err = rig.database.Pool.Exec(ctx, `alter table historical_dispatch_mail drop constraint refuse_bind`)
		require.NoError(t, err)

		result, err := rig.gate.DeliverHistoricalDispatchMail(ctx, rig.client, rig.delivery())
		require.NoError(t, err)
		rig.requireDelivery(t, ctx, result, historicalTestSession)
		require.EqualValues(t, 2, rig.mailboxCopies(t))
		repeat, err := rig.gate.DeliverHistoricalDispatchMail(ctx, rig.client, rig.delivery())
		require.NoError(t, err)
		require.True(t, repeat.AlreadyDelivered)
		require.Equal(t, result.Sequence, repeat.Sequence)
		require.EqualValues(t, 2, rig.mailboxCopies(t))
	})
}

// TestADroppedHistoricalMailReceiptIsWrittenOnceOnRepeat holds that when the broker commits the
// replacement and the receipt write fails, deliver-historical-mail ends UNKNOWN with one replacement
// in the mailbox. Its repeat writes the receipt at that replacement's broker sequence and publishes
// nothing, and the repeat after that reports the row already delivered at the same sequence.
func TestADroppedHistoricalMailReceiptIsWrittenOnceOnRepeat(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := setupHistoricalMailTest(t, false)
	rig.quarantine(t, nil)
	_, err := rig.database.Pool.Exec(ctx, `alter table historical_dispatch_mail add constraint refuse_receipt check (delivered_sequence is null) not valid`)
	require.NoError(t, err)
	_, err = rig.gate.DeliverHistoricalDispatchMail(ctx, rig.client, rig.delivery())
	require.ErrorIs(t, err, store.ErrHistoricalDispatchMailUnknown)
	require.EqualValues(t, 2, rig.mailboxCopies(t), "the broker must hold the one committed replacement")
	first, err := rig.client.LastStoredMessage(ctx, rig.stored.Subject)
	require.NoError(t, err)
	_, err = rig.database.Pool.Exec(ctx, `alter table historical_dispatch_mail drop constraint refuse_receipt`)
	require.NoError(t, err)
	before, err := rig.stream.Info(ctx)
	require.NoError(t, err)

	result, err := rig.gate.DeliverHistoricalDispatchMail(ctx, rig.client, rig.delivery())
	require.NoError(t, err)
	require.False(t, result.AlreadyDelivered, "the repeat writes the receipt the first run dropped")
	require.Equal(t, first.Sequence, result.Sequence)
	rig.requireDelivery(t, ctx, result, historicalTestSession)
	after, err := rig.stream.Info(ctx)
	require.NoError(t, err)
	require.Equal(t, before.State.LastSeq, after.State.LastSeq, "the repeat must publish nothing")
	require.EqualValues(t, 2, rig.mailboxCopies(t))

	again, err := rig.gate.DeliverHistoricalDispatchMail(ctx, rig.client, rig.delivery())
	require.NoError(t, err)
	require.True(t, again.AlreadyDelivered)
	require.Equal(t, first.Sequence, again.Sequence)
}
