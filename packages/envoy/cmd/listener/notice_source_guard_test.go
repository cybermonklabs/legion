package main

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/nats-io/nats.go"
)

func TestSourceCheckLeavesNoticesOwedUntilTheirLaneStoresThem(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"kept letter", "pending handover"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			rig := newHourRigOn(t, testnats.URL(t), bus.WithSourceCheck(true))
			const role, sender = "notice-source-check", "ses_notice_source_check"
			cfg := rig.listeners[0].cfg
			var send func() error
			var sequence uint64
			if kind == "kept letter" {
				kept, err := keepRoleMessage(cfg, role, listenerCopy(role, sender, "the message"), bus.Keep{})
				if err != nil {
					t.Fatal(err)
				}
				stored, _, err := readKeptRoleAt(t.Context(), cfg.client, role, kept.sequence)
				if err != nil {
					t.Fatal(err)
				}
				sequence = kept.sequence
				rig.holdClock(stored.Time.Add(2 * time.Hour))
				send = func() error { return walkNoticeRole(t, cfg, role, rig.now) }
			} else {
				at := time.Now()
				send = func() error {
					return tellHandoverPending(t.Context(), cfg, role, "ses_notice_source_previous", sender, at, at.Add(handoverRecordLife))
				}
			}
			if err := send(); !errors.Is(err, errNoticeLaneRequired) {
				t.Fatalf("missing lane returned %v, want the notice left owed", err)
			}
			if _, err := cfg.client.LastStoredMessage(t.Context(), contracts.LegacyAgentSubject(sender)); !errors.Is(err, nats.ErrMsgNotFound) {
				t.Fatalf("notice on agent subject: %v", err)
			}
			if kind == "kept letter" {
				cursor, err := cfg.client.ReadKeptRoleCursor(t.Context(), role)
				if err != nil || cursor.Cursor.Kept >= sequence || cursor.Cursor.Claiming != 0 {
					t.Fatalf("missing lane claimed or settled the copy: %+v %v", cursor.Cursor, err)
				}
			} else {
				if _, err := cfg.client.LastStoredMessage(t.Context(), bus.HandoverNoticeSubject(role, "ses_notice_source_previous", sender)); !errors.Is(err, nats.ErrMsgNotFound) {
					t.Fatalf("missing lane recorded a notice identity: %v", err)
				}
			}
			addStreamSubject(t, cfg.client.JS(), "notifications.envoy.notice.>")
			rig.holdClock(rig.now().Add(bus.KeptRoleClaimWindow + time.Second))
			if err := send(); err != nil {
				t.Fatal(err)
			}
			stored, err := cfg.client.LastStoredMessage(t.Context(), "notifications.envoy.notice._."+sender)
			if err != nil {
				t.Fatal(err)
			}
			requireNoticeIdentity(t, stored)
			requireSessionNotice(t, cfg.client, sender, stored)
			retireStreamSubject(t, cfg.client.JS(), "notifications.envoy.notice.>")
			if _, err := chooseSessionNoticePath(t.Context(), cfg, sender); !errors.Is(err, errNoticeLaneRequired) {
				t.Fatalf("removed lane returned %v", err)
			}
			if _, err := cfg.client.LastStoredMessage(t.Context(), contracts.LegacyAgentSubject(sender)); !errors.Is(err, nats.ErrMsgNotFound) {
				t.Fatalf("removed lane stored an agent notice: %v", err)
			}
		})
	}
}

func TestSourceCheckEndsAnUnkeptLetterWithoutAnAgentSubjectCopy(t *testing.T) {
	t.Parallel()
	for _, sender := range []string{"ses_notice_unkept_source", "legacy:notice"} {
		t.Run(sender, func(t *testing.T) {
			t.Parallel()
			rig := newHourRigOn(t, testnats.URL(t), bus.WithSourceCheck(true))
			cfg := rig.listeners[0].cfg
			item := listenerCopy("notice-unkept-source", sender, "not quoted")
			ended := endedOriginCopy{path: originCopyLane, origin: item.Topic, role: "notice-unkept-source", item: item, refusal: errors.New("too large")}
			if err := ended.end(t.Context(), cfg); err != nil {
				t.Fatalf("unkept copy did not end: %v", err)
			}
			if _, err := cfg.client.LastStoredMessage(t.Context(), contracts.LegacyAgentSubject(sender)); !errors.Is(err, nats.ErrMsgNotFound) {
				t.Fatalf("unkept letter on agent subject: %v", err)
			}
			lines := linesIn(rig.listeners[0].harness.logs.String(), originCopyTooLargeLine, map[string]any{"event_id": item.EventID, "source_session": sender, "level": "ERROR"})
			if len(lines) != 1 || lines[0]["dead_letter_refused"] == nil {
				t.Fatalf("want one ERROR naming the event, session and refusal:\n%s", rig.listeners[0].harness.logs.String())
			}
			if sender == "ses_notice_unkept_source" && !strings.Contains(lines[0]["dead_letter_refused"].(string), "notice lane") {
				t.Fatalf("missing lane not explained: %+v", lines[0])
			}
		})
	}
}

func TestSourceCheckSettlesAnUnnameableNoticeAndForwardsTheNextCopy(t *testing.T) {
	t.Parallel()
	rig := newHourRigOn(t, testnats.URL(t), bus.WithSourceCheck(true))
	const role, sender, holder = "notice-unnameable", "legacy:notice", "ses_notice_valid_holder"
	cfg := rig.listeners[0].cfg
	kept, err := keepRoleMessage(cfg, role, listenerCopy(role, sender, "the old message"), bus.Keep{})
	if err != nil {
		t.Fatal(err)
	}
	stored, _, err := readKeptRoleAt(t.Context(), rig.client(), role, kept.sequence)
	if err != nil {
		t.Fatal(err)
	}
	rig.holdClock(stored.Time.Add(2 * time.Hour))
	for range 2 {
		if err := walkNoticeRole(t, cfg, role, rig.now); err != nil {
			t.Fatal(err)
		}
	}
	cursor, err := rig.client().ReadKeptRoleCursor(t.Context(), role)
	if err != nil || cursor.Cursor.Kept != kept.sequence || cursor.Cursor.Claiming != 0 {
		t.Fatalf("unnameable notice did not settle: %+v %v", cursor.Cursor, err)
	}
	lines := linesIn(rig.listeners[0].harness.logs.String(), roleDeadLetterRefusedLine, map[string]any{"role": role, "level": "ERROR"})
	if len(lines) != 1 {
		t.Fatalf("want one refusal, got %d:\n%s", len(lines), rig.listeners[0].harness.logs.String())
	}
	if _, err := rig.client().LastStoredMessage(t.Context(), contracts.LegacyAgentSubject(sender)); !errors.Is(err, nats.ErrMsgNotFound) {
		t.Fatalf("unnameable notice reached agent subject: %v", err)
	}
	next := listenerCopy(role, "ses_notice_next_sender", "the next message")
	if _, err := keepRoleMessage(cfg, role, next, bus.Keep{Since: rig.now()}); err != nil {
		t.Fatal(err)
	}
	frames := startStandIn(t, rig.uri, holder)
	claimRoleWith(t, rig.listeners[0].harness, holder, role, liveRoleActEntry)
	head, err := readKeptLaneHead(t.Context(), cfg.client, keptLane{role: role})
	if err != nil {
		t.Fatal(err)
	}
	result, err := walkKeptRole(t.Context(), cfg, keptLane{role: role}, holder, liveRoleActEntry, head, rig.now, reportsInline)
	if err != nil || result.forwarded != 1 {
		t.Fatalf("next copy did not proceed: %+v %v", result, err)
	}
	if frame := testwait.Receive(t, "the next copy reaching its holder", frames); frame.EventID != next.EventID {
		data, _ := json.Marshal(frame)
		t.Fatalf("next copy is %s, want %s", data, next.EventID)
	}
}

func TestSourceCheckGivesUpAPendingNoticeThatNoSubjectCanName(t *testing.T) {
	t.Parallel()
	rig := newHourRigOn(t, testnats.URL(t), bus.WithSourceCheck(true))
	addStreamSubject(t, rig.client().JS(), "notifications.envoy.notice.>")
	const role, previous, claimant = "notice-unnameable-claimant", "ses_notice_unnameable_previous", "legacy:claimant"
	listener, at := rig.listeners[0], time.Now()
	if err := tellHandoverPending(t.Context(), listener.cfg, role, previous, claimant, at, at.Add(handoverRecordLife)); err != nil {
		t.Fatalf("a notice that no subject can name holds the claim back: %v", err)
	}
	for _, subject := range []string{contracts.LegacyAgentSubject(claimant), bus.HandoverNoticeSubject(role, previous, claimant)} {
		if _, err := rig.client().LastStoredMessage(t.Context(), subject); !errors.Is(err, nats.ErrMsgNotFound) {
			t.Errorf("%s holds a message or cannot be read: %v", subject, err)
		}
	}
	if lines := linesIn(listener.harness.logs.String(), handoverNoticeRefusedLine, map[string]any{"session_id": claimant, "role": role, "level": "ERROR"}); len(lines) != 1 {
		t.Errorf("logged %d ERROR lines for the notice, want 1:\n%s", len(lines), listener.harness.logs.String())
	}
}
