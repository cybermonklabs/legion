package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/roleturn"
)

func payloadRig(t *testing.T) (listenerDeliveryHandlerConfig, *bus.Client) {
	t.Helper()
	_, uri := testnats.Start(t)
	client := setupPublishTestClientOn(t, uri)
	harness := newListenerDeliveryHarnessOn(t, client)
	cfg := harness.config
	cfg.roleTurns = &roleturn.Runner{
		Mailbox:   listenerRoleMailbox{client: client},
		Writer:    "payload-test",
		Duration:  3 * time.Second,
		ReadLease: absentRoleLease,
	}
	return cfg, client
}

func absentRoleLease(_ context.Context, role string) (rolelease.LeaseRead, error) {
	key, err := rolelease.LeaseKey(3, role)
	if err != nil {
		return rolelease.LeaseRead{}, err
	}
	return rolelease.LeaseRead{Key: key, Absent: true, UpTo: 9}, nil
}

func activeRoleLease(t *testing.T, role string) rolelease.LeaseRead {
	t.Helper()
	key, err := rolelease.LeaseKey(3, role)
	if err != nil {
		t.Fatal(err)
	}
	body, err := rolelease.EncodeLease(rolelease.Lease{
		Generation: 3,
		Role:       role,
		Active:     &rolelease.Active{Pair: rolelease.Pair{Generation: 3}, Side: rolelease.SideListener},
	})
	if err != nil {
		t.Fatal(err)
	}
	return rolelease.LeaseRead{
		Key:   key,
		Found: true,
		Entry: rolelease.Entry{Key: key, Value: body, Revision: 9, UpTo: 9},
	}
}

func TestKeptPayloadStepTakesOneTurnAndReleasesIt(t *testing.T) {
	cfg, client := payloadRig(t)
	ctx := testwait.Context(t)
	const role = "payload-one-turn"
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, "payload-event")
	if _, err := storeKeptRoleCopy(ctx, cfg, role, item, cfg.keepPublish, bus.Keep{}); err != nil {
		t.Fatalf("keep under a turn: %v", err)
	}
	fence, err := client.LastStoredMessage(ctx, roleturn.FenceSubject(role))
	if err != nil {
		t.Fatal(err)
	}
	turn, err := rolelease.DecodeRoleTurn(fence.Data)
	if err != nil || turn.Kind != rolelease.TurnRelease || turn.Writer != "payload-test" || turn.Releases == 0 || turn.Releases >= fence.Sequence {
		t.Fatalf("fence lane ends with %+v, %v; want this writer's release of its own turn", turn, err)
	}
	kept, err := client.LastStoredMessage(ctx, bus.KeptRoleSubject(role))
	if err != nil || kept.Headers.Get(native.HeaderNatsExpectedLastSubjectSequenceSubject) != roleturn.FenceSubject(role) {
		t.Fatalf("kept copy carries no cross-subject fence: %+v, %v", kept.Headers, err)
	}
}

func TestPayloadTurnCanonicalizesRoleTopicForms(t *testing.T) {
	cfg, client := payloadRig(t)
	ctx := testwait.Context(t)
	canonical := contracts.RoleClaimKey("INFRA", "legion-infra-architect")
	if err := withRolePayload(ctx, cfg, "INFRA.legion-infra-architect", func(step context.Context) error {
		return withRolePayload(step, cfg, canonical, func(context.Context) error { return nil })
	}); err != nil {
		t.Fatalf("canonical role payload step failed: %v", err)
	}
	fence, err := client.LastStoredMessage(ctx, roleturn.FenceSubject(canonical))
	if err != nil {
		t.Fatalf("expected fence under canonical key %s: %v", canonical, err)
	}
	turn, err := rolelease.DecodeRoleTurn(fence.Data)
	if err != nil || turn.Kind != rolelease.TurnRelease {
		t.Fatalf("canonical fence last message = %+v, %v; want release", turn, err)
	}
}

func TestPayloadStepRefusedAfterAForeignTurn(t *testing.T) {
	cfg, client := payloadRig(t)
	ctx := testwait.Context(t)
	const role = "payload-foreign-turn"
	foreign, err := rolelease.EncodeRoleTurn(rolelease.RoleTurn{Kind: rolelease.TurnTake, Writer: "another-listener", Duration: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.PublishRetained(ctx, roleturn.FenceSubject(role), foreign, ""); err != nil {
		t.Fatal(err)
	}
	bounded, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, "payload-waits")
	_, err = storeKeptRoleCopy(bounded, cfg, role, item, cfg.keepPublish, bus.Keep{})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("keep under a live foreign turn = %v, want it to wait for that turn", err)
	}
	if _, err := client.LastStoredMessage(ctx, bus.KeptRoleSubject(role)); !errors.Is(err, nats.ErrMsgNotFound) {
		t.Fatalf("a payload stored while another writer holds the turn: %v", err)
	}
}

func TestBookkeepingCursorCarriesNoRoleFence(t *testing.T) {
	cfg, client := payloadRig(t)
	ctx := testwait.Context(t)
	const role = "payload-bookkeeping"
	lane := &roleKeepLaneCursor{cfg: cfg, role: role, subject: bus.KeptRoleCursorSubject(role)}
	if err := lane.write(ctx, bus.KeptRoleCursor{Kept: 1}); err != nil {
		t.Fatalf("write the drain cursor: %v", err)
	}
	cursor, err := client.LastStoredMessage(ctx, bus.KeptRoleCursorSubject(role))
	if err != nil || cursor.Headers.Get(native.HeaderNatsExpectedLastSubjectSequenceSubject) != "" {
		t.Fatalf("cursor headers = %+v, %v; want its own compare-and-set only", cursor.Headers, err)
	}
	if _, err := client.LastStoredMessage(ctx, roleturn.FenceSubject(role)); !errors.Is(err, nats.ErrMsgNotFound) {
		t.Fatalf("a bookkeeping write took a role turn: %v", err)
	}
}

func TestLeaseReadRefusesAbsentStampWithRetainedLeaseKeys(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	client := setupPublishTestClientOn(t, uri)
	ctx := testwait.Context(t)
	runner := listenerRoleTurns(client, "lease-read-test")
	if _, err := runner.ReadLease(ctx, "lease-read-role"); err == nil {
		t.Fatal("missing role lease bucket read as no lease; want fail closed")
	}
	listenertest.ProvisionRoleLease(t, uri, 1)
	if _, err := runner.ReadLease(ctx, "lease-read-role"); !errors.Is(err, roleturn.ErrNoStamp) {
		t.Fatalf("the lease read of a bucket with no stamp = %v; want ErrNoStamp", err)
	}
	turn, err := runner.Acquire(ctx, "lease-read-role")
	if err != nil {
		t.Fatalf("a turn before any generation = %v; want it admitted", err)
	}
	if err := turn.Release(ctx); err != nil {
		t.Fatal(err)
	}
	key, err := rolelease.LeaseKey(1, "lease-read-role")
	if err != nil {
		t.Fatal(err)
	}
	kv, err := bus.OpenKeyValue(ctx, client.Connection(), client.JS(), rolelease.LeaseBucket)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := kv.PutWithin(ctx, key, []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := runner.Acquire(ctx, "lease-read-role"); !errors.Is(err, roleturn.ErrNoStamp) || !strings.Contains(err.Error(), key) {
		t.Fatalf("a turn over a retained lease key with no stamp = %v; want ErrNoStamp naming %s", err, key)
	}
	if _, err := runner.Acquire(ctx, "another-role"); err != nil {
		t.Fatalf("a turn of a role with no retained lease = %v; want it admitted", err)
	}
	if err := kv.Delete(key); err != nil {
		t.Fatal(err)
	}
	if _, err := runner.Acquire(ctx, "lease-read-role"); !errors.Is(err, roleturn.ErrNoStamp) {
		t.Fatalf("a turn over a lease's delete marker with no stamp = %v; want ErrNoStamp", err)
	}
}

func TestLeaseReadServingGenerationQualifiesAbsenceAndMarkers(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	client := setupPublishTestClientOn(t, uri)
	listenertest.ProvisionRoleLease(t, uri, 1)
	ctx := testwait.Context(t)
	kv, err := bus.OpenKeyValue(ctx, client.Connection(), client.JS(), rolelease.LeaseBucket)
	if err != nil {
		t.Fatal(err)
	}
	stampBody, err := rolelease.EncodeStamp(rolelease.ServingStamp(3, "serving-token", "11111111111111111111111111111111", executorTestStreams))
	if err != nil {
		t.Fatal(err)
	}
	stampRev, err := kv.PutWithin(ctx, rolelease.StampKey, stampBody)
	if err != nil {
		t.Fatal(err)
	}
	const role = "lease-serving-role"
	key, err := rolelease.LeaseKey(3, role)
	if err != nil {
		t.Fatal(err)
	}
	runner := listenerRoleTurns(client, "lease-serving-test")
	read, err := runner.ReadLease(ctx, role)
	if err != nil || read.Key != key || read.Found || !read.Absent || read.UpTo < stampRev {
		t.Fatalf("absent serving lease read = %+v, %v; want Key=%q Absent=true UpTo>=%d", read, err, key, stampRev)
	}
	if !rolelease.DecideTurn(rolelease.FenceRead{Subject: roleturn.FenceSubject(role)}, read, time.Now()).Admit {
		t.Fatalf("DecideTurn refused qualified serving absence: %+v", read)
	}
	activeBody, err := rolelease.EncodeLease(rolelease.Lease{
		Generation: 3, Role: role,
		Active: &rolelease.Active{Pair: rolelease.Pair{Generation: 3}, Side: rolelease.SideListener},
	})
	if err != nil {
		t.Fatal(err)
	}
	activeRev, err := kv.PutWithin(ctx, key, activeBody)
	if err != nil {
		t.Fatal(err)
	}
	read, err = runner.ReadLease(ctx, role)
	if err != nil || read.Key != key || !read.Found || read.Entry.Deleted || read.Entry.Revision != activeRev || read.Entry.UpTo != activeRev {
		t.Fatalf("active serving lease read = %+v, %v; want Found at revision %d", read, err, activeRev)
	}
	if _, err := runner.Acquire(ctx, role); !errors.Is(err, roleturn.ErrLeased) {
		t.Fatalf("Acquire over active serving lease = %v, want ErrLeased", err)
	}
	if err := kv.Delete(key); err != nil {
		t.Fatal(err)
	}
	read, err = runner.ReadLease(ctx, role)
	if err != nil || read.Key != key || !read.Found || !read.Entry.Deleted || read.Entry.Revision <= activeRev || read.Entry.UpTo != read.Entry.Revision {
		t.Fatalf("deleted serving lease read = %+v, %v; want delete marker after %d", read, err, activeRev)
	}
	if !rolelease.DecideTurn(rolelease.FenceRead{Subject: roleturn.FenceSubject(role)}, read, time.Now()).Admit {
		t.Fatalf("DecideTurn refused delete marker: %+v", read)
	}
}

func TestOrdinaryHeldRoleSendWithoutLeaseBucketStoresAndDeliversWithoutTurn(t *testing.T) {
	_, uri := testnats.Start(t)
	bustest.ProvisionURL(t, uri, 1)
	client := setupPublishTestClientOn(t, uri)
	requireBucketMissing(t, client.JS(), rolelease.LeaseBucket, "before the listener starts")
	listener := listenertest.Start(t, listenertest.Options{
		NATSURL: uri, MachineID: "activation-boundary", Token: listenerTestToken, Unprovisioned: true,
	})
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("listener output:\n%s", listener.Output.String())
		}
	})
	listener.WaitForOutput(t, readyLine)
	const holder, sender = "ses_activation_boundary_holder", "ses_activation_boundary_sender"
	const role = "activation-boundary"
	stand := listenertest.StartStandIn(t, testnats.Connect(t, uri), holder, listenertest.Done)
	registerAsTheClientDoes(t, listener.Port, consumerRegistration(holder, "epoch-1"))
	registerAsTheClientDoes(t, listener.Port, consumerRegistration(sender, "epoch-1"))
	status, answer := callListener(t, listener.Port, http.MethodPost, "/v1/roles/set",
		`{"session_id":"ses_activation_boundary_holder","role":"activation-boundary"}`)
	if status != http.StatusOK {
		t.Fatalf("claim ordinary role = %d %s", status, answer)
	}
	status, answer = callListener(t, listener.Port, http.MethodPost, "/v1/messages/publish",
		`{"topic":"notifications.role.activation-boundary","source":"agent","source_session":"ses_activation_boundary_sender","message":"ordinary mixed-deployment payload","idempotency_key":"activation-boundary-ordinary"}`)
	if status != http.StatusOK {
		t.Fatalf("ordinary held-role send without a lease bucket = %d %s", status, answer)
	}
	var response listenerwire.PublishResponse
	if err := json.Unmarshal([]byte(answer), &response); err != nil {
		t.Fatal(err)
	}
	if response.Holder != holder || response.Kept || response.PayloadSummary != "ordinary mixed-deployment payload" {
		t.Fatalf("ordinary held-role send answer = %+v", response)
	}
	ctx := testwait.Context(t)
	stored, err := client.LastStoredMessage(ctx, "notifications.agent.ses_activation_boundary_holder")
	if err != nil {
		t.Fatal(err)
	}
	var item contracts.Envelope
	if err := json.Unmarshal(stored.Data, &item); err != nil {
		t.Fatal(err)
	}
	if item.PayloadSummary != "ordinary mixed-deployment payload" ||
		item.Topic != "notifications.role.activation-boundary" ||
		item.Source != "agent" || item.SourceSession != sender || item.EventID != response.EventID {
		t.Fatalf("ordinary held-role send stored the wrong envelope: %+v", item)
	}
	if stored.Headers.Get(native.HeaderNatsExpectedLastSubjectSequenceSubject) != "" ||
		stored.Headers.Get(native.HeaderNatsExpectedLastSubjectSequence) != "" ||
		stored.Headers.Get(native.HeaderPublicationDigest) != "" {
		t.Fatalf("ordinary held-role send carries protected-execution headers: %+v", stored.Headers)
	}
	frame := nextOf(t, stand, "ordinary mixed-deployment payload")
	if !bytes.Equal(frame.Msg.Data, stored.Data) ||
		frame.Msg.Header.Get(bus.RelayHeaderStreamSeq) != native.FormatSequence(stored.Sequence) {
		t.Fatalf("ordinary delivery differs from its stored copy: %s, headers %+v; stored %s at %d",
			frame.Msg.Data, frame.Msg.Header, stored.Data, stored.Sequence)
	}
	if _, err := client.LastStoredMessage(ctx, roleturn.FenceSubject(role)); !errors.Is(err, nats.ErrMsgNotFound) {
		t.Fatalf("ordinary held-role send acquired or wrote a protected turn: %v", err)
	}
	requireBucketMissing(t, client.JS(), rolelease.LeaseBucket, "after ordinary delivery")
}
