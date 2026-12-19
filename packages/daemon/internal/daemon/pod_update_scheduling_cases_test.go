//go:build e2e

package daemon

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func schedulingEntered(b *schedulingBarrier) bool {
	select {
	case <-b.entered:
		return true
	default:
		return false
	}
}

func TestPodUpdateSchedulingLive(t *testing.T) {
	// Not parallel: fixtureenv.Live restores the process environment and this proof measures wall-clock deadlines.
	fixtureenv.Live(t)
	const p = "SCHED-1"
	const q = "SCHED-2"
	a, b, c := schedulingRoles.A, schedulingRoles.B, schedulingRoles.C
	r := newSchedulingRig(t, true, map[string][]claim.Role{p: {a, b, c}, q: {a, b, c}})
	all := []claim.Role{a, b, c}
	for _, issue := range []string{p, q} {
		for _, role := range all {
			token := r.token(issue, role)
			if !r.ready(token, time.Now().Add(12*time.Minute)) {
				t.Fatalf("setup: %s never ready", token)
			}
		}
		r.assertPod(r.token(issue, a))
		// C's session ends before the round: the claim is queued with its session kept, which the
		// round passes over, and a start later brings it into the pod while the round is open.
		r.stop(r.token(issue, c))
		for _, role := range []claim.Role{a, b} {
			r.tell(r.token(issue, role), schedulingPlan{Turn: "open"})
		}
		if !r.until(time.Now().Add(time.Minute), func() bool { return r.stored(r.token(issue, b)).State == supervise.StateWorking }) {
			t.Fatal("setup: B's turn barrier did not start")
		}
	}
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
	// All checkpoints below belong to this one wall-clock loop. No wait for P reaching its call,
	// its ask or its decision can postpone Q's independent start of C or omit Q's bound observation.
	qCheckpoint := qo.Add(5 * time.Minute)
	pStarted, qStarted, pEligible, qEligible, pEnded, qEnded := false, false, false, false, false, false
	pAnswered, pAskChecked, qAskChecked, pDecisionChecked, qDecisionChecked := false, false, false, false, false
	pReleased, orphanReleased, standingFailed := false, false, false
	var pc, qc map[string]any
	var pDeadline, qDeadline time.Time
	end := heldAt.Add(schedulingOrphanHold + 4*time.Minute)
	for time.Now().Before(end) {
		now := time.Now().UTC()
		if !pStarted {
			r.start(r.token(p, c))
			pStarted = true
		}
		if !qStarted && !now.Before(qCheckpoint) {
			if !schedulingEntered(pCall) {
				r.fail("P-call-before-Q", "P's actual runtime call is not held; Q's C still starts at its checkpoint")
			}
			r.start(r.token(q, c))
			qStarted = true
		}
		for _, item := range []struct {
			issue, round  string
			opened, bound time.Time
			started       bool
			eligible      *bool
			row           *map[string]any
			deadline      *time.Time
		}{{p, pr, po, pb, pStarted, &pEligible, &pc, &pDeadline}, {q, qr, qo, qb, qStarted, &qEligible, &qc, &qDeadline}} {
			if item.started && !*item.eligible {
				x := r.stored(r.token(item.issue, c))
				if supervise.SaidReady(x.State) && x.Locator != nil && x.UpdateRound == item.round {
					*item.eligible = true
					*item.row = r.selectClaim(x.Token, item.round, item.opened, item.bound)
					*item.deadline = x.LastReady.Add(schedulingLimit)
					margin := 2 * time.Minute
					if item.issue == p {
						margin = 4 * time.Minute
					}
					r.require("setup-margin/"+item.issue, !x.LastReady.After(item.bound.Add(-margin)), "late C eligibility missed the required prebound setup margin")
					r.tell(r.token(item.issue, b), schedulingPlan{Answer: item.round, Report: true})
					r.tell(x.Token, schedulingPlan{Turn: "open"})
				}
			}
		}
		if pEligible && !pEnded {
			bc := r.stored(r.token(p, b))
			if bc.State != supervise.StateWorking && claim.ReadSessionWork(bc.ActivityAt, bc.LastTurnStart, bc.ActivityBackground) == claim.WorkSettled && r.stored(r.token(p, c)).UpdateTaskedAt != nil {
				// C may answer only AFTER B ended and reported. Its own turn then ends and reports.
				r.tell(r.token(p, c), schedulingPlan{Answer: pr, Report: true})
				pEnded = true
			}
		}
		if qEligible && !qEnded {
			bc := r.stored(r.token(q, b))
			if bc.State != supervise.StateWorking && claim.ReadSessionWork(bc.ActivityAt, bc.LastTurnStart, bc.ActivityBackground) == claim.WorkSettled && r.stored(r.token(q, c)).UpdateTaskedAt != nil {
				r.tell(r.token(q, c), schedulingPlan{Report: true})
				qEnded = true
			}
		}
		if pEnded && !pAnswered && r.settled(p, pr, "") {
			pAnswered = true
			x := r.stored(r.token(p, c))
			r.require("P-answer-margin", x.UpdateSignalledAt != nil && !x.UpdateSignalledAt.After(pb.Add(-2*time.Minute)) && !x.ActivityAt.After(pb.Add(-2*time.Minute)) && !now.After(pb.Add(-2*time.Minute)), "C must answer and settle at least two minutes before P's effective bound")
			pRow["answersSettledAt"] = now
			r.snapshot(p)
		}
		if qEnded && qRow["soleUnansweredSnapshotAt"] == nil && !now.After(qb) && r.settled(q, qr, r.token(q, c)) {
			qRow["soleUnansweredSnapshotAt"] = now
			r.snapshot(q)
		}
		if pEligible && !pAskChecked && !now.Before(pDeadline) {
			r.checkAsk(pc, pDeadline)
			pAskChecked = true
		}
		if qEligible && !qAskChecked && !now.Before(qDeadline) {
			r.checkAsk(qc, qDeadline)
			qAskChecked = true
		}
		if !pDecisionChecked && !now.Before(pb) {
			lines := r.logLines(schedulingDecisionLog, pr)
			pRow["decisions"] = lines
			r.require("P-decision", pAnswered && len(lines) > 0, "missing P decision after settled C answer and before P bound")
			for _, line := range lines {
				at, ok := lineTime(line, "decidedAt")
				settled, known := pRow["answersSettledAt"].(time.Time)
				r.require("P-decision-time", ok && known && !at.Before(settled.Add(-time.Second)) && at.Before(pb), "P decision must follow the answer/report and precede its bound")
			}
			pDecisionChecked = true
		}
		if now.Before(qb) && len(r.logLines(schedulingDecisionLog, qr)) > 0 {
			r.failOnce("Q-no-early-decision", "Q decided before its bound with C unanswered")
		}
		if !qDecisionChecked && !now.Before(qb.Add(schedulingLimit)) {
			r.require("Q-sole-unanswered", qRow["soleUnansweredSnapshotAt"] != nil, "claims never established settled C as the sole unanswered hold")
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
	if !pEligible {
		r.fail("P-C-enqueue", "C never became ready and round-bearing; missing ask deadline")
	}
	if !qEligible {
		r.fail("Q-C-enqueue", "C never became ready and round-bearing; missing ask deadline")
	}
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

func (r *schedulingRig) failOnce(name, detail string) {
	r.mu.Lock()
	for _, line := range r.failures {
		if strings.HasPrefix(line, name+":") {
			r.mu.Unlock()
			return
		}
	}
	r.mu.Unlock()
	r.fail(name, "%s", detail)
}
func (r *schedulingRig) completed(row map[string]any) bool {
	issue := row["issue"].(string)
	var completions []map[string]any
	for _, call := range r.calls(issue) {
		if !call.Ended.IsZero() && call.Error == "" {
			completions = append(completions, map[string]any{"at": call.Ended, "startedAt": call.Started})
		}
	}
	row["completions"] = completions
	if len(completions) == 0 {
		return false
	}
	for _, c := range r.group(issue) {
		if c.UpdateRound == row["round"] {
			return false
		}
	}
	pod, read := r.rt.real.IssuePod(issue)
	return read && "pod:"+pod != row["round"]
}
func (r *schedulingRig) checkUnanswered(line map[string]any, token claim.Token) {
	rows, ok := line["unanswered"].([]any)
	if !ok {
		r.fail("Q-decision-fields", "unanswered list missing")
		return
	}
	found := false
	for _, value := range rows {
		if entry, ok := value.(map[string]any); ok && entry["claim"] == string(token) {
			found = true
			ready, dated := lineTime(entry, "lastReady")
			state, _ := entry["deliveryState"].(string)
			var expected map[string]any
			for _, row := range r.selected {
				if row["claim"] == string(token) {
					expected = row
					break
				}
			}
			freshState, stateKnown := entry["state"].(string)
			matched := expected != nil && entry["role"] == string(expected["role"].(claim.Role)) &&
				entry["session"] == expected["session"] && stateKnown && supervise.SaidReady(supervise.ClaimState(freshState))
			r.require("Q-unanswered-fields", matched && dated && sameSchedulingTime(ready, expected["lastReady"].(time.Time)) && state == "delivered",
				"C identity, ready state, exact persisted LastReady and delivered ask state required")
		}
	}
	r.require("Q-unanswered-C", found && len(rows) == 1, "C must be the only unanswered claim")
}
func (r *schedulingRig) checkDurations(issue string, through time.Time) {
	orphanOK, operationOK := false, false
	for _, call := range r.rt.observations() {
		if call.Method == "ReconcileOrphans" && !call.Ended.IsZero() && call.Ended.Sub(call.Started) >= schedulingOrphanHold {
			orphanOK = true
			r.slowSteps = append(r.slowSteps, map[string]any{"step": "orphan-reconciliation", "startedAt": call.Started, "endedAt": call.Ended, "seconds": call.Ended.Sub(call.Started).Seconds(), "sharedSweep": true})
		}
	}
	r.require("orphan-wall-duration", orphanOK, "actual orphan operation must last at least 20 minutes")
	sweepLogged := false
	for _, line := range r.logLines(schedulingSweepLog, "") {
		orphanSeconds, ok := line["orphansSeconds"].(float64)
		if !ok || orphanSeconds < 1200 {
			continue
		}
		start, started := lineTime(line, "startedAt")
		end, ended := lineTime(line, "completedAt")
		total, totalOK := line["seconds"].(float64)
		valid := started && ended && totalOK && total >= 1200 && total >= end.Sub(start).Seconds()-1
		sum := 0.0
		for _, field := range []string{"claimsSeconds", "orphansSeconds", "replacementHoldsSeconds", "pluginRefreshSeconds", "backstopSeconds"} {
			seconds, present := line[field].(float64)
			if !present || seconds < 0 {
				valid = false
			}
			sum += seconds
		}
		r.require("all-sweep-step-fields", valid && sum <= total+2, "every completed sweep needs its own times and a nonnegative numeric duration for every step")
		sweepLogged = true
	}
	r.require("orphan-step-log", sweepLogged, "completed sweep must report its at-least-20-minute orphan step")
	schedulerLogged := false
	for _, line := range r.logLines("supervise: pod update scheduling pass completed", "") {
		if line["mode"] != "walk" && line["mode"] != "asks" {
			r.failOnce("scheduler-mode", "scheduling pass must identify its actual walk or ask-only work")
			continue
		}
		start, started := lineTime(line, "startedAt")
		end, ended := lineTime(line, "completedAt")
		total, totalOK := line["seconds"].(float64)
		active, activeKnown := line["activeReplacements"].(float64)
		valid := started && ended && totalOK && activeKnown && active >= 0 && total >= end.Sub(start).Seconds()-1
		sum := 0.0
		for _, field := range []string{"claimsSeconds", "walkSeconds", "asksSeconds", "dispatchSeconds"} {
			seconds, present := line[field].(float64)
			valid = valid && present && seconds >= 0
			sum += seconds
		}
		r.require("all-scheduler-step-fields", valid && sum <= total+2, "independent scheduler must log actual nonnegative step durations, not replacement time")
		schedulerLogged = true
	}
	r.require("scheduler-pass-log", schedulerLogged, "independent scheduling pass timings are required separately from orphan work")
	for _, line := range r.logLines(schedulingOperationLog, "") {
		start, a := lineTime(line, "startedAt")
		end, b := lineTime(line, "completedAt")
		seconds, ok := line["seconds"].(float64)
		operation, named := line["operation"].(string)
		outcome, classified := line["outcome"].(string)
		if line["issue"] == issue && a && b && ok && named && operation != "" && classified && (outcome == "completed" || outcome == "refused" || outcome == "error") && !end.Before(through) && start.Before(through) && seconds >= end.Sub(start).Seconds()-1 {
			operationOK = true
		}
	}
	r.require("P-operation-log", operationOK, "separate actual operation duration must span Q bound plus two minutes")
}
