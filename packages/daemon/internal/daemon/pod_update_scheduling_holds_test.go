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

// schedulingHold is the round a hold variant opens over SCHED-10's real pod, with its row of the
// cohort.
type schedulingHold struct {
	round         string
	opened, bound time.Time
	row           map[string]any
}

func TestPodUpdateSchedulingHoldsLive(t *testing.T) {
	// Not parallel: fixtureenv.Live changes the process environment; fixed holds measure real wall-clock bounds.
	fixtureenv.Live(t)
	variant := os.Getenv("LEGION_E2E_CASE")
	run, known := map[string]func(*testing.T){
		"gone":      schedulingGoneCase,
		"fallback":  schedulingFallbackCase,
		"restart":   schedulingRestartCase,
		"nearbound": schedulingNearBoundCase,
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

// newSchedulingHoldRig seeds SCHED-10 with A, B and more, and waits until each is ready in the
// issue's real gVisor pod.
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

// askA requires A's ask, has A answer it and report settled, and returns A's row of the cohort.
func (r *schedulingRig) askA(h schedulingHold) map[string]any {
	token := r.token(schedulingHoldIssue, schedulingRoles.A)
	row := r.selectClaim(token, h.round, h.opened, h.bound)
	r.checkAsk(row, h.opened.Add(schedulingLimit))
	r.tell(token, schedulingPlan{Answer: h.round, Report: true})
	return row
}

// openAsked opens the round while B holds a turn open, and has A answer its ask. The open turn is
// only a setup barrier: each variant establishes its named hold before that turn ends, and its
// state checks refuse unrelated holds after that.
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

// watchHold observes every second until the bound plus two minutes, not only at the end: a
// decision or runtime call that crosses the hold and then recovers still fails. This is the H
// mutant's failure boundary, never a setup timeout. A watch that starts at or after the bound
// cannot see the hold at the bound, so it fails too. It returns when the watch started.
func (r *schedulingRig) watchHold(h schedulingHold, kind, crossed string) time.Time {
	start := time.Now().UTC()
	r.require("watch-before-bound/"+kind, start.Before(h.bound), fmt.Sprintf("the watch of the %s hold must start before the bound %s; it started %s",
		kind, h.bound.Format(time.RFC3339Nano), start.Format(time.RFC3339Nano)))
	for time.Now().Before(h.bound.Add(schedulingLimit + time.Second)) {
		if len(r.logLines(schedulingDecisionLog, h.round)) > 0 || len(r.calls(schedulingHoldIssue)) > 0 {
			r.failOnce("hold-crossed/"+kind, crossed)
		}
		time.Sleep(time.Second)
	}
	return start
}

// holdPastBound keeps the variant's hold, standing since start, through the bound plus two
// minutes, then clears it with release and requires the decision within two minutes of the
// clearing, with no new grace period.
func (r *schedulingRig) holdPastBound(h schedulingHold, kind string, start time.Time, release func()) {
	// The pause variant's hold is the project's pause itself, which its case reads open.
	if kind != "pause" {
		if pause, found, err := r.st.OpenPause(r.ctx, r.cfg.Project); err != nil || found {
			r.t.Fatalf("setup: unrelated project pause %+v %v", pause, err)
		}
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
	// The decision names the round's own bound, its opening plus the grace: a hold that stood
	// past the bound moved nothing (decide holds the line to row's effectiveBound).
	r.decide(h.row, cleared, cleared.Add(schedulingLimit))
	r.completed(h.row)
}

// removeProcesses has B answer too, and once the round settles ends A's and B's sessions through
// the operator's stop, so neither keeps a process while their real pod stays readable; it returns
// A's last locator. The pod's read fails meanwhile: that setup barrier closes the race between
// the last settled answer and the removal.
func (r *schedulingRig) removeProcesses(h schedulingHold) runtime.Locator {
	issue := schedulingHoldIssue
	a, b := r.token(issue, schedulingRoles.A), r.token(issue, schedulingRoles.B)
	r.setUnread(true)
	r.tell(b, schedulingPlan{Answer: h.round, Report: true})
	if !r.until(time.Now().Add(time.Minute), func() bool { return r.settled(issue, h.round, "") }) {
		r.t.Fatal("setup: answered processes did not settle before removal")
	}
	usable := *r.stored(a).Locator
	// Each role's session ends: the operator stops it, which leaves it queued with its session
	// kept and no process, as a claim whose session ended stands.
	r.stop(a)
	r.stop(b)
	for _, x := range r.group(issue) {
		if x.Locator != nil || !x.PassedOverByRound() {
			r.t.Fatal("setup: the no-process fixture has a process or a claim the round does not pass over")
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
		// Restore the existing usable AwaitingPod path rather than changing the launch hook:
		// an ordinary launch with no process after the bound could otherwise replace at launch,
		// which is intentionally outside this scheduler's decision surface.
		r.rt.mu.Lock()
		r.rt.awaiting = map[claim.Token]runtime.Locator{a: usable}
		r.rt.mu.Unlock()
		r.start(a)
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
	// Two actual startup scheduler opportunities while publication stays blocked exercise the
	// queued-row dedup, not just the already-delivered mark.
	time.Sleep(2 * time.Minute)
	r.require("restart-queue-dedup", len(r.askRows(issue, h.round, a)) == len(oldA) && len(r.askRows(issue, h.round, b)) == len(oldB), "restart must retain stored asks without another insert")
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
	// C's session ends before the round: it is queued with its session kept, which the round
	// passes over, until a start brings it into the pod a minute before the bound.
	r.stop(c)
	h := r.openAsked()
	if wait := time.Until(h.bound.Add(-time.Minute)); wait > 0 {
		time.Sleep(wait)
	}
	r.start(c)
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
	r := newSchedulingHoldRig(t, true)
	h := r.openAsked()
	// The temporary unread setup barrier closes the race between the last settled answer and the
	// project's pause, and is cleared once the pause stands.
	r.setUnread(true)
	r.tell(r.token(schedulingHoldIssue, schedulingRoles.B), schedulingPlan{Answer: h.round, Report: true})
	if !r.until(time.Now().Add(time.Minute), func() bool { return r.settled(schedulingHoldIssue, h.round, "") }) {
		t.Fatal("setup: the answered processes did not settle before the pause")
	}
	// The project's pause stops admission and delivery and cuts no turn; it holds the
	// replacement, which reads it again before it decides, with no move of the bound.
	if status, body := r.d.request(http.MethodPost, "/legion/v1/operator/project/pause", map[string]any{"reason": "fixture pause across the round's bound"}, true); status != http.StatusOK {
		t.Fatalf("pause: %d %s", status, body)
	}
	if _, found, err := r.st.OpenPause(r.ctx, r.cfg.Project); err != nil || !found {
		t.Fatalf("setup: the project's pause is not open: found %t, %v", found, err)
	}
	r.setUnread(false)
	r.holdPastBound(h, "pause", time.Now().UTC(), func() {
		if status, body := r.d.request(http.MethodPost, "/legion/v1/operator/project/resume", nil, true); status != http.StatusOK {
			t.Fatalf("resume: %d %s", status, body)
		}
	})
	r.finish()
}
