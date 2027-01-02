package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
)

func runHistoricalMailRunner(t *testing.T, rig historicalMailTestRig) (string, int) {
	t.Helper()
	authorization := rig.delivery()
	env := bootEnvironment(map[string]string{
		"DATABASE_URL": rig.database.Pool.Config().ConnString(),
		"NATS_URLS":    rig.url,
	})
	args := []string{"deliver-historical-mail", "--stream-id", authorization.StreamID,
		"--sequence", strconv.FormatUint(authorization.Sequence, 10), "--operator", authorization.Operator,
		"--authorization-kind", authorization.AuthorizationKind, "--authorization-ref", authorization.AuthorizationRef}
	var out, stderr bytes.Buffer
	code := runSubcommand(t.Context(), args, env, &out, &stderr)
	return out.String() + stderr.String(), code
}

func dropHistoricalMailThrough(t *testing.T, consumer jetstream.Consumer, sequence uint64) {
	t.Helper()
	for range 20 {
		batch, err := consumer.Fetch(10, jetstream.FetchMaxWait(time.Second))
		require.NoError(t, err)
		for msg := range batch.Messages() {
			meta, err := msg.Metadata()
			require.NoError(t, err)
			require.NoError(t, msg.DoubleAck(t.Context()))
			if meta.Sequence.Stream >= sequence {
				return
			}
		}
		require.NoError(t, batch.Error())
	}
	t.Fatalf("the session's consumer never delivered the released copy at %d", sequence)
}

func TestTheReplayRunnerReportsNoDeliveryOfACopyItsListenerDropped(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := setupHistoricalMailTest(t, false)
	rig.quarantine(t, nil)
	result, err := rig.gate.DeliverHistoricalDispatchMail(ctx, rig.client, rig.delivery())
	require.NoError(t, err)
	dropHistoricalMailThrough(t, rig.consumer, result.Sequence)
	info, err := rig.consumer.Info(ctx)
	require.NoError(t, err)
	require.GreaterOrEqual(t, info.AckFloor.Stream, result.Sequence,
		"control: the listener's acknowledgement of the dropped copy moves the session's consumer past it")

	printed, code := runHistoricalMailRunner(t, rig)
	require.NotContains(t, printed, "delivered", "the runner reported a copy the listener dropped as delivered")
	require.Equal(t, 4, code, printed)
	require.Equal(t, fmt.Sprintf("published copy %s/%d at broker sequence %d; session %s has not taken it\n",
		rig.request.StreamID, rig.request.Sequence, result.Sequence, historicalTestSession), printed)
}

func TestTheReplayRunnerNamesTheCopyAndTheSessionThatTookIt(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := setupHistoricalMailTest(t, false)
	rig.quarantine(t, nil)
	result, err := rig.gate.DeliverHistoricalDispatchMail(ctx, rig.client, rig.delivery())
	require.NoError(t, err)
	stored, err := rig.client.StoredCopyAt(ctx, result.Sequence)
	require.NoError(t, err)
	header, err := nats.DecodeHeadersMsg(stored.HeaderBlock)
	require.NoError(t, err)
	take := func(session string) bool {
		t.Helper()
		data, err := json.Marshal(bus.ControllerArchitectReturnRequest{
			SessionID: session, StreamID: rig.request.StreamID, Sequence: result.Sequence, MessageID: strings.TrimPrefix(header.Get("Nats-Expected-Last-Subject-Sequence-Subject"), bus.ControllerDeliveryPermits),
		})
		require.NoError(t, err)
		answer := handleControllerDelivery(ctx, rig.client, rig.gate, "historical-mail-taken", data)
		require.Empty(t, answer.Error)
		var taken bus.ControllerArchitectReturnAnswer
		require.NoError(t, json.Unmarshal(answer.Value, &taken))
		return taken.Recorded
	}
	require.False(t, take(historicalTestSuccessor), "a session the copy was not released to recorded a take of it")
	require.True(t, take(historicalTestSession), "the recipient's listener could not record its take")

	printed, code := runHistoricalMailRunner(t, rig)
	require.Equal(t, 0, code, printed)
	require.Equal(t, fmt.Sprintf("already delivered copy %s/%d at broker sequence %d to session %s\n",
		rig.request.StreamID, rig.request.Sequence, result.Sequence, historicalTestSession), printed)
}

func runKeptHistoricalMailRunner(t *testing.T, rig historicalMailTestRig, sequence uint64) (string, int) {
	t.Helper()
	authorization := rig.delivery()
	env := bootEnvironment(map[string]string{
		"DATABASE_URL": rig.database.Pool.Config().ConnString(),
		"NATS_URLS":    rig.url,
	})
	args := []string{"deliver-historical-mail", "--stream-id", authorization.StreamID,
		"--sequence", strconv.FormatUint(sequence, 10), "--operator", authorization.Operator,
		"--authorization-kind", authorization.AuthorizationKind, "--authorization-ref", authorization.AuthorizationRef,
		"--receipt-wait", "0s"}
	var out, stderr bytes.Buffer
	code := runSubcommand(t.Context(), args, env, &out, &stderr)
	return out.String() + stderr.String(), code
}

func TestTheReplayRunnerDeliversAKeptRoleCopyToTheRolesHolderWithTheHoldersTake(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := setupHistoricalMailTest(t, true)
	req := historicalKeptOriginal(t, rig)
	_, err := rig.gate.RecordHistoricalDispatchMail(ctx, rig.client, req)
	require.NoError(t, err)
	claims, err := rig.js.KeyValue(ctx, bus.RoleClaimBucket)
	require.NoError(t, err)
	_, err = claims.Put(ctx, historicalKeptRole, []byte(`{"holder_session_id":"`+historicalTestSession+`"}`))
	require.NoError(t, err)
	sessions, err := rig.js.CreateOrUpdateKeyValue(ctx, jetstream.KeyValueConfig{Bucket: bus.SessionBucket, Storage: jetstream.MemoryStorage})
	require.NoError(t, err)
	entry, err := json.Marshal(map[string]any{"session_id": historicalTestSession, "machine_id": "historical-mail", "projects": []string{},
		"updated_at": time.Now().UnixMilli()})
	require.NoError(t, err)
	_, err = sessions.Put(ctx, historicalTestSession, entry)
	require.NoError(t, err)

	printed, code := runKeptHistoricalMailRunner(t, rig, req.Sequence)
	require.Equal(t, 4, code, printed)
	var delivered uint64
	require.NoError(t, rig.database.Pool.QueryRow(ctx, `select coalesce(delivered_sequence, 0) from public.historical_dispatch_mail
		where stream_id = $1 and stream_sequence = $2`, req.StreamID, req.Sequence).Scan(&delivered))
	require.Equal(t, fmt.Sprintf("published copy %s/%d at broker sequence %d; session %s has not taken it\n",
		req.StreamID, req.Sequence, delivered, historicalTestSession), printed,
		"a kept role copy whose role a live session holds goes to that session with its take receipt")
	stored, err := rig.client.StoredCopyAt(ctx, delivered)
	require.NoError(t, err)
	require.Equal(t, contracts.LegacyAgentSubject(historicalTestSession), stored.Subject)
	header, err := nats.DecodeHeadersMsg(stored.HeaderBlock)
	require.NoError(t, err)
	require.Empty(t, header.Get(bus.KeptSinceHeader), "the holder's copy carries no role keep")
	data, err := json.Marshal(bus.ControllerArchitectReturnRequest{
		SessionID: historicalTestSession, StreamID: req.StreamID, Sequence: delivered, MessageID: strings.TrimPrefix(header.Get("Nats-Expected-Last-Subject-Sequence-Subject"), bus.ControllerDeliveryPermits),
	})
	require.NoError(t, err)
	answer := handleControllerDelivery(ctx, rig.client, rig.gate, "historical-mail-taken", data)
	require.Empty(t, answer.Error)
	var taken bus.ControllerArchitectReturnAnswer
	require.NoError(t, json.Unmarshal(answer.Value, &taken))
	require.True(t, taken.Recorded, "the holder's listener could not record its take")

	printed, code = runKeptHistoricalMailRunner(t, rig, req.Sequence)
	require.Equal(t, 0, code, printed)
	require.Equal(t, fmt.Sprintf("already delivered copy %s/%d at broker sequence %d to session %s\n",
		req.StreamID, req.Sequence, delivered, historicalTestSession), printed)
}
