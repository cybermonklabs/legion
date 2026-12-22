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
	if variant == "nearbound" {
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
	if variant == "nearbound" {
		// C's session ends before the round: it is queued with its session kept, which the round
		// passes over, until a start brings it into the pod a minute before the bound.
		r.stop(r.token(issue, c))
	}
	if variant == "restart" {
		r.mu.Lock()
		r.publicationHeld = true
		r.mu.Unlock()
	}
	// A live turn is only a SETUP barrier. Each variant establishes its named hold before this
	// turn ends. The state assertions below refuse unrelated holds after that point.
	r.tell(r.token(issue, b), schedulingPlan{Turn: "open"})
	round, opened, bound := r.open(issue)
	row := r.newRoundRow(issue, round, opened, bound)
	if variant == "restart" {
		r.restartCase(issue, round, opened, bound)
		r.finish()
		return
	}
	candidate := r.selectClaim(r.token(issue, a), round, opened, bound)
	r.checkAsk(candidate, opened.Add(schedulingLimit))
	r.tell(r.token(issue, a), schedulingPlan{Answer: round, Report: true})
	if variant == "nearbound" {
		r.nearBoundCase(issue, round, opened, bound, row)
		r.finish()
		return
	}
	if variant == "split" {
		r.splitCase(issue, round, bound, row)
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
	if variant != "unread" && variant != "noprocess" && variant != "fallback" && variant != "pause" {
		t.Fatalf("unknown hold variant %q", variant)
	}
	// The temporary unread setup barrier closes the race between the last settled answer and the
	// hold the variant sets: the removal of every process, or the project's pause. Each of those
	// variants clears it once its own hold stands; the unread variant keeps it as its hold.
	r.rt.mu.Lock()
	r.rt.unread[issue] = true
	r.rt.mu.Unlock()
	r.tell(r.token(issue, b), schedulingPlan{Answer: round, Report: true})
	if !r.until(time.Now().Add(time.Minute), func() bool { return r.settled(issue, round, "") }) {
		t.Fatal("setup: the answered processes did not settle before the hold")
	}
	var usable runtime.Locator
	if variant == "noprocess" || variant == "fallback" {
		// Each role's session ends: the operator stops it, which leaves it queued with its session
		// kept and no process, as a claim whose session ended stands.
		usable = *r.stored(r.token(issue, a)).Locator
		r.stop(r.token(issue, a))
		r.stop(r.token(issue, b))
		for _, x := range r.group(issue) {
			if x.Locator != nil || !x.PassedOverByRound() {
				t.Fatal("setup: the no-process fixture has a process or a claim the round does not pass over")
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
	if variant == "pause" {
		// The project's pause stops admission and delivery and cuts no turn; it holds the
		// replacement, which reads it again before it decides, with no move of the bound.
		if status, body := r.d.request(http.MethodPost, "/legion/v1/operator/project/pause", map[string]any{"reason": "fixture pause across the round's bound"}, true); status != http.StatusOK {
			t.Fatalf("pause: %d %s", status, body)
		}
		if _, found, err := r.st.OpenPause(r.ctx, r.cfg.Project); err != nil || !found {
			t.Fatalf("setup: the project's pause is not open: found %t, %v", found, err)
		}
		r.rt.mu.Lock()
		r.rt.unread[issue] = false
		r.rt.mu.Unlock()
	} else if pause, found, err := r.st.OpenPause(r.ctx, r.cfg.Project); err != nil || found {
		t.Fatalf("setup: unrelated project pause %+v %v", pause, err)
	}
	holdStart := time.Now().UTC()
	r.require("watch-before-bound/"+variant, holdStart.Before(bound), "observation must start before the bound")
	r.snapshot(issue)
	row["holds"] = []map[string]any{{"kind": variant, "startedAt": holdStart, "endedAt": nil, "evidence": "independent claims and real runtime read; snapshots in this cohort"}}
	// Observe continuously, not only at the final timestamp: a crossing followed by recovery
	// still fails. This is the hold-gate mutant's failure boundary, never a setup timeout.
	deadline := bound.Add(schedulingLimit + time.Second)
	for time.Now().Before(deadline) {
		if len(r.logLines(schedulingDecisionLog, round)) > 0 || len(r.calls(issue)) > 0 {
			r.failOnce("hold-crossed/"+variant, "replacement decision or runtime call crossed the standing hold")
		}
		time.Sleep(time.Second)
	}
	r.snapshot(issue)
	cleared := time.Now().UTC()
	if variant == "pause" {
		if status, body := r.d.request(http.MethodPost, "/legion/v1/operator/project/resume", nil, true); status != http.StatusOK {
			t.Fatalf("resume: %d %s", status, body)
		}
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
		r.start(r.token(issue, a))
	}
	row["holds"] = []map[string]any{{"kind": variant, "startedAt": holdStart, "endedAt": cleared, "evidence": "fixture established sole hold before setup barrier release, then cleared it"}}
	row["dueAtBound"] = true
	row["lastHoldClearedAt"] = cleared
	// The decision names the round's own bound, its opening plus the grace: a hold that stood
	// past the bound moved nothing (decide holds the line to row's effectiveBound).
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
	r.start(r.token(issue, c))
	ready := r.ready(r.token(issue, c), bound)
	x := r.stored(r.token(issue, c))
	r.snapshot(issue)
	fmt.Printf("NEAR-BOUND ready=%s bound=%s round=%s\n", x.LastReady.Format(time.RFC3339Nano), bound.Format(time.RFC3339Nano), round)
	inRound := ready && x.LastReady.Before(bound) && x.UpdateRound == round && supervise.SaidReady(x.State)
	r.require("nearbound-C-ready", inRound, "C must become ready in the round's pod before its bound")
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
