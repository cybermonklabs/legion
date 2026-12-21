//go:build e2e

package daemon

import (
	"fmt"
	"slices"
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

// firstCall is the start of the issue's first runtime replacement call since opened.
func (r *schedulingRig) firstCall(issue string, opened time.Time) (time.Time, bool) {
	var first time.Time
	for _, call := range r.replacementCalls(issue) {
		if !call.Started.Before(opened) && (first.IsZero() || call.Started.Before(first)) {
			first = call.Started
		}
	}
	return first, !first.IsZero()
}

// decidedAt is when the daemon first decided the issue's replacement in round, as the proof sees
// it: the earlier of its first decision line and its first runtime replacement call since opened.
// A build that writes no decision line makes that call as it decides, so a control is judged on
// this time against the deadline, never on whether the line exists.
func (r *schedulingRig) decidedAt(issue, round string, opened time.Time) (time.Time, bool) {
	first, found := r.firstCall(issue, opened)
	for _, line := range r.logLines(schedulingDecisionLog, round) {
		if at, ok := schedulingLineTime(line, "decidedAt"); ok && (!found || at.Before(first)) {
			first, found = at, true
		}
	}
	return first, found
}

// firstAskRow is the commit time of the first ask row of role in round.
func (r *schedulingRig) firstAskRow(issue, round string, role claim.Role) (time.Time, bool) {
	var first time.Time
	for _, row := range r.askRows(issue, round, role) {
		if at := row["rowAt"].(time.Time); first.IsZero() || at.Before(first) {
			first = at
		}
	}
	return first, !first.IsZero()
}

// standingRecords is how many replacement records of the issue stand in the store.
func (r *schedulingRig) standingRecords(issue string) int {
	var n int
	if err := r.st.Pool().QueryRow(r.ctx, `select count(*) from pod_replacements where issue=$1`, issue).Scan(&n); err != nil {
		r.t.Fatalf("count the replacement records of %s: %v", issue, err)
	}
	return n
}

func schedulingSeen(at time.Time, ok bool) string {
	if !ok {
		return "none"
	}
	return at.Format(time.RFC3339Nano)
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
		r.suspendBy(r.token(issue, c), supervise.SuspendedByReleased)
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
	// its ask or its decision can postpone Q's independent resume or omit Q's bound observation.
	qCheckpoint := qo.Add(5 * time.Minute)
	pResumed, qResumed, pEligible, qEligible, pEnded, qEnded := false, false, false, false, false, false
	pAnswered, pAskChecked, qAskChecked, pDecisionChecked, qDecisionChecked := false, false, false, false, false
	pReleased, orphanReleased, standingFailed := false, false, false
	var pc, qc map[string]any
	var pDeadline, qDeadline time.Time
	end := heldAt.Add(schedulingOrphanHold + 4*time.Minute)
	for time.Now().Before(end) {
		now := time.Now().UTC()
		if !pResumed {
			r.action(r.token(p, c), "resume")
			pResumed = true
		}
		if !qResumed && !now.Before(qCheckpoint) {
			if !schedulingEntered(pCall) {
				r.fail("P-call-before-Q", "P's actual runtime call is not held; Q still resumes at its checkpoint")
			}
			r.action(r.token(q, c), "resume")
			qResumed = true
		}
		for _, item := range []struct {
			issue, round  string
			opened, bound time.Time
			resumed       bool
			eligible      *bool
			row           *map[string]any
			deadline      *time.Time
		}{{p, pr, po, pb, pResumed, &pEligible, &pc, &pDeadline}, {q, qr, qo, qb, qResumed, &qEligible, &qc, &qDeadline}} {
			if item.resumed && !*item.eligible {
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
			if x.UpdateSignalledAt != nil {
				settled := x.ActivityAt
				if x.UpdateSignalledAt.After(settled) {
					settled = *x.UpdateSignalledAt
				}
				pRow["answersSettledAt"] = settled
			}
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
				at, ok := schedulingLineTime(line, "decidedAt")
				settled, known := pRow["answersSettledAt"].(time.Time)
				r.require("P-decision-time", ok && known && at.After(settled) && at.Before(pb), "P decision must follow C's answer and settled report and precede its bound")
			}
			at, ok := r.decidedAt(p, pr, po)
			r.require("decided-before-bound/"+p, ok && at.Before(pb), fmt.Sprintf("P's decision, seen as its decision line or its first runtime replacement call, must come before P's bound %s; first seen %s",
				pb.Format(time.RFC3339Nano), schedulingSeen(at, ok)))
			pDecisionChecked = true
		}
		if now.Before(qb) && len(r.logLines(schedulingDecisionLog, qr)) > 0 {
			r.failOnce("Q-no-early-decision", "Q decided before its bound with C unanswered")
		}
		if !qDecisionChecked && !now.Before(qb.Add(schedulingLimit)) {
			r.require("Q-sole-unanswered", qRow["soleUnansweredSnapshotAt"] != nil, "claims never established settled C as the sole unanswered hold")
			r.decide(qRow, qb, qb.Add(schedulingLimit))
			at, ok := r.decidedAt(q, qr, qo)
			r.require("decided-by-deadline/"+q, ok && !at.Before(qb) && !at.After(qb.Add(schedulingLimit)),
				fmt.Sprintf("Q's decision, seen as its decision line or its first runtime replacement call, must come between its bound %s and two minutes after; first seen %s",
					qb.Format(time.RFC3339Nano), schedulingSeen(at, ok)))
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
	// P's held call outlives its own deadline, so where it fails, P's round is decided again after
	// its bound: the round was not over at its bound, and its in-flight replacement held it
	// (finish records that operation as a hold).
	for _, line := range r.logLines(schedulingDecisionLog, pr) {
		if at, ok := schedulingLineTime(line, "decidedAt"); ok && at.After(pb) {
			delete(pRow, "endedBeforeBound")
			pRow["dueAtBound"] = true
		}
	}
	r.finish()
}

// TestPodUpdateSchedulingRecordsLive is the standing-records case of c-records. The replacement
// calls of two other issues' rounds fail, so their records stand, and each read of their acts
// fails at once until Q's round is recorded open; from then each read waits until Q's effective
// bound plus three minutes and fails, as reads of an API server that does not answer would. Q's A
// and B answer, B with a turn held open as the main case's barrier until C is ready; Q's late role
// C is resumed once a held read is in flight and stays Q's only unanswered hold. C's ask and Q's
// decision must come on time, each finish of a standing issue's records must log its duration,
// and neither standing issue may be decided while its record stands. The within-30s checks judge
// the control built from the change before its finish of standing records left the walk's turn:
// it must miss C's ask and Q's runtime call by at least 30 s.
func TestPodUpdateSchedulingRecordsLive(t *testing.T) {
	// Not parallel: fixtureenv.Live restores the process environment and this proof measures wall-clock deadlines.
	fixtureenv.Live(t)
	const q, r1, r2 = "SCHED-40", "SCHED-41", "SCHED-42"
	a, b, c := schedulingRoles.A, schedulingRoles.B, schedulingRoles.C
	standing := []string{r1, r2}
	seeds := map[string][]claim.Role{q: {a, b, c}, r1: {a}, r2: {a}}
	r := newSchedulingRig(t, true, seeds)
	for issue, roles := range seeds {
		for _, role := range roles {
			if token := r.token(issue, role); !r.ready(token, time.Now().Add(12*time.Minute)) {
				t.Fatalf("setup: %s never ready", token)
			}
		}
	}
	r.assertPod(r.token(q, a))
	r.suspendBy(r.token(q, c), supervise.SuspendedByReleased)
	r.rt.mu.Lock()
	r.rt.failReplace = map[string]bool{r1: true, r2: true}
	r.rt.failAct = map[string]bool{r1: true, r2: true}
	r.rt.mu.Unlock()

	for _, issue := range standing {
		round, _, _ := r.open(issue)
		token := r.token(issue, a)
		if !r.until(time.Now().Add(3*time.Minute), func() bool { return r.stored(token).UpdateTaskedAt != nil }) {
			t.Fatalf("setup: %s was never asked", token)
		}
		r.tell(token, schedulingPlan{Answer: round, Report: true})
	}
	failedAt := map[string]time.Time{}
	if !r.until(time.Now().Add(5*time.Minute), func() bool {
		for _, issue := range standing {
			for _, call := range r.calls(issue) {
				if _, seen := failedAt[issue]; !seen && call.Method == "ReplacePod" && call.Error != "" && r.standingRecords(issue) > 0 {
					failedAt[issue] = call.Started
				}
			}
		}
		return len(failedAt) == len(standing)
	}) {
		t.Fatalf("setup: the replacement calls of %v failed with their records standing at %v, want each", standing, failedAt)
	}

	// B keeps a turn open as the main case's setup barrier, so Q's round cannot end while its
	// released C has no process: a released claim holds no round, and A and B alone answer.
	for _, role := range []claim.Role{a, b} {
		r.tell(r.token(q, role), schedulingPlan{Turn: "open"})
	}
	if !r.until(time.Now().Add(time.Minute), func() bool { return r.stored(r.token(q, b)).State == supervise.StateWorking }) {
		t.Fatal("setup: B's turn barrier did not start")
	}
	qr, qo, qb := r.open(q)
	holdStart := time.Now().UTC()
	held := qb.Add(3 * time.Minute)
	r.rt.mu.Lock()
	r.rt.actHeldUntil = held
	r.rt.mu.Unlock()
	fmt.Printf("ACT-READS-HELD from=%s until=%s\n", holdStart.Format(time.RFC3339Nano), held.Format(time.RFC3339Nano))
	qRow := r.newRoundRow(q, qr, qo, qb)
	qRow["dueAtBound"] = true
	qRow["onlyUnansweredHold"] = true
	for _, role := range []claim.Role{a, b} {
		token := r.token(q, role)
		r.checkAsk(r.selectClaim(token, qr, qo, qb), qo.Add(schedulingLimit))
		plan := schedulingPlan{Answer: qr, Report: true}
		if role == b {
			plan.Turn = "open"
		}
		r.tell(token, plan)
	}

	cToken := r.token(q, c)
	if !r.until(qb.Add(-5*time.Minute), func() bool {
		for _, issue := range standing {
			for _, call := range r.calls(issue) {
				if call.Method == "ReadAct" && !call.Started.Before(holdStart) && call.Ended.IsZero() {
					return true
				}
			}
		}
		return false
	}) {
		t.Fatalf("setup: no read of a standing record's act was held by %s", qb.Add(-5*time.Minute).Format(time.RFC3339Nano))
	}
	r.action(cToken, "resume")
	var cRow map[string]any
	var cDeadline time.Time
	cAskChecked, cLateChecked, qDecisionChecked, qLateChecked, cEnded := false, false, false, false, false
	for end := held.Add(2 * time.Minute); time.Now().Before(end); time.Sleep(time.Second) {
		now := time.Now().UTC()
		if cRow == nil {
			if x := r.stored(cToken); supervise.SaidReady(x.State) && x.Locator != nil && x.UpdateRound == qr && x.LastReady.After(holdStart) {
				cRow = r.selectClaim(cToken, qr, qo, qb)
				cDeadline = x.LastReady.Add(schedulingLimit)
				r.require("setup-margin/"+q, !x.LastReady.After(qb.Add(-2*time.Minute)), "late C eligibility missed the required prebound setup margin")
				r.tell(r.token(q, b), schedulingPlan{Answer: qr, Report: true})
				r.tell(cToken, schedulingPlan{Turn: "open"})
			}
		}
		if cRow != nil && !cEnded {
			bc := r.stored(r.token(q, b))
			if bc.State != supervise.StateWorking && claim.ReadSessionWork(bc.ActivityAt, bc.LastTurnStart, bc.ActivityBackground) == claim.WorkSettled && r.stored(cToken).UpdateTaskedAt != nil {
				// C ends its turn without answering and reports, as Q's C does in the main case.
				r.tell(cToken, schedulingPlan{Report: true})
				cEnded = true
			}
		}
		if qRow["soleUnansweredSnapshotAt"] == nil && cRow != nil && !now.After(qb) && r.settled(q, qr, cToken) {
			qRow["soleUnansweredSnapshotAt"] = now
			r.snapshot(q)
		}
		if cRow != nil && !cAskChecked && !now.Before(cDeadline) {
			r.checkAsk(cRow, cDeadline)
			cAskChecked = true
		}
		if cRow != nil && !cLateChecked && !now.Before(cDeadline.Add(30*time.Second)) {
			at, ok := r.firstAskRow(q, qr, c)
			r.require("within-30s/ask/"+string(cToken), ok && !at.After(cDeadline.Add(30*time.Second)),
				fmt.Sprintf("C's ask row must be committed no later than 30 s after its deadline %s; first seen %s", cDeadline.Format(time.RFC3339Nano), schedulingSeen(at, ok)))
			cLateChecked = true
		}
		if now.Before(qb) && len(r.logLines(schedulingDecisionLog, qr)) > 0 {
			r.failOnce("Q-no-early-decision", "Q decided before its bound with C unanswered")
		}
		if !qDecisionChecked && !now.Before(qb.Add(schedulingLimit)) {
			r.require("Q-sole-unanswered", qRow["soleUnansweredSnapshotAt"] != nil, "claims never established settled C as the sole unanswered hold")
			r.decide(qRow, qb, qb.Add(schedulingLimit))
			at, ok := r.decidedAt(q, qr, qo)
			r.require("decided-by-deadline/"+q, ok && !at.Before(qb) && !at.After(qb.Add(schedulingLimit)),
				fmt.Sprintf("Q's decision, seen as its decision line or its first runtime replacement call, must come between its bound %s and two minutes after; first seen %s",
					qb.Format(time.RFC3339Nano), schedulingSeen(at, ok)))
			for _, line := range r.logLines(schedulingDecisionLog, qr) {
				r.checkUnanswered(line, cToken)
			}
			qDecisionChecked = true
		}
		if !qLateChecked && !now.Before(qb.Add(schedulingLimit+30*time.Second)) {
			at, ok := r.firstCall(q, qo)
			r.require("within-30s/call/"+q, ok && !at.After(qb.Add(schedulingLimit+30*time.Second)),
				fmt.Sprintf("Q's runtime replacement call must start no later than 30 s after its deadline %s; first seen %s",
					qb.Add(schedulingLimit).Format(time.RFC3339Nano), schedulingSeen(at, ok)))
			qLateChecked = true
		}
	}
	if cRow == nil {
		r.fail("slowrecovery-C-eligible", "C never became ready and round-bearing after the act reads began to wait")
	}

	for _, issue := range standing {
		readHeld := false
		for _, call := range r.calls(issue) {
			readHeld = readHeld || call.Method == "ReadAct" && call.Started.Before(qb) && !call.Ended.IsZero() && !call.Ended.Before(held.Add(-2*time.Second))
		}
		r.require("reads-held/"+issue, readHeld, "a read of the standing record's act must wait from before Q's bound until the hold ends")
		spanned := false
		for _, line := range r.logLines(schedulingFinishLog, "") {
			startedAt, started := schedulingLineTime(line, "startedAt")
			completedAt, completed := schedulingLineTime(line, "completedAt")
			seconds, timed := line["seconds"].(float64)
			spanned = spanned || line["issue"] == issue && started && completed && timed &&
				(time.Duration(seconds*float64(time.Second))-completedAt.Sub(startedAt)).Abs() <= time.Second &&
				startedAt.Before(qb) && !completedAt.Before(held.Add(-2*time.Second))
		}
		r.require("finish-duration/"+issue, spanned, "the finish of the standing issue's records must log its start, its end, and seconds within one second of the time between them, across the held read")
		// No decision of any round of the standing issue, and no runtime replacement call for it,
		// after the failed call that left its record standing: every read of its act fails, so the
		// record stands to the end of the case.
		var late []string
		for _, line := range r.logLines(schedulingDecisionLog, "") {
			if line["issue"] != issue {
				continue
			}
			if at, ok := schedulingLineTime(line, "decidedAt"); !ok || !at.Before(failedAt[issue]) {
				late = append(late, fmt.Sprintf("decision of %v at %v", line["round"], line["decidedAt"]))
			}
		}
		for _, call := range r.calls(issue) {
			if (call.Method == "ReplacePod" || call.Method == "ReplaceIssuePod") && call.Started.After(failedAt[issue]) {
				late = append(late, fmt.Sprintf("%s at %s", call.Method, call.Started.Format(time.RFC3339Nano)))
			}
		}
		r.require("no-decision-while-standing/"+issue, len(late) == 0, fmt.Sprintf("the standing issue was decided or replaced while its record stood: %v", late))
	}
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
	if r.recordCompletions(row) == 0 {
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

// recordCompletions sets row's completions to every replacement call of its issue that ended
// without an error, and answers how many there are. A read of an act replaces nothing, so it is no
// completion.
func (r *schedulingRig) recordCompletions(row map[string]any) int {
	var completions []map[string]any
	for _, call := range r.replacementCalls(row["issue"].(string)) {
		if !call.Ended.IsZero() && call.Error == "" {
			completions = append(completions, map[string]any{"at": call.Ended, "startedAt": call.Started})
		}
	}
	row["completions"] = completions
	return len(completions)
}

// replacementCalls is every runtime call that replaces the issue's pod, by process or by issue.
func (r *schedulingRig) replacementCalls(issue string) []schedulingCall {
	return slices.DeleteFunc(r.calls(issue), func(call schedulingCall) bool {
		return call.Method != "ReplacePod" && call.Method != "ReplaceIssuePod"
	})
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
			ready, dated := schedulingLineTime(entry, "lastReady")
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

// schedulingPassSteps is, for each mode of a completed scheduling pass, whether the pass logs the
// duration of each step: a pass logs its own mode's steps and none of the other mode's.
var schedulingPassSteps = map[string]map[string]bool{
	"walk": {"claimsSeconds": true, "walkSeconds": true, "asksSeconds": false, "dispatchSeconds": true},
	"asks": {"claimsSeconds": true, "walkSeconds": false, "asksSeconds": true, "dispatchSeconds": false},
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
		start, started := schedulingLineTime(line, "startedAt")
		end, ended := schedulingLineTime(line, "completedAt")
		total, totalOK := line["seconds"].(float64)
		valid := started && ended && totalOK && total >= 1200 && total >= end.Sub(start).Seconds()-1
		sum := 0.0
		for _, field := range []string{"claimsSeconds", "orphansSeconds", "repositoryCachesSeconds", "replacementHoldsSeconds", "pluginRefreshSeconds", "backstopSeconds", "silentWorkersSeconds"} {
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
		mode, _ := line["mode"].(string)
		steps, known := schedulingPassSteps[mode]
		if !known {
			r.failOnce("scheduler-mode", "scheduling pass must identify its actual walk or ask-only work")
			continue
		}
		start, started := schedulingLineTime(line, "startedAt")
		end, ended := schedulingLineTime(line, "completedAt")
		total, totalOK := line["seconds"].(float64)
		active, activeKnown := line["activeOperations"].(float64)
		valid := started && ended && totalOK && activeKnown && active >= 0 && total >= end.Sub(start).Seconds()-1
		sum := 0.0
		for field, logged := range steps {
			value, carried := line[field]
			if !logged {
				valid = valid && !carried
				continue
			}
			seconds, numeric := value.(float64)
			valid = valid && numeric && seconds >= 0
			sum += seconds
		}
		r.require("all-scheduler-step-fields", valid && sum <= total+2, "a completed scheduling pass must log a nonnegative duration for each step of its mode and none for the other mode's steps, never replacement time")
		schedulerLogged = true
	}
	r.require("scheduler-pass-log", schedulerLogged, "independent scheduling pass timings are required separately from orphan work")
	for _, line := range r.logLines(schedulingOperationLog, "") {
		start, a := schedulingLineTime(line, "startedAt")
		end, b := schedulingLineTime(line, "completedAt")
		seconds, ok := line["seconds"].(float64)
		operation, named := line["operation"].(string)
		outcome, classified := line["outcome"].(string)
		if line["issue"] == issue && a && b && ok && named && operation != "" && classified && (outcome == "completed" || outcome == "refused" || outcome == "error") && !end.Before(through) && start.Before(through) && seconds >= end.Sub(start).Seconds()-1 {
			operationOK = true
		}
	}
	r.require("P-operation-log", operationOK, "separate actual operation duration must span Q bound plus two minutes")
}
