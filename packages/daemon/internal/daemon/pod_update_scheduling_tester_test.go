//go:build e2e

package daemon

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// testerLate is one late role of the tester's cases: idle-release-suspended before its round
// opens, resumed into the round's pod while the round is open.
type testerLate struct {
	issue, round  string
	role          claim.Role
	opened, bound time.Time
	margin        time.Duration
	answers       bool
	resumed       bool
	eligible      bool
	ended         bool
	askChecked    bool
	resumedAt     time.Time
	deadline      time.Time
	row           map[string]any
}

// TestPodUpdateSchedulingTesterLateRolesLive is the main case with a second late role in Q: Q's
// D resumes only after Q's C has a committed ask row of the round, so a per-round rather than
// per-claim deduplication would leave D unasked. D answers; C does not. Both barriers stand
// through Q's bound plus two minutes.
func TestPodUpdateSchedulingTesterLateRolesLive(t *testing.T) {
	fixtureenv.Live(t)
	const p = "SCHED-1"
	const q = "SCHED-2"
	a, b, c := schedulingRoles.A, schedulingRoles.B, schedulingRoles.C
	// A reviewer's launch needs a recorded pull request, which this rig has none of, and the
	// daemon wakes a released architect for each notice the fixture's fresh sessions cause.
	d := claim.RoleMerger
	lateRoles := map[string][]claim.Role{p: {c}, q: {c, d}}
	r := newSchedulingRig(t, true, map[string][]claim.Role{p: {a, b, c}, q: {a, b, c, d}})
	for _, issue := range []string{p, q} {
		for _, role := range append([]claim.Role{a, b}, lateRoles[issue]...) {
			if !r.ready(r.token(issue, role), time.Now().Add(12*time.Minute)) {
				t.Fatalf("setup: %s never ready", r.token(issue, role))
			}
		}
		r.assertPod(r.token(issue, a))
		for _, role := range lateRoles[issue] {
			r.suspendBy(r.token(issue, role), supervise.SuspendedByReleased)
		}
		for _, role := range []claim.Role{a, b} {
			r.tell(r.token(issue, role), schedulingPlan{Turn: "open"})
		}
		if !r.until(time.Now().Add(time.Minute), func() bool { return r.stored(r.token(issue, b)).State == supervise.StateWorking }) {
			t.Fatal("setup: B's turn barrier did not start")
		}
	}
	suspended := time.Now().UTC()
	pr, po, pb := r.open(p)
	qr, qo, qb := r.open(q)
	pRow := r.newRoundRow(p, pr, po, pb)
	pRow["endedBeforeBound"] = true
	qRow := r.newRoundRow(q, qr, qo, qb)
	qRow["dueAtBound"] = true
	qRow["onlyUnansweredHold"] = true
	for _, pair := range []struct {
		issue, round  string
		opened, bound time.Time
	}{{p, pr, po, pb}, {q, qr, qo, qb}} {
		for _, role := range []claim.Role{a, b} {
			token := r.token(pair.issue, role)
			row := r.selectClaim(token, pair.round, pair.opened, pair.bound)
			r.checkAsk(row, pair.opened.Add(schedulingLimit))
			plan := schedulingPlan{Answer: pair.round, Report: true}
			if role == b {
				plan.Turn = "open"
			}
			r.tell(token, plan)
		}
	}
	if !r.until(time.Now().Add(time.Minute), func() bool {
		for _, issue := range []string{p, q} {
			for _, role := range []claim.Role{a, b} {
				if r.stored(r.token(issue, role)).UpdateSignalledAt == nil {
					return false
				}
			}
		}
		return true
	}) {
		t.Fatal("setup: A/B did not answer before orphan hold")
	}
	orphan := newSchedulingBarrier()
	pCall := newSchedulingBarrier()
	r.rt.mu.Lock()
	r.rt.orphan = orphan
	r.rt.replacements[p] = pCall
	r.rt.mu.Unlock()
	if !r.until(time.Now().Add(2*time.Minute), func() bool { return schedulingEntered(orphan) }) {
		t.Fatal("setup: production orphan sweep never reached barrier")
	}
	heldAt := time.Now().UTC()
	fmt.Printf("ORPHAN-HELD at=%s\n", heldAt.Format(time.RFC3339Nano))
	pc := &testerLate{issue: p, round: pr, role: c, opened: po, bound: pb, margin: 4 * time.Minute, answers: true}
	qc := &testerLate{issue: q, round: qr, role: c, opened: qo, bound: qb, margin: 2 * time.Minute}
	qd := &testerLate{issue: q, round: qr, role: d, opened: qo, bound: qb, margin: 2 * time.Minute, answers: true}
	late := []*testerLate{pc, qc, qd}
	qCheckpoint := qo.Add(5 * time.Minute)
	pBEnded, qBEnded, pAnswered, pDecisionChecked, qDecisionChecked := false, false, false, false, false
	pReleased, orphanReleased, standingFailed, dOrderChecked := false, false, false, false
	// The round's end clears the claim's round marks, so D's answer is read while the round stands.
	var dAnsweredAt *time.Time
	end := heldAt.Add(schedulingOrphanHold + 4*time.Minute)
	for time.Now().Before(end) {
		now := time.Now().UTC()
		if !pc.resumed {
			r.action(r.token(p, c), "resume")
			pc.resumed, pc.resumedAt = true, now
		}
		if !qc.resumed && !now.Before(qCheckpoint) {
			if !schedulingEntered(pCall) {
				r.fail("P-call-before-Q", "P's actual runtime call is not held; Q still resumes at its checkpoint")
			}
			r.action(r.token(q, c), "resume")
			qc.resumed, qc.resumedAt = true, now
		}
		// D waits for C's committed ask row, or for a fixed fallback so that a control that never
		// asks C still observes D and Q's bound.
		if qc.resumed && !qd.resumed && (len(r.askRows(q, qr, c)) > 0 || !now.Before(qCheckpoint.Add(90*time.Second))) {
			r.resumeLate(r.token(q, d))
			qd.resumed, qd.resumedAt = true, now
			fmt.Printf("Q-D-RESUMED at=%s cAskRows=%d\n", now.Format(time.RFC3339Nano), len(r.askRows(q, qr, c)))
		}
		for _, l := range late {
			if !l.resumed || l.eligible {
				continue
			}
			x := r.stored(r.token(l.issue, l.role))
			if supervise.SaidReady(x.State) && x.Locator != nil && x.UpdateRound == l.round && x.LastReady.After(suspended) {
				l.eligible = true
				l.row = r.selectClaim(x.Token, l.round, l.opened, l.bound)
				l.deadline = x.LastReady.Add(schedulingLimit)
				fmt.Printf("LATE-ELIGIBLE claim=%s resumed=%s lastReady=%s bound=%s\n", x.Token, l.resumedAt.Format(time.RFC3339Nano), x.LastReady.Format(time.RFC3339Nano), l.bound.Format(time.RFC3339Nano))
				r.require("setup-margin/"+string(x.Token), !x.LastReady.After(l.bound.Add(-l.margin)), "late eligibility missed the required prebound setup margin")
				r.tell(x.Token, schedulingPlan{Turn: "open"})
			}
		}
		if !pBEnded && pc.eligible {
			r.tell(r.token(p, b), schedulingPlan{Answer: pr, Report: true})
			pBEnded = true
		}
		if !qBEnded && qc.eligible && qd.eligible {
			r.tell(r.token(q, b), schedulingPlan{Answer: qr, Report: true})
			qBEnded = true
		}
		for _, l := range late {
			if !l.eligible || l.ended {
				continue
			}
			if (l.issue == p && !pBEnded) || (l.issue == q && !qBEnded) {
				continue
			}
			bc := r.stored(r.token(l.issue, b))
			if bc.State != supervise.StateWorking && claim.ReadSessionWork(bc.ActivityAt, bc.LastTurnStart, bc.ActivityBackground) == claim.WorkSettled && r.stored(r.token(l.issue, l.role)).UpdateTaskedAt != nil {
				plan := schedulingPlan{Report: true}
				if l.answers {
					plan.Answer = l.round
				}
				r.tell(r.token(l.issue, l.role), plan)
				l.ended = true
			}
		}
		if !dOrderChecked && qd.eligible && len(r.askRows(q, qr, d)) > 0 {
			cRows := r.askRows(q, qr, c)
			dReady := qd.row["lastReady"].(time.Time)
			ok := len(cRows) == 1 && dReady.After(cRows[0]["rowAt"].(time.Time))
			r.require("setup-D-ready-after-C-ask", ok, fmt.Sprintf("D must become ready after C's committed ask row; cRows=%d dReady=%s", len(cRows), dReady.Format(time.RFC3339Nano)))
			dOrderChecked = true
		}
		if dAnsweredAt == nil && qd.eligible {
			if x := r.stored(r.token(q, d)); x.UpdateRound == qr && x.UpdateSignalledAt != nil {
				dAnsweredAt = x.UpdateSignalledAt
			}
		}
		if pc.ended && !pAnswered && r.settled(p, pr, "") {
			pAnswered = true
			x := r.stored(r.token(p, c))
			r.require("P-answer-margin", x.UpdateSignalledAt != nil && !x.UpdateSignalledAt.After(pb.Add(-2*time.Minute)) && !now.After(pb.Add(-2*time.Minute)), "C must answer and settle at least two minutes before P's effective bound")
			pRow["answersSettledAt"] = now
			r.snapshot(p)
		}
		if qc.ended && qd.ended && qRow["soleUnansweredSnapshotAt"] == nil && !now.After(qb) && r.settled(q, qr, r.token(q, c)) {
			qRow["soleUnansweredSnapshotAt"] = now
			r.snapshot(q)
		}
		for _, l := range late {
			if l.eligible && !l.askChecked && !now.Before(l.deadline) {
				r.checkAsk(l.row, l.deadline)
				l.askChecked = true
			}
		}
		if !pDecisionChecked && !now.Before(pb) {
			lines := r.logLines(schedulingDecisionLog, pr)
			pRow["decisions"] = lines
			r.require("P-decision", pAnswered && len(lines) > 0, "missing P decision after settled C answer and before P bound")
			pDecisionChecked = true
		}
		if now.Before(qb) && len(r.logLines(schedulingDecisionLog, qr)) > 0 {
			r.failOnce("Q-no-early-decision", "Q decided before its bound with C unanswered")
		}
		if !qDecisionChecked && !now.Before(qb.Add(schedulingLimit)) {
			r.require("Q-sole-unanswered", qRow["soleUnansweredSnapshotAt"] != nil, "claims never established settled C as the sole unanswered hold with D answered")
			r.require("Q-D-answered-before-bound", dAnsweredAt != nil && dAnsweredAt.Before(qb), "the second late role's answer must be recorded before Q's bound")
			r.decide(qRow, qb, qb.Add(schedulingLimit))
			r.require("Q-both-barriers", !pReleased && !orphanReleased && schedulingEntered(pCall), "Q deadline must be observed while both actual runtime barriers stand")
			for _, line := range r.logLines(schedulingDecisionLog, qr) {
				r.checkUnanswered(line, r.token(q, c))
			}
			fmt.Println("Q-BOUND-OBSERVED")
			qDecisionChecked = true
		}
		if schedulingEntered(pCall) && !pReleased {
			var n int
			err := r.st.Pool().QueryRow(r.ctx, `select count(*) from pod_replacements where issue=$1`, p).Scan(&n)
			if !standingFailed && (err != nil || n != 1 || len(r.calls(p)) != 1) {
				r.fail("P-standing-record", "held operation needs exactly one standing record and runtime call; records=%d calls=%d err=%v", n, len(r.calls(p)), err)
				standingFailed = true
			}
		}
		if qDecisionChecked && !pReleased && now.After(qb.Add(schedulingLimit+2*time.Second)) {
			pCall.letGo()
			pReleased = true
		}
		if !orphanReleased && !now.Before(heldAt.Add(schedulingOrphanHold)) {
			orphan.letGo()
			orphanReleased = true
		}
		if qDecisionChecked && pReleased && orphanReleased && r.completed(pRow) && r.completed(qRow) {
			break
		}
		time.Sleep(time.Second)
	}
	pCall.letGo()
	orphan.letGo()
	for _, l := range late {
		if !l.eligible {
			r.fail("late-enqueue/"+l.issue+"/"+string(l.role), "late role never became ready and round-bearing; missing ask deadline")
		} else if !l.askChecked {
			r.checkAsk(l.row, time.Now())
		}
	}
	r.require("D-order-checked", dOrderChecked, "D's ask row never appeared, so the per-claim ordering was not observed")
	if !qDecisionChecked {
		r.fail("Q-bound", "Q observation loop ended without its bound checkpoint")
	}
	for _, row := range []map[string]any{pRow, qRow} {
		r.require("eventual-completion/"+row["issue"].(string), r.completed(row), "completion after barrier release is required separately from decision timing")
	}
	r.until(time.Now().Add(time.Minute), func() bool {
		for _, line := range r.logLines(schedulingSweepLog, "") {
			if seconds, ok := line["orphansSeconds"].(float64); ok && seconds >= 1200 {
				return true
			}
		}
		return false
	})
	r.checkDurations(p, qb.Add(schedulingLimit))
	r.finish()
}

// TestPodUpdateSchedulingTesterNearBoundLive resumes two late roles inside the last two minutes
// before the bound: C about 100 seconds before it, D about 20 seconds before it. Neither answers.
// It records whether and when each was asked, and requires the decision at the original bound,
// within two minutes, naming each ready late role with the delivery state the independent ask rows
// and claim marks give.
func TestPodUpdateSchedulingTesterNearBoundLive(t *testing.T) {
	fixtureenv.Live(t)
	const issue = "SCHED-10"
	a, b, c := schedulingRoles.A, schedulingRoles.B, schedulingRoles.C
	d := claim.RoleMerger
	roles := []claim.Role{a, b, c, d}
	r := newSchedulingRig(t, true, map[string][]claim.Role{issue: roles})
	for _, role := range roles {
		if !r.ready(r.token(issue, role), time.Now().Add(12*time.Minute)) {
			t.Fatalf("setup: %s not ready", r.token(issue, role))
		}
	}
	r.assertPod(r.token(issue, a))
	r.suspendBy(r.token(issue, c), supervise.SuspendedByReleased)
	r.suspendBy(r.token(issue, d), supervise.SuspendedByReleased)
	r.tell(r.token(issue, b), schedulingPlan{Turn: "open"})
	suspended := time.Now().UTC()
	round, opened, bound := r.open(issue)
	row := r.newRoundRow(issue, round, opened, bound)
	row["dueAtBound"] = true
	candidate := r.selectClaim(r.token(issue, a), round, opened, bound)
	r.checkAsk(candidate, opened.Add(schedulingLimit))
	r.tell(r.token(issue, a), schedulingPlan{Answer: round, Report: true})
	type nearRole struct {
		role        claim.Role
		resumeAt    time.Time
		resumed     bool
		eligible    bool
		lastReady   time.Time
		deliveredAt *time.Time
	}
	near := []*nearRole{{role: c, resumeAt: bound.Add(-100 * time.Second)}, {role: d, resumeAt: bound.Add(-20 * time.Second)}}
	bEnded := false
	for time.Now().Before(bound.Add(schedulingLimit + 5*time.Second)) {
		now := time.Now().UTC()
		for _, n := range near {
			token := r.token(issue, n.role)
			if !n.resumed && !now.Before(n.resumeAt) {
				r.resumeLate(token)
				n.resumed = true
				fmt.Printf("NEAR-BOUND-RESUME claim=%s at=%s bound=%s\n", token, now.Format(time.RFC3339Nano), bound.Format(time.RFC3339Nano))
			}
			if n.resumed {
				x := r.stored(token)
				if !n.eligible && supervise.SaidReady(x.State) && x.Locator != nil && x.UpdateRound == round && x.LastReady.After(suspended) {
					n.eligible, n.lastReady = true, x.LastReady
					r.snapshot(issue)
					r.tell(token, schedulingPlan{Report: true})
					fmt.Printf("NEAR-BOUND-READY claim=%s lastReady=%s beforeBound=%s\n", token, x.LastReady.Format(time.RFC3339Nano), bound.Sub(x.LastReady))
				}
				if n.deliveredAt == nil && x.UpdateRound == round && x.UpdateTaskedAt != nil {
					n.deliveredAt = x.UpdateTaskedAt
				}
			}
		}
		if !bEnded && near[0].eligible {
			r.tell(r.token(issue, b), schedulingPlan{Answer: round, Report: true})
			bEnded = true
		}
		if now.Before(bound) && len(r.logLines(schedulingDecisionLog, round)) > 0 {
			r.failOnce("nearbound2-no-early-decision", "the round was decided before its bound with a ready late role unanswered")
		}
		if !now.Before(bound) && len(r.logLines(schedulingDecisionLog, round)) > 0 {
			break
		}
		time.Sleep(time.Second)
	}
	r.require("setup-nearbound2-C", near[0].eligible && near[0].lastReady.After(bound.Add(-schedulingLimit)) && near[0].lastReady.Before(bound.Add(-30*time.Second)),
		"C must become ready inside the final two minutes, at least 30 seconds before the bound")
	r.snapshot(issue)
	r.decide(row, bound, bound.Add(schedulingLimit))
	lines := r.logLines(schedulingDecisionLog, round)
	r.require("nearbound2-one-decision", len(lines) == 1, fmt.Sprintf("exactly one decision line; got %d", len(lines)))
	for _, line := range lines {
		decided, _ := schedulingLineTime(line, "decidedAt")
		logged, ok := schedulingLineTime(line, "effectiveBound")
		r.require("nearbound2-no-new-grace", ok && sameSchedulingTime(logged, bound) && line["atTheBound"] == true, "the decision must be at the original bound, with no extension")
		entries, _ := line["unanswered"].([]any)
		seen := map[string]map[string]any{}
		for _, value := range entries {
			if entry, ok := value.(map[string]any); ok {
				seen[fmt.Sprint(entry["claim"])] = entry
			}
		}
		for _, n := range near {
			token := r.token(issue, n.role)
			entry, listed := seen[string(token)]
			rows := r.askRows(issue, round, n.role)
			var askAt time.Time
			if len(rows) > 0 {
				askAt = rows[0]["rowAt"].(time.Time)
			}
			fmt.Printf("NEAR-BOUND-ASK claim=%s lastReady=%s askRows=%d firstRowAt=%s deliveredAt=%v decidedAt=%s listed=%t deliveryState=%v\n",
				token, n.lastReady.Format(time.RFC3339Nano), len(rows), askAt.Format(time.RFC3339Nano), n.deliveredAt, decided.Format(time.RFC3339Nano), listed, entry["deliveryState"])
			r.require("nearbound2-ask-count/"+string(token), len(rows) <= 1, fmt.Sprintf("at most one ask row; got %d", len(rows)))
			r.require("nearbound2-no-ask-after-decision/"+string(token), len(rows) == 0 || !askAt.After(decided.Add(time.Second)), "no ask may be committed after the round's decision")
			if !n.eligible || !n.lastReady.Before(decided) {
				fmt.Printf("NEAR-BOUND-INCONCLUSIVE claim=%s: not ready before the decision\n", token)
				continue
			}
			r.require("nearbound2-listed/"+string(token), listed && sameSchedulingTime(mustLineTime(entry, "lastReady"), n.lastReady), "a ready unanswered late role must be named with its exact last ready")
			// The loop polls each second, so a mark within two seconds of the decision is either.
			state, _ := entry["deliveryState"].(string)
			delivered := n.deliveredAt != nil && n.deliveredAt.Before(decided.Add(-2*time.Second))
			rowBefore := len(rows) > 0 && !askAt.After(decided.Add(time.Second))
			consistent := false
			switch state {
			case "delivered":
				consistent = delivered || rowBefore
			case "queued":
				consistent = rowBefore && !delivered
			case "unasked":
				consistent = len(rows) == 0 || askAt.After(decided.Add(-2*time.Second))
			}
			r.require("nearbound2-delivery-state/"+string(token), consistent, fmt.Sprintf("delivery state %q, independent evidence: delivered=%t rowBefore=%t rows=%d", state, delivered, rowBefore, len(rows)))
		}
		r.require("nearbound2-only-late-unanswered", len(entries) == len(seen) && func() bool {
			for key := range seen {
				if key != string(r.token(issue, c)) && key != string(r.token(issue, d)) {
					return false
				}
			}
			return true
		}(), "only the late roles may be unanswered")
	}
	r.require("nearbound2-completion", r.until(time.Now().Add(4*time.Minute), func() bool { return r.completed(row) }), "the decided replacement must complete")
	r.finish()
}

func mustLineTime(line map[string]any, key string) time.Time {
	at, _ := schedulingLineTime(line, key)
	return at
}

// resumeLate is the operator's resume of a released late role. A role the daemon woke already
// is printed rather than failed: its readiness is what the case observes.
func (r *schedulingRig) resumeLate(token claim.Token) {
	status, body := r.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/resume", nil, true)
	if status == http.StatusOK || status == http.StatusAccepted {
		return
	}
	if status == http.StatusConflict && strings.Contains(string(body), "not suspended") {
		fmt.Printf("LATE-ALREADY-WOKEN claim=%s at=%s answer=%s\n", token, time.Now().UTC().Format(time.RFC3339Nano), body)
		return
	}
	r.t.Fatalf("resume %s: %d %s", token, status, body)
}

// TestPodUpdateSchedulingTesterSlowRecoveryLive: two other rounds' replacement calls fail, so their
// records stand, and every read of those acts waits as two API reads that run out their 30-second
// timeouts would (55 s) and fails, as under a slow API server. Q's round is open across it. Q's
// late role must still be asked within two minutes of its last ready, and Q decided within two
// minutes of its bound.
func TestPodUpdateSchedulingTesterSlowRecoveryLive(t *testing.T) {
	fixtureenv.Live(t)
	const r1, r2, q = "SCHED-21", "SCHED-22", "SCHED-23"
	a, b, c := schedulingRoles.A, schedulingRoles.B, schedulingRoles.C
	seeds := map[string][]claim.Role{r1: {a}, r2: {a}, q: {a, b, c}}
	r := newSchedulingRig(t, true, seeds)
	for issue, roles := range seeds {
		for _, role := range roles {
			if !r.ready(r.token(issue, role), time.Now().Add(12*time.Minute)) {
				t.Fatalf("setup: %s never ready", r.token(issue, role))
			}
		}
	}
	r.assertPod(r.token(q, a))
	r.suspendBy(r.token(q, c), supervise.SuspendedByReleased)
	suspended := time.Now().UTC()
	r.rt.mu.Lock()
	r.rt.failReplace = map[string]bool{r1: true, r2: true}
	r.rt.slowAct = map[string]time.Duration{r1: 55 * time.Second, r2: 55 * time.Second}
	r.rt.mu.Unlock()

	for _, issue := range []string{r1, r2} {
		round, _, _ := r.open(issue)
		token := r.token(issue, a)
		if !r.until(time.Now().Add(3*time.Minute), func() bool { return r.stored(token).UpdateTaskedAt != nil }) {
			t.Fatalf("setup: %s was never asked", token)
		}
		r.tell(token, schedulingPlan{Answer: round, Report: true})
	}
	slowSince := time.Time{}
	if !r.until(time.Now().Add(8*time.Minute), func() bool {
		reads := map[string]bool{}
		for _, call := range r.rt.observations() {
			if call.Method == "ReadAct" && !call.Ended.IsZero() && call.Ended.Sub(call.Started) >= 50*time.Second {
				reads[call.Issue] = true
				if slowSince.IsZero() || call.Started.Before(slowSince) {
					slowSince = call.Started
				}
			}
		}
		return reads[r1] && reads[r2]
	}) {
		t.Fatal("setup: the two failed replacements' records were never read slowly")
	}
	fmt.Printf("SLOW-RECOVERY records-slow-since=%s\n", slowSince.Format(time.RFC3339Nano))

	qr, qo, qb := r.openWithin(q, 8*time.Minute)
	qRow := r.newRoundRow(q, qr, qo, qb)
	qRow["dueAtBound"] = true
	for _, role := range []claim.Role{a, b} {
		row := r.selectClaim(r.token(q, role), qr, qo, qb)
		r.checkAsk(row, qo.Add(schedulingLimit))
	}
	r.tell(r.token(q, a), schedulingPlan{Answer: qr, Report: true})
	r.tell(r.token(q, b), schedulingPlan{Report: true})

	resumeAt := qo.Add(5 * time.Minute)
	if wait := time.Until(resumeAt); wait > 0 {
		time.Sleep(wait)
	}
	r.resumeLate(r.token(q, c))
	var cRow map[string]any
	var cDeadline time.Time
	cAsked := false
	for time.Now().Before(qb.Add(6 * time.Minute)) {
		now := time.Now().UTC()
		if cRow == nil {
			x := r.stored(r.token(q, c))
			if supervise.SaidReady(x.State) && x.Locator != nil && x.UpdateRound == qr && x.LastReady.After(suspended) {
				cRow = r.selectClaim(x.Token, qr, qo, qb)
				cDeadline = x.LastReady.Add(schedulingLimit)
				r.tell(x.Token, schedulingPlan{Report: true})
				fmt.Printf("SLOW-RECOVERY C-ready lastReady=%s bound=%s\n", x.LastReady.Format(time.RFC3339Nano), qb.Format(time.RFC3339Nano))
			}
		}
		if cRow != nil && !cAsked && !now.Before(cDeadline) {
			r.checkAsk(cRow, cDeadline)
			cAsked = true
		}
		if now.Before(qb) && len(r.logLines(schedulingDecisionLog, qr)) > 0 {
			r.failOnce("slowrecovery-no-early-decision", "Q decided before its bound with B and C unanswered")
		}
		if !now.Before(qb) && len(r.logLines(schedulingDecisionLog, qr)) > 0 && cAsked {
			break
		}
		time.Sleep(time.Second)
	}
	for _, line := range r.logLines("supervise: pod update scheduling pass completed", "") {
		if line["mode"] == "walk" {
			fmt.Printf("SLOW-RECOVERY walk startedAt=%v seconds=%v walkSeconds=%v\n", line["startedAt"], line["seconds"], line["walkSeconds"])
		}
	}
	for _, line := range r.logLines(schedulingDecisionLog, qr) {
		at, _ := schedulingLineTime(line, "decidedAt")
		fmt.Printf("SLOW-RECOVERY Q-decided decidedAt=%s afterBound=%s\n", at.Format(time.RFC3339Nano), at.Sub(qb))
	}
	r.require("slowrecovery-C-eligible", cRow != nil, "Q's late role never became ready and round-bearing")
	r.decide(qRow, qb, qb.Add(schedulingLimit))
	r.finish()
}

// openWithin is the rig's open with a longer wait: under slow walks a round opens only at the end
// of the walk that reads its drift.
func (r *schedulingRig) openWithin(issue string, within time.Duration) (string, time.Time, time.Time) {
	for _, candidate := range r.group(issue) {
		r.mu.Lock()
		r.candidates[candidate.Token] = candidate
		r.mu.Unlock()
	}
	r.rt.mu.Lock()
	r.rt.drift[issue] = true
	r.rt.mu.Unlock()
	var round string
	var opened time.Time
	if !r.until(time.Now().Add(within), func() bool {
		for _, c := range r.group(issue) {
			if c.UpdateRound == "" || c.UpdateOpenedAt == nil {
				return false
			}
			round = c.UpdateRound
			if opened.IsZero() || c.UpdateOpenedAt.Before(opened) {
				opened = *c.UpdateOpenedAt
			}
		}
		return round != ""
	}) {
		r.t.Fatalf("setup: no round over %s within %s", issue, within)
	}
	bound := opened.Add(schedulingGrace)
	fmt.Printf("ROUND issue=%s round=%s opened=%s effectiveBound=%s\n", issue, round, opened.Format(time.RFC3339Nano), bound.Format(time.RFC3339Nano))
	return round, opened, bound
}
