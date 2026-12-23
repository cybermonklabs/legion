package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A takeover's copy of the previous holder's unread role messages keeps Envoy's at-least-once
// contract when a listener stops between two of its steps, when a pass runs again or beside
// another, and when a forward to the previous holder is stored late: in every row each role
// message of the takeover reaches the session the row names, and the kept lane holds one copy of
// it. Each row is a listener of its own over a stream of its own (crashRig), and forces its fault
// through the takeover copy's test seams (setTakeoverFaults) or the listener's clock.
//
// Rows 6 and 13 are the controls. A build with no takeover copy never moves a message off the
// previous holder's own consumer, so in row 6 the first holder reads its messages there when it
// takes the role back; and it writes no takeover record, so in row 13 the lane's readers read the
// kept lane alone. Every other row is a case: such a build gives the role's next holder none of the
// messages, and it has no seam to force a row's fault, so a row that waits for its seam fails there.
func TestATakeoverCopyThatStopsOrRunsAgainLosesNothing(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		run  func(*testing.T)
	}{
		{"1 a listener stopped after the claim write leaves the copy to the next sweep", crashStoppedAfterTheClaimWrite},
		{"1b a record whose claim never landed leaves the holder that kept the role its own messages", crashRecordWhoseClaimNeverLanded},
		{"1c an older pass paused before its last write leaves a newer takeover of the holder to copy", crashOlderPassPausedBeforeItsLastWrite},
		{"2 a pass stopped after its first copy is gone on from and the lane holds one copy of each", crashPassStoppedAfterItsFirstCopy},
		{"3 two listeners copying one takeover at once leave one copy of each", crashTwoListenersCopyAtOnce},
		{"4 a release before any pass leaves the copy to the sweep for the next holder", crashReleasedBeforeAnyPass},
		{"4 the reaper deleting the claim before any pass leaves the copy to the sweep for the next holder", crashReapedBeforeAnyPass},
		{"5 a kept copy forwarded to the previous holder and not read reaches the new holder", crashKeptCopyForwardedAndNotRead},
		{"6 control a role taken back from a holder that read none of the copies reaches the first holder", crashRoleTakenBack},
		{"7 a claim that met a concurrent claim's write takes over from that claim's holder too", crashConcurrentClaims},
		{"7b a claim that meets a conflict at every try answers 503 and writes nothing", crashConflictAtEveryTry},
		{"8 a copied forward reaches the new holder with one forward prefix", crashCopiedForwardHasOnePrefix},
		{"9 passes past roleKeepScanMax go on from the record's sequence across a restart", crashPassesAcrossARestart},
		{"10 a release while the record is unfinished and a late forward still reach the next holder", crashReleaseWhileUnfinished},
		{"10b a forward whose resolution is past the fence resolves again and goes to the new holder", crashForwardPastTheFence},
		{"11 a forward stored after the claim's first pass is copied by the next pass", crashForwardStoredAfterTheFirstPass},
		{"12 every listener down past the hour after the takeover and the next sweep still copies", crashListenersDownPastTheHour},
		{"12b a forward stored inside the hour after the takeover is copied by the next pass, and the pass past the hour ends the record", crashForwardInsideTheHour},
		{"12d a record is held and copies a forward stored 55m after the takeover and ends only past its hour", crashRecordHeldToItsLastHour},
		{"12c a claim that meets a renewal at every try leaves the holder that kept the role its own messages", crashRenewalAtEveryTry},
		{"13 control a takeover record ahead of a kept copy changes nothing the lane's readers read", crashRecordAheadOfAKeptCopy},
		{"14 a role taken back before the previous holder's relay ran reaches both sessions", crashTakenBackBeforeItsRelayRan},
		{"15 a previous holder's relay of the release before reaches both sessions", crashRelayOfTheReleaseBefore},
		{"16 a role taken back reaches the previous holder through the copy of the new holder's frame", crashTakeBackReachesThePreviousHolder},
		{"17 the take-back copy is the same event under a dedupe key of its own", crashTakeBackCopyIsTheSameEvent},
		{"18 control the new holder receives a copy once, not twice", crashCopyReachesTheNewHolderOnce},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			row.run(t)
		})
	}
}

func crashStoppedAfterTheClaimWrite(t *testing.T) {
	rig := newCrashRig(t)
	const a, b, role = "ses_cr1_a", "ses_cr1_b", "cr1"
	rig.gone(a)
	rig.claim(rig.away, a, role)
	sent := rig.sendTo(a, role, 3, "for the holder that stops")
	next := rig.relayed(b, answerDone)
	setTakeoverFaults(t, rig.harness.config, takeoverFaultSet{skipClaimHandover: func(r string) bool { return r == role }})
	rig.claim(rig.mux, b, role)
	if kept := rig.kept(role); len(kept) != 0 {
		t.Fatalf("role %s's kept lane holds %v after a claim whose listener stopped before its pass; want nothing copied yet", role, kept)
	}
	if frames := rig.throughHandover(next, b, role); len(frames) != 0 {
		t.Fatalf("the new holder %s received %v before the sweep, after a claim whose listener stopped before its pass; want nothing", b, frameEvents(frames))
	}
	rig.sweep(rig.cfg(), role)
	crashAwaitEvents(t, next, sent, nil, "the new holder, from the sweep's pass of the takeover record")
}

func crashRecordWhoseClaimNeverLanded(t *testing.T) {
	rig := newCrashRig(t)
	const a, b, role = "ses_cr1b_a", "ses_cr1b_b", "cr1b"
	keeper := rig.relayed(a, crashAnswerReceived)
	rig.claim(rig.mux, a, role)
	sent := rig.sendTo(a, role, 3, "for the holder that keeps the role")
	crashAwaitEvents(t, keeper, sent, nil, "the holder's own frames, each answered received alone")
	rig.relayed(b, answerDone)
	setTakeoverFaults(t, rig.harness.config, takeoverFaultSet{beforeClaimTry: func(r, previous string) error {
		if r == role && previous == a {
			return errors.New("the listener stopped after the takeover record and before the claim write")
		}
		return nil
	}})
	if recorder := rig.claimThrough(rig.mux, b, role, ""); recorder.Code == http.StatusOK {
		t.Fatalf("%s's claim answered 200 %s; want a claim stopped before its write, which writes nothing", b, recorder.Body.String())
	}
	if holder := rig.holder(role); holder != a {
		t.Fatalf("role %s's claim names %q after a claim that stopped before its write; want %s, which kept it", role, holder, a)
	}
	if records := rig.records(role, a); len(records) == 0 {
		t.Errorf("the stream holds no takeover record of %s from %s; want the one the try wrote before it stopped", role, a)
	}
	crashKeptByItsHolder(t, rig, keeper, a, role, sent)
}

func crashKeptByItsHolder(t *testing.T, rig *crashRig, standIn *sessionStandIn, holder, role string, sent []string) {
	t.Helper()
	agent := contracts.LegacyAgentSubject(holder)
	for i := range 3 {
		rig.sweep(rig.cfg(), role)
		if kept := rig.kept(role); len(kept) != 0 {
			t.Fatalf("after sweep %d role %s's kept lane holds %v; want no copy while its claim names %s", i+1, role, kept, holder)
		}
		if events := rig.events(agent); !slices.Equal(events, sent) {
			t.Fatalf("after sweep %d %s's own subject holds %v; want its three role messages alone, %v", i+1, holder, events, sent)
		}
	}
	standIn.close()
	awaitNoRelaySubscriber(t, rig.url, holder)
	awaitSessionConsumerStored(t, rig.lane, holder)
	back := startSessionStandIn(t, rig.url, holder, answerDone)
	rig.register(rig.mux, holder, "epoch-2")
	crashAwaitEvents(t, back, sent, nil, holder+", back and holding the role, from its own consumer")
}

const crashOlderClaimAge = 72 * time.Hour

func crashOlderPassPausedBeforeItsLastWrite(t *testing.T) {
	rig := newCrashRig(t)
	const a, b, c, role = "ses_cr1c_a", "ses_cr1c_b", "ses_cr1c_c", "cr1c"
	rig.gone(a)
	rig.gone(b)
	rig.claim(rig.away, a, role)
	rig.sendTo(a, role, 3, "before the older takeover")
	paused, resume := make(chan struct{}), make(chan struct{})
	var pauseOnce, resumeOnce sync.Once
	resumeOlder := func() { resumeOnce.Do(func() { close(resume) }) }
	setTakeoverFaults(t, rig.harness.config, takeoverFaultSet{
		skipClaimHandover: func(r string) bool { return r == role },
		beforeRecordWrite: func(r, previous string, _ uint64, finished bool) {
			if r != role || previous != a || !finished {
				return
			}
			first := false
			pauseOnce.Do(func() { first = true; close(paused) })
			if first {
				<-resume
			}
		},
	})
	rig.clock.advance(-crashOlderClaimAge)
	rig.claim(rig.away, b, role)
	rig.clock.advance(crashOlderClaimAge)
	olderDone := make(chan struct{})
	go func() {
		defer close(olderDone)
		sweepOnce(rig.ctx, rig.cfg())
	}()
	t.Cleanup(func() {
		resumeOlder()
		testwait.Receive(t, "the older pass's sweep ending at the row's end", olderDone)
	})
	testwait.Receive(t, "the older takeover's pass reaching the write that marks its record finished", paused)
	rig.claim(rig.away, a, role)
	after := rig.sendTo(a, role, 3, "after the older pass stopped")
	next := rig.relayed(c, answerDone)
	rig.claim(rig.mux, c, role)
	resumeOlder()
	testwait.Receive(t, "the older pass's sweep ending once its write went on", olderDone)
	records := rig.records(role, a)
	finished, open := 0, 0
	for _, record := range records {
		if record.Finished {
			finished++
		} else {
			open++
		}
	}
	if finished != 1 || open != 1 {
		t.Fatalf("the takeover records of %s from %s are %+v; want the older one finished and the newer one open, each on its own subject", role, a, records)
	}
	rig.sweep(rig.cfg(), role)
	crashAwaitEvents(t, next, after, nil, "the newer holder, from the newer record's passes")
}

func crashPassStoppedAfterItsFirstCopy(t *testing.T) {
	rig := newCrashRig(t)
	const a, b, role = "ses_cr2_a", "ses_cr2_b", "cr2"
	rig.gone(a)
	rig.claim(rig.away, a, role)
	sent := rig.sendTo(a, role, 3, "copied across a stop")
	second := rig.seqOn(contracts.LegacyAgentSubject(a), sent[1])
	next := rig.relayed(b, answerDone)
	var stoppedAt atomic.Uint64
	setTakeoverFaults(t, rig.harness.config, takeoverFaultSet{beforeCopy: func(r, _ string, frameSeq uint64) error {
		if r == role && frameSeq == second && stoppedAt.CompareAndSwap(0, frameSeq) {
			return errors.New("the listener stopped after the pass's first copy")
		}
		return nil
	}})
	rig.claim(rig.mux, b, role)
	crashAwaitEvents(t, next, sent[:1], nil, "the new holder, from the pass that stopped after its first copy")
	if got := stoppedAt.Load(); got != second {
		t.Fatalf("the pass stopped at sequence %d; want the second message's, %d", got, second)
	}
	if kept := rig.kept(role); !slices.Equal(kept, sent[:1]) {
		t.Fatalf("role %s's kept lane holds %v after the pass that stopped; want the first message alone, %v", role, kept, sent[:1])
	}
	rig.sweep(rig.cfg(), role)
	crashAwaitEvents(t, next, sent[1:], nil, "the new holder, from the next pass")
	crashRequireOneEach(t, "role "+role+"'s kept lane", rig.kept(role), sent)
}

func crashTwoListenersCopyAtOnce(t *testing.T) {
	rig := newCrashRig(t)
	const a, b, role = "ses_cr3_a", "ses_cr3_b", "cr3"
	rig.gone(a)
	rig.claim(rig.away, a, role)
	sent := rig.sendTo(a, role, 3, "copied by two listeners")
	first := rig.seqOn(contracts.LegacyAgentSubject(a), sent[0])
	next := rig.relayed(b, answerDone)
	var arrived, written atomic.Int32
	ctx, cancel := context.WithCancel(rig.ctx)
	t.Cleanup(cancel)
	both := make(chan struct{})
	var bothOnce sync.Once
	setTakeoverFaults(t, rig.harness.config, takeoverFaultSet{
		skipClaimHandover: func(r string) bool { return r == role },
		beforeCopy: func(r, _ string, frameSeq uint64) error {
			if r == role && frameSeq == first {
				if arrived.Add(1) >= 2 {
					bothOnce.Do(func() { close(both) })
				}
				select {
				case <-both:
				case <-ctx.Done():
				}
			}
			return nil
		},
		beforeRecordWrite: func(r, previous string, _ uint64, _ bool) {
			if r == role && previous == a {
				written.Add(1)
			}
		},
	})
	rig.claim(rig.mux, b, role)
	other := rig.anotherListener()
	var sweeps sync.WaitGroup
	for _, cfg := range []listenerDeliveryHandlerConfig{rig.cfg(), other} {
		sweeps.Go(func() { sweepOnce(ctx, cfg) })
	}
	t.Cleanup(func() {
		cancel()
		testwait.Returns(t, "the two listeners' sweeps returning once the row ended them", sweeps.Wait)
	})
	testwait.Eventually(t, "both listeners' passes writing the record", func() bool { return written.Load() >= 2 })
	if got := arrived.Load(); got != 2 {
		t.Fatalf("the two listeners' passes reached the first copy %d times; want 2, together", got)
	}
	crashRequireOneEach(t, "role "+role+"'s kept lane", rig.kept(role), sent)
	crashAwaitEvents(t, next, sent, nil, "the new holder")
}

func crashEndedBeforeAnyPass(t *testing.T, row, instance string, end func(rig *crashRig, standIn *sessionStandIn, holder, role string)) {
	rig := newCrashRig(t)
	a, b, c, role := "ses_cr"+row+"_a", "ses_cr"+row+"_b", "ses_cr"+row+"_c", "cr"+row
	rig.gone(a)
	rig.claim(rig.away, a, role)
	sent := rig.sendTo(a, role, 3, "for the role's next holder")
	standIn := rig.relayed(b, answerDone)
	var skip atomic.Bool
	skip.Store(true)
	setTakeoverFaults(t, rig.harness.config, takeoverFaultSet{skipClaimHandover: func(r string) bool { return r == role && skip.Load() }})
	if recorder := rig.claimThrough(rig.mux, b, role, instance); recorder.Code != http.StatusOK {
		t.Fatalf("%s claims %s: status %d %s; want 200", b, role, recorder.Code, recorder.Body.String())
	}
	end(rig, standIn, b, role)
	if holder := rig.holder(role); holder != "" {
		t.Fatalf("role %s's claim names %q; want none once %s's claim ended", role, holder, b)
	}
	skip.Store(false)
	rig.sweep(rig.cfg(), role)
	crashRequireOneEach(t, "role "+role+"'s kept lane", rig.kept(role), sent)
	next := rig.relayed(c, answerDone)
	rig.claim(rig.mux, c, role)
	crashAwaitEvents(t, next, sent, nil, "the role's next holder")
}

func crashReleasedBeforeAnyPass(t *testing.T) {
	const instance = "process-of-the-new-holder"
	crashEndedBeforeAnyPass(t, "4r", instance, func(rig *crashRig, _ *sessionStandIn, holder, role string) {
		rig.release(holder, role, instance)
	})
}

func crashReapedBeforeAnyPass(t *testing.T) {
	crashEndedBeforeAnyPass(t, "4p", "", func(rig *crashRig, standIn *sessionStandIn, holder, role string) {
		standIn.close()
		if recorder := rig.send(rig.mux, http.MethodDelete, "/v1/sessions/"+holder, ""); recorder.Code != http.StatusOK {
			rig.t.Fatalf("DELETE /v1/sessions/%s: status %d %s", holder, recorder.Code, recorder.Body.String())
		}
		testwait.Eventually(rig.t, holder+" read as not live", func() bool {
			_, state := rig.harness.sessions.Lookup(holder)
			return state != session.Live
		})
		if claimed := rig.holder(role); claimed != holder {
			rig.t.Fatalf("role %s's claim names %q after %s deregistered; want %s, for the reaper to delete", role, claimed, holder, holder)
		}
		ageRoleClaim(rig.t, rig.deps, role, 2*session.LiveWindow)
		isAlive := func(sessionID string) bool {
			return roleHolderMayBeLive(rig.harness.config.logger, rig.harness.config.clk(), rig.harness.sessions, sessionID)
		}
		if sweep, err := rig.harness.registry.ReapRoleClaims(rig.ctx, isAlive, rig.harness.sessions.TTL(), session.LiveWindow); err != nil || sweep.Reaped != 1 {
			rig.t.Fatalf("reap the role claims = %+v, %v; want role %s's claim deleted", sweep, err, role)
		}
	})
}

func crashKeptCopyForwardedAndNotRead(t *testing.T) {
	rig := newCrashRig(t)
	const a, b, role = "ses_cr5_a", "ses_cr5_b", "cr5"
	kept := rig.publish(role, "kept while no session holds the role")
	if kept.status != http.StatusAccepted || !kept.Kept {
		t.Fatalf("publish to the unclaimed role %s: status %d %s; want 202 kept", role, kept.status, kept.raw)
	}
	waitForKeptRoleMessage(t, rig.harness.client, role, kept.EventID)
	rig.gone(a)
	rig.claim(rig.away, a, role)
	forwarded := rig.awaitStored(contracts.LegacyAgentSubject(a), kept.EventID, "the claim's handover forwarding the kept copy to "+a)
	if forwarded.item.KeptAt == nil {
		t.Fatalf("the message on %s's own subject carries no kept_at; want the kept lane's forward of the kept copy", a)
	}
	next := rig.relayed(b, answerDone)
	rig.claim(rig.mux, b, role)
	crashAwaitEvents(t, next, []string{kept.EventID}, nil, "the new holder, handed the kept message the previous holder was forwarded and did not read")
}

func crashRoleTakenBack(t *testing.T) {
	rig := newCrashRig(t)
	const a, b, role = "ses_cr6_a", "ses_cr6_b", "cr6"
	first := rig.relayed(a, crashAnswerReceived)
	rig.claim(rig.mux, a, role)
	agent := contracts.LegacyAgentSubject(a)
	sent := make([]string, 0, 3)
	for i := range 3 {
		item := rig.onLane(role, fmt.Sprintf("on the role lane %d", i+1))
		rig.awaitStored(agent, item.EventID, "the role lane's forward to "+a)
		sent = append(sent, item.EventID)
	}
	crashAwaitEvents(t, first, sent, nil, a+"'s frames, each answered received alone")
	first.close()
	awaitNoRelaySubscriber(t, rig.url, a)
	rig.gone(b)
	rig.claim(rig.away, b, role)
	rig.idle(rig.cfg(), role)
	t.Logf("%s's own subject holds %v", b, rig.events(contracts.LegacyAgentSubject(b)))
	awaitSessionConsumerStored(t, rig.lane, a)
	back := startSessionStandIn(t, rig.url, a, answerDone)
	rig.register(rig.mux, a, "epoch-2")
	awaitAcked(t, rig.consumers, a, rig.seqOn(agent, sent[len(sent)-1]))
	rig.claim(rig.mux, a, role)
	crashAwaitEvents(t, back, sent, nil, a+", which took the role back")
	rig.idle(rig.cfg(), role)
	held := rig.events(agent)
	for i := range 5 {
		rig.sweep(rig.cfg(), role)
		if now := rig.events(agent); len(now) != len(held) {
			t.Fatalf("after sweep %d %s's own subject holds %d messages, %v; want the %d it held once it had each of the three, %v", i+1, a, len(now), now, len(held), held)
		}
	}
}

func crashConcurrentClaims(t *testing.T) {
	rig := newCrashRig(t)
	const a, b, c, role = "ses_cr7_a", "ses_cr7_b", "ses_cr7_c", "cr7"
	rig.gone(a)
	rig.claim(rig.away, a, role)
	fromA := rig.sendTo(a, role, 1, "for the first holder")
	rig.gone(b)
	next := rig.relayed(c, answerDone)
	var reads atomic.Int32
	cRead, bLanded := make(chan struct{}), make(chan struct{})
	landed := sync.OnceFunc(func() { close(bLanded) })
	setTakeoverFaults(t, rig.harness.config, takeoverFaultSet{beforeClaimTry: func(r, previous string) error {
		if r == role && previous == a && reads.Add(1) == 1 {
			close(cRead)
			<-bLanded
		}
		return nil
	}})
	cAnswer := make(chan *httptest.ResponseRecorder, 1)
	go func() { cAnswer <- rig.claimThrough(rig.mux, c, role, "") }()
	t.Cleanup(func() {
		landed()
		testwait.Receive(t, c+"'s claim answering at the row's end", cAnswer)
	})
	testwait.Receive(t, c+"'s claim reaching its write, having read "+a, cRead)
	rig.claim(rig.away, b, role)
	fromB := rig.sendTo(b, role, 1, "for the holder between")
	landed()
	answer := testwait.Receive(t, c+"'s claim answering once "+b+"'s write landed", cAnswer)
	cAnswer <- answer
	if answer.Code != http.StatusOK {
		t.Fatalf("%s's claim: status %d %s; want 200", c, answer.Code, answer.Body.String())
	}
	if holder := rig.holder(role); holder != c {
		t.Fatalf("role %s's claim names %q; want %s, whose write landed last", role, holder, c)
	}
	if records := rig.records(role, b); len(records) == 0 {
		t.Fatalf("the stream holds no takeover record of %s from %s; want the one %s's second try wrote", role, b, c)
	}
	crashAwaitEvents(t, next, append(fromA, fromB...), nil, c+", handed what "+a+" and "+b+" were sent")
}

func crashConflictAtEveryTry(t *testing.T) {
	routeClock := clocktest.New(time.Now())
	rig := newCrashRig(t, crashRouteClock(routeClock))
	const a, b, role = "ses_cr7b_a", "ses_cr7b_b", "cr7b"
	rig.gone(a)
	rig.claim(rig.away, a, role)
	rig.relayed(b, answerDone)
	tries, failed, held, release := rig.renewEveryTry(role)
	recorder := rig.claimPastItsBudget(routeClock, b, role, held, release)
	t.Logf("the claim made %d tries and answered %d (Retry-After %q): %s", tries.Load(), recorder.Code, recorder.Header().Get("Retry-After"), strings.TrimSpace(recorder.Body.String()))
	if recorder.Code != http.StatusServiceUnavailable || recorder.Header().Get("Retry-After") != "1" {
		t.Fatalf("%s's claim: status %d, Retry-After %q, body %s; want 503 with Retry-After: 1", b, recorder.Code, recorder.Header().Get("Retry-After"), recorder.Body.String())
	}
	if err := failed.Load(); err != nil {
		t.Fatalf("a renewal before a try failed: %v", *err)
	}
	if got := tries.Load(); got < 2 {
		t.Fatalf("the claim made %d tries; want it to read and write again after each conflict", got)
	}
	if holder := rig.holder(role); holder != a {
		t.Fatalf("role %s's claim names %q; want %s, since the claim wrote nothing", role, holder, a)
	}
	interest, err := rig.harness.registry.Get(rig.ctx, b)
	if err != nil {
		t.Fatalf("read %s's record: %v", b, err)
	}
	if slices.Contains(interest.Topics, contracts.RoleTopicPrefix+role) {
		t.Fatalf("%s's record follows %v; want no topic of role %s, which the claim did not take", b, interest.Topics, role)
	}
}

func crashCopiedForwardHasOnePrefix(t *testing.T) {
	rig := newCrashRig(t)
	const a, b, role = "ses_cr8_a", "ses_cr8_b", "cr8"
	rig.gone(a)
	rig.claim(rig.away, a, role)
	answer := rig.publish(role, "itself a forward")
	if answer.status != http.StatusOK || answer.Holder != a {
		t.Fatalf("publish to %s: status %d %s; want 200 stored for %s", role, answer.status, answer.raw, a)
	}
	want := roleForwardDedupePrefix + answer.DedupeKey
	if stored := rig.awaitStored(contracts.LegacyAgentSubject(a), answer.EventID, "the forward to "+a); stored.item.DedupeKey != want {
		t.Fatalf("the message on %s's own subject carries dedupe key %q; want the forward's %q", a, stored.item.DedupeKey, want)
	}
	next := rig.relayed(b, answerDone)
	rig.claim(rig.mux, b, role)
	frames := crashAwaitEvents(t, next, []string{answer.EventID}, nil, "the new holder")
	copied := roleForwardDedupePrefix + bus.PublishDedupePrefix
	for _, frame := range frames {
		key := frame.item.DedupeKey
		if frame.item.EventID == answer.EventID && (!strings.HasPrefix(key, copied) || key == want || strings.Count(key, roleForwardDedupePrefix) != 1) {
			t.Errorf("the new holder received event %s under dedupe key %q; want the copy's own key after one forward mark, %q…, not the message's %q", answer.EventID, key, copied, want)
		}
	}
}

func crashPassesAcrossARestart(t *testing.T) {
	const scanMax = 5
	rig := newCrashRig(t, crashKeptScanMax(scanMax))
	const a, b, role = "ses_cr9_a", "ses_cr9_b", "cr9"
	rig.gone(a)
	rig.claim(rig.away, a, role)
	const toSession = 2*scanMax + 3
	rig.storeToSession(a, toSession)
	sent := rig.sendTo(a, role, 3, "behind the session's own messages")
	held := rig.stored(contracts.LegacyAgentSubject(a))
	if len(held) != toSession+len(sent) {
		t.Fatalf("%s's own subject holds %d messages; want %d", a, len(held), toSession+len(sent))
	}
	wantNext := held[scanMax-1].seq + 1
	next := rig.relayed(b, answerDone)
	var writes atomic.Int32
	var firstNext atomic.Uint64
	stopped, gone := make(chan struct{}), make(chan struct{})
	var goneOnce sync.Once
	t.Cleanup(func() { goneOnce.Do(func() { close(gone) }) })
	setTakeoverFaults(t, rig.harness.config, takeoverFaultSet{beforeRecordWrite: func(r, previous string, next uint64, _ bool) {
		if r != role || previous != a {
			return
		}
		switch writes.Add(1) {
		case 1:
			firstNext.Store(next)
		case 2:
			close(stopped)
			<-gone
		}
	}})
	rig.claim(rig.mux, b, role)
	testwait.Receive(t, "the claim's handover reaching its second pass's record write, where its listener stops", stopped)
	if got := firstNext.Load(); got != wantNext {
		t.Errorf("the first pass wrote its record at sequence %d; want %d, past the %d messages it read", got, wantNext, scanMax)
	}
	if record := rig.onlyRecord(role, a); record.Next != wantNext {
		t.Errorf("the takeover record on the stream names sequence %d; want %d, where the first pass stopped", record.Next, wantNext)
	}
	restarted := rig.anotherListener()
	ctx, cancel := context.WithCancel(rig.ctx)
	swept := make(chan struct{})
	go func() {
		defer close(swept)
		sweepOnce(ctx, restarted)
	}()
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "the restarted listener's sweep returning once the row ended it", swept)
	})
	crashAwaitEvents(t, next, sent, nil, "the new holder, from the restarted listener's passes")
}

func crashReleaseWhileUnfinished(t *testing.T) {
	rig := newCrashRig(t)
	const a, b, c, role = "ses_cr10_a", "ses_cr10_b", "ses_cr10_c", "cr10"
	const instance = "process-of-the-new-holder"
	rig.gone(a)
	rig.claim(rig.away, a, role)
	sent := rig.sendTo(a, role, 3, "before the release")
	rig.relayed(b, answerDone)
	var failing atomic.Bool
	failing.Store(true)
	var refused atomic.Int32
	setTakeoverFaults(t, rig.harness.config, takeoverFaultSet{floorRead: func(previous string) error {
		if previous == a && failing.Load() {
			refused.Add(1)
			return errors.New("the read of the previous holder's consumer failed")
		}
		return nil
	}})
	if recorder := rig.claimThrough(rig.mux, b, role, instance); recorder.Code != http.StatusOK {
		t.Fatalf("%s claims %s: status %d %s; want 200", b, role, recorder.Code, recorder.Body.String())
	}
	testwait.Eventually(t, "the claim's pass meeting the failed read", func() bool { return refused.Load() > 0 })
	rig.release(b, role, instance)
	late := rig.lateForward(a, role, "stored after the release")
	failing.Store(false)
	rig.sweep(rig.cfg(), role)
	all := append(slices.Clone(sent), late)
	crashRequireOneEach(t, "role "+role+"'s kept lane", rig.kept(role), all)
	next := rig.relayed(c, answerDone)
	rig.claim(rig.mux, c, role)
	crashAwaitEvents(t, next, all, nil, "the role's next holder")
}

func crashForwardPastTheFence(t *testing.T) {
	rig := newCrashRig(t)
	const a, b, role = "ses_cr10b_a", "ses_cr10b_b", "cr10b"
	rig.gone(a)
	rig.claim(rig.away, a, role)
	next := rig.relayed(b, answerDone)
	const blocker = "holds the previous holder's queue"
	held, release := rig.holdForward(blocker)
	rig.onLane(role, blocker)
	testwait.Receive(t, "the first forward to "+a+" starting", held)
	target := rig.onLane(role, "waits in the previous holder's queue")
	testwait.Eventually(t, "the second forward queued behind the first", func() bool {
		return rig.cfg().roleForwards.outstanding() == 2
	})
	rig.clock.advance(roleKeepWindow - roleWakeInterval + time.Minute)
	rig.claim(rig.mux, b, role)
	release()
	rig.awaitStored(contracts.LegacyAgentSubject(b), target.EventID, "the waiting forward, resolved again, on the new holder's own subject")
	crashAwaitEvents(t, next, []string{target.EventID}, nil, "the new holder")
	if slices.Contains(rig.events(contracts.LegacyAgentSubject(a)), target.EventID) {
		t.Fatalf("%s's own subject holds event %s; want it stored for the new holder alone", a, target.EventID)
	}
}

func crashForwardStoredAfterTheFirstPass(t *testing.T) {
	rig := newCrashRig(t)
	const a, b, role = "ses_cr11_a", "ses_cr11_b", "cr11"
	rig.gone(a)
	rig.claim(rig.away, a, role)
	first := rig.sendTo(a, role, 1, "before the takeover")
	next := rig.relayed(b, answerDone)
	const waiting = "waits in the previous holder's queue"
	held, release := rig.holdForward(waiting)
	target := rig.onLane(role, waiting)
	testwait.Receive(t, "the forward to "+a+" starting and waiting", held)
	rig.claim(rig.mux, b, role)
	crashAwaitEvents(t, next, first, nil, "the new holder, from the claim's first pass")
	release()
	rig.awaitStored(contracts.LegacyAgentSubject(a), target.EventID, "the waiting forward stored on "+a+"'s own subject after the first pass")
	rig.sweep(rig.cfg(), role)
	crashAwaitEvents(t, next, []string{target.EventID}, nil, "the new holder, from the next pass")
}

func crashListenersDownPastTheHour(t *testing.T) {
	rig := newCrashRig(t)
	const a, b, role = "ses_cr12_a", "ses_cr12_b", "cr12"
	rig.gone(a)
	rig.claim(rig.away, a, role)
	sent := rig.sendTo(a, role, 3, "while every listener is down")
	next := rig.relayed(b, answerDone)
	setTakeoverFaults(t, rig.harness.config, takeoverFaultSet{skipClaimHandover: func(r string) bool { return r == role }})
	rig.clock.advance(-2 * roleKeepWindow)
	rig.claim(rig.mux, b, role)
	rig.clock.advance(2 * roleKeepWindow)
	if kept := rig.kept(role); len(kept) != 0 {
		t.Fatalf("role %s's kept lane holds %v while no listener ran a pass; want nothing", role, kept)
	}
	if records := rig.records(role, a); len(records) != 1 || rig.clock.Now().Sub(time.UnixMilli(records[0].ClaimedAt)) <= roleKeepWindow {
		t.Errorf("the takeover records of %s from %s are %+v; want one whose claim is more than %s ago", role, a, records, roleKeepWindow)
	}
	up := rig.anotherListener()
	rig.sweep(up, role)
	crashAwaitEvents(t, next, sent, nil, "the new holder, from the sweep of the listener that is up again")
}

func crashForwardInsideTheHour(t *testing.T) {
	rig := newCrashRig(t)
	const a, b, role = "ses_cr12b_a", "ses_cr12b_b", "cr12b"
	rig.gone(a)
	rig.claim(rig.away, a, role)
	first := rig.sendTo(a, role, 1, "before the takeover")
	next := rig.relayed(b, answerDone)
	rig.claim(rig.mux, b, role)
	crashAwaitEvents(t, next, first, nil, "the new holder, from the claim's own pass")
	rig.idle(rig.cfg(), role)
	rig.clock.advance(roleKeepWindow - 5*time.Minute)
	late := rig.lateForward(a, role, "stored 55 minutes after the takeover")
	rig.sweep(rig.cfg(), role)
	crashAwaitEvents(t, next, []string{late}, nil, "the new holder, from the next pass")
	if record := rig.onlyRecord(role, a); record.Finished {
		t.Fatalf("the record %+v is finished inside its hour", record)
	}
	rig.clock.advance(10 * time.Minute)
	rig.sweep(rig.cfg(), role)
	ended := rig.onlyRecord(role, a)
	if !ended.Finished {
		t.Fatalf("the record %+v is not finished by the pass past its hour", ended)
	}
	rig.clock.advance(roleWakeInterval)
	rig.sweep(rig.cfg(), role)
	if again := rig.onlyRecord(role, a); !again.written.Equal(ended.written) {
		t.Fatalf("a pass after the record ended wrote it again at %s", again.written)
	}
}

type crashRecordWrite struct {
	next     uint64
	finished bool
}

func crashRecordHeldToItsLastHour(t *testing.T) {
	const scanMax = 5
	rig := newCrashRig(t, crashKeptScanMax(scanMax))
	const a, b, role = "ses_cr12d_a", "ses_cr12d_b", "cr12d"
	rig.gone(a)
	rig.claim(rig.away, a, role)
	first := rig.sendTo(a, role, 1, "before the takeover")
	next := rig.relayed(b, answerDone)
	var mu sync.Mutex
	var writes []crashRecordWrite
	setTakeoverFaults(t, rig.harness.config, takeoverFaultSet{
		skipClaimHandover: func(r string) bool { return r == role },
		beforeRecordWrite: func(r, previous string, n uint64, finished bool) {
			if r == role && previous == a {
				mu.Lock()
				writes = append(writes, crashRecordWrite{next: n, finished: finished})
				mu.Unlock()
			}
		},
	})
	const sinceClaim = 10 * time.Minute
	rig.clock.advance(-sinceClaim)
	rig.claim(rig.mux, b, role)
	rig.clock.advance(sinceClaim)
	rig.sweep(rig.cfg(), role)
	crashAwaitEvents(t, next, first, nil, "the new holder, from the record's first pass")
	record := rig.onlyRecord(role, a)
	if record.Finished {
		t.Fatalf("the record %+v is finished by a pass that started inside its hour", record)
	}
	rig.sweep(rig.cfg(), role)
	if again := rig.onlyRecord(role, a); !again.written.Equal(record.written) {
		t.Fatalf("a pass that found nothing new, %s after the record's last write, wrote it again at %s; want no write before takeoverRecordRefresh", again.written.Sub(record.written), again.written)
	}
	for i := range 3 {
		rig.clock.advance(takeoverRecordRefresh)
		rig.sweep(rig.cfg(), role)
		again := rig.onlyRecord(role, a)
		if again.Finished {
			t.Fatalf("pass %d after the first, inside the hour, finished the record %+v", i+1, again)
		}
		if !again.written.After(record.written) {
			t.Fatalf("pass %d after the first, takeoverRecordRefresh on, left the record as written at %s; want it written again, so the stream's age limit starts again", i+1, record.written)
		}
		record = again
	}
	late := rig.lateForward(a, role, "stored 55 minutes after the takeover")
	rig.sweep(rig.cfg(), role)
	crashAwaitEvents(t, next, []string{late}, nil, "the new holder, from the pass after the late forward")
	if record := rig.onlyRecord(role, a); record.Finished {
		t.Fatalf("the record %+v is finished inside its hour", record)
	}
	rig.clock.advance(10 * time.Minute)
	rig.storeToSession(a, scanMax+3)
	held := rig.stored(contracts.LegacyAgentSubject(a))
	end := held[len(held)-1].seq + 1
	mu.Lock()
	writes = nil
	mu.Unlock()
	rig.sweep(rig.cfg(), role)
	mu.Lock()
	past := slices.Clone(writes)
	mu.Unlock()
	if len(past) < 2 {
		t.Fatalf("the sweep past the hour wrote the record %d times (%+v); want a pass that did not reach the end and the one that did", len(past), past)
	}
	for i, write := range past[:len(past)-1] {
		if write.finished || write.next >= end {
			t.Fatalf("write %d of the sweep past the hour is %+v; want it unfinished, short of the end at %d", i+1, write, end)
		}
	}
	if last := past[len(past)-1]; !last.finished || last.next != end {
		t.Fatalf("the last write of the sweep past the hour is %+v; want it finished at the end, %d", last, end)
	}
	if record := rig.onlyRecord(role, a); !record.Finished || record.Next != end {
		t.Fatalf("the record on the stream is %+v; want it finished at %d", record, end)
	}
}

func crashRenewalAtEveryTry(t *testing.T) {
	routeClock := clocktest.New(time.Now())
	rig := newCrashRig(t, crashRouteClock(routeClock))
	const a, b, role = "ses_cr12c_a", "ses_cr12c_b", "cr12c"
	keeper := rig.relayed(a, crashAnswerReceived)
	rig.claim(rig.mux, a, role)
	sent := rig.sendTo(a, role, 3, "for the holder that renews")
	crashAwaitEvents(t, keeper, sent, nil, "the holder's own frames, each answered received alone")
	rig.relayed(b, answerDone)
	tries, failed, held, release := rig.renewEveryTry(role)
	recorder := rig.claimPastItsBudget(routeClock, b, role, held, release)
	t.Logf("the claim made %d tries and answered %d (Retry-After %q): %s", tries.Load(), recorder.Code, recorder.Header().Get("Retry-After"), strings.TrimSpace(recorder.Body.String()))
	if recorder.Code != http.StatusServiceUnavailable || recorder.Header().Get("Retry-After") != "1" {
		t.Fatalf("%s's claim: status %d, Retry-After %q, body %s; want 503 with Retry-After: 1", b, recorder.Code, recorder.Header().Get("Retry-After"), recorder.Body.String())
	}
	if err := failed.Load(); err != nil {
		t.Fatalf("a renewal before a try failed: %v", *err)
	}
	if holder := rig.holder(role); holder != a {
		t.Fatalf("role %s's claim names %q; want %s, which renewed it", role, holder, a)
	}
	if records := rig.records(role, a); len(records) < 2 {
		t.Errorf("the stream holds %d takeover records of %s from %s; want one for each try", len(records), role, a)
	}
	setTakeoverFaults(t, rig.harness.config, takeoverFaultSet{})
	crashKeptByItsHolder(t, rig, keeper, a, role, sent)
}

func crashRecordAheadOfAKeptCopy(t *testing.T) {
	rig := newCrashRig(t)
	const a, b, c, role = "ses_cr13_a", "ses_cr13_b", "ses_cr13_c", "cr13"
	const instance = "process-of-the-new-holder"
	rig.gone(a)
	rig.claim(rig.away, a, role)
	fromA := rig.sendTo(a, role, 1, "for the first holder")
	rig.relayed(b, answerDone)
	var skip atomic.Bool
	skip.Store(true)
	setTakeoverFaults(t, rig.harness.config, takeoverFaultSet{skipClaimHandover: func(r string) bool { return r == role && skip.Load() }})
	if recorder := rig.claimThrough(rig.mux, b, role, instance); recorder.Code != http.StatusOK {
		t.Fatalf("%s claims %s: status %d %s; want 200", b, role, recorder.Code, recorder.Body.String())
	}
	rig.release(b, role, instance)
	t.Logf("the takeover records ahead of the kept lane: %+v", rig.records(role, a))
	lane := keptLane{role: role}
	if wakes, err := keptLaneWakesItsRole(rig.ctx, rig.harness.client, lane, 1, rig.cfg().now(), rig.cfg().keptScanBound()); err != nil || wakes {
		t.Fatalf("the wake scan of role %s's kept lane, which holds no copy: %v, %v; want no wake", role, wakes, err)
	}
	kept := rig.publish(role, "kept behind a takeover record")
	if kept.status != http.StatusAccepted || !kept.Kept {
		t.Fatalf("publish to the unclaimed role %s: status %d %s; want 202 kept", role, kept.status, kept.raw)
	}
	waitForKeptRoleMessage(t, rig.harness.client, role, kept.EventID)
	if wakes, err := keptLaneWakesItsRole(rig.ctx, rig.harness.client, lane, 1, rig.cfg().now(), rig.cfg().keptScanBound()); err != nil || !wakes {
		t.Fatalf("the wake scan of role %s's kept lane, which holds the kept copy: %v, %v; want a wake", role, wakes, err)
	}
	cursor, err := rig.harness.client.ReadKeptRoleCursor(rig.ctx, role)
	if err != nil {
		t.Fatalf("read role %s's drain cursor: %v", role, err)
	}
	lead, err := rig.harness.client.NextStoredMessage(rig.ctx, bus.KeptRoleSubject(role), cursor.Cursor.Kept+1)
	if err != nil {
		t.Fatalf("read role %s's kept lane past its cursor %d: %v", role, cursor.Cursor.Kept, err)
	}
	var head contracts.Envelope
	if err := json.Unmarshal(lead.Data, &head); err != nil || head.EventID != kept.EventID || head.DedupeKey != kept.DedupeKey {
		t.Fatalf("the first copy past role %s's cursor is %s (%v); want the kept copy %s under %s", role, lead.Data, err, kept.EventID, kept.DedupeKey)
	}
	skip.Store(false)
	next := rig.relayed(c, answerDone)
	rig.claim(rig.mux, c, role)
	frames := crashAwaitEvents(t, next, []string{kept.EventID}, nil, "the role's next holder")
	frames = append(frames, rig.throughHandover(next, c, role)...)
	known := append(slices.Clone(fromA), kept.EventID)
	for _, frame := range frames {
		if !slices.Contains(known, frame.item.EventID) {
			t.Errorf("the role's next holder received %s (event %q, topic %q); want only role messages: the kept copy and %s's message", frame.msg.Data, frame.item.EventID, frame.item.Topic, a)
		}
	}
}
