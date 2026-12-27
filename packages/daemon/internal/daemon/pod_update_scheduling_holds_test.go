//go:build e2e

package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const schedulingHoldIssue = "SCHED-10"

type schedulingHold struct {
	round         string
	opened, bound time.Time
	row           map[string]any
}

func TestPodUpdateSchedulingHoldsLive(t *testing.T) {
	fixtureenv.Live(t)
	variant := os.Getenv("LEGION_E2E_CASE")
	run, known := map[string]func(*testing.T){
		"gone":       schedulingGoneCase,
		"fallback":   schedulingFallbackCase,
		"restart":    schedulingRestartCase,
		"nearbound":  schedulingNearBoundCase,
		"unanswered": schedulingUnansweredCase,
		"noprocess":  schedulingNoProcessCase,
		"unread":     schedulingUnreadCase,
		"split":      schedulingSplitCase,
		"pause":      schedulingPauseCase,
	}[variant]
	if !known {
		t.Fatalf("LEGION_E2E_CASE is %q, which names no hold variant", variant)
	}
	run(t)
}

func newSchedulingHoldRig(t *testing.T, issueReplacer bool, more ...claim.Role) *schedulingRig {
	roles := append([]claim.Role{schedulingRoles.A, schedulingRoles.B}, more...)
	r := newSchedulingRig(t, issueReplacer, map[string][]claim.Role{schedulingHoldIssue: roles})
	for _, role := range roles {
		if role == schedulingRoles.C && (os.Getenv("LEGION_E2E_CASE") == "nearbound" || os.Getenv("LEGION_E2E_CASE") == "unanswered") {
			continue
		}
		token := r.token(schedulingHoldIssue, role)
		if !r.ready(token, time.Now().Add(12*time.Minute)) {
			t.Fatalf("setup: %s not ready", token)
		}
	}
	r.assertPod(r.token(schedulingHoldIssue, schedulingRoles.A))
	return r
}

func (r *schedulingRig) openHold() schedulingHold {
	round, opened, bound := r.open(schedulingHoldIssue)
	return schedulingHold{round: round, opened: opened, bound: bound, row: r.newRoundRow(schedulingHoldIssue, round, opened, bound)}
}

func (r *schedulingRig) askA(h schedulingHold) map[string]any {
	token := r.token(schedulingHoldIssue, schedulingRoles.A)
	row := r.selectClaim(token, h.round, h.opened, h.bound)
	r.checkAsk(row, h.opened.Add(schedulingLimit))
	r.tell(token, schedulingPlan{Answer: h.round, Report: true})
	return row
}

func (r *schedulingRig) openAsked() schedulingHold {
	r.tell(r.token(schedulingHoldIssue, schedulingRoles.B), schedulingPlan{Turn: "open"})
	h := r.openHold()
	r.askA(h)
	return h
}

func (r *schedulingRig) setUnread(unread bool) {
	r.rt.mu.Lock()
	r.rt.unread[schedulingHoldIssue] = unread
	r.rt.mu.Unlock()
}

func (r *schedulingRig) watchHold(h schedulingHold, kind, crossed string) time.Time {
	start := time.Now().UTC()
	r.require("watch-before-bound/"+kind, start.Before(h.bound), fmt.Sprintf("the watch of the %s hold must start before the bound %s; it started %s",
		kind, h.bound.Format(time.RFC3339Nano), start.Format(time.RFC3339Nano)))
	r.until(h.bound.Add(schedulingLimit+time.Second), func() bool {
		if len(r.schedulerLines(schedulingDecisionLog, h.round)) > 0 || len(r.replacementCalls(schedulingHoldIssue)) > 0 {
			r.failOnce("hold-crossed/"+kind, crossed)
		}
		return false
	})
	return start
}

func (r *schedulingRig) holdPastBound(h schedulingHold, kind string, start time.Time, release func()) {
	if pause, found, err := r.st.OpenPause(r.ctx, r.cfg.Project); err != nil || found {
		r.t.Fatalf("setup: unrelated project pause %+v %v", pause, err)
	}
	r.snapshot(schedulingHoldIssue)
	h.row["holds"] = []map[string]any{{"kind": kind, "startedAt": start, "endedAt": nil, "evidence": "independent claims and real runtime read; snapshots in this cohort"}}
	r.watchHold(h, kind, "replacement decision or runtime call crossed the standing hold")
	r.snapshot(schedulingHoldIssue)
	cleared := time.Now().UTC()
	release()
	h.row["holds"] = []map[string]any{{"kind": kind, "startedAt": start, "endedAt": cleared, "evidence": "fixture established sole hold before setup barrier release, then cleared it"}}
	h.row["dueAtBound"] = true
	h.row["lastHoldClearedAt"] = cleared
	r.decide(h.row, cleared, cleared.Add(schedulingLimit))
	r.completed(h.row)
}

func (r *schedulingRig) removeProcesses(h schedulingHold) runtime.Locator {
	issue := schedulingHoldIssue
	a, b := r.token(issue, schedulingRoles.A), r.token(issue, schedulingRoles.B)
	r.setUnread(true)
	r.tell(b, schedulingPlan{Answer: h.round, Report: true})
	if !r.until(time.Now().Add(time.Minute), func() bool { return r.settled(issue, h.round, "") }) {
		r.t.Fatal("setup: answered processes did not settle before removal")
	}
	usable := *r.stored(a).Locator
	r.endProcess(a)
	r.endProcess(b)
	for _, x := range r.group(issue) {
		if x.Locator != nil || x.State != supervise.StateQueued {
			r.t.Fatal("setup: no-process fixture still records a usable process")
		}
	}
	pod, read := r.rt.real.IssuePod(issue)
	if !read || pod == "" {
		r.t.Fatal("setup: no-process fixture lost its real pod")
	}
	if _, err := r.rt.real.IssuePodDrift(r.ctx, issue, pod, []claim.Role{schedulingRoles.A, schedulingRoles.B}); err != nil {
		r.t.Fatalf("setup: real pod unreadable: %v", err)
	}
	r.setUnread(false)
	return usable
}

func schedulingGoneCase(t *testing.T) {
	r := newSchedulingHoldRig(t, true)
	h := r.openAsked()
	issue := schedulingHoldIssue
	before := r.stored(r.token(issue, schedulingRoles.A))
	known := runtime.Known{Claim: before.Token, Locator: before.Locator}
	if err := r.rt.real.SuspendIssue(r.ctx, issue, issue, func(context.Context) (bool, error) { return true, nil }); err != nil {
		t.Fatal(err)
	}
	r.require("gone-real-read", r.until(time.Now().Add(time.Minute), func() bool { _, err := r.rt.real.PodDrift(r.ctx, known); return errors.Is(err, runtime.ErrPodGone) }), "real runtime must confirm old pod gone")
	r.require("gone-round-ended", r.until(time.Now().Add(schedulingLimit), func() bool {
		for _, x := range r.group(issue) {
			if x.UpdateRound == h.round {
				return false
			}
		}
		return true
	}), "a confirmed gone pod must end the existing round")
	r.require("gone-no-replacement", len(r.calls(issue)) == 0, "gone pod must not trigger a runtime replacement")
	h.row["endedGone"] = true
	r.finish()
}

func schedulingFallbackCase(t *testing.T) {
	r := newSchedulingHoldRig(t, true)
	h := r.openAsked()
	r.removeProcesses(h)
	h.row["endedBeforeBound"] = true
	r.decide(h.row, h.opened, time.Now().Add(schedulingLimit))
	r.require("fallback-by-issue", r.until(time.Now().Add(3*time.Minute), func() bool {
		for _, call := range r.calls(schedulingHoldIssue) {
			if call.Method == "ReplaceIssuePod" && !call.Ended.IsZero() && call.Error == "" {
				return true
			}
		}
		return false
	}), "available issue-level fallback must replace the real pod")
	r.completed(h.row)
	r.finish()
}

func schedulingNoProcessCase(t *testing.T) {
	r := newSchedulingHoldRig(t, false)
	h := r.openAsked()
	a := r.token(schedulingHoldIssue, schedulingRoles.A)
	usable := r.removeProcesses(h)
	r.holdPastBound(h, "noprocess", time.Now().UTC(), func() {
		r.rt.mu.Lock()
		r.rt.awaiting = map[claim.Token]runtime.Locator{a: usable}
		r.rt.mu.Unlock()
		machine, ok := r.sup.Machine(a)
		if !ok {
			t.Fatal("setup: no process-restoration machine")
		}
		if err := machine.Handle(r.ctx, supervise.RequestSpawn{Claim: a, Exempt: true}); !errors.Is(err, runtime.ErrAwaitingPodRound) {
			t.Fatalf("restore the real recorded pod path: %v, want the supported awaiting-round response", err)
		}
		waiting, _ := machine.AwaitsPod()
		if waiting == nil || waiting.Sandbox == nil || supervise.PodRound(waiting.Sandbox.PodUID) != h.round {
			t.Fatal("restored launch records no usable wait on the existing round's real pod")
		}
	})
	r.finish()
}

func schedulingUnreadCase(t *testing.T) {
	r := newSchedulingHoldRig(t, true)
	h := r.openAsked()
	r.setUnread(true)
	r.tell(r.token(schedulingHoldIssue, schedulingRoles.B), schedulingPlan{Answer: h.round, Report: true})
	if !r.until(time.Now().Add(time.Minute), func() bool { return r.settled(schedulingHoldIssue, h.round, "") }) {
		t.Fatal("setup: unread fixture has another answer/turn/report hold")
	}
	for _, x := range r.group(schedulingHoldIssue) {
		if x.Locator == nil || x.Locator.Sandbox == nil || supervise.PodRound(x.Locator.Sandbox.PodUID) != h.round {
			t.Fatal("setup: unread fixture needs usable processes in the round's real pod")
		}
		if _, err := r.rt.real.PodDrift(r.ctx, runtime.Known{Claim: x.Token, Locator: x.Locator}); err != nil {
			t.Fatalf("setup: underlying real pod read failed: %v", err)
		}
		if _, err := r.rt.PodDrift(r.ctx, runtime.Known{Claim: x.Token, Locator: x.Locator}); err == nil {
			t.Fatal("setup: unread fixture did not observe the failed real-pod read")
		}
	}
	r.holdPastBound(h, "unread", time.Now().UTC(), func() { r.setUnread(false) })
	r.finish()
}

func schedulingUnansweredCase(t *testing.T) {
	r := newSchedulingHoldRig(t, true, schedulingRoles.C)
	issue := schedulingHoldIssue
	a, b, c := r.token(issue, schedulingRoles.A), r.token(issue, schedulingRoles.B), r.token(issue, schedulingRoles.C)
	for _, token := range []claim.Token{a, b} {
		r.tell(token, schedulingPlan{Turn: "open"})
	}
	if !r.until(time.Now().Add(time.Minute), func() bool {
		return r.stored(a).State == supervise.StateWorking && r.stored(b).State == supervise.StateWorking
	}) {
		t.Fatal("setup: U's A/B turns did not start")
	}
	h := r.openHold()
	h.row["dueAtBound"] = true
	h.row["onlyUnansweredHold"] = true
	for _, token := range []claim.Token{a, b} {
		r.checkAsk(r.selectClaim(token, h.round, h.opened, h.bound), h.opened.Add(schedulingLimit))
		plan := schedulingPlan{Report: true}
		if token == a {
			plan.Answer = h.round
		}
		r.tell(token, plan)
	}
	if !r.until(time.Now().Add(time.Minute), func() bool {
		for _, token := range []claim.Token{a, b} {
			x := r.stored(token)
			if x.State == supervise.StateWorking || claim.ReadSessionWork(x.ActivityAt, x.LastTurnStart, x.ActivityBackground) != claim.WorkSettled ||
				(token == a) != (x.UpdateSignalledAt != nil) {
				return false
			}
		}
		return true
	}) {
		t.Fatal("setup: U needs settled A answered and B unanswered before C launches")
	}
	r.startInPod(c)
	r.tell(c, schedulingPlan{Turn: "open"})
	ready := r.until(h.bound.Add(-4*time.Minute), func() bool { return r.readyInRound(r.stored(c), h.round) })
	r.require("setup-margin/"+issue, ready && !r.stored(c).LastReady.After(h.bound.Add(-4*time.Minute)) && !time.Now().After(h.bound.Add(-4*time.Minute)),
		"U's C must become ready in the round's pod at least four minutes before the bound")
	if ready {
		row := r.selectClaim(c, h.round, h.opened, h.bound)
		row["replacementHeldByOtherClaim"] = string(b)
		var working supervise.Claim
		turnStarted := r.until(h.bound.Add(-2*time.Minute), func() bool {
			working = r.stored(c)
			return r.readyInRound(working, h.round) && working.State == supervise.StateWorking &&
				!working.LastTurnStart.IsZero() && working.LastTurnStart.After(working.LastTurnEnd) &&
				working.UpdateSignalledAt == nil
		})
		r.snapshot(issue)
		r.require("U-C-turn-started", turnStarted, "C's independent snapshot must show its nonzero working turn before its answer is allowed")
		deadline := r.stored(c).LastReady.Add(schedulingLimit)
		r.checkAsk(row, deadline)
		r.snapshot(issue)
		x := r.stored(c)
		if x.UpdateRound == h.round && x.UpdateTaskedAt != nil {
			r.tell(c, schedulingPlan{Answer: h.round, Report: true})
		} else {
			r.tell(c, schedulingPlan{Report: true})
		}
		settledBeforeMargin := r.until(h.bound.Add(-2*time.Minute), func() bool {
			if !turnStarted || !schedulingTurnSettled(r.stored(c), working) {
				return false
			}
			if !r.settled(issue, h.round, b) {
				return false
			}
			h.row["soleUnansweredSnapshotAt"] = time.Now().UTC()
			r.snapshot(issue)
			return true
		})
		r.require("U-sole-unanswered", settledBeforeMargin, "settled B's missing answer must be U's sole replacement hold after C answers and settles")
		x = r.stored(c)
		r.require("U-answer-margin", settledBeforeMargin && x.UpdateSignalledAt != nil && !x.UpdateSignalledAt.After(h.bound.Add(-2*time.Minute)) &&
			!x.ActivityAt.After(h.bound.Add(-2*time.Minute)) && !time.Now().After(h.bound.Add(-2*time.Minute)),
			"setup: U's C must give its accepted answer and settled report at least two minutes before the bound")
	}
	r.until(h.bound, func() bool {
		for _, line := range r.schedulerLines(schedulingDecisionLog, h.round) {
			if at, ok := schedulingLineTime(line, "decidedAt"); !ok || at.Before(h.bound) {
				r.failOnce("U-no-early-decision", "U decided before its bound while B remained unanswered")
			}
		}
		for _, call := range r.replacementCalls(issue) {
			if call.Started.Before(h.bound) {
				r.failOnce("U-no-early-decision", "U attempted replacement before its bound while B remained unanswered")
			}
		}
		return false
	})
	r.decide(h.row, h.bound, h.bound.Add(schedulingLimit))
	r.require("decided-by-deadline/"+issue, r.until(h.bound.Add(schedulingLimit), func() bool {
		at, ok := r.decidedAt(issue, h.round, h.opened)
		return ok && !at.Before(h.bound) && !at.After(h.bound.Add(schedulingLimit))
	}), "U's replacement decision must come within two minutes of its existing bound")
	r.finish()
}

func schedulingRestartCase(t *testing.T) {
	r := newSchedulingHoldRig(t, true)
	issue := schedulingHoldIssue
	a, b := schedulingRoles.A, schedulingRoles.B
	r.mu.Lock()
	r.publicationHeld = true
	r.mu.Unlock()
	r.tell(r.token(issue, b), schedulingPlan{Turn: "open"})
	h := r.openHold()
	if !r.until(time.Now().Add(schedulingLimit), func() bool {
		return len(r.askRows(issue, h.round, a)) == 1 && len(r.askRows(issue, h.round, b)) == 1
	}) {
		t.Fatal("setup: restart has no committed queued asks")
	}
	oldA := r.askRows(issue, h.round, a)
	oldB := r.askRows(issue, h.round, b)
	for _, pub := range r.publications {
		if strings.Contains(fmt.Sprint(pub), h.round) {
			t.Fatal("setup: ask was published before restart")
		}
	}
	r.quietAgents()
	r.d.stop()
	r.boot()
	r.resumeAgentPosts()
	for _, role := range []claim.Role{a, b} {
		if r.stored(r.token(issue, role)).UpdateRound != h.round {
			r.fail("restart-round", "stored round did not survive restart")
		}
	}
	inserted := r.until(time.Now().Add(2*time.Minute), func() bool {
		return len(r.askRows(issue, h.round, a)) != len(oldA) || len(r.askRows(issue, h.round, b)) != len(oldB)
	})
	r.require("restart-queue-dedup", !inserted, "restart must retain stored asks without another insert")
	r.mu.Lock()
	r.publicationHeld = false
	r.mu.Unlock()
	for _, role := range []claim.Role{a, b} {
		row := r.selectClaim(r.token(issue, role), h.round, h.opened, h.bound)
		r.checkAsk(row, time.Now().Add(schedulingLimit))
		r.tell(r.token(issue, role), schedulingPlan{Answer: h.round, Report: true})
	}
	r.finish()
}

func schedulingNearBoundCase(t *testing.T) {
	r := newSchedulingHoldRig(t, true, schedulingRoles.C)
	issue := schedulingHoldIssue
	b, c := r.token(issue, schedulingRoles.B), r.token(issue, schedulingRoles.C)
	if x := r.stored(c); x.State != supervise.StateQueued || x.Generation != 0 || x.Locator != nil {
		t.Fatal("setup: near-bound C must wait queued and unlaunched")
	}
	h := r.openAsked()
	finalMinute := h.bound.Add(-time.Minute)
	r.until(finalMinute, func() bool { return !time.Now().Before(finalMinute) })
	r.startInPod(c)
	ready := r.until(h.bound, func() bool { return r.readyInRound(r.stored(c), h.round) })
	x := r.stored(c)
	r.snapshot(issue)
	fmt.Printf("NEAR-BOUND ready=%s bound=%s round=%s\n", x.LastReady.Format(time.RFC3339Nano), h.bound.Format(time.RFC3339Nano), h.round)
	inRound := ready && !x.LastReady.Before(finalMinute) && x.LastReady.Before(h.bound) && r.readyInRound(x, h.round)
	r.require("nearbound-C-ready", inRound, "C must become ready in the round's pod in the minute before its bound")
	if inRound {
		r.tell(b, schedulingPlan{Answer: h.round, Report: true})
		r.tell(x.Token, schedulingPlan{Report: true})
	}
	h.row["dueAtBound"] = true
	r.decide(h.row, h.bound, h.bound.Add(schedulingLimit))
	for _, line := range r.schedulerLines(schedulingDecisionLog, h.round) {
		logged, ok := schedulingLineTime(line, "effectiveBound")
		r.require("nearbound-no-new-grace", ok && sameSchedulingTime(logged, h.bound), "near-bound readiness must not extend grace")
	}
	r.finish()
}

func schedulingPauseCase(t *testing.T) {
	r := newSchedulingHoldRig(t, true)
	h := r.openAsked()
	issue := schedulingHoldIssue
	a, b := r.token(issue, schedulingRoles.A), r.token(issue, schedulingRoles.B)
	if !r.until(time.Now().Add(time.Minute), func() bool {
		x := r.stored(a)
		return x.State != supervise.StateWorking && x.UpdateSignalledAt != nil &&
			claim.ReadSessionWork(x.ActivityAt, x.LastTurnStart, x.ActivityBackground) == claim.WorkSettled
	}) {
		t.Fatal("setup: pause needs settled answered A before pausing")
	}
	r.checkAsk(r.selectClaim(b, h.round, h.opened, h.bound), h.opened.Add(schedulingLimit))
	if !r.until(time.Now().Add(time.Minute), func() bool {
		x := r.stored(b)
		return x.State == supervise.StateWorking && x.UpdateSignalledAt == nil && r.readyInRound(x, h.round)
	}) {
		t.Fatal("setup: pause needs B's real unanswered turn before the bound")
	}
	before := r.stored(b)
	r.snapshot(issue)
	beforeLoc := *before.Locator
	activeObservations := []map[string]any{}
	var firstChangedClaim time.Time
	observeActive := func(stage string) bool {
		started := time.Now().UTC()
		x := r.stored(b)
		claimRead := time.Now().UTC()
		m, supervised := r.sup.Machine(b)
		awaiting, waking := false, false
		if supervised {
			awaited, _ := m.AwaitsPod()
			awaiting, waking = awaited != nil, m.View().WakeWaiting != nil
		}
		incarnation, pod := "", ""
		if x.Locator != nil {
			incarnation = x.Locator.Incarnation
			if x.Locator.Sandbox != nil {
				pod = x.Locator.Sandbox.PodUID
			}
		}
		claimActive := !before.LastTurnStart.IsZero() && before.LastTurnStart.After(before.LastTurnEnd) &&
			r.readyInRound(x, h.round) && x.State == supervise.StateWorking && x.UpdateRound == h.round &&
			x.Session == before.Session && x.Generation == before.Generation && incarnation == beforeLoc.Incarnation &&
			sameSchedulingTime(x.LastTurnStart, before.LastTurnStart) && sameSchedulingTime(x.LastTurnEnd, before.LastTurnEnd) &&
			x.UpdateOpenedAt != nil && sameSchedulingTime(*x.UpdateOpenedAt, *before.UpdateOpenedAt) &&
			x.UpdateSignalledAt == nil && !x.PassedOverByRound()
		if !claimActive && firstChangedClaim.IsZero() {
			firstChangedClaim = claimRead
		}
		obs, err := r.rt.real.Probe(r.ctx, beforeLoc)
		active := claimActive && supervised && !awaiting && !waking && err == nil && obs.Kind == runtime.Alive
		activeObservations = append(activeObservations, map[string]any{
			"startedAt": started, "claimReadAt": claimRead, "at": time.Now().UTC(), "stage": stage, "claim": b, "session": x.Session, "generation": x.Generation,
			"incarnation": incarnation, "pod": pod, "state": x.State, "round": x.UpdateRound, "openedAt": x.UpdateOpenedAt,
			"lastTurnStart": x.LastTurnStart, "lastTurnEnd": x.LastTurnEnd, "active": active, "awaitingPod": awaiting,
			"runtimeObservation": obs.Kind, "runtimeError": fmt.Sprint(err)})
		return active
	}
	if !observeActive("before-pause") {
		t.Fatal("setup: no independent real active-turn witness before pause")
	}
	r.mu.Lock()
	r.launchesHeld = true
	r.mu.Unlock()
	t.Cleanup(func() {
		r.mu.Lock()
		r.launchesHeld = false
		r.mu.Unlock()
	})
	h.row["activeTurnObservations"] = activeObservations
	start := time.Now().UTC()
	if !start.Before(h.bound.Add(-schedulingLimit)) {
		t.Fatal("setup: pause must start with more than two minutes of the original grace remaining")
	}
	status, body := r.d.request(http.MethodPost, "/legion/v1/operator/project/pause", map[string]any{"reason": "fixture pause across the effective bound"}, true)
	if status != http.StatusOK {
		t.Fatalf("pause: %d %s", status, body)
	}
	held, found, err := r.st.OpenPause(r.ctx, r.cfg.Project)
	if err != nil || !found {
		t.Fatalf("setup: project pause is absent: found=%t error=%v", found, err)
	}
	if !held.Since.Before(h.bound.Add(-schedulingLimit)) {
		t.Fatal("setup: recorded project pause must begin with more than two minutes of original grace remaining")
	}
	start = held.Since
	if !r.until(time.Now().Add(2*time.Minute), func() bool {
		x := r.stored(a)
		m, ok := r.sup.Machine(a)
		var stopped bool
		err := r.st.Pool().QueryRow(r.ctx, `select exists(select 1 from project_pause_stops where pause_id=$1 and claim=$2 and ended_as='stopped')`, held.ID, string(a)).Scan(&stopped)
		return err == nil && stopped && x.State == supervise.StateQueued && x.Locator == nil && ok && m.View().WakeWaiting == nil && m.Deciding() == nil
	}) {
		t.Fatal("setup: pause did not acknowledge ending settled A's session")
	}
	solePrebound := func() bool { return observeActive("paused") }
	if !solePrebound() {
		t.Fatal("setup: pause did not preserve B's real unanswered in-turn process")
	}
	r.snapshot(issue)
	r.require("watch-before-bound/pause", time.Now().Before(h.bound), "setup: pause watch must begin before the original effective bound")
	r.until(h.bound.Add(schedulingLimit+time.Second), func() bool {
		if !solePrebound() {
			r.failOnce("pause-active-through-pause", "B's independently read real turn ended while the project pause stood")
		}
		if len(r.schedulerLines(schedulingDecisionLog, h.round)) > 0 || len(r.replacementCalls(issue)) > 0 {
			r.failOnce("hold-crossed/pause", "replacement decision or runtime replacement crossed the project pause")
		}
		return false
	})
	if !solePrebound() {
		t.Fatal("setup: B's unanswered real turn ended before the overdue resume")
	}
	if obs, err := r.rt.real.Probe(r.ctx, beforeLoc); err != nil || obs.Kind != runtime.Alive {
		t.Fatalf("setup: B's real process was not alive before overdue resume: obs=%+v err=%v", obs, err)
	}
	for _, token := range []claim.Token{a, b} {
		m, ok := r.sup.Machine(token)
		if !ok || m.View().WakeWaiting != nil || m.Deciding() != nil {
			t.Fatalf("setup: %s has a parked launch wake or active machine decision before resume", token)
		}
	}
	for _, line := range r.logLines("supervise: the project is paused; its gate holds this claim's launch, and the claim's session is ended for the pause", "") {
		if line["pause"] == float64(held.ID) && (line["claim"] == string(a) || line["claim"] == string(b)) {
			t.Fatal("setup: a relevant launch already entered the machine's pause gate before resume")
		}
	}
	if r.sup.deps.Paused == nil {
		t.Fatal("setup: no independent project pause gate observer")
	}
	lastHeld := time.Now().UTC()
	if id, paused := r.sup.deps.Paused(); !paused || id != held.ID {
		t.Fatal("setup: independent gate observer did not see the standing pause")
	}
	resuming := time.Now().UTC()
	type resumeReply struct {
		status int
		body   []byte
		at     time.Time
	}
	resumed := make(chan resumeReply, 1)
	replacement := newSchedulingBarrier()
	defer replacement.letGo()
	r.rt.mu.Lock()
	r.rt.replacements[issue] = replacement
	r.rt.mu.Unlock()
	go func() {
		reply := resumeReply{}
		defer func() { resumed <- reply }()
		reply.status, reply.body = r.d.request(http.MethodPost, "/legion/v1/operator/project/resume", nil, true)
		reply.at = time.Now().UTC()
	}()
	var firstClear time.Time
	for time.Now().Before(resuming.Add(schedulingLimit)) {
		reading := time.Now().UTC()
		if _, paused := r.sup.deps.Paused(); !paused {
			firstClear = time.Now().UTC()
			break
		}
		lastHeld = reading
		select {
		case <-r.ctx.Done():
			t.Fatal("setup: fixture ended before pause clearance was observed")
		case <-time.After(time.Millisecond):
		}
	}
	if firstClear.IsZero() || !firstClear.Before(lastHeld.Add(schedulingLimit)) {
		t.Fatal("setup: independent pause clearance bracket is missing or ambiguous")
	}
	deadline := lastHeld.Add(schedulingLimit)
	releaseReplacement := replacement.releaseBy(r.ctx, deadline)
	defer releaseReplacement()
	h.row["pauseClearance"] = map[string]any{"lastHeldAt": lastHeld, "firstClearAt": firstClear, "source": "pause-gate"}
	h.row["pauseStartedAt"], h.row["resumeStartedAt"] = start, resuming
	h.row["holds"] = []map[string]any{{"kind": "pause", "startedAt": start, "endedAt": firstClear, "evidence": "independent reads of the atomic project pause gate; no request or response timestamp sets clearance"}}
	h.row["dueAtBound"] = true
	h.row["lastHoldClearedAt"] = lastHeld
	observedActive := false
	r.until(deadline, func() bool {
		observedActive = observeActive("after-resume") || observedActive
		if observedActive {
			replacement.letGo()
		}
		return observedActive && len(r.schedulerLines(schedulingDecisionLog, h.round)) > 0
	})
	replacement.letGo()
	h.row["activeTurnObservations"] = activeObservations
	r.require("pause-overdue-unanswered", lastHeld.After(h.bound) && observedActive,
		"an independent post-clearance observation must show B's same real unanswered working turn")
	r.decide(h.row, firstClear, deadline)
	decision := deadline
	for _, line := range r.schedulerLines(schedulingDecisionLog, h.round) {
		if at, ok := schedulingLineTime(line, "decidedAt"); ok && at.Before(decision) {
			decision = at
		}
	}
	lostBeforeDecision := !firstChangedClaim.IsZero() && !firstChangedClaim.After(decision)
	for _, observation := range activeObservations {
		at := observation["at"].(time.Time)
		end := observation["lastTurnEnd"].(time.Time)
		lostBeforeDecision = lostBeforeDecision || (observation["active"] != true && !at.After(decision)) ||
			(!end.Before(before.LastTurnStart) && !end.After(decision))
	}
	r.require("pause-active-through-decision", observedActive && !lostBeforeDecision,
		"independent observations must retain the same active turn through the decision or deadline; replacement after the decision may end it")
	select {
	case reply := <-resumed:
		h.row["resumedAt"] = reply.at
		if reply.status != http.StatusOK {
			t.Fatalf("resume: %d %s", reply.status, reply.body)
		}
	case <-time.After(schedulingLimit):
		t.Fatal("resume HTTP response did not finish after independently observed gate clearance")
	}
	if _, found, err := r.st.OpenPause(r.ctx, r.cfg.Project); err != nil || found {
		t.Fatalf("resume left an unread or standing pause: found=%t error=%v", found, err)
	}
	if m, ok := r.sup.Machine(a); !ok || m.View().WakeWaiting != nil {
		r.fail("pause-no-parked-wake", "stopped role A must hold no machine-parked launch wake across resume")
	}
	r.snapshot(issue)
	fmt.Printf("PAUSE original=%s lastHeld=%s firstClear=%s deadline=%s effectiveBound=%s\n",
		h.bound.Format(time.RFC3339Nano), lastHeld.Format(time.RFC3339Nano), firstClear.Format(time.RFC3339Nano),
		deadline.Format(time.RFC3339Nano), h.bound.Format(time.RFC3339Nano))
	r.recordLaunches(h.row, start, decision)
	r.require("pause-scheduler-only", len(h.row["launches"].([]map[string]any)) == 0,
		"no Spawn or Resume may reach the runtime before the changed scheduler's decision or its deadline")
	h.row["decisionOrigin"] = "unknown"
	if len(r.schedulerLines(schedulingDecisionLog, h.round)) > 0 && len(h.row["launches"].([]map[string]any)) == 0 {
		h.row["decisionOrigin"] = "scheduler"
	}
	for _, line := range r.schedulerLines(schedulingDecisionLog, h.round) {
		bound, known := schedulingLineTime(line, "effectiveBound")
		r.require("pause-no-new-grace", known && sameSchedulingTime(bound, h.bound), "the resumed decision must retain the independent opening plus grace")
		rows, _ := line["unanswered"].([]any)
		namedB := len(rows) == 1
		if namedB {
			entry, _ := rows[0].(map[string]any)
			namedB = entry["claim"] == string(b) && entry["session"] == before.Session && entry["state"] == string(supervise.StateWorking)
		}
		r.require("pause-unanswered-B", namedB, "the overdue scheduler decision must record active unanswered B as its sole unanswered claim")
	}
	r.mu.Lock()
	r.launchesHeld = false
	r.mu.Unlock()
	r.completed(h.row)
	r.finish()
}
