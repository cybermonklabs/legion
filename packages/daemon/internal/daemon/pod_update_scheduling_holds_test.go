//go:build e2e

package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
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
		"gone":      schedulingGoneCase,
		"fallback":  schedulingFallbackCase,
		"restart":   schedulingRestartCase,
		"nearbound": schedulingNearBoundCase,
		"holding":   schedulingHoldingCase,
		"noprocess": schedulingNoProcessCase,
		"unread":    schedulingUnreadCase,
		"split":     schedulingSplitCase,
		"pause":     schedulingPauseCase,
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
		if len(r.logLines(schedulingDecisionLog, h.round)) > 0 || len(r.calls(schedulingHoldIssue)) > 0 {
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
	r.suspendBy(a, supervise.SuspendedByDaemon)
	r.suspendBy(b, supervise.SuspendedByDaemon)
	for _, x := range r.group(issue) {
		if x.Locator != nil || !x.PassedOverByRound() {
			r.t.Fatal("setup: no-process fixture has a process or holding suspension")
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
	if _, err := r.rt.real.ReleaseIssue(r.ctx, issue, issue, func(context.Context) (bool, error) { return true, nil }, nil); err != nil {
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
		r.action(a, "resume")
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
	r.holdPastBound(h, "unread", time.Now().UTC(), func() { r.setUnread(false) })
	r.finish()
}

func schedulingHoldingCase(t *testing.T) {
	r := newSchedulingHoldRig(t, true)
	a, b := r.token(schedulingHoldIssue, schedulingRoles.A), r.token(schedulingHoldIssue, schedulingRoles.B)
	r.suspendBy(b, supervise.SuspendedByOperator)
	h := r.openHold()
	r.askA(h)["replacementHeldByOtherClaim"] = string(b)
	r.tell(b, schedulingPlan{Answer: h.round, Report: true})
	if r.stored(b).SuspendedBy != supervise.SuspendedByOperator {
		t.Fatal("setup: H's operator suspension is absent")
	}
	if !r.until(time.Now().Add(time.Minute), func() bool {
		x := r.stored(a)
		return x.State != supervise.StateWorking && x.UpdateSignalledAt != nil && claim.ReadSessionWork(x.ActivityAt, x.LastTurnStart, x.ActivityBackground) == claim.WorkSettled
	}) {
		t.Fatal("setup: H ready claim still has unrelated answer/turn/report hold")
	}
	r.holdPastBound(h, "holding", h.opened, func() { r.action(b, "resume") })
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
	r.suspendBy(c, supervise.SuspendedByReleased)
	h := r.openAsked()
	finalMinute := h.bound.Add(-time.Minute)
	r.until(finalMinute, func() bool { return !time.Now().Before(finalMinute) })
	r.action(c, "resume")
	ready := r.ready(c, h.bound)
	x := r.stored(c)
	r.snapshot(issue)
	fmt.Printf("NEAR-BOUND ready=%s bound=%s round=%s\n", x.LastReady.Format(time.RFC3339Nano), h.bound.Format(time.RFC3339Nano), h.round)
	inRound := ready && x.LastReady.Before(h.bound) && x.UpdateRound == h.round && supervise.SaidReady(x.State)
	r.require("nearbound-C-ready", inRound, "C must become ready in the round's pod in the minute before its bound")
	if inRound {
		r.tell(b, schedulingPlan{Answer: h.round, Report: true})
		r.tell(x.Token, schedulingPlan{Report: true})
	}
	h.row["dueAtBound"] = true
	r.decide(h.row, h.bound, h.bound.Add(schedulingLimit))
	for _, line := range r.logLines(schedulingDecisionLog, h.round) {
		logged, ok := schedulingLineTime(line, "effectiveBound")
		r.require("nearbound-no-new-grace", ok && sameSchedulingTime(logged, h.bound), "near-bound readiness must not extend grace")
	}
	r.finish()
}

func schedulingPauseCase(t *testing.T) {
	r := newSchedulingHoldRig(t, true, schedulingRoles.C)
	h := r.openAsked()
	issue := schedulingHoldIssue
	b, c := r.token(issue, schedulingRoles.B), r.token(issue, schedulingRoles.C)
	for _, role := range []claim.Role{schedulingRoles.A, schedulingRoles.C} {
		r.tell(r.token(issue, role), schedulingPlan{Turn: "open"})
	}
	if !r.until(time.Now().Add(2*time.Minute), func() bool {
		for _, x := range r.group(issue) {
			if x.State != supervise.StateWorking {
				return false
			}
		}
		return true
	}) {
		t.Fatal("setup: not every role held a turn open before the pause")
	}
	untaken := func(x claim.Token) bool {
		p := r.stored(x).Pending
		return p != nil && p.ConfirmedAt.IsZero()
	}
	for _, x := range []claim.Token{b, c} {
		if untaken(x) {
			continue
		}
		status, body := r.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(x)+"/deliver",
			map[string]any{"task": "fixture task held across the pause"}, true)
		if status != http.StatusOK && status != http.StatusAccepted && status != http.StatusConflict {
			t.Fatalf("deliver %s: %d %s", x, status, body)
		}
		if !r.until(time.Now().Add(2*time.Minute), func() bool { return untaken(x) }) {
			t.Fatalf("setup: %s holds no task its open turn has not taken (its deliver answered %d %s)", x, status, body)
		}
	}
	status, body := r.d.request(http.MethodPost, "/legion/v1/operator/project/pause", map[string]any{"reason": "fixture pause across original wall-clock bound"}, true)
	if status != http.StatusOK {
		t.Fatalf("pause: %d %s", status, body)
	}
	for _, role := range []claim.Role{schedulingRoles.A, schedulingRoles.B, schedulingRoles.C} {
		r.tell(r.token(issue, role), schedulingPlan{Report: true})
	}
	if !r.until(time.Now().Add(2*time.Minute), func() bool {
		for _, x := range r.group(issue) {
			if x.State != supervise.StateSuspended {
				return false
			}
		}
		return true
	}) {
		t.Fatal("setup: pause did not stop all roles after setup turn ended")
	}
	if !r.until(time.Now().Add(2*time.Minute), func() bool {
		standing, err := r.st.OpenPausePodHolds(r.ctx, r.cfg.Project)
		return err == nil && len(standing) > 0
	}) {
		t.Fatal("setup: actual pause recorded no pod hold")
	}
	owed := map[string]bool{}
	for _, line := range r.logLines("pause: a role stopped", "") {
		if stopped, _ := line["claim"].(string); line["launch_owed"] == true {
			owed[stopped] = true
		}
	}
	if len(owed) != 2 || !owed[string(b)] || !owed[string(c)] {
		t.Fatalf("setup: the pause owes held launches to %v, want B's and C's alone so the resume paces the second", owed)
	}
	crossed := r.until(h.bound.Add(time.Second), func() bool {
		return len(r.logLines(schedulingDecisionLog, h.round)) > 0 || len(r.calls(issue)) > 0
	})
	r.require("pause-original-bound", !crossed, "pause must prevent decision/replacement across original bound")
	moving := r.effectiveBound(issue, h.opened)
	r.require("pause-moving-bound", moving.After(h.bound), "standing pause must move the effective bound")
	if status, body = r.d.request(http.MethodPost, "/legion/v1/operator/project/resume", nil, true); status != http.StatusOK {
		t.Fatalf("resume: %d %s", status, body)
	}
	for _, token := range []claim.Token{b, c} {
		r.require("pause-letout-ready/"+string(token), r.ready(token, time.Now().Add(4*time.Minute)), "the launch the pause owed must bring the role back ready after the resume")
		r.tell(token, schedulingPlan{Report: true})
	}
	var holds []store.PausePodHold
	var letOut time.Time
	paced := r.until(time.Now().Add(time.Minute), func() bool {
		read, err := r.pausePodHolds(h.opened, time.Now(), issue)
		if err != nil {
			t.Fatal(err)
		}
		var latest time.Time
		for _, hold := range read {
			if hold.LetOut.After(latest) {
				latest = hold.LetOut
			}
		}
		written := latest.Equal(letOut) && slices.ContainsFunc(read, func(hold store.PausePodHold) bool { return hold.LetOut.Sub(hold.EndedAt) > 30*time.Second })
		holds, letOut = read, latest
		return written
	})
	r.require("pause-paced-letout", paced, "case must observe a written paced held-launch let-out extending the pause clock")
	final := r.effectiveBound(issue, h.opened)
	var evidence []map[string]any
	for _, hold := range holds {
		evidence = append(evidence, map[string]any{"kind": "pause", "startedAt": hold.HeldAt, "endedAt": hold.EndedAt, "letOut": hold.LetOut, "evidence": "store.PausePodHoldsSince, actual pause and paced launches"})
	}
	h.row["holds"] = evidence
	h.row["effectiveBound"] = final
	h.row["dueAtBound"] = true
	fmt.Printf("PAUSE original=%s moving=%s final=%s\n", h.bound.Format(time.RFC3339Nano), moving.Format(time.RFC3339Nano), final.Format(time.RFC3339Nano))
	r.decide(h.row, final, final.Add(schedulingLimit))
	r.finish()
}

func (r *schedulingRig) effectiveBound(issue string, opened time.Time) time.Time {
	now := time.Now()
	holds, err := r.pausePodHolds(opened, now, issue)
	if err != nil {
		r.t.Fatal(err)
	}
	bound := opened.Add(schedulingGrace)
	for _, h := range holds {
		start := h.HeldAt
		if start.Before(opened) {
			start = opened
		}
		end := h.EndedAt
		if end.IsZero() {
			end = now
		}
		if h.LetOut.After(end) {
			end = h.LetOut
		}
		if end.After(start) {
			bound = bound.Add(end.Sub(start))
		}
	}
	return bound
}

func (r *schedulingRig) pausePodHolds(since, now time.Time, issue string) ([]store.PausePodHold, error) {
	return r.st.PausePodHoldsSince(r.ctx, r.cfg.Project, since, now, []string{issue})
}
