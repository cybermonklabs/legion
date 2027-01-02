//go:build testhooks

package main

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestNamedAnswerKeepsRefusedExpiryAfterSourceRetention(t *testing.T) {
	t.Parallel()
	const holder = "ses_answer_after_retention"
	role := contracts.ControllerRoleToken("tt")
	lane := keptLane{role: role}
	expirySubject := bus.KeptExpiredSubject(role)
	seed, public := testnats.User(t)
	server := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: testnats.Grant{
		Publish:   testnats.GrantRules{Allow: []string{">"}, Deny: []string{expirySubject}},
		Subscribe: testnats.GrantRules{Allow: []string{">"}},
	}})
	ctx := testwait.Context(t)
	admin := testnats.Connect(t, server.AdminURL)
	t.Cleanup(admin.Close)
	js, err := jetstream.New(admin)
	require.NoError(t, err)
	stream, err := js.CreateStream(ctx, jetstream.StreamConfig{
		Name: bus.Stream, Storage: jetstream.MemoryStorage, AllowAtomicPublish: true,
		Subjects: bus.StreamCarriedSubjects(),
		Metadata: map[string]string{bus.StreamIDMetadataKey: "answer-expiry-retention"},
	})
	require.NoError(t, err)
	reader := bustest.Client(t, server.AdminURL, answeredClient(t)...)
	writer := bustest.Client(t, server.URL(), append(answeredClient(t), bus.WithEnvironment(testnats.SeedOnly(seed)))...)
	original := newListenerDeliveryHarnessOver(t, writer, reader.Conn, nil, nil)

	fixture := dispatchKeptCopiesOf(t, 2)
	answer := func(item contracts.Envelope) bus.StoredMessage {
		t.Helper()
		keepAsTheOutbox(t, reader, role, item)
		held := waitForKeptRoleMessage(t, reader, role, item.EventID)
		require.Equal(t, contracts.ControllerDeliveryDeliberate, held.DispatchDeliveryClass())
		stored, err := reader.LastStoredMessage(ctx, lane.subject())
		require.NoError(t, err)
		var read contracts.Envelope
		require.NoError(t, json.Unmarshal(stored.Data, &read))
		require.Equal(t, item.EventID, read.EventID)
		t.Logf("Answer event=%s source=%s sequence=%d key=%s", item.EventID, stored.Subject, stored.Sequence, stored.MsgID)
		return stored
	}
	walk := func(cfg listenerDeliveryHandlerConfig, recipient string, now time.Time) (roleKeepDrainResult, error) {
		t.Helper()
		head, err := readKeptLaneHead(ctx, cfg.client, lane)
		require.NoError(t, err)
		return walkKeptRole(ctx, cfg, lane, recipient, liveRoleActEntry, head, func() time.Time { return now }, reportsInline)
	}
	firstCopy, laterCopy := fixture.Copies[0], fixture.Copies[1]
	first := answer(firstCopy)
	var refused bus.KeptCopyExpiry
	var brokerRefusal error
	publish := original.config.publishExpiryNotice
	original.config.publishExpiryNotice = func(ctx context.Context, notice bus.KeptCopyExpiry) error {
		refused = notice
		brokerRefusal = publish(ctx, notice)
		return brokerRefusal
	}
	firstExpiry := bus.KeptCopyDeadline(first, listenerRoleKeepWindow).Add(time.Millisecond)
	_, rejected := walk(original.config, "", firstExpiry)
	require.ErrorIs(t, brokerRefusal, bus.ErrPublishDenied, "the first listener must reach the broker's exact expiry refusal: %v", rejected)
	require.ErrorIs(t, brokerRefusal, natsgo.ErrPermissionViolation)
	require.Equal(t, first.Sequence, refused.Sequence)
	require.Equal(t, firstCopy.SourceEventID, refused.SourceEventID)
	debt, err := reader.ReadKeptRoleCursorAt(ctx, role, lane.cursorSubject())
	require.NoError(t, err)
	deferred := debt.Cursor.Deferred()
	require.Len(t, deferred, 1)
	require.Equal(t, first.Sequence, deferred[0].Through)
	_, err = reader.LastStoredMessage(ctx, expirySubject)
	require.ErrorIs(t, err, natsgo.ErrMsgNotFound)
	t.Logf("broker refused expiry=%s key=%s original=%d cursor=%d dropped_at=%d error=%v",
		expirySubject, bus.KeptExpiryMsgID(role, first.Sequence), first.Sequence, debt.Sequence, refused.DroppedAt, brokerRefusal)

	later := answer(laterCopy)
	require.Greater(t, later.Sequence, first.Sequence)
	require.True(t, firstExpiry.Before(bus.KeptCopyDeadline(later, listenerRoleKeepWindow)), "the restarted listener must still have a window to send the later Answer")

	proof := bustest.StartStreamInfoReplies(t, server.AdminURL)
	proof.Hooks(nil, func(detailed bool, data []byte) ([]byte, error) {
		if detailed {
			return []byte(`{"type":"io.nats.jetstream.api.v1.stream_info_response","error":{"code":503,"err_code":10008,"description":"JetStream system temporarily unavailable"}}`), nil
		}
		return data, nil
	})
	reads := bustest.StartUnreadableReads(t, proof.URL())
	uncertainReader := bustest.Client(t, reads.URL(), answeredClient(t)...)
	unreadable := newListenerDeliveryHarnessOver(t, uncertainReader, reader.Conn, nil, nil)
	reads.Fail(bustest.SequenceRead, "", -1)
	_, err = walk(unreadable.config, "", firstExpiry)
	require.NoError(t, err)
	require.Positive(t, proof.Detailed(), "the walk must reach the refused final membership read")
	misses := 0
	for _, read := range reads.Reads() {
		if read.Seq == first.Sequence && read.Unread {
			misses++
		}
	}
	require.GreaterOrEqual(t, misses, 2)
	live, err := stream.GetMsg(ctx, first.Sequence)
	require.NoError(t, err)
	require.Equal(t, first.Data, live.Data)
	unresolved, err := reader.ReadKeptRoleCursorAt(ctx, role, lane.cursorSubject())
	require.NoError(t, err)
	uncertainNotices, err := readStored(ctx, reader, expirySubject)
	require.NoError(t, err)
	t.Logf("unavailable absence proof source=%d exact_misses=%d proof_attempts=%d real_source_present=true cursor=%d expiry_count=%d",
		first.Sequence, misses, proof.Detailed(), unresolved.Sequence, len(uncertainNotices))
	require.Equal(t, debt, unresolved, "an unreadable source must keep its exact cursor debt")
	require.Empty(t, uncertainNotices, "an unreadable source must not trigger expiry replay")

	claim, err := original.registry.RoleClaim(ctx, role)
	require.NoError(t, err)
	require.Empty(t, claim.HolderSessionID)
	t.Logf("the role %s was vacant at retention; deliberate Answer event=%s source=%d", role, firstCopy.EventID, first.Sequence)
	info, err := stream.Info(ctx)
	require.NoError(t, err)
	config := info.Config
	var newer int64
	for seq := first.Sequence + 1; seq <= info.State.LastSeq; seq++ {
		_, err := stream.GetMsg(ctx, seq)
		if errors.Is(err, jetstream.ErrMsgNotFound) {
			continue
		}
		require.NoError(t, err)
		newer++
	}
	require.Positive(t, newer)
	limited := config
	limited.MaxMsgs = newer
	_, err = js.UpdateStream(ctx, limited)
	require.NoError(t, err)
	info, err = stream.Info(ctx)
	require.NoError(t, err)
	_, err = stream.GetMsg(ctx, first.Sequence)
	require.ErrorIs(t, err, jetstream.ErrMsgNotFound)
	require.Greater(t, info.State.FirstSeq, first.Sequence)
	kept, err := stream.GetMsg(ctx, later.Sequence)
	require.NoError(t, err)
	require.Equal(t, later.Subject, kept.Subject)
	require.Equal(t, later.Data, kept.Data)
	_, err = js.UpdateStream(ctx, config)
	require.NoError(t, err)
	t.Logf("retention removed sequence=%d floor=%d survivor=%d subject=%s", first.Sequence, info.State.FirstSeq, later.Sequence, kept.Subject)

	writer.Close()
	fresh := bustest.Client(t, server.AdminURL, answeredClient(t)...)
	restarted := newListenerDeliveryHarnessOver(t, fresh, reader.Conn, nil, nil)
	require.NoError(t, restarted.sessions.Put(holder, liveRoleActEntry))
	requireKeptClaim(t, restarted, holder, role)
	result, err := walk(restarted.config, holder, firstExpiry)
	require.NoError(t, err)
	require.Equal(t, 1, result.forwarded)
	after, err := reader.ReadKeptRoleCursorAt(ctx, role, lane.cursorSubject())
	require.NoError(t, err)
	require.True(t, after.Cursor.Finished(later.Sequence))
	inbox, err := readStored(ctx, reader, contracts.LegacyAgentSubject(holder))
	require.NoError(t, err)
	require.Len(t, inbox, 1)
	var delivered contracts.Envelope
	require.NoError(t, json.Unmarshal(inbox[0].Data, &delivered))
	require.Equal(t, laterCopy.EventID, delivered.EventID)
	notices, err := readStored(ctx, reader, expirySubject)
	require.NoError(t, err)
	t.Logf("restart cursor=%d kept=%d older_finished=%t later_inbox_sequence=%d later_event=%s expiry_count=%d",
		after.Sequence, after.Cursor.Kept, after.Cursor.Finished(first.Sequence), inbox[0].Sequence, delivered.EventID, len(notices))
	require.Len(t, notices, 1, "the cursor must settle the evicted Answer only after storing its original expiry notice")
	var recovered bus.KeptCopyExpiry
	require.NoError(t, json.Unmarshal(notices[0].Data, &recovered))
	require.Equal(t, refused, recovered)
	require.Equal(t, bus.KeptExpiryMsgID(role, first.Sequence), notices[0].MsgID)
}
