package main

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dedupe"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestARoleForwardIsStoredOncePerMessageAndTwoUnderOneChosenKeyTwice(t *testing.T) {
	t.Parallel()
	chosen := func(name string) contracts.Envelope {
		item := listenerTestEnvelope("", "shared-key")
		item.SourceEventID = "src-" + name
		return item
	}
	dispatch := listenerTestEnvelope("", "dispatch-7")
	dispatch.Source, dispatch.SourceEventID = "dispatch", "7"
	webhook := listenerTestEnvelope("", "github.guid-1")
	webhook.Source, webhook.SourceEventID = "github", "guid-1"
	for _, tc := range []struct {
		name, holder string
		sends        []contracts.Envelope
		want         uint64
	}{
		{"two envelopes under one key their caller chose", "ses_forward_chosen", []contracts.Envelope{chosen("first"), chosen("second")}, 2},
		{"a dispatch envelope sent twice", "ses_forward_dispatch", []contracts.Envelope{dispatch, dispatch}, 1},
		{"a webhook envelope sent twice", "ses_forward_webhook", []contracts.Envelope{webhook, webhook}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			harness := newListenerDeliveryHarness(t)
			const role = "forward-dedupe"
			if err := harness.sessions.Put(tc.holder, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true}); err != nil {
				t.Fatalf("register the holder: %v", err)
			}
			if _, _, err := harness.registry.SetRole(tc.holder, "test-machine", role, false); err != nil {
				t.Fatalf("claim the role: %v", err)
			}
			subject := contracts.LegacyAgentSubject(tc.holder)
			forwardThrough := startRoleForward(harness.client, clock.Real())

			for index, item := range tc.sends {
				cfg := harness.config
				cfg.dedupeCache, cfg.attemptCache = dedupe.New[bus.MsgKey](10*time.Minute), dedupe.New[bus.MsgKey](5*time.Minute)
				t.Cleanup(cfg.dedupeCache.Stop)
				t.Cleanup(cfg.attemptCache.Stop)
				var forwardErr error
				forwards := 0
				cfg.forwardRole = func(ctx context.Context, subject string, item contracts.Envelope, msgID string, timeout time.Duration, keep bus.Keep) (func() (bus.StoredAck, error), error) {
					forwards++
					wait, err := forwardThrough(ctx, subject, item, msgID, timeout, keep)
					if err != nil {
						forwardErr = err
						return nil, err
					}
					return func() (bus.StoredAck, error) {
						var ack bus.StoredAck
						ack, forwardErr = wait()
						return ack, forwardErr
					}, nil
				}
				cfg = wireTestRoleForwarder(t, cfg)
				item.Topic = contracts.RoleTopicPrefix + role
				item.Payload = `{"type":"worker-queued"}`
				item.IssuedAt = contracts.NowMillis()
				coreNATSDeliveryHandler(cfg)(&natsgo.Msg{Subject: item.Topic, Data: marshalListenerEnvelope(t, item)})
				cfg.roleForwards.settled(t)
				if forwards != 1 || forwardErr != nil {
					t.Fatalf("delivery %d forwarded %d times, the last returning %v; want one forward that returned nil", index+1, forwards, forwardErr)
				}
			}
			if _, err := harness.client.JS().Publish(subject+"_after", []byte("{}")); err != nil {
				t.Fatalf("publish the message after the forwards: %v", err)
			}
			info, err := harness.client.JS().StreamInfo(bus.Stream, &natsgo.StreamInfoRequest{SubjectsFilter: subject})
			if err != nil {
				t.Fatalf("read the stream: %v", err)
			}
			if got := info.State.Subjects[subject]; got != tc.want {
				t.Fatalf("the stream holds %d copies on %s after %d forwards, want %d", got, subject, len(tc.sends), tc.want)
			}
		})
	}
}

func withRoleRecipientChecks(t *testing.T, cfg listenerDeliveryHandlerConfig, allowed int32, unread error) listenerDeliveryHandlerConfig {
	t.Helper()
	service := setupPublishTestClientOn(t, testnats.URL(t))
	var checks atomic.Int32
	stop, err := bus.ServeDispatchSessionAccess(t.Context(), service, func(context.Context, bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error) {
		if checks.Add(1) <= allowed {
			return bus.DispatchSessionAccessAnswer{Allowed: true}, nil
		}
		return bus.DispatchSessionAccessAnswer{}, unread
	})
	if err != nil {
		t.Fatalf("serve the recipient checks: %v", err)
	}
	t.Cleanup(stop)
	if err := service.Connection().Flush(); err != nil {
		t.Fatalf("flush the recipient checks' subscription: %v", err)
	}
	cfg.sessionAccess = bus.NewDispatchSessionAccess(cfg.client)
	cfg.privacy = listenerPrivacyAnswer(t, cfg.client, bus.PrivacyAnswerRestricted)
	pollPrivacyAnswer(t, cfg.privacy)
	return wireTestRoleForwarder(t, cfg)
}

func requireRecipientUnreadWarnings(t *testing.T, logs, role, holder string, item contracts.Envelope, want int) {
	t.Helper()
	warnings := warnLinesNaming(logs, holder)
	if len(warnings) != want {
		t.Fatalf("the listener logged %d warnings for %s, want %d:\n%s", len(warnings), holder, want, logs)
	}
	for _, warning := range warnings {
		if warning["delivery_status"] != "recipient_unread" || warning["role"] != role || warning["topic"] != item.Topic ||
			warning["event_id"] != item.EventID || warning["error"] != "session access unavailable" {
			t.Fatalf("the warning is %v, want the unread recipient check of event %s with its error:\n%s", warning, item.EventID, logs)
		}
	}
}

func TestARoleMessageWithheldFromItsHolderIsKeptUnderItsCause(t *testing.T) {
	t.Parallel()
	const holder = "ses_forward_withheld"
	for _, verdict := range []struct {
		name, reason string
		unread       error
		warnings     int
	}{
		{name: "refused", reason: "recipient_withheld"},
		{name: "unread", reason: "recipient_unread", unread: errors.New("the authorization store did not answer"), warnings: 2},
	} {
		for _, check := range []struct {
			name, role string
			allowed    int32
		}{
			{name: "at its resolution", role: "forward-withheld-resolution"},
			{name: "before its publish", role: "forward-withheld-publish", allowed: 1},
		} {
			t.Run(verdict.name+" "+check.name, func(t *testing.T) {
				t.Parallel()
				harness := newListenerDeliveryHarness(t)
				claimRoleWith(t, harness, holder, check.role, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true})
				cfg := withRoleRecipientChecks(t, harness.config, check.allowed, verdict.unread)
				item := listenerTestEnvelope(contracts.RoleTopicPrefix+check.role, "dispatch-7")
				item.Source, item.SourceEventID = "dispatch", "7"

				coreNATSDeliveryHandler(cfg)(&natsgo.Msg{Subject: item.Topic, Data: marshalListenerEnvelope(t, item)})
				cfg.roleForwards.settled(t)
				waitForKeptRoleMessage(t, harness.client, check.role, item.EventID)
				awaitKeptHandoversIdle(t, &cfg, check.role)

				logs := harness.logs.String()
				kept := logRecordsNamed(logs, "listener kept role message for the role's next holder", check.role)
				if len(kept) != 1 || kept[0]["reason"] != verdict.reason || kept[0]["session_id"] != holder || kept[0]["event_id"] != item.EventID {
					t.Fatalf("the kept lines are %v, want one naming reason %s, %s and event %s:\n%s", kept, verdict.reason, holder, item.EventID, logs)
				}
				requireRecipientUnreadWarnings(t, logs, check.role, holder, item, verdict.warnings)
				if got := storedForwards(t, harness.client, contracts.LegacyAgentSubject(holder)); got != 0 {
					t.Fatalf("the stream holds %d forwards to %s, want none", got, holder)
				}
				cursor, err := harness.client.ReadKeptRoleCursor(testwait.Context(t), check.role)
				if err != nil || cursor.Cursor.Claiming != 0 || len(cursor.Cursor.Passed) != 1 || cursor.Cursor.Passed[0] != (bus.PassedKeptCopy{Sequence: cursor.Cursor.Kept}) {
					t.Fatalf("role %s's cursor is %+v, %v; want its kept copy passed over and not claimed", check.role, cursor.Cursor, err)
				}
			})
		}
	}
}

func TestAKeptCopyWithheldAfterItsForwardStaysKept(t *testing.T) {
	t.Parallel()
	const (
		role   = "forward-withheld-recheck"
		holder = "ses_forward_withheld_recheck"
	)
	for _, verdict := range []struct {
		name     string
		unread   error
		warnings int
	}{
		{name: "refused"},
		{name: "unread", unread: errors.New("the authorization store did not answer"), warnings: 1},
	} {
		t.Run(verdict.name, func(t *testing.T) {
			t.Parallel()
			harness := newListenerDeliveryHarness(t)
			claimRoleWith(t, harness, holder, role, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true})
			cfg := withRoleRecipientChecks(t, harness.config, 1, verdict.unread)
			item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, "dispatch-7")
			item.Source, item.SourceEventID = "dispatch", "7"
			kept, err := keepRoleMessage(cfg, role, item, bus.Keep{})
			if err != nil {
				t.Fatalf("keep the role message; the listener log says why:\n%s", harness.logs.String())
			}

			if err := drainKeptRole(testwait.Context(t), cfg, role, time.Now); err != nil {
				t.Fatalf("the drain reported %v, want the lane walked past the copy", err)
			}

			requireRecipientUnreadWarnings(t, harness.logs.String(), role, holder, item, verdict.warnings)
			cursor, err := harness.client.ReadKeptRoleCursor(testwait.Context(t), role)
			if want := (bus.KeptRoleCursor{Kept: kept.sequence, Passed: []bus.PassedKeptCopy{{Sequence: kept.sequence, ForwardUnconfirmed: true}}}); err != nil || !cursor.Cursor.Equal(want) {
				t.Fatalf("role %s's cursor is %+v, %v; want %+v:\n%s", role, cursor.Cursor, err, want, harness.logs.String())
			}
		})
	}
}
