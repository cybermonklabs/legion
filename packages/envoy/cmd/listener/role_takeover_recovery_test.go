package main

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
)

func TestRecoveryFrameMustPrecedeTheClaimHour(t *testing.T) {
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

func TestRecoveryDoesNotDeliverFromAnUncommittedClaim(t *testing.T) {
	for _, tc := range []struct {
		name               string
		releaseBeforeClaim bool
	}{
		{"losing preparation only", true},
		{"losing preparation beside the committed claim", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newRecoveryCrashRig(t)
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

// A listener that wrote a takeover record with recovery off leaves no binding mark on that
// record. A listener that turns recovery on while the record is still live copies its unread
// frames as an ordinary takeover instead of treating the missing mark as proof the claim failed.
func TestRecoveryCopiesACommittedRecordWrittenWithoutBinding(t *testing.T) {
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
	rig := newRecoveryCrashRig(t)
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
	want := time.UnixMilli(record.ClaimedAt).Add(takeoverRecoveryWindow)
	if !stored.RecoveryDeadline.Equal(want) {
		t.Fatalf("the relay's copy deadline is %s; want P1's takeover deadline %s", stored.RecoveryDeadline, want)
	}
}

// A claim's conditional write commits on the broker and its reply never reaches the listener, so
// the claim route cannot tell that the claim it made stands. A second listener then reaps that
// claim, or the owning listener replaces it, and the next holder claims the role. The recovery
// deadline of the takeover record the winning claim prepared stays that winning claim's: a forward
// stored inside the winner's hour reaches the next holder when the sweep copies it one minute
// before the winner's deadline, and reaches no holder when the sweep first copies it one minute
// past it. The rows differ only in the winning claim's age when the sweep runs, so a row that
// delivers nothing does so because of the winner's deadline: the next holder's own claim is
// minutes old in every row.
func TestRecoveryDeadlineStaysWithTheCommittedClaimWhoseReplyWasLost(t *testing.T) {
	// Not parallel: the rows each use a single three-server NATS rig.
	for _, row := range []struct {
		name         string
		reaped       bool
		winnerAge    time.Duration
		wantDelivery bool
	}{
		{"reaped by a second listener, a copy one minute before the winner's deadline reaches the next holder", true, 74 * time.Minute, true},
		{"reaped by a second listener, a copy one minute past the winner's deadline reaches no holder", true, 76 * time.Minute, false},
		{"replaced, a copy one minute before the winner's deadline reaches the replacement", false, 74 * time.Minute, true},
		{"replaced, a copy one minute past the winner's deadline reaches no holder", false, 76 * time.Minute, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			recoveryDeadlineAfterLostClaimReply(t, row.reaped, row.winnerAge, row.wantDelivery)
		})
	}
}

// recoveryDeadlineAfterLostClaimReply is one row of
// TestRecoveryDeadlineStaysWithTheCommittedClaimWhoseReplyWasLost. The winning claim is made
// winnerAge before the broker's clock: the row's clock is moved back by winnerAge for the claim
// and forward again after it, and the winner's route writes the claim through a registry on the
// row's clock, so the takeover record and the committed claim both carry that moment. The broker
// stores every message at its own time, so the copies a sweep makes are stored winnerAge after the
// winning claim. The forward the sweep copies reads as stored 50 minutes after the winning claim
// through the listener's store-time seam (takeoverFaultHooks.storedAt), inside the winner's hour.
func recoveryDeadlineAfterLostClaimReply(t *testing.T, reaped bool, winnerAge time.Duration, wantDelivery bool) {
	t.Helper()
	rig := newRecoveryCrashRig(t)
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
	// A second listener of the deployment, with its own connection, caches and registry, runs
	// before the winning claim: a registry restores the claims it finds when it opens and gives
	// each one a session TTL's restart grace (Registry.releaseReadExpiredRoleClaim), and the
	// winning claim is one it then reads as it lands.
	var other listenerDeliveryHarness
	if reaped {
		other = newListenerDeliveryHarnessOn(t, setupPublishTestClient(t),
			session.WithSessionClock(rig.harness.sessionClock.Now))
	}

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
	rig.clock.advance(-winnerAge)
	lost := rig.claimThrough(winnerRoutes, winner, role, "winner-process")
	proxy.Restore()
	rig.clock.advance(winnerAge)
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
	if age := time.Since(claimedAt); age < winnerAge-time.Minute || age > winnerAge+time.Minute {
		t.Fatalf("the committed claim is stamped %s, %s before the broker's clock; want about %s", claimedAt, age, winnerAge)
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
	if reaped {
		// The second listener reaps the winner's claim once the winner's session is gone: the
		// claim's renewal is winnerAge old.
		if deleted := rig.send(rig.mux, http.MethodDelete, "/v1/sessions/"+winner, ""); deleted.Code != http.StatusOK {
			t.Fatalf("delete %s after its lost claim reply: status %d %s", winner, deleted.Code, deleted.Body.String())
		}
		waitFor(t, "the second listener to see the winner gone", func() bool {
			_, state := other.sessions.Lookup(winner)
			return state != session.Live
		})
		isAlive := func(sessionID string) bool {
			return roleHolderMayBeLive(other.config.logger, clock.Real(), other.sessions, sessionID)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		if sweep, err := other.registry.ReapRoleClaims(ctx, isAlive, other.sessions.TTL(), session.LiveWindow); err != nil || sweep.Reaped != 1 {
			t.Fatalf("the second listener reaped %+v, %v; want the winner's claim", sweep, err)
		}
		if holder := rig.holder(role); holder != "" {
			t.Fatalf("the role after the second listener's reap names %q, want no claim before the next holder takes it", holder)
		}
	}
	rig.claim(rig.mux, replacement, role)
	if holder := rig.holder(role); holder != replacement {
		t.Fatalf("the next holder's claim names %q, want %s", holder, replacement)
	}
	if record := rig.onlyRecord(role, previous); record.ClaimedAt != winnerRecord.ClaimedAt {
		t.Fatalf("the record from %s after the next claim is %+v, want the winner's record %+v", previous, record, winnerRecord)
	}
	deadline := claimedAt.Add(75 * time.Minute)
	if now := time.Now(); wantDelivery != now.Before(deadline) {
		t.Fatalf("the sweep starts at %s against the winner's deadline %s; the row's copy must be stored on the side of it the row names", now, deadline)
	}

	for range 2 {
		rig.sweep(rig.cfg(), role)
	}
	rig.idle(rig.cfg(), role)
	if wantDelivery {
		frames := crashAwaitEvents(t, next, []string{late}, crashKeptCopy, "the next holder's receipt of the copy stored before the winner's deadline")
		got := make([]string, len(frames))
		for i, frame := range frames {
			got[i] = frame.item.EventID
		}
		crashRequireOneEach(t, "the next holder's deliveries", got, []string{late})
		return
	}
	if slices.Contains(rig.events(contracts.LegacyAgentSubject(replacement)), late) {
		t.Fatalf("%s's subject holds %s, copied past the winner's deadline %s", replacement, late, deadline)
	}
	next.none(t, 5*time.Second)
}
