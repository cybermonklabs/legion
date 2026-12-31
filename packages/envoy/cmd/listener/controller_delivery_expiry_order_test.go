package main

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func walkExpiryOrder(t *testing.T, ctx context.Context, cfg listenerDeliveryHandlerConfig, lane keptLane, holder string, now time.Time) (roleKeepDrainResult, error) {
	t.Helper()
	head, err := readKeptLaneHead(ctx, cfg.client, lane)
	if err != nil {
		return roleKeepDrainResult{}, err
	}
	return walkKeptRole(ctx, cfg, lane, holder, liveRoleActEntry, head, func() time.Time { return now }, reportsInline)
}

func storeExpiryOrderCopy(t *testing.T, ctx context.Context, client *bus.Client, lane keptLane, event int, class string, since time.Time) bus.StoredMessage {
	t.Helper()
	key := fmt.Sprintf("dispatch-%d", event)
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+lane.role, key)
	item.EventID, item.Source, item.SourceEventID = key, "dispatch", fmt.Sprint(event)
	item.ControllerDelivery = class
	item.Payload = fmt.Sprintf(`{"id":%d,"type":"message.created","payload":{"body":"Copy %d"}}`, event, event)
	ack, err := client.PublishStoredAckKeptFor(ctx, lane.subject(), item, bus.KeptAttemptMsgID(key, lane.role, 1), bus.Keep{Since: since, Origin: item.Topic})
	require.NoError(t, err)
	require.False(t, ack.Duplicate)
	stored, err := client.StoredMessageAt(ctx, lane.subject(), ack.Sequence)
	require.NoError(t, err)
	return stored
}

func TestAnUnconfirmedRoutineExpiryDoesNotHoldLaterKeptMail(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	_, url := testnats.Start(t)
	provisionOriginSizeNoticeStream(t, url)
	reader := bustest.Client(t, url, answeredClient(t)...)
	replies := testnats.StartReplyHold(t, url)
	writer := bustest.Client(t, replies.URL(), answeredClient(t)...)
	original := newListenerDeliveryHarnessOver(t, writer, reader.Conn, nil, nil)
	const role, holder = "kept-expiry-unknown", "ses_expiry_unknown_holder"
	lane := keptLane{role: role}
	expirySubject, inboxSubject := bus.KeptExpiredSubject(role), contracts.LegacyAgentSubject(holder)
	requireKeptClaim(t, original, holder, role)
	start := time.Now().Truncate(time.Millisecond)
	routine := storeExpiryOrderCopy(t, ctx, reader, lane, 41, contracts.ControllerDeliveryRoutine, start.Add(-time.Hour-time.Minute))
	later := storeExpiryOrderCopy(t, ctx, reader, lane, 42, contracts.ControllerDeliveryDeliberate, start.Add(-time.Hour+10*time.Second))
	require.True(t, start.Before(keptCopyDeadline(later)))

	cfg := original.config
	publish := cfg.publishExpiryNotice
	expiryAnswer := make(chan error, 1)
	cfg.publishExpiryNotice = func(ctx context.Context, notice bus.KeptCopyExpiry) error {
		if notice.Sequence != routine.Sequence {
			return publish(ctx, notice)
		}
		bounded, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		err := publish(bounded, notice)
		expiryAnswer <- err
		return err
	}
	held := replies.Hold(expirySubject)
	defer replies.Release()
	done := make(chan error, 1)
	go func() {
		_, err := walkExpiryOrder(t, ctx, cfg, lane, holder, start)
		done <- err
	}()
	select {
	case <-held.Withheld():
	case err := <-done:
		t.Fatalf("the expiry walk ended before the broker acknowledgement was withheld: %v", err)
	case <-ctx.Done():
		t.Fatal("the test did not reach JetStream's expiry acknowledgement")
	}
	committed, err := reader.LastStoredMessage(ctx, expirySubject)
	require.NoError(t, err)
	originalKey := bus.KeptExpiryMsgID(role, routine.Sequence)
	require.Equal(t, originalKey, committed.MsgID)
	var notice bus.KeptCopyExpiry
	require.NoError(t, json.Unmarshal(committed.Data, &notice))
	require.Equal(t, routine.Sequence, notice.Sequence)
	require.Equal(t, "dispatch-41", notice.EventID)
	ackErr := testwait.Receive(t, "the routine expiry acknowledgement to time out", expiryAnswer)
	require.ErrorIs(t, ackErr, bus.ErrUnacknowledged)
	firstErr := testwait.Receive(t, "the first walk to finish", done)
	require.NoError(t, writer.Conn.FlushWithContext(ctx))
	claimed, err := writer.ReadKeptRoleCursorAt(ctx, role, lane.cursorSubject())
	require.NoError(t, err)
	t.Logf("real expiry stored=%d original_source=%d key=%s cursor=%d claiming=%d first_walk=%v", committed.Sequence, routine.Sequence, originalKey, claimed.Sequence, claimed.Cursor.Claiming, firstErr)

	fresh := bustest.Client(t, url, answeredClient(t)...)
	restarted := newListenerDeliveryHarnessOver(t, fresh, reader.Conn, nil, nil)
	before, err := walkExpiryOrder(t, ctx, restarted.config, lane, holder, start)
	require.NoError(t, err)
	inbox, err := readStored(ctx, reader, inboxSubject)
	require.NoError(t, err)
	t.Logf("successor before deadline source=%d cursor_result=%+v inbox=%s stored=%d", later.Sequence, before, inboxSubject, len(inbox))
	if len(inbox) != 1 {
		t.Errorf("the later deliberate copy %d must reach %s before its keep deadline", later.Sequence, inboxSubject)
	}

	afterDeadline := start.Add(bus.KeptRoleClaimWindow + time.Second)
	require.True(t, keptCopyDeadline(later).Before(afterDeadline))
	_, err = walkExpiryOrder(t, ctx, restarted.config, lane, holder, afterDeadline)
	require.NoError(t, err)
	notices, err := readStored(ctx, reader, expirySubject)
	require.NoError(t, err)
	for _, stored := range notices {
		var got bus.KeptCopyExpiry
		require.NoError(t, json.Unmarshal(stored.Data, &got))
		t.Logf("expiry after later deadline notice_sequence=%d source=%d event=%s key=%s", stored.Sequence, got.Sequence, got.EventID, stored.MsgID)
	}
	require.Len(t, notices, 1, "only the original routine expiry may remain after recovery")
	require.Equal(t, committed.Sequence, notices[0].Sequence)
	require.Equal(t, committed.Data, notices[0].Data)
	inbox, err = readStored(ctx, reader, inboxSubject)
	require.NoError(t, err)
	require.Len(t, inbox, 1)
	var delivered contracts.Envelope
	require.NoError(t, json.Unmarshal(inbox[0].Data, &delivered))
	require.Equal(t, "dispatch-42", delivered.EventID)
	settled, err := reader.ReadKeptRoleCursorAt(ctx, role, lane.cursorSubject())
	require.NoError(t, err)
	require.True(t, settled.Cursor.Finished(routine.Sequence))
	require.True(t, settled.Cursor.Finished(later.Sequence))

	wrong, err := reader.PublishRetained(ctx, expirySubject, committed.Data, originalKey+".fresh-key-control")
	require.NoError(t, err)
	require.False(t, wrong.Duplicate)
	duplicate, err := readStored(ctx, reader, expirySubject)
	require.NoError(t, err)
	require.Len(t, duplicate, 2, "a fresh key must create a second stored notice for the exact original source")
	require.Equal(t, committed.Data, duplicate[1].Data)
	t.Logf("fresh-key control duplicated original_source=%d at notice_sequences=%d,%d", routine.Sequence, committed.Sequence, wrong.Sequence)
}

func TestKeptWalkRetriesLaterOwedExpiryWhileRoutineParkingIsRefused(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	role := contracts.ControllerRoleToken("owed-expiry")
	const holder = "ses_expiry_owed_holder"
	lane := keptLane{role: role}
	ordinary := keptLane{role: role, ordinaryOnly: true}
	expirySubject := bus.KeptExpiredSubject(role)
	seedBoth, publicBoth := testnats.User(t)
	seedParking, publicParking := testnats.User(t)
	deny := func(public string, subjects ...string) testnats.GrantedUser {
		return testnats.GrantedUser{Public: public, Grant: testnats.Grant{
			Publish:   testnats.GrantRules{Allow: []string{">"}, Deny: subjects},
			Subscribe: testnats.GrantRules{Allow: []string{">"}},
		}}
	}
	server := testnats.StartGranted(t, deny(publicBoth, ordinary.subject(), expirySubject), deny(publicParking, ordinary.subject()))
	provisionOriginSizeNoticeStream(t, server.AdminURL)
	reader := bustest.Client(t, server.AdminURL, answeredClient(t)...)
	writer := func(seed string) listenerDeliveryHandlerConfig {
		t.Helper()
		client := bustest.Client(t, server.URL(), answeredClient(t, bus.WithEnvironment(testnats.SeedOnly(seed)))...)
		return newListenerDeliveryHarnessOver(t, client, reader.Conn, nil, nil).config
	}
	claimant := newListenerDeliveryHarnessOver(t, reader, reader.Conn, nil, nil)
	requireKeptClaim(t, claimant, holder, role)
	start := time.Now().Truncate(time.Millisecond)
	routine := storeExpiryOrderCopy(t, ctx, reader, lane, 51, contracts.ControllerDeliveryRoutine, start)
	deliberate := storeExpiryOrderCopy(t, ctx, reader, lane, 52, contracts.ControllerDeliveryDeliberate, start.Add(-time.Hour-time.Minute))
	cfg := writer(seedBoth)
	var parkingErr, expiryErr error
	var originalNotice bus.KeptCopyExpiry
	track := func(cfg *listenerDeliveryHandlerConfig) {
		park, expire := cfg.keepPublish, cfg.publishExpiryNotice
		cfg.keepPublish = func(ctx context.Context, subject string, item contracts.Envelope, key string, keep bus.Keep) (bus.StoredAck, error) {
			ack, err := park(ctx, subject, item, key, keep)
			if subject == ordinary.subject() {
				parkingErr = err
			}
			return ack, err
		}
		cfg.publishExpiryNotice = func(ctx context.Context, notice bus.KeptCopyExpiry) error {
			originalNotice = notice
			expiryErr = expire(ctx, notice)
			return expiryErr
		}
	}
	track(&cfg)
	_, err := walkExpiryOrder(t, ctx, cfg, lane, holder, start)
	require.NoError(t, err)
	require.ErrorIs(t, parkingErr, bus.ErrPublishDenied)
	require.ErrorIs(t, expiryErr, bus.ErrPublishDenied)
	require.ErrorIs(t, parkingErr, natsgo.ErrPermissionViolation)
	require.ErrorIs(t, expiryErr, natsgo.ErrPermissionViolation)
	require.Equal(t, deliberate.Sequence, originalNotice.Sequence)
	owed, err := reader.ReadKeptRoleCursorAt(ctx, role, lane.cursorSubject())
	require.NoError(t, err)
	require.NotNil(t, owed.Cursor.Progress)
	require.Len(t, owed.Cursor.Progress.Owed, 2)
	require.Equal(t, routine.Sequence, owed.Cursor.Progress.Owed[0].Sequence)
	require.Equal(t, deliberate.Sequence, owed.Cursor.Progress.Owed[1].Sequence)

	cfg = writer(seedParking)
	originalNotice, parkingErr, expiryErr = bus.KeptCopyExpiry{}, nil, nil
	track(&cfg)
	_, err = walkExpiryOrder(t, ctx, cfg, lane, holder, start)
	require.NoError(t, err)
	require.ErrorIs(t, parkingErr, bus.ErrPublishDenied)
	notices, err := readStored(ctx, reader, expirySubject)
	require.NoError(t, err)
	after, err := reader.ReadKeptRoleCursorAt(ctx, role, lane.cursorSubject())
	require.NoError(t, err)
	t.Logf("healed only expiry subject=%s deliberate_source=%d routine_source=%d cursor=%d progress=%+v expiry_count=%d",
		expirySubject, deliberate.Sequence, routine.Sequence, after.Sequence, after.Cursor.Progress, len(notices))
	require.False(t, after.Cursor.Finished(routine.Sequence))
	if len(notices) != 1 || !after.Cursor.Finished(deliberate.Sequence) {
		t.Errorf("routine parking still refused and held the later deliberate expiry: notices=%d, cursor=%+v", len(notices), after.Cursor)
	} else {
		require.NoError(t, expiryErr)
		require.Equal(t, deliberate.Sequence, originalNotice.Sequence)
		require.Equal(t, bus.KeptExpiryMsgID(role, deliberate.Sequence), notices[0].MsgID)
	}
	parked, err := readStored(ctx, reader, ordinary.subject())
	require.NoError(t, err)
	require.Empty(t, parked)

	for range 2 {
		_, err = walkExpiryOrder(t, ctx, claimant.config, lane, holder, start)
		require.NoError(t, err)
	}
	parked, err = readStored(ctx, reader, ordinary.subject())
	require.NoError(t, err)
	require.Len(t, parked, 1)
	require.Equal(t, bus.KeptCopyIdentity{Key: "dispatch-51", Role: role, Attempt: 1, After: routine.Sequence}.LogicalID(), parked[0].MsgID)
	notices, err = readStored(ctx, reader, expirySubject)
	require.NoError(t, err)
	require.Len(t, notices, 1)
	require.Equal(t, bus.KeptExpiryMsgID(role, deliberate.Sequence), notices[0].MsgID)
}
