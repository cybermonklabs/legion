package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestRecoveryFrameMustPrecedeTheClaimHour(t *testing.T) {
	t.Parallel()
	claimed := time.Date(2026, time.December, 2, 0, 0, 0, 0, time.UTC)
	for _, row := range []struct {
		name string
		at   time.Duration
		want bool
	}{
		{"one nanosecond before the hour", time.Hour - time.Nanosecond, true},
		{"at the hour", time.Hour, false},
		{"after the hour", time.Hour + time.Nanosecond, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := recoveryFrameEligible(claimed, claimed.Add(row.at)); got != row.want {
				t.Fatalf("recoveryFrameEligible(%s, %s) = %t, want %t", claimed, claimed.Add(row.at), got, row.want)
			}
		})
	}
}
func TestRecoveryDeadlineSeparatesPreClaimFramesFromFollowingClaims(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name            string
		storedAt        func(time.Time) time.Time
		wantPreClaimEnd bool
	}{
		{
			name: "before every claim",
			storedAt: func(claimed time.Time) time.Time {
				return claimed.Add(-roleKeepWindow - streamClockAllowance - time.Nanosecond)
			},
			wantPreClaimEnd: true,
		},
		{
			name:     "following claim",
			storedAt: func(claimed time.Time) time.Time { return claimed.Add(-roleKeepWindow + time.Nanosecond) },
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			cluster := testnats.StartCluster(t, 3)
			rig := newCrashRigAs(t, cluster.Servers[0].URL(), cluster.Servers[0].URL(), crashRigOptions{takeoverRecovery: true})
			const previous, holder, role = "ses_recovery_deadline_previous", "ses_recovery_deadline_holder", "recovery-deadline-reason"
			rig.gone(previous)
			grantRoleClaim(t, rig.away, previous, role, "previous-process", false)
			setTakeoverFaults(t, rig.cfg(), takeoverFaultSet{
				skipClaimHandover: func(r string) bool { return r == role },
			})
			rig.relayed(holder, answerDone)
			rig.claim(rig.mux, holder, role)
			live, err := rig.harness.registry.RoleClaim(t.Context(), role)
			if err != nil {
				t.Fatalf("read the claim that follows %s: %v", previous, err)
			}
			claimed := time.UnixMilli(live.ClaimedAt)
			deadline, err := currentRecoveryDeadline(t.Context(), rig.cfg(), role, previous, live, row.storedAt(claimed))
			if row.wantPreClaimEnd {
				if err == nil || !strings.Contains(err.Error(), "before") {
					t.Fatalf("the frame before every claim has deadline=%s, err=%v; want a distinct pre-claim end", deadline, err)
				}
				return
			}
			want := claimed.Add(takeoverRecoveryWindow)
			if err != nil || !deadline.Equal(want) {
				t.Fatalf("the following claim gives deadline=%s, err=%v; want %s", deadline, err, want)
			}
		})
	}
}

func TestRecoveryCopiesAtAndPastDeadlineUseTheExpiryPath(t *testing.T) {
	t.Parallel()
	const role = "recovery-boundary"
	claimedAt := time.Date(2026, time.December, 2, 0, 0, 0, 0, time.UTC)
	deadline := claimedAt.Add(takeoverRecoveryWindow)
	data, err := json.Marshal(contracts.Envelope{
		EventID:       "evt_recovery_boundary",
		Topic:         contracts.RoleTopicPrefix + role,
		DedupeKey:     "recovery-boundary",
		SourceSession: "ses_recovery_sender",
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name   string
		stored time.Time
	}{
		{"stored exactly at the deadline", deadline},
		{"stored 76 minutes after the claim", claimedAt.Add(76 * time.Minute)},
	} {
		t.Run(row.name, func(t *testing.T) {
			stored := bus.StoredMessage{Sequence: 1, Data: data, Time: row.stored, RecoveryDeadline: deadline}
			if !stored.RecoveryDeadline.Equal(claimedAt.Add(takeoverRecoveryWindow)) {
				t.Fatalf("the stored copy recovery deadline is %s, want %s", stored.RecoveryDeadline, claimedAt.Add(takeoverRecoveryWindow))
			}
			verdict := judgeKeptRoleCopy(listenerDeliveryHandlerConfig{}, role, "ses_recovery_holder",
				session.SessionEntry{Capabilities: []string{"btw"}}, stored, keptCopyClaim{},
				func() time.Time { return row.stored }, func(string, string) bool { return false })
			if verdict.step != keptCopyDeadLetter || verdict.drop.reason != deadLetterExpired {
				t.Fatalf("the boundary copy verdict is %+v, want an expired copy with a dead letter", verdict)
			}
		})
	}
}

func TestRecoveryRetryLeavesAnEndedCopyUndelivered(t *testing.T) {
	t.Parallel()
	rig, _ := newRecoveryCrashRig(t)
	const previous, holder, role = "ses_recovery_retry_previous", "ses_recovery_retry_holder", "recovery-retry"
	rig.gone(previous)
	grantRoleClaim(t, rig.away, previous, role, "previous-process", false)
	rig.relayed(holder, answerDone)
	rig.claim(rig.mux, holder, role)

	cfg := rig.cfg()
	cfg.keepRecoveryPublish = func(ctx context.Context, subject string, item contracts.Envelope, msgID string, _ time.Time) (bus.StoredAck, error) {
		return rig.harness.client.PublishRecoveryCopy(ctx, subject, item, msgID, time.Now().Add(-time.Nanosecond))
	}
	storedAt := time.Now()
	frame := contracts.Envelope{
		EventID:   "evt_recovery_retry",
		Topic:     contracts.RoleTopicPrefix + role,
		DedupeKey: contracts.RoleForwardDedupePrefix + "recovery-retry",
		IssuedAt:  storedAt.Add(-lateFrameAge).UnixMilli(),
	}
	if withdrawn, err := lateFrameWithdrawn(t.Context(), cfg, frame, 1, storedAt, role, previous); !errors.Is(err, errRecoveryCopyEnded) || withdrawn {
		t.Fatalf("the retry settled an ended copy as withdrawn=%t, err=%v; want an ended-copy error", withdrawn, err)
	}
}

func TestRecoveryRetryReportsAFrameBeforeEveryClaim(t *testing.T) {
	t.Parallel()
	rig, _ := newRecoveryCrashRig(t)
	const previous, holder, role = "ses_recovery_preclaim_previous", "ses_recovery_preclaim_holder", "recovery-retry-preclaim"
	rig.gone(previous)
	grantRoleClaim(t, rig.away, previous, role, "previous-process", false)
	rig.relayed(holder, answerDone)
	rig.claim(rig.mux, holder, role)
	live, err := rig.harness.registry.RoleClaim(t.Context(), role)
	if err != nil {
		t.Fatalf("read the claim: %v", err)
	}
	storedAt := time.UnixMilli(live.ClaimedAt).Add(-roleKeepWindow - streamClockAllowance - time.Nanosecond)
	frame := contracts.Envelope{
		EventID:   "evt_recovery_retry_preclaim",
		Topic:     contracts.RoleTopicPrefix + role,
		DedupeKey: contracts.RoleForwardDedupePrefix + "recovery-retry-preclaim",
		IssuedAt:  storedAt.Add(-lateFrameAge).UnixMilli(),
	}
	withdrawn, err := lateFrameWithdrawn(t.Context(), rig.cfg(), frame, 1, storedAt, role, previous)
	if !errors.Is(err, errRecoveryCopyBeforeEveryClaim) || withdrawn {
		t.Fatalf("the retry before every claim returned withdrawn=%t, err=%v; want its distinct pre-claim error", withdrawn, err)
	}
}

func TestRecoveryRetryStandingNamesAFrameBeforeEveryClaim(t *testing.T) {
	t.Parallel()
	rig, _ := newRecoveryCrashRig(t)
	const previous, holder, role = "ses_recovery_standing_previous", "ses_recovery_standing_holder", "recovery-retry-standing-preclaim"
	rig.gone(previous)
	grantRoleClaim(t, rig.away, previous, role, "previous-process", false)
	rig.relayed(holder, answerDone)
	rig.claim(rig.mux, holder, role)
	live, err := rig.harness.registry.RoleClaim(t.Context(), role)
	if err != nil {
		t.Fatalf("read the claim: %v", err)
	}
	storedAt := time.UnixMilli(live.ClaimedAt).Add(-roleKeepWindow - streamClockAllowance - time.Nanosecond)
	item := contracts.Envelope{
		EventID:   "evt_recovery_standing_preclaim",
		Topic:     contracts.RoleTopicPrefix + role,
		DedupeKey: "recovery-retry-standing-preclaim",
		IssuedAt:  storedAt.Add(-lateFrameAge).UnixMilli(),
	}
	forwarded := item
	forwarded.DedupeKey = contracts.RoleForwardDedupePrefix + item.DedupeKey
	subject := contracts.LegacyAgentSubject(previous)
	ack, err := rig.harness.client.PublishStoredAck(t.Context(), subject, forwarded, bus.ForwardMsgID(item.DedupeKey, subject))
	if err != nil {
		t.Fatalf("store the retry frame: %v", err)
	}
	readAt := func(readSubject string, sequence uint64, actual time.Time) time.Time {
		if readSubject == subject && sequence == ack.Sequence {
			return storedAt
		}
		return rig.storedAt(readSubject, sequence, actual)
	}
	rig.cfg().takeoverFaults.storedAt.Store(&readAt)
	t.Cleanup(func() {
		original := rig.storedAt
		rig.cfg().takeoverFaults.storedAt.Store(&original)
	})
	recorder := httptest.NewRecorder()
	send := roleSend{
		w: recorder,
		record: &requestRecord{
			logger:  rig.cfg().logger,
			line:    "listener publish",
			laneKey: "topic",
			lane:    item.Topic,
			item:    &item,
		},
		d:       rig.deps,
		ctx:     t.Context(),
		role:    role,
		holder:  previous,
		shown:   roles.Resolution{Holder: previous},
		item:    item,
		arrived: time.Now(),
	}
	_, withdrawn, answered := send.standing(t.Context(), ack.Sequence)
	if !answered || withdrawn {
		t.Fatalf("the retry standing verdict is answered=%t, withdrawn=%t; want an answered delivery failure", answered, withdrawn)
	}
	var failure listenerwire.RoleSendFailure
	if err := json.Unmarshal(recorder.Body.Bytes(), &failure); err != nil || recorder.Code != http.StatusGatewayTimeout ||
		failure.Reason != string(sendDeliveryFailed) || failure.Error != "the frame was stored before every claim's copy window" {
		t.Fatalf("the retry standing answer is %d %s; want 504 delivery_failed naming the frame before every claim's copy window", recorder.Code, recorder.Body.String())
	}
}

func TestRecoveryDoesNotDeliverFromAnUncommittedClaim(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name               string
		releaseBeforeClaim bool
	}{
		{"losing preparation only", true},
		{"losing preparation beside the committed claim", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig, _ := newRecoveryCrashRig(t)
			const previous, losing, nextHolder, role = "ses_receipt_previous", "ses_receipt_losing", "ses_receipt_next", "receipt-bound"
			rig.gone(previous)
			const instance = "process-of-the-previous-holder"
			grantRoleClaim(t, rig.away, previous, role, instance, false)
			wantForward := rig.sendTo(previous, role, 1, "unread forward")
			rig.relayed(losing, answerDone)
			setTakeoverFaults(t, rig.cfg(), takeoverFaultSet{
				beforeClaimTry: func(_, _ string) error {
					return errors.New("stop after preparation and before the claim write")
				},
			})
			if got := rig.claimThrough(rig.mux, losing, role, ""); got.Code == http.StatusOK {
				t.Fatalf("the stopped claim returned %d: %s", got.Code, got.Body.String())
			}
			if got := rig.holder(role); got != previous {
				t.Fatalf("the stopped claim replaced %s with %s", previous, got)
			}
			rig.onlyRecord(role, previous)
			setTakeoverFaults(t, rig.cfg(), takeoverFaultSet{
				skipClaimHandover: func(r string) bool { return r == role },
			})
			if tc.releaseBeforeClaim {
				rig.release(previous, role, instance)
			}
			next := rig.relayed(nextHolder, answerDone)
			rig.claim(rig.mux, nextHolder, role)
			rig.sweep(rig.cfg(), role)

			// The sweep is synchronous; check the stored copies before waiting for relay receipts.
			if tc.releaseBeforeClaim {
				crashRequireOneEach(t, "copies made by a preparation whose claim did not take effect", rig.kept(role), nil)
			}
			marker := rig.sendTo(nextHolder, role, 1, "new holder receives current messages")
			want := marker
			if !tc.releaseBeforeClaim {
				want = append(wantForward, marker...)
			}
			frames := crashAwaitEvents(t, next, want, nil, "the new holder's receipts")
			got := make([]string, len(frames))
			for i, frame := range frames {
				got[i] = frame.item.EventID
			}
			crashRequireOneEach(t, "the new holder's deliveries", got, want)
		})
	}
}

// A bound preparation that lost its claim can be in flight for only the claim request budget and
// the stream-clock allowance. After that, its record neither blocks its former holder's frames
// nor needs another takeover pass. The frame in each row was stored just before the losing
// preparation and the later claim is an edge claim, which writes no recovery binding.
func TestRecoveryLosingPreparationExpiresWithoutBinding(t *testing.T) {
	t.Parallel()
	for _, route := range []struct {
		name string
		run  func(t *testing.T, rig *crashRig, role, previous, eventID string)
	}{
		{
			name: "relay",
			run: func(t *testing.T, rig *crashRig, role, previous, eventID string) {
				rig.relayed(previous, answerDone)
				rig.awaitStored(bus.KeptRoleSubject(role), eventID, "the relay's ordinary copy after the losing preparation expired")
			},
		},
		{
			name: "retry",
			run: func(t *testing.T, rig *crashRig, role, previous, eventID string) {
				stored, err := rig.harness.client.LastStoredMessage(t.Context(), contracts.LegacyAgentSubject(previous))
				if err != nil {
					t.Fatalf("read the retry frame: %v", err)
				}
				frame, err := readRoleFrame(stored.Data)
				if err != nil {
					t.Fatalf("read the retry frame: %v", err)
				}
				item := frame.envelope()
				item.IssuedAt = stored.Time.Add(-lateFrameAge).UnixMilli()
				withdrawn, err := lateFrameWithdrawn(t.Context(), rig.cfg(), item, stored.Sequence, stored.Time, role, previous)
				if err != nil || withdrawn {
					t.Fatalf("the retry after the losing preparation expired returned withdrawn=%t, err=%v; want its ordinary copy to stand", withdrawn, err)
				}
				rig.awaitStored(bus.KeptRoleSubject(role), eventID, "the retry's ordinary copy after the losing preparation expired")
			},
		},
	} {
		t.Run(route.name, func(t *testing.T) {
			cluster := testnats.StartCluster(t, 3)
			rig := newCrashRigAs(t, cluster.Servers[0].URL(), cluster.Servers[0].URL(), crashRigOptions{takeoverRecovery: true})
			const previous, loser, edgeHolder, role = "ses_recovery_expired_previous", "ses_recovery_expired_loser", "ses_recovery_expired_edge", "recovery-expired-losing-preparation"
			rig.gone(previous)
			grantRoleClaim(t, rig.away, previous, role, "previous-process", false)
			eventID := rig.lateForward(previous, role, "frame stored before the losing preparation")
			rig.relayed(loser, answerDone)
			setTakeoverFaults(t, rig.cfg(), takeoverFaultSet{
				beforeClaimTry: func(_, _ string) error {
					return errors.New("leave the preparation without a claim")
				},
			})
			if got := rig.claimThrough(rig.mux, loser, role, ""); got.Code == http.StatusOK {
				t.Fatalf("the losing preparation returned %d: %s", got.Code, got.Body.String())
			}
			records, err := rig.harness.client.TakeoverRecords(t.Context(), role)
			if err != nil {
				t.Fatalf("read the losing preparation: %v", err)
			}
			if len(records) != 1 || !records[0].Record.Bound {
				t.Fatalf("the losing preparation records are %+v, want one bound record", records)
			}
			setTakeoverFaults(t, rig.cfg(), takeoverFaultSet{})
			if _, err := rig.harness.registry.SetRole(edgeHolder, "edge-machine", role, false); err != nil {
				t.Fatalf("write the later edge claim: %v", err)
			}
			rig.clock.advance(sendRequestBudget + streamClockAllowance + time.Nanosecond)
			rig.sweep(rig.cfg(), role)
			records, err = rig.harness.client.TakeoverRecords(t.Context(), role)
			if err != nil {
				t.Fatalf("read the finished losing preparation: %v", err)
			}
			if len(records) != 1 || !records[0].Record.Finished {
				t.Fatalf("the losing preparation records are %+v, want its only record finished", records)
			}
			route.run(t, rig, role, previous, eventID)
		})
	}
}

// A record is prepared before every conditional claim write. One that loses its write has no
// binding, but it must not keep a later, committed claim from resolving the relay or retry path.
func TestRecoveryLosingPreparationDoesNotBlockLaterCommittedClaim(t *testing.T) {
	t.Parallel()
	for _, route := range []struct {
		name string
		run  func(t *testing.T, rig *crashRig, holder *sessionStandIn, role, previous string, deadline time.Time)
	}{
		{
			name: "relay",
			run: func(t *testing.T, rig *crashRig, holder *sessionStandIn, role, previous string, _ time.Time) {
				eventID := rig.lateForward(previous, role, "the relay copies through the committed claim")
				rig.awaitStored(bus.KeptRoleSubject(role), eventID, "the relay's recovery copy")
				frames := crashAwaitEvents(t, holder, []string{eventID}, crashKeptCopy, "the holder's relay recovery receipt")
				if len(frames) != 1 || frames[0].item.EventID != eventID {
					t.Fatalf("the relay recovery receipt is %+v; want %s once", frames, eventID)
				}
			},
		},
		{
			name: "retry",
			run: func(t *testing.T, rig *crashRig, _ *sessionStandIn, role, previous string, deadline time.Time) {
				storedAt := time.Now()
				frame := contracts.Envelope{
					EventID:   "evt_recovery_retry_losing_preparation",
					Topic:     contracts.RoleTopicPrefix + role,
					DedupeKey: contracts.RoleForwardDedupePrefix + "retry-losing-preparation",
					IssuedAt:  storedAt.Add(-lateFrameAge).UnixMilli(),
				}
				withdrawn, err := lateFrameWithdrawn(t.Context(), rig.cfg(), frame, 1, storedAt, role, previous)
				if err != nil || withdrawn {
					t.Fatalf("the retry beside a committed claim returned withdrawn=%t, err=%v; want its recovery copy to stand", withdrawn, err)
				}
				rig.awaitStored(bus.KeptRoleSubject(role), frame.EventID, "the retry's recovery copy")
				stored, err := rig.harness.client.LastStoredMessage(t.Context(), bus.KeptRoleSubject(role))
				if err != nil {
					t.Fatalf("read the retry's recovery copy: %v", err)
				}
				if !stored.RecoveryDeadline.Equal(deadline) {
					t.Fatalf("the retry's recovery deadline is %s, want the committed claim deadline %s", stored.RecoveryDeadline, deadline)
				}
			},
		},
	} {
		t.Run(route.name, func(t *testing.T) {
			cluster := testnats.StartCluster(t, 3)
			rig := newCrashRigAs(t, cluster.Servers[0].URL(), cluster.Servers[0].URL(), crashRigOptions{takeoverRecovery: true})
			const previous, loser, committedHolder, liveHolder, role = "ses_recovery_losing_previous", "ses_recovery_losing_try", "ses_recovery_losing_committed", "ses_recovery_losing_live", "recovery-losing-preparation"
			rig.relayed(previous, answerDone)
			rig.claim(rig.mux, previous, role)
			waitFor(t, "the initial holder's claim", func() bool {
				claim, err := rig.harness.registry.RoleClaim(t.Context(), role)
				return err == nil && claim.HolderSessionID == previous
			})
			rig.relayed(loser, answerDone)
			setTakeoverFaults(t, rig.cfg(), takeoverFaultSet{
				beforeClaimTry: func(_, _ string) error {
					return errors.New("leave the preparation without a claim")
				},
			})
			if got := rig.claimThrough(rig.mux, loser, role, ""); got.Code == http.StatusOK {
				t.Fatalf("the losing claim returned %d: %s", got.Code, got.Body.String())
			}
			records, err := rig.harness.client.TakeoverRecords(t.Context(), role)
			if err != nil {
				t.Fatalf("list the losing preparation: %v", err)
			}
			if len(records) != 1 || !records[0].Record.Bound {
				t.Fatalf("the losing preparation records are %+v, want one bound record", records)
			}
			losingAttempt, takeover := bus.TakeoverAttempt(records[0].Subject)
			if !takeover {
				t.Fatalf("the losing preparation subject is %q; want a takeover record", records[0].Subject)
			}
			if _, committed, err := rig.harness.registry.TakeoverClaim(t.Context(), role, losingAttempt, previous); err != nil || committed {
				t.Fatalf("the losing preparation binding is committed=%t, err=%v; want no committed claim", committed, err)
			}
			setTakeoverFaults(t, rig.cfg(), takeoverFaultSet{})

			rig.relayed(committedHolder, answerDone)
			rig.claim(rig.mux, committedHolder, role)
			committed, err := rig.harness.registry.RoleClaim(t.Context(), role)
			if err != nil {
				t.Fatalf("read the committed claim: %v", err)
			}
			if committed.HolderSessionID != committedHolder || committed.TakeoverPrevious != previous {
				t.Fatalf("the committed claim is %+v; want %s taking over from %s", committed, committedHolder, previous)
			}
			records, err = rig.harness.client.TakeoverRecords(t.Context(), role)
			if err != nil {
				t.Fatalf("list the losing preparation and committed claim: %v", err)
			}
			var sawLosing, sawCommitted bool
			for _, record := range records {
				attempt, takeover := bus.TakeoverAttempt(record.Subject)
				if !takeover {
					t.Fatalf("the recovery record subject is %q; want a takeover record", record.Subject)
				}
				claim, bound, err := rig.harness.registry.TakeoverClaim(t.Context(), role, attempt, previous)
				if err != nil {
					t.Fatalf("read recovery binding for %s: %v", record.Subject, err)
				}
				if attempt == losingAttempt {
					if bound {
						t.Fatalf("the losing preparation %s is bound to %+v; want no claim", record.Subject, claim)
					}
					sawLosing = true
					continue
				}
				if bound && claim.HolderSessionID == committedHolder && claim.ClaimedAt == committed.ClaimedAt {
					sawCommitted = true
				}
			}
			if !sawLosing || !sawCommitted {
				t.Fatalf("the recovery records are %+v; want the losing preparation and %s's committed claim", records, committedHolder)
			}

			receiver := rig.relayed(liveHolder, answerDone)
			rig.claim(rig.mux, liveHolder, role)
			live, err := rig.harness.registry.RoleClaim(t.Context(), role)
			if err != nil {
				t.Fatalf("read the later live claim: %v", err)
			}
			if live.HolderSessionID != liveHolder || live.TakeoverPrevious != committedHolder {
				t.Fatalf("the later live claim is %+v; want %s taking over from %s", live, liveHolder, committedHolder)
			}
			wantDeadline := time.UnixMilli(committed.ClaimedAt).Add(takeoverRecoveryWindow)
			if deadline, err := currentRecoveryDeadline(t.Context(), rig.cfg(), role, previous, live, time.Now()); err != nil || !deadline.Equal(wantDeadline) {
				t.Fatalf("the later committed claim has deadline=%s, err=%v; want %s despite the losing preparation", deadline, err, wantDeadline)
			}
			route.run(t, rig, receiver, role, previous, time.UnixMilli(committed.ClaimedAt).Add(takeoverRecoveryWindow))
		})
	}
}

// A listener that wrote a takeover record with recovery off leaves no binding mark on that
// record. A listener that turns recovery on while the record is still live copies its unread
// frames as an ordinary takeover instead of treating the missing mark as proof the claim failed.
func TestRecoveryCopiesACommittedRecordWrittenWithoutBinding(t *testing.T) {
	t.Parallel()
	rig := newCrashRig(t)
	const previous, nextHolder, role = "ses_recovery_unbound_previous", "ses_recovery_unbound_next", "recovery-unbound"
	rig.gone(previous)
	grantRoleClaim(t, rig.away, previous, role, "previous-process", false)
	sent := rig.sendTo(previous, role, 1, "unread before the setting turns on")
	setTakeoverFaults(t, rig.harness.config, takeoverFaultSet{
		skipClaimHandover: func(r string) bool { return r == role },
	})
	next := rig.relayed(nextHolder, answerDone)
	rig.claim(rig.mux, nextHolder, role)
	if record := rig.onlyRecord(role, previous); record.Bound {
		t.Fatalf("the takeover record written while recovery was off is %+v; want no binding mark", record)
	}

	cfg := rig.cfg()
	cfg.takeoverRecovery = true
	rig.sweep(cfg, role)
	frames := crashAwaitEvents(t, next, sent, crashKeptCopy, "the next holder's copy of the unbound takeover record")
	got := make([]string, len(frames))
	for i, frame := range frames {
		got[i] = frame.item.EventID
	}
	crashRequireOneEach(t, "the next holder's deliveries", got, sent)

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	stored, err := rig.harness.client.LastStoredMessage(ctx, bus.KeptRoleSubject(role))
	if err != nil {
		t.Fatalf("read the copied recovery message: %v", err)
	}
	if !stored.RecoveryDeadline.IsZero() {
		t.Fatalf("the recovery copy written without a binding mark has deadline %s; want no deadline", stored.RecoveryDeadline)
	}
}

// A relay that sees a frame from P1 after B and then C took its role must bind that copy to P1's
// committed takeover record. The live claim names B, so it cannot supply P1's deadline.
func TestRecoveryRelayCopyUsesTheInitialTakeoverDeadlineAcrossAChain(t *testing.T) {
	t.Parallel()
	rig, _ := newRecoveryCrashRig(t)
	const previous, middle, current, role = "ses_recovery_chain_p1", "ses_recovery_chain_b", "ses_recovery_chain_c", "recovery-chain"
	rig.relayed(previous, answerDone)
	rig.claim(rig.mux, previous, role)
	setTakeoverFaults(t, rig.harness.config, takeoverFaultSet{
		skipClaimHandover: func(r string) bool { return r == role },
	})
	rig.relayed(middle, answerDone)
	rig.claim(rig.mux, middle, role)
	record := rig.onlyRecord(role, previous)
	if !record.Bound {
		t.Fatalf("the takeover record of %s from %s is %+v; want its recovery binding mark", role, previous, record)
	}
	claim, err := rig.harness.registry.RoleClaim(t.Context(), role)
	if err != nil {
		t.Fatalf("read P1's claim: %v", err)
	}
	rig.relayed(current, answerDone)
	rig.claim(rig.mux, current, role)

	eventID := rig.lateForward(previous, role, "a P1 forward copied by its relay after C takes the role")
	rig.awaitStored(bus.KeptRoleSubject(role), eventID, "the relay's takeover copy")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	stored, err := rig.harness.client.LastStoredMessage(ctx, bus.KeptRoleSubject(role))
	if err != nil {
		t.Fatalf("read the relay's recovery copy: %v", err)
	}
	want := time.UnixMilli(claim.ClaimedAt).Add(takeoverRecoveryWindow)
	if !stored.RecoveryDeadline.Equal(want) {
		t.Fatalf("the relay's copy deadline is %s; want P1's takeover deadline %s", stored.RecoveryDeadline, want)
	}
}

// A claim's conditional write commits on the broker and its reply never reaches the listener, so
// the claim route cannot tell that the claim it made stands. The winning claim remains the recovery
// copy's deadline after its holder is replaced.
func TestRecoveryDeadlineStaysWithTheCommittedClaimWhoseReplyWasLost(t *testing.T) {
	t.Parallel()
	recoveryDeadlineAfterLostClaimReply(t)
}

// recoveryDeadlineAfterLostClaimReply loses the winning claim's reply and then replaces that
// winner. Its stored recovery copy must retain the claim's broker timestamp.
func recoveryDeadlineAfterLostClaimReply(t *testing.T) {
	t.Helper()
	rig, _ := newRecoveryCrashRig(t)
	const (
		previous    = "ses_recovery_previous"
		winner      = "ses_recovery_winner"
		replacement = "ses_recovery_replacement"
		role        = "recovery-deadline"
	)
	rig.gone(previous)
	grantRoleClaim(t, rig.away, previous, role, "previous-process", false)
	before, err := rig.harness.registry.RoleClaim(t.Context(), role)
	if err != nil {
		t.Fatalf("read %s before the winning claim: %v", role, err)
	}
	rig.gone(winner)

	// The winner's route is the owning listener's, with a registry of its own whose connection
	// passes a proxy: once the try's takeover record is stored, the proxy holds every server reply
	// on that connection, so the claim write reaches the broker and its reply does not reach the
	// route.
	proxy := testnats.StartProxy(t, rig.url)
	t.Cleanup(proxy.Restore)
	proxied := testnats.Connect(t, proxy.URL())
	t.Cleanup(proxied.Close)
	winnerRegistry, err := store.Open(t.Context(), proxied, store.WithReplicas(1), store.WithClock(rig.clock.Now))
	if err != nil {
		t.Fatalf("open the winner's registry: %v", err)
	}
	waitForRegistry(t, winnerRegistry)
	winnerDeps := *rig.deps
	winnerDeps.registry = winnerRegistry
	winnerRoutes := http.NewServeMux()
	registerV1Routes(winnerRoutes, &winnerDeps, "gone-machine", rig.cfg().logger)
	var freeze sync.Once
	setTakeoverFaults(t, rig.cfg(), takeoverFaultSet{
		beforeClaimTry: func(r, p string) error {
			if r == role && p == previous {
				freeze.Do(proxy.FreezeServerReplies)
			}
			return nil
		},
		skipClaimHandover: func(r string) bool { return r == role },
	})
	lost := rig.claimThrough(winnerRoutes, winner, role, "winner-process")
	proxy.Restore()
	if lost.Code == http.StatusOK {
		t.Fatalf("the winning claim answered 200 %s; want an answer that cannot say the claim stands, its write's reply having been held", lost.Body.String())
	}
	var won store.RoleClaim
	waitFor(t, "the owning listener to read the winner's committed claim", func() bool {
		claim, err := rig.harness.registry.RoleClaim(t.Context(), role)
		won = claim
		return err == nil && claim.HolderSessionID == winner
	})
	if won.Revision <= before.Revision || won.ClientInstanceID != "winner-process" {
		t.Fatalf("the claim after the lost reply is %+v after revision %d; want the winner's committed claim", won, before.Revision)
	}
	claimedAt := time.UnixMilli(won.ClaimedAt)
	if distance := time.Since(claimedAt); distance < -time.Minute || distance > time.Minute {
		t.Fatalf("the committed claim is stamped %s, %s from the broker's clock; want within one minute", claimedAt, distance)
	}
	winnerRecord := rig.onlyRecord(role, previous)

	late := rig.lateForward(previous, role, "a forward stored inside the winner's hour")
	lateSeq := rig.seqOn(contracts.LegacyAgentSubject(previous), late)
	lateStoredAt := claimedAt.Add(50 * time.Minute)
	storedAt := func(subject string, seq uint64, at time.Time) time.Time {
		if seq == lateSeq {
			return lateStoredAt
		}
		return rig.storedAt(subject, seq, at)
	}
	rig.cfg().takeoverFaults.storedAt.Store(&storedAt)
	t.Cleanup(func() {
		original := rig.storedAt
		rig.cfg().takeoverFaults.storedAt.Store(&original)
	})

	next := rig.relayed(replacement, answerDone)
	rig.claim(rig.mux, replacement, role)
	if holder := rig.holder(role); holder != replacement {
		t.Fatalf("the next holder's claim names %q, want %s", holder, replacement)
	}
	if record := rig.onlyRecord(role, previous); record.ClaimedAt != winnerRecord.ClaimedAt {
		t.Fatalf("the record from %s after the next claim is %+v, want the winner's record %+v", previous, record, winnerRecord)
	}
	deadline := claimedAt.Add(takeoverRecoveryWindow)
	for range 2 {
		rig.sweep(rig.cfg(), role)
	}
	rig.idle(rig.cfg(), role)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	stored, err := rig.harness.client.LastStoredMessage(ctx, bus.KeptRoleSubject(role))
	if err != nil {
		t.Fatalf("read the sweep's recovery copy: %v", err)
	}
	if !stored.RecoveryDeadline.Equal(deadline) {
		t.Fatalf("the sweep's recovery copy deadline is %s; want the winning claim deadline %s", stored.RecoveryDeadline, deadline)
	}
	frames := crashAwaitEvents(t, next, []string{late}, crashKeptCopy, "the next holder's receipt of the recovery copy")
	got := make([]string, len(frames))
	for i, frame := range frames {
		got[i] = frame.item.EventID
	}
	crashRequireOneEach(t, "the next holder's deliveries", got, []string{late})
}

func TestTakeoverRecoveryRolloutAndRollbackKeepOneIsolatedStream(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	client, err := bus.ConnectOwningStream(cluster.URLs(), bus.WithReplicas(3))
	if err != nil {
		t.Fatalf("connect the isolated three-replica recovery stream: %v", err)
	}
	t.Cleanup(client.Close)
	const role = "recovery-rollout-rollback"
	item := contracts.Envelope{
		EventID:       "evt_recovery_rollout_rollback",
		Topic:         contracts.RoleTopicPrefix + role,
		DedupeKey:     "recovery-rollout-rollback",
		SourceSession: "ses_recovery_rollout_sender",
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	oldWriter, err := client.PublishStoredAck(ctx, bus.KeptRoleSubject(role), item, "old-writer-copy")
	if err != nil {
		t.Fatalf("the writes-disabled writer stores its ordinary copy: %v", err)
	}
	oldCopy, err := client.NextStoredMessage(ctx, bus.KeptRoleSubject(role), oldWriter.Sequence)
	if err != nil {
		t.Fatalf("read the writes-disabled copy: %v", err)
	}
	if !oldCopy.RecoveryDeadline.IsZero() {
		t.Fatalf("the writes-disabled copy has recovery deadline %s, want no new metadata", oldCopy.RecoveryDeadline)
	}
	deadline := time.Now().Add(-time.Second)
	newWriter, err := client.PublishRecoveryCopy(ctx, bus.KeptRoleSubject(role), item, "new-writer-copy", deadline)
	if err != nil {
		t.Fatalf("the enabled writer stores its bounded copy: %v", err)
	}
	bounded, err := client.NextStoredMessage(ctx, bus.KeptRoleSubject(role), newWriter.Sequence)
	if err != nil {
		t.Fatalf("read the enabled writer's copy: %v", err)
	}
	if !bounded.RecoveryDeadline.Equal(deadline.Truncate(time.Millisecond)) {
		t.Fatalf("the enabled copy deadline is %s, want %s", bounded.RecoveryDeadline, deadline.Truncate(time.Millisecond))
	}
	rollbackReader := listenerDeliveryHandlerConfig{takeoverRecovery: false}
	verdict := judgeKeptRoleCopy(rollbackReader, role, "ses_recovery_rollout_holder",
		session.SessionEntry{Capabilities: []string{"btw"}}, bounded, keptCopyClaim{},
		time.Now, func(string, string) bool { return false })
	if verdict.step != keptCopyDeadLetter {
		t.Fatalf("the writes-disabled compatible reader gives the bounded copy verdict %+v, want expiry without forwarding", verdict)
	}
	t.Logf("R17 rollout/rollback: old writer deadline=%s, new writer deadline=%s, rollback reader step=%d", oldCopy.RecoveryDeadline, bounded.RecoveryDeadline, verdict.step)
}
