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
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestPodUpdateSchedulingHoldsLive(t *testing.T) {
	// Not parallel: fixtureenv.Live changes the process environment; fixed holds measure real wall-clock bounds.
	fixtureenv.Live(t)
	variant := os.Getenv("LEGION_E2E_CASE")
	if variant == "" {
		t.Fatal("LEGION_E2E_CASE is required")
	}
	const issue = "SCHED-10"
	a, b, c := schedulingRoles.A, schedulingRoles.B, schedulingRoles.C
	roles := []claim.Role{a, b}
	if variant == "nearbound" || variant == "pause" {
		roles = append(roles, c)
	}
	r := newSchedulingRig(t, variant != "noprocess", map[string][]claim.Role{issue: roles})
	for _, role := range roles {
		token := r.token(issue, role)
		if !r.ready(token, time.Now().Add(12*time.Minute)) {
			t.Fatalf("setup: %s not ready", token)
		}
	}
	r.assertPod(r.token(issue, a))
	if variant == "holding" {
		r.suspendBy(r.token(issue, b), supervise.SuspendedByOperator)
	}
	if variant == "nearbound" {
		r.suspendBy(r.token(issue, c), supervise.SuspendedByReleased)
	}
	if variant == "restart" {
		r.mu.Lock()
		r.publicationHeld = true
		r.mu.Unlock()
	}
	// A live turn is only a SETUP barrier. Each variant establishes its named hold before this
	// turn ends. The state assertions below refuse unrelated holds after that point.
	if variant != "holding" {
		r.tell(r.token(issue, b), schedulingPlan{Turn: "open"})
	}
	round, opened, bound := r.open(issue)
	row := r.newRoundRow(issue, round, opened, bound)
	if variant == "restart" {
		r.restartCase(issue, round, opened, bound)
		r.finish()
		return
	}
	candidate := r.selectClaim(r.token(issue, a), round, opened, bound)
	if variant == "holding" {
		candidate["replacementHeldByOtherClaim"] = string(r.token(issue, b))
	}
	r.checkAsk(candidate, opened.Add(schedulingLimit))
	r.tell(r.token(issue, a), schedulingPlan{Answer: round, Report: true})
	if variant == "nearbound" {
		r.nearBoundCase(issue, round, opened, bound, row)
		r.finish()
		return
	}
	if variant == "split" {
		r.splitCase(issue, round, opened, bound, row)
		r.finish()
		return
	}
	if variant == "gone" {
		before := r.stored(r.token(issue, a))
		known := runtime.Known{Claim: before.Token, Locator: before.Locator}
		if _, err := r.rt.real.ReleaseIssue(r.ctx, issue, issue, func(context.Context) (bool, error) { return true, nil }, nil); err != nil {
			t.Fatal(err)
		}
		r.require("gone-real-read", r.until(time.Now().Add(time.Minute), func() bool { _, err := r.rt.real.PodDrift(r.ctx, known); return errors.Is(err, runtime.ErrPodGone) }), "real runtime must confirm old pod gone")
		r.require("gone-round-ended", r.until(time.Now().Add(schedulingLimit), func() bool {
			for _, x := range r.group(issue) {
				if x.UpdateRound == round {
					return false
				}
			}
			return true
		}), "a confirmed gone pod must end the existing round")
		r.require("gone-no-replacement", len(r.calls(issue)) == 0, "gone pod must not trigger a runtime replacement")
		row["endedGone"] = true
		r.finish()
		return
	}
	if variant == "pause" {
		r.pauseCase(issue, round, opened, bound, row)
		r.finish()
		return
	}
	if variant != "holding" && variant != "unread" && variant != "noprocess" && variant != "fallback" {
		t.Fatalf("unknown hold variant %q", variant)
	}
	// The temporary unread setup barrier closes the race between the last settled answer and
	// process removal. It is cleared before observing the no-process hold/fallback.
	if variant != "holding" {
		r.rt.mu.Lock()
		r.rt.unread[issue] = true
		r.rt.mu.Unlock()
	}
	r.tell(r.token(issue, b), schedulingPlan{Answer: round, Report: true})
	var usable runtime.Locator
	if variant == "noprocess" || variant == "fallback" {
		if !r.until(time.Now().Add(time.Minute), func() bool { return r.settled(issue, round, "") }) {
			t.Fatal("setup: answered processes did not settle before removal")
		}
		usable = *r.stored(r.token(issue, a)).Locator
		r.suspendBy(r.token(issue, a), supervise.SuspendedByDaemon)
		r.suspendBy(r.token(issue, b), supervise.SuspendedByDaemon)
		for _, x := range r.group(issue) {
			if x.Locator != nil || !x.PassedOverByRound() {
				t.Fatal("setup: no-process fixture has a process or holding suspension")
			}
		}
		pod, read := r.rt.real.IssuePod(issue)
		if !read || pod == "" {
			t.Fatal("setup: no-process fixture lost its real pod")
		}
		if _, err := r.rt.real.IssuePodDrift(r.ctx, issue, pod, []claim.Role{a, b}); err != nil {
			t.Fatalf("setup: real pod unreadable: %v", err)
		}
		r.rt.mu.Lock()
		r.rt.unread[issue] = false
		r.rt.mu.Unlock()
		if variant == "fallback" {
			row["endedBeforeBound"] = true
			r.decide(row, opened, time.Now().Add(schedulingLimit))
			r.require("fallback-by-issue", r.until(time.Now().Add(3*time.Minute), func() bool {
				for _, call := range r.calls(issue) {
					if call.Method == "ReplaceIssuePod" && !call.Ended.IsZero() && call.Error == "" {
						return true
					}
				}
				return false
			}), "available issue-level fallback must replace the real pod")
			r.completed(row)
			r.finish()
			return
		}
	}
	if variant == "holding" {
		x := r.stored(r.token(issue, b))
		if x.SuspendedBy != supervise.SuspendedByOperator {
			t.Fatal("setup: H's operator suspension is absent")
		}
		if !r.until(time.Now().Add(time.Minute), func() bool {
			x := r.stored(r.token(issue, a))
			return x.State != supervise.StateWorking && x.UpdateSignalledAt != nil && claim.ReadSessionWork(x.ActivityAt, x.LastTurnStart, x.ActivityBackground) == claim.WorkSettled
		}) {
			t.Fatal("setup: H ready claim still has unrelated answer/turn/report hold")
		}
	}
	if variant == "unread" && !r.until(time.Now().Add(time.Minute), func() bool { return r.settled(issue, round, "") }) {
		t.Fatal("setup: unread fixture has another answer/turn/report hold")
	}
	if pause, found, err := r.st.OpenPause(r.ctx, r.cfg.Project); err != nil || found {
		t.Fatalf("setup: unrelated project pause %+v %v", pause, err)
	}
	holdStart := time.Now().UTC()
	if variant == "holding" {
		holdStart = opened
	}
	r.snapshot(issue)
	row["holds"] = []map[string]any{{"kind": variant, "startedAt": holdStart, "endedAt": nil, "evidence": "independent claims and real runtime read; snapshots in this cohort"}}
	// Observe continuously, not only at the final timestamp: a crossing followed by recovery
	// still fails. This is the H mutant's failure boundary, never a setup timeout.
	deadline := bound.Add(schedulingLimit + time.Second)
	for time.Now().Before(deadline) {
		if len(r.logLines(schedulingDecisionLog, round)) > 0 || len(r.calls(issue)) > 0 {
			r.failOnce("hold-crossed/"+variant, "replacement decision or runtime call crossed the standing hold")
		}
		time.Sleep(time.Second)
	}
	r.snapshot(issue)
	cleared := time.Now().UTC()
	if variant == "holding" {
		r.action(r.token(issue, b), "resume")
	}
	if variant == "unread" {
		r.rt.mu.Lock()
		r.rt.unread[issue] = false
		r.rt.mu.Unlock()
	}
	if variant == "noprocess" {
		// Restore the existing usable AwaitingPod path rather than changing the launch hook:
		// an ordinary launch with no process after the bound could otherwise replace at launch,
		// which is intentionally outside this scheduler's decision surface.
		r.rt.mu.Lock()
		r.rt.awaiting = map[claim.Token]runtime.Locator{r.token(issue, a): usable}
		r.rt.mu.Unlock()
		r.action(r.token(issue, a), "resume")
	}
	row["holds"] = []map[string]any{{"kind": variant, "startedAt": holdStart, "endedAt": cleared, "evidence": "fixture established sole hold before setup barrier release, then cleared it"}}
	row["dueAtBound"] = true
	row["lastHoldClearedAt"] = cleared
	r.decide(row, cleared, cleared.Add(schedulingLimit))
	r.completed(row)
	r.finish()
}

func (r *schedulingRig) restartCase(issue, round string, opened, bound time.Time) {
	a, b := schedulingRoles.A, schedulingRoles.B
	if !r.until(time.Now().Add(schedulingLimit), func() bool { return len(r.askRows(issue, round, a)) == 1 && len(r.askRows(issue, round, b)) == 1 }) {
		r.t.Fatal("setup: restart has no committed queued asks")
	}
	oldA := r.askRows(issue, round, a)
	oldB := r.askRows(issue, round, b)
	for _, pub := range r.publications {
		if strings.Contains(fmt.Sprint(pub), round) {
			r.t.Fatal("setup: ask was published before restart")
		}
	}
	r.quietAgents()
	r.d.stop()
	r.boot()
	r.resumeAgentPosts()
	for _, role := range []claim.Role{a, b} {
		if r.stored(r.token(issue, role)).UpdateRound != round {
			r.fail("restart-round", "stored round did not survive restart")
		}
	}
	// Two actual startup scheduler opportunities while publication stays blocked exercise the
	// queued-row dedup, not just the already-delivered mark.
	time.Sleep(2 * time.Minute)
	r.require("restart-queue-dedup", len(r.askRows(issue, round, a)) == len(oldA) && len(r.askRows(issue, round, b)) == len(oldB), "restart must retain stored asks without another insert")
	r.mu.Lock()
	r.publicationHeld = false
	r.mu.Unlock()
	for _, role := range []claim.Role{a, b} {
		row := r.selectClaim(r.token(issue, role), round, opened, bound)
		r.checkAsk(row, time.Now().Add(schedulingLimit))
		r.tell(r.token(issue, role), schedulingPlan{Answer: round, Report: true})
	}
}

func (r *schedulingRig) nearBoundCase(issue, round string, opened, bound time.Time, row map[string]any) {
	b, c := schedulingRoles.B, schedulingRoles.C
	if wait := time.Until(bound.Add(-time.Minute)); wait > 0 {
		time.Sleep(wait)
	}
	r.action(r.token(issue, c), "resume")
	ready := r.ready(r.token(issue, c), bound.Add(30*time.Second))
	x := r.stored(r.token(issue, c))
	r.snapshot(issue)
	fmt.Printf("NEAR-BOUND ready=%s bound=%s round=%s\n", x.LastReady.Format(time.RFC3339Nano), bound.Format(time.RFC3339Nano), round)
	inRound := ready && x.UpdateRound == round && supervise.SaidReady(x.State)
	r.require("nearbound-C-ready", inRound, "C must become ready in the round's pod in the minute before its bound")
	if inRound {
		r.tell(r.token(issue, b), schedulingPlan{Answer: round, Report: true})
		r.tell(x.Token, schedulingPlan{Report: true})
	}
	row["dueAtBound"] = true
	r.decide(row, bound, bound.Add(schedulingLimit))
	for _, line := range r.logLines(schedulingDecisionLog, round) {
		logged, ok := schedulingLineTime(line, "effectiveBound")
		r.require("nearbound-no-new-grace", ok && sameSchedulingTime(logged, bound), "near-bound readiness must not extend grace")
	}
}

func (r *schedulingRig) pauseCase(issue, round string, opened, original time.Time, row map[string]any) {
	// B stays unanswered. Pause stops the agents and records the real pod hold. Its running
	// bound moves; do not try to outwait it while the pause stands. A pause stop owes a launch
	// only for a claim that holds a task no turn has taken (supervise's holdsTask): B holds the
	// round's ask, sent inside its open turn, and C is given an operator's task inside an open
	// turn of its own. The resume lets those two held launches out one a minute
	// (WorkerWakesPerMinute), so the first ends the hold and the second, let out after it, carries
	// the pause clock past the hold's end, which the case must observe. No stop lands, and so no
	// pod hold is recorded, until the roles end their turns, so the hold is read after that.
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
		r.t.Fatal("setup: not every role held a turn open before the pause")
	}
	c := r.token(issue, schedulingRoles.C)
	if status, body := r.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(c)+"/deliver",
		map[string]any{"task": "fixture task held across the pause"}, true); status != http.StatusOK && status != http.StatusAccepted {
		r.t.Fatalf("deliver %s: %d %s", c, status, body)
	}
	if !r.until(time.Now().Add(2*time.Minute), func() bool {
		p := r.stored(c).Pending
		return p != nil && p.ConfirmedAt.IsZero()
	}) {
		r.t.Fatalf("setup: %s holds no task its open turn has not taken", c)
	}
	status, body := r.d.request(http.MethodPost, "/legion/v1/operator/project/pause", map[string]any{"reason": "fixture pause across original wall-clock bound"}, true)
	if status != http.StatusOK {
		r.t.Fatalf("pause: %d %s", status, body)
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
		r.t.Fatal("setup: pause did not stop all roles after setup turn ended")
	}
	if !r.until(time.Now().Add(2*time.Minute), func() bool { h, err := r.st.OpenPausePodHolds(r.ctx, r.cfg.Project); return err == nil && len(h) > 0 }) {
		r.t.Fatal("setup: actual pause recorded no pod hold")
	}
	owed := 0
	for _, line := range r.logLines("pause: a role stopped", "") {
		if line["launch_owed"] == true {
			owed++
		}
	}
	if owed < 2 {
		r.t.Fatalf("setup: the pause owes %d held launches, want B's and C's so the resume paces the second", owed)
	}
	if wait := time.Until(original.Add(time.Second)); wait > 0 {
		time.Sleep(wait)
	}
	r.require("pause-original-bound", len(r.logLines(schedulingDecisionLog, round)) == 0 && len(r.calls(issue)) == 0, "pause must prevent decision/replacement across original bound")
	moving := r.effectiveBound(issue, opened)
	r.require("pause-moving-bound", moving.After(original), "standing pause must move the effective bound")
	if status, body = r.d.request(http.MethodPost, "/legion/v1/operator/project/resume", nil, true); status != http.StatusOK {
		r.t.Fatalf("resume: %d %s", status, body)
	}
	for _, role := range []claim.Role{schedulingRoles.A, schedulingRoles.B, schedulingRoles.C} {
		r.ready(r.token(issue, role), time.Now().Add(4*time.Minute))
		r.tell(r.token(issue, role), schedulingPlan{Report: true})
	}
	final := r.effectiveBound(issue, opened)
	holds, err := r.pausePodHolds(opened, time.Now(), issue)
	if err != nil {
		r.t.Fatal(err)
	}
	paced := false
	var evidence []map[string]any
	for _, h := range holds {
		if h.LetOut.Sub(h.EndedAt) > 30*time.Second {
			paced = true
		}
		evidence = append(evidence, map[string]any{"kind": "pause", "startedAt": h.HeldAt, "endedAt": h.EndedAt, "letOut": h.LetOut, "evidence": "store.PausePodHoldsSince, actual pause and paced launches"})
	}
	r.require("pause-paced-letout", paced, "case must observe a paced held-launch let-out extending the pause clock")
	row["holds"] = evidence
	row["effectiveBound"] = final
	row["dueAtBound"] = true
	fmt.Printf("PAUSE original=%s moving=%s final=%s\n", original.Format(time.RFC3339Nano), moving.Format(time.RFC3339Nano), final.Format(time.RFC3339Nano))
	r.decide(row, final, final.Add(schedulingLimit))
}
func (r *schedulingRig) effectiveBound(issue string, opened time.Time) time.Time {
	now := time.Now()
	holds, err := r.pausePodHolds(opened, now, issue)
	if err != nil {
		r.t.Fatal(err)
	}
	// One fixture pause, read independently from its stored timestamps and paced let-outs.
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

// pausePodHolds reads issue's pause holds from since to now through the store's own read.
func (r *schedulingRig) pausePodHolds(since, now time.Time, issue string) ([]store.PausePodHold, error) {
	return r.st.PausePodHoldsSince(r.ctx, r.cfg.Project, since, now, []string{issue})
}
