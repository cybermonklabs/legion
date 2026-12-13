package daemon

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan" // the package's own `plan` type holds the bare name
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// backstopStalledTurns ends the turn of every claim the sweep finds in one whose recorded last
// step is older than its role's backstop bound (`worker_stall_backstop_hours`,
// config.Config.StallBackstopFor), over the claims the orphan sweep already read this tick. It is
// the daemon's half of INFRA-1274: the worker's own plugin watches its tool calls and recovers in
// steps, and this acts where that plugin is itself the thing that is broken, since the daemon is
// the only part that outlives it.
//
// It reads the record and nothing else (supervise.StepRecord.LastStep): the last step the daemon
// received, or the turn's own start for a claim whose agent has sent nothing since that turn
// began. A claim whose record holds neither is judged from nothing and left alone, because this
// pass never guesses. It does not ask whether the worker's own ladder is running — the daemon
// cannot see it, since no step of that ladder crosses the wire — and nothing here needs to: the
// configuration refuses a bound below that whole ladder (config's checkStallBackstops), so a
// working plugin always finishes first.
//
// Three claims are passed over. A role whose bound is 0 is switched off by the deployment and is
// never read again. A role the plan in force of the claim's issue defines takes none of the
// settings the deployment keys by its name, so it runs under the bound of a role the file names
// none for, whatever the file names for a deployment role of that name (stallBackstopOf). A
// claim in no turn has no turn to end: a claim's record is never cleared, so
// the step of a turn that ended hours ago still stands on an idle claim, and reading it would end
// a turn nobody is in. A claim in an update round is the round's to carry: the round replaces
// that process with its pod once every worker of the pod has answered, no turn runs and no
// claim's activity report holds it (roundEnd.holding), or at the round's bound whatever the
// workers answered and whatever runs, and tells the controller when something holds it past that
// bound (reconcilePodUpdates, tellUpdateStalled), so a backstop relaunch under it would replace a
// process the round is about to replace and start its clock again.
//
// The stop itself is the machine's (supervise's backstopStalledTurn), which re-reads the claim's
// own record before it acts and charges nothing. The post is made at every tick that finds the
// claim still stalled, as StalePlugin's is, so a stop the runtime refuses is tried again at the
// next sweep with no timer of its own, and the record it read goes with it: the claim a machine
// holds carries the record as it stood when that machine was built, and the owner's notice must
// name the call the agent is actually in (supervise.StallBackstop.Step).
//
// Nobody is told from here. What this pass asks for is not what happens — the machine's own
// fence can leave the turn alone, a wake already parked over the claim takes it, and a
// suspension held for that turn ends the process rather than replacing it — so the owner is told
// by the machine's own report of the end it made (stallBackstopped), and a sweep that posts over
// a claim already told nothing tells nothing. The one thing left here is the notice a store
// refused, told again at this tick (tellStallsOwed).
func (s *supervision) backstopStalledTurns(ctx context.Context, claims []supervise.Claim) {
	s.tellStallsOwed(ctx)
	now := s.plan.clock.Now()
	for _, c := range claims {
		if ctx.Err() != nil {
			return
		}
		if c.State != supervise.StateWorking || c.UpdateRound != "" {
			continue
		}
		last := c.Step.LastStep()
		if last.IsZero() {
			continue
		}
		// Either the deployment's named bound or the unnamed bound can apply. A claim still
		// within every positive candidate needs no plan read; a disabled candidate stalls none.
		named := s.cfg.StallBackstopFor(c.Role)
		unnamed := s.cfg.UnnamedStallBackstopFor(c.Role)
		if (named <= 0 || !last.Add(named).Before(now)) && (unnamed <= 0 || !last.Add(unnamed).Before(now)) {
			continue
		}
		bound, err := s.stallBackstopOf(ctx, c)
		if err != nil {
			// A read that fails because ctx ended, the daemon stopping, says nothing of the store,
			// and the sweep ends at the next claim.
			if ctx.Err() == nil {
				s.log.Warn("supervision: the stall backstop could not read the plan of the claim's issue, so the claim is judged again at the next sweep",
					"claim", c.Token, "error", err)
			}
			continue
		}
		if bound <= 0 {
			continue
		}
		if !last.Add(bound).Before(now) {
			continue
		}
		s.supervisor.post(c.Token, supervise.StallBackstop{Claim: c.Token, Bound: bound, Deadline: last.Add(bound), Step: c.Step})
	}
}

// stallBackstopOf is the backstop bound of c's role (config.Config.StallBackstopFor). A role the
// plan in force of c's issue defines takes none of the settings the deployment keys by its name
// (stepplan.Overrides, of the one rule every reader of a role asks), so where
// `worker_stall_backstop_hours` names a bound for a deployment role of that name, such a claim runs
// under the bound of a role the file names none for (config.Config.UnnamedStallBackstopFor). The
// plan is read for such a name alone: a role of Legion's, a role the file names no bound for and a
// claim of no issue read none, and neither does a supervision with no reader of the plan (planRole
// nil). A read that fails is the error.
func (s *supervision) stallBackstopOf(ctx context.Context, c supervise.Claim) (time.Duration, error) {
	bound, named := s.cfg.WorkerStallBackstops[c.Role]
	if !named {
		return s.cfg.UnnamedStallBackstopFor(c.Role), nil
	}
	_, planned, err := s.planRole.of(ctx, c.Issue, c.Role)
	if err != nil {
		return 0, err
	}
	if stepplan.Overrides(string(c.Role), planned) {
		return s.cfg.UnnamedStallBackstopFor(c.Role), nil
	}
	return bound, nil
}

// stallNoticeBudget bounds the write of one owner's notice, which is made outside the sweep on a
// goroutine of its own (stallBackstopped): a store that never answers holds nothing open longer
// than this, and what it refuses is written again at the next sweep.
const stallNoticeBudget = 30 * time.Second

// stallBackstopped is the machine's report of what it did to a stalled turn
// (supervise.Deps.StallBackstopped), and the only thing that tells the owner: a request the
// machine answered by leaving the turn alone is told to nobody, and a turn a held suspension
// ended is told as that. It is called inside the machine's decision, so the row is written on a
// goroutine of its own, bounded by stallNoticeBudget; the sweep is not waited for, because a
// notice whose whole purpose is that somebody hears it should not wait a tick for a tick it does
// not need.
//
// Nothing of what it writes is in the store, as the pod-update sweep's own pace is not
// (podUpdateOpenings). A row the store refuses is kept in memory and written again at the next
// sweep (oweStallNotice, tellStallsOwed), which is the same retry a stalled update round's
// notice gets (tellUpdateStalled).
func (s *supervision) stallBackstopped(c supervise.Claim, stop supervise.StallBackstopStop) {
	go func() {
		// This goroutine runs beside the machine that started it and every other, so it takes a
		// hold mark of its own (store.ForConcurrentWorker).
		ctx, cancel := context.WithTimeout(store.ForConcurrentWorker(context.Background()), stallNoticeBudget)
		defer cancel()
		if !s.tellStallBackstopped(ctx, c, stop) {
			s.oweStallNotice(c, stop)
		}
	}()
}

// oweStallNotice keeps one owner's notice for the next sweep, after the store refused it. One
// claim owes at most one: a second stall of the same claim is a later end of the same worker,
// and the newer record is the one its owner wants.
func (s *supervision) oweStallNotice(c supervise.Claim, stop supervise.StallBackstopStop) {
	s.backstopMu.Lock()
	defer s.backstopMu.Unlock()
	if s.backstopOwed == nil {
		s.backstopOwed = map[claim.Token]stallNoticeOwed{}
	}
	s.backstopOwed[c.Token] = stallNoticeOwed{claim: c, stop: stop}
}

// oweStallNoticeAgain puts back a notice the sweep took out of the owed set and could not write,
// unless the claim owes another one by now. Whatever is owed for it since was owed by a
// machine's own report while this one was in the sweep's hand (stallBackstopped), which is a
// later stall of the same worker, and the newer record is the one its owner wants
// (oweStallNotice): putting the older one back over it would tell the owner a stall the
// daemon has since acted on again, and never tell the one it acted on last.
func (s *supervision) oweStallNoticeAgain(c supervise.Claim, stop supervise.StallBackstopStop) {
	s.backstopMu.Lock()
	defer s.backstopMu.Unlock()
	if _, newer := s.backstopOwed[c.Token]; newer {
		return
	}
	if s.backstopOwed == nil {
		s.backstopOwed = map[claim.Token]stallNoticeOwed{}
	}
	s.backstopOwed[c.Token] = stallNoticeOwed{claim: c, stop: stop}
}

// tellStallsOwed writes the notices a store refused since the last sweep. Each is taken out of
// the owed set before it is tried, and put back where it fails unless a newer one was owed
// meanwhile (oweStallNoticeAgain), so the sweep and the machine's own goroutine never write one
// row twice: a notice is in the set or in a hand, never both.
func (s *supervision) tellStallsOwed(ctx context.Context) {
	s.backstopMu.Lock()
	owed := s.backstopOwed
	s.backstopOwed = nil
	s.backstopMu.Unlock()
	for _, notice := range owed {
		if ctx.Err() != nil || !s.tellStallBackstopped(ctx, notice.claim, notice.stop) {
			s.oweStallNoticeAgain(notice.claim, notice.stop)
		}
	}
}

// stallNoticeOwed is one owner's notice the daemon has not managed to write: the claim as the
// machine held it when it acted on the stall, and what it did (supervise.StallBackstopStop).
type stallNoticeOwed struct {
	claim supervise.Claim
	stop  supervise.StallBackstopStop
}

// tellStallBackstopped tells the architect that owns the stall's notice — for a phase worker the
// architect its issue's notices reach, for a child's own architect the architect above that child,
// and for a tree's architect that architect itself, with the controller too only when the stall's
// end failed the claim over a stop the runtime did not confirm (enqueueStallNotice) — what the
// daemon's stall backstop did to this turn, with the record the machine acted on in the notice:
// how long the agent was silent, the bound it passed, when the turn began and the call the record
// names, if any. The call's arguments are in no part of it: their text is in no column either, a
// shell command routinely holding a credential (supervise.StepRecord).
//
// What the lines below say of the end is the record itself, which carries it: the end says what
// became of the claim's process, the machine's own record of the stop says whether the runtime
// confirmed it, and its count of what the replacement charged says what the claim paid for it,
// so what the notice claims about the turn, about that process and about the charge is derived
// from those and written in no row (stallTurnClause, stallStopClause, stallChargeClause,
// stallBackstopEnds).
//
// It reports whether the owner was told: a row the store refuses is owed and told again at the
// next sweep, as a stalled update round's is (tellUpdateStalled). The project controller's own
// claim has no issue and so no owner to tell; the line it logs is the whole of its telling, and
// the record is in it. So is the line of a claim of another project's issue, which the operator's
// spawn makes: its owner's notice would be a row keyed by that issue, which only that project's
// daemon runs, so none is written (plan.enqueue), and the line says so.
func (s *supervision) tellStallBackstopped(ctx context.Context, c supervise.Claim, stop supervise.StallBackstopStop) bool {
	found := stallBackstopRecord(c, stop, s.plan.clock.Now().Sub(stop.LastStep))
	if c.Issue == "" {
		s.log.Warn("supervise: the daemon's stall backstop acted on a stalled turn of a claim on no issue; there is no owner to tell",
			"claim", c.Token, "role", c.Role, "record", found)
		return true
	}
	if s.plan.enqueue == nil {
		s.log.Warn("supervise: the daemon's stall backstop acted on a stalled turn, and this deployment has no workflow to tell the owner through",
			"claim", c.Token, "issue", c.Issue, "record", found)
		return true
	}
	written, err := s.enqueueStallNotice(ctx, c, stop, found)
	if err != nil {
		if ctx.Err() == nil {
			s.log.Error("supervise: tell the owner what the daemon's stall backstop did to a stalled turn; telling again at the next sweep",
				"claim", c.Token, "issue", c.Issue, "error", err)
		}
		return false
	}
	if !written {
		s.log.Warn("supervise: the daemon's stall backstop acted on a stalled turn of a claim of another project's issue, whose rows this daemon writes none of; no owner is told",
			"claim", c.Token, "issue", c.Issue, "role", c.Role, "record", found)
		return true
	}
	s.log.Warn("supervise: the daemon's stall backstop acted on a stalled turn; the owner is told",
		"claim", c.Token, "issue", c.Issue, "role", c.Role, "record", found)
	return true
}

// enqueueStallNotice writes the owner's notice rows, both in one call so a stall told to one
// side and not the other is never told again at the next sweep (tellUpdateStalled's own reason
// for one call), and answers whether it wrote them (plan.enqueue). A phase worker's stall
// is read by the architect that owns its issue, and a child's own architect's stall by the
// architect above that child, as each one's death is. A tree architect's own stall whose end
// failed its claim over a stop the runtime did not confirm
// (supervise.StallBackstopStop.StopUnconfirmed) is told to the controller as well, in a row of
// its own: every notice of the tree that no child's own architect takes reaches that architect,
// whose claim has failed, so nobody inside the tree is left to open the finding for a process
// that may still be running. A failed claim whose stop the runtime confirmed is told to the
// architect alone: the controller answers the `worker-died` that failure sends it (workflow's
// claimFailed), and the stall's copy would be a wake it does nothing on. Every other end of that
// architect's stall is told to the architect alone too: the task is still owed to it and nothing
// failed, and the architect's own skill opens the finding for a stop the runtime did not confirm
// and for a stall that repeats, so the controller's copy would be a second telling (#4065).
func (s *supervision) enqueueStallNotice(ctx context.Context, c supervise.Claim, stop supervise.StallBackstopStop, found string) (bool, error) {
	notice := record.Notice{Kind: stallBackstopNotice, Role: c.Role, Reason: found}
	rows := []record.OutboxPayload{notice}
	if claim.IsTreeArchitect(c.Role, c.Issue, c.Tree) && stop.End == supervise.EndFailed && stop.StopUnconfirmed {
		rows = append(rows, record.ControllerNotice(notice))
	}
	return s.plan.enqueue(ctx, c.Issue, rows...)
}

// stallBackstopNotice is the kind of the notice above (record's validNoticeKind), beside
// `worker-died`, which is what the architect hears of a claim that died rather than stalled.
const stallBackstopNotice = "worker-stalled"

// promptAnswersReached tells the architect that owns the claim's notices that its pending task
// keeps failing with an answer while the worker is kept (supervise's Deps.PromptAnswersReached):
// the machine counts the answers and decides when to tell, and this writes the `worker-stalled`
// notice (tellOwner). A row the store refuses is logged and not written again, as a
// provider-error run's notice is not (providerErrorRunReached): the task is sent again at each
// sweep either way.
func (s *supervision) promptAnswersReached(c supervise.Claim, reason string) {
	s.tellOwner(c, reason, ownerNoticeLines{
		noOwner:      "supervise: a pending task keeps failing with an answer, and there is no owner to tell",
		failed:       "supervise: tell the owner that a pending task keeps failing with an answer",
		otherProject: "supervise: a pending task of a claim of another project's issue keeps failing with an answer; no owner is told",
	})
}

// issueHoldReached tells the architect that owns the claim's notices that its phase task, which
// adopts the working copy or still owes its start at the issue's branch, has waited more than
// supervise's bound behind holder, another claim of the issue in a turn or with a send on its way
// to one (supervise's Deps.IssueHoldReached, whose one kind is supervise.IssueHoldTurn): the
// machine times the hold and decides when to tell, once per hold, and this writes the
// `worker-stalled` notice (tellOwner), so the architect reads it where it reads a stall, and a
// release that reads notices today reads this one, where a kind of its own would be refused by the
// strict decode of earlier releases (record's validNoticeKind). The holder can be that architect's
// own claim, and the notice still goes to it, naming its own claim, since its send is what holds
// the task. A row the store refuses is logged and not written again, as promptAnswersReached's is
// not: the hold is told once, and the task goes when what holds it ends either way.
func (s *supervision) issueHoldReached(c supervise.Claim, holder claim.Token, _ supervise.IssueHoldKind, held time.Duration) {
	s.tellOwner(c, issueHoldReason(c, holder, held), ownerNoticeLines{
		noOwner:      "supervise: a phase task waits long behind a claim of its issue, and there is no owner to tell",
		failed:       "supervise: tell the owner that a phase task waits long behind a claim of its issue",
		otherProject: "supervise: a phase task of a claim of another project's issue waits long behind a claim of that issue; no owner is told",
	})
}

// ownerNoticeLines are the log lines of one kind of notice tellOwner writes: the line of a claim
// with no owner to tell, of a write that failed, and of an issue of another project's.
type ownerNoticeLines struct{ noOwner, failed, otherProject string }

// tellOwner writes reason as a `worker-stalled` notice to the architect that owns c's notices,
// through the stall notice's own rows (enqueueStallNotice), so the same architect reads it. No
// stop was made and no claim failed (the zero StallBackstopStop), so the architect is told alone,
// with no controller row. The machine calls it inside its decision, so the row is written on a
// goroutine of its own, bounded by stallNoticeBudget, and lines name what is logged where the row
// is not written.
func (s *supervision) tellOwner(c supervise.Claim, reason string, lines ownerNoticeLines) {
	if c.Issue == "" || s.plan.enqueue == nil {
		s.log.Warn(lines.noOwner, "claim", c.Token, "issue", c.Issue, "reason", reason)
		return
	}
	go func() {
		// This goroutine runs beside the machine that started it and every other, so it takes a
		// hold mark of its own (store.ForConcurrentWorker).
		ctx, cancel := context.WithTimeout(store.ForConcurrentWorker(context.Background()), stallNoticeBudget)
		defer cancel()
		written, err := s.enqueueStallNotice(ctx, c, supervise.StallBackstopStop{}, reason)
		switch {
		case err != nil:
			s.log.Error(lines.failed, "claim", c.Token, "issue", c.Issue, "error", err)
		case !written:
			s.log.Warn(lines.otherProject, "claim", c.Token, "issue", c.Issue, "reason", reason)
		}
	}()
}

// issueHoldReason is what the architect is told of a phase task held back from adopting the
// working copy, or from starting it at the issue's branch (issueHoldReached): the held claim, its
// task, by its phase and delivery id, the claim that holds it, in a turn or with a prompt on its
// way to one, and how long the task has waited, in words built from those fields alone.
func issueHoldReason(c supervise.Claim, holder claim.Token, held time.Duration) string {
	task := "its phase task"
	if p := c.Pending; p != nil {
		task = fmt.Sprintf("its %s task %s", p.Phase, p.ID)
	}
	behind := fmt.Sprintf("behind another claim of its issue in a turn: %s is in a turn or has a prompt on its way to one", holder)
	why := "a phase task does not adopt it, or start it at the issue's branch, while another role is in a turn; the daemon sends the task once that turn ends."
	return fmt.Sprintf("The %s claim %s has waited %s to be sent %s, %s. The roles of an issue share one working copy, so %s",
		c.Role, c.Token, held.Round(time.Second), task, behind, why)
}

// stallBackstopRecord is what the owner is told and what the log line carries: the record the
// daemon read, in one sentence, and what it did about it. It is the same text either way, so a
// deployment with no workflow leaves the same account in its log as the notice would have
// carried.
//
// What it says happened is the end the machine reported (supervise.StallBackstopStop.End),
// never what the sweep asked for and never what the machine set out to do: a turn a suspension
// was already waiting for ends in that suspension, with nothing launched in its place, and an
// owner told that the session had come back would go looking for a process that is not there.
// Every other end reads the same way — a replacement the pacing parked has taken the task back
// and not replaced the process yet, one the store would not write has stopped the worker and
// not brought it back, and one whose every try the runtime refused has failed the claim — so
// each says what is running for the claim now and what the owner is waiting on
// (stallBackstopEnds).
//
// Its opening is the end's too, and not one sentence shared by all of them, because the ends
// are not one thing done. Its first clause — what the daemon did to the turn — is derived from
// the end's own record of the process and of the stop rather than written per end, so no row
// can call a turn ended over a stop the runtime never confirmed (stallTurnClause). Every clause
// of what follows is something the daemon has already done, and what is not done is named as
// what the claim waits on and never as what will happen, since nothing tells this owner a
// second time if it does not happen (supervise's backstopStalledTurn).
//
// What became of the stalled process is a sentence of its own (stallStopClause), written from
// the machine's own record of the stop rather than from the end: the end says whether the
// process was let go, and only the machine knows whether the runtime stopped it
// (supervise.StallBackstopStop.StopUnconfirmed). A pod the runtime would not stop goes on
// running and goes on holding what it runs on, which is the half of this news its owner acts on.
//
// What the claim was charged is the third (stallChargeClause), read from the launch failures
// the replacement charged on its way to this end
// (supervise.StallBackstopStop.LaunchFailures): the stall itself charges nothing, and a start
// the runtime refused inside the replacement is charged all the same, so an end as ordinary as
// the relaunch that worked on its second try reaches its owner with a failure to its name.
//
// Those three derived clauses are the whole of what this notice says about the stalled process,
// about the stalled turn and about the charge. A row of stallBackstopEnds words none of them,
// and what holds every row to that is read from the notice itself rather than from the rows:
// the daemon's own words are taken out of the rendered text, and what is left, which is the
// row's own words and nothing else, must contain none of the names the test lists for any of
// those three subjects (stallRecordInWords,
// TestTheRowsOwnWordsSayNothingOfTheSubjectsTheDaemonDerives). That
// is a list of names, so a row that speaks of a subject by pronoun, or by a name the list
// lacks, passes it; the rows are reviewed constants, and the test's own comment states the gap.
func stallBackstopRecord(c supervise.Claim, stop supervise.StallBackstopStop, silent time.Duration) string {
	return stallRecordInWords(c, stop, silent, stallBackstopEnd(stop.End))
}

// stallRecordInWords is that notice written from the words it is handed rather than from the
// ones its end carries, which is the seam the property above reads it through: the same notice
// written from no words at all is every word of it the daemon derived, so what the two differ
// by is the row's own words and nothing else, and no part of the notice can be mistaken for
// the other side.
func stallRecordInWords(c supervise.Claim, stop supervise.StallBackstopStop, silent time.Duration, words stallEndWords) string {
	call := "the daemon saw no call of this turn"
	if stop.Step.CallID != "" {
		call = fmt.Sprintf("the last call the daemon saw was %s (%s), which started at %s and has not ended",
			stop.Step.Tool, stop.Step.CallID, stallInstant(stop.Step.StartedAt))
		if !stop.Step.EndedAt.IsZero() && !stop.Step.EndedAt.Before(stop.Step.StartedAt) {
			call = fmt.Sprintf("the last call the daemon saw was %s (%s), which started at %s and ended at %s",
				stop.Step.Tool, stop.Step.CallID, stallInstant(stop.Step.StartedAt), stallInstant(stop.Step.EndedAt))
		}
	}
	fill := stallFill(c, stop)
	return fmt.Sprintf("%s: its agent last stepped at %s, %s ago, past the %s this deployment gives the role (worker_stall_backstop_hours). The turn began at %s, and %s. The task it was serving is still owed to it and %s; %s %sThe arguments of a call are never recorded, so they are in no part of this notice.",
		fill.Replace(words.opening(stop)), stallInstant(stop.LastStep), silent.Round(time.Minute), stop.Bound,
		stallInstant(stop.Step.TurnStartedAt), call, fill.Replace(words.end), stallChargeClause(stop),
		stallStopClause(words, stop))
}

// stallTurnClause is what the notice says the daemon did to the stalled turn, and no row of the
// table words it: it is read from the same two facts the sentence about the process is read
// from (stallStopClause) — whether this end let that process go, and whether the runtime
// confirmed the stop of it — so a row cannot say a turn was ended while the stop stands
// unconfirmed, however that row is worded or whoever adds it. A process nobody saw stop may be
// running that turn still; what the daemon has done to it is take the turn off the claim, which
// is what this says instead.
//
// An end that kept the claim's process kept the turn on it (supervise.EndRelaunchParked): the
// task the turn was serving went back to waiting and the process runs on. An end this daemon
// has no row for says neither, and names the turn alone (stallFateUnsaid, stallBackstopEnd).
func stallTurnClause(process stallProcessFate, stop supervise.StallBackstopStop) string {
	switch process {
	case stallProcessLetGo:
		if stop.StopUnconfirmed {
			return stallTurnOffTheClaim
		}
		return stallTurnEnded
	case stallProcessKept:
		return stallTurnTaskTakenBack
	}
	return stallTurnActedOn
}

// The four openings stallTurnClause picks between, which are the whole of what this notice
// claims about the stalled turn itself.
const (
	stallTurnEnded         = "the daemon ended the " + stallRoleWord + "'s turn"
	stallTurnOffTheClaim   = "the daemon took the " + stallRoleWord + "'s turn off its claim"
	stallTurnTaskTakenBack = "the daemon took back the " + stallRoleWord + "'s task without ending its turn"
	stallTurnActedOn       = "the daemon's stall backstop acted on the " + stallRoleWord + "'s stalled turn"
)

// stallStopClause is what the notice says of the stalled process itself, and the whole of what
// it says of it. For an end that let that process go: that it was stopped, or that the runtime
// would not stop it and it may be running still. For the one end that kept it — the relaunch
// the pacing parked, whose claim goes on recording its process (supervise.EndRelaunchParked) —
// that the daemon made no stop of it, which is what that owner acts on while the queued launch
// waits. An end this daemon has no row for has no such sentence, since it says nothing of a
// process it cannot name (stallBackstopEnd).
//
// None of the three says the process is alive. The daemon has not looked: this notice is
// written because the agent stopped stepping, and an agent that stopped stepping because its
// process died silently is one of the shapes a stall takes. What each says is what the daemon
// did about that process and what follows from that — a stop made, a stop the runtime never
// answered, or no stop at all.
//
// The sentence ends with a space, since it stands between the charge clause and the one about a
// call's arguments, and is empty where there is none.
func stallStopClause(words stallEndWords, stop supervise.StallBackstopStop) string {
	switch words.process {
	case stallProcessKept:
		return stallProcessNotStopped + " "
	case stallProcessLetGo:
		if stop.StopUnconfirmed {
			return stallStopRefused + " "
		}
		return stallProcessStopped + " "
	}
	return ""
}

// The three sentences stallStopClause picks between, which are every statement this notice
// makes about the claim's stalled process. stallStopRefused says what the daemon knows and no
// more: the runtime did not answer the stop, so the process is one nobody has seen end, and a
// pod of it goes on holding its node's room and its disk until an operator or the tree's close
// ends it (supervise's endHeld, stopPrevious). stallProcessNotStopped is the end that asked
// for no stop at all, where that room and that disk are what nothing of the daemon's has given
// back, and where the claim goes on recording the process until the queued launch comes due
// (supervise's reserveWake, waitOnMachine).
const (
	stallProcessStopped    = "Its stalled process was stopped."
	stallProcessNotStopped = "The daemon made no stop of its stalled process, and the claim records that process still, so nothing the daemon has done has taken away what that process holds."
	stallStopRefused       = "The runtime did not confirm the stop of its stalled process, so that process may be running still and holding what it runs on."
)

// stallFill fills the two values a clause of the notice names where it names them: the claim's
// role, and the moment the wake pacing estimated, when the stop was built, that it lets out the
// launch a park queued (supervise.StallBackstopStop.WakeDue). They are written into the clauses
// as words rather than handed to a format string so that each row of stallBackstopEnds reads as
// the sentence the owner gets, and so that a clause naming neither needs nothing of its caller.
func stallFill(c supervise.Claim, stop supervise.StallBackstopStop) *strings.Replacer {
	return strings.NewReplacer(stallRoleWord, string(c.Role), stallDueWord, stallInstant(stop.WakeDue))
}

// stallRoleWord and stallDueWord are those two values as the clauses of stallBackstopEnds write
// them (stallFill).
const (
	stallRoleWord = "{role}"
	stallDueWord  = "{due}"
)

// stallEndWords is what the notice says of one end: the end's own half of the opening, which
// follows the clause the notice derives about the turn; the clause that says what is running
// for the claim now and what it waits on; and whether the end let the claim's process go
// (stallTurnClause, stallStopClause). What the claim was charged is no part of it: that
// sentence is derived too, from what the replacement charged (stallChargeClause).
type stallEndWords struct {
	did, end string
	process  stallProcessFate
}

// opening is the sentence the notice begins with: what the daemon did to the stalled turn,
// derived from this end's own record of the process and of the stop, and then the end's own
// words for the rest of what the daemon did (stallTurnClause). An end this daemon has no row
// for adds no words of its own, and the derived clause stands alone.
func (w stallEndWords) opening(stop supervise.StallBackstopStop) string {
	clause := stallTurnClause(w.process, stop)
	if w.did == "" {
		return clause
	}
	return clause + " " + w.did
}

// stallProcessFate is what an end did with the claim's process, which no clause of the table
// says because the sentence about it is written from the machine's record of the stop rather
// than from the end (stallStopClause). Its zero value says neither, so a row added without it is
// a row the walk fails (TestTheNoticeHasWordsForEveryEndThatTellsItsOwner): an end that lets a
// process go must not reach its owner with nothing said about that process.
type stallProcessFate int

const (
	stallFateUnsaid stallProcessFate = iota
	// stallProcessKept is the claim still recording and running the process it had.
	stallProcessKept
	// stallProcessLetGo is the claim no longer recording it: stopped, or left running by a
	// runtime that would not stop it (supervise.StallBackstopStop.StopUnconfirmed).
	stallProcessLetGo
)

// stallNothingCharged is the charge clause of a replacement that charged the claim nothing,
// which is every one the runtime took the first start of (stallChargeClause).
const stallNothingCharged = "nothing was charged to the claim."

// stallChargeClause is what the notice says the claim was charged, and no row of the table
// words it: it is read from the launch failures the replacement this end came out of charged
// (supervise.StallBackstopStop.LaunchFailures), so a row cannot say the claim was charged
// nothing while the machine's own budgets say otherwise, however that row is worded and
// whoever adds it.
//
// The stall itself charges nothing, which is the whole reason this recovery is not the death
// path (supervise's backstopStalledTurn). The replacement made for it is another matter: a
// start the runtime refuses inside that replacement is a launch failure like any other
// (supervise's launchTries), and the loop tries again, so a single transient refusal reaches its
// owner as a relaunch that worked with one failure charged, and a refusal followed by a write
// the store would not take as a relaunch still pending with the same. Those are the common
// shapes, not the rare one: the end that failed the claim is every try of it refused, and it
// carries the count the same way rather than a sentence of its own.
func stallChargeClause(stop supervise.StallBackstopStop) string {
	switch {
	case stop.LaunchFailures <= 0:
		return stallNothingCharged
	case stop.LaunchFailures == 1:
		return "the stall itself charged the claim nothing; the one launch failure the replacement charged is what it was charged."
	}
	return fmt.Sprintf("the stall itself charged the claim nothing; the %d launch failures the replacement charged are what it was charged.", stop.LaunchFailures)
}

// stallBackstopEnds is what the owner's notice says for each end the machine can reach
// (supervise.ProcessEnd): the end's own half of the opening the notice begins with, the clause
// that says what is running for the claim now and what it waits on, and what the end did with
// the claim's process. It is a table keyed by the end, and not a switch with a
// default, because a default is how this notice came to tell an owner that a session had been
// brought back for ends nobody had worded: the wording is total over the type, and
// TestTheNoticeHasWordsForEveryEndThatTellsItsOwner walks supervise.ProcessEnds() and fails
// until a new end has every word of a row here. An end that tells nobody
// (supervise.ProcessEnd.TellsOwner) has no row, because no notice is ever written from it.
//
// Each row is held to one rule: it states what the daemon has already done, and names what the
// claim waits on for anything it has not. Only the relaunched row ends in something running,
// because only there has a process been started (supervise's launchTries records the locator the
// runtime answered with). Where the daemon has queued work — the parked launch, the launch waiting
// at its issue pod's start gate, the retry of a launch the store refused — the row says what is
// queued and what can end the claim before that work runs, since nothing writes this owner a
// second notice when it does: a suspension already waiting ends the wake's turn in a stop
// (supervise's wakeNow, endHeld), a suspension or a close takes a launch out of the pod's gate
// (supervise's endPodPark), a lifecycle recheck refuses the launch and leaves the process as it
// stands (runWake, relaunchRefused), a tree's close drops the queued launch with the process
// (letGo), and a retry of a launch can run the claim's budget out and fail it (launchTries, fail).
// Where nothing is queued — suspended, failed — the row says so and names what can bring the
// claim back or end it, rather than promising a resume or a retry that may never come.
//
// No row names the stalled process or the stalled turn — not to say the
// process was stopped, however plainly its end let that process go, and not that the turn was
// ended: the runtime can refuse a stop and the machine goes on anyway (supervise's endHeld,
// stopPrevious), so both subjects belong to the clauses the daemon derives from the machine's
// own record of the stop (stallTurnClause, stallStopClause, stallProcessFate). A row that names
// either of them by a name the property lists is a row the property fails
// (TestTheRowsOwnWordsSayNothingOfTheSubjectsTheDaemonDerives), so each row below says what
// the daemon did to the launch, the session, the claim or the task, and leaves those two
// subjects to the daemon's own sentences.
//
// No row says what the claim was charged either, for the same reason: a start the runtime
// refuses inside the replacement is charged like any other launch failure (supervise's
// launchTries), and the end can still be the relaunch that worked, so a row claiming the stall
// charged nothing would be a sentence the claim's own budgets contradict. That clause is the
// third the daemon derives, from what the machine says this replacement charged
// (stallChargeClause), and the charge is the third subject that property holds the rows off:
// a row that wrote a charge sentence of its own would reach the owner beside the derived one,
// and the two would say different things in the one notice.
var stallBackstopEnds = map[supervise.ProcessEnd]stallEndWords{
	supervise.EndRelaunched: {
		did:     "and started a replacement in its place",
		end:     "its session was brought back on the replacement the daemon started",
		process: stallProcessLetGo},
	supervise.EndRelaunchParked: {
		did: "and queued the replacement launch",
		end: "the launch that replaces it is queued in the daemon's wake pacing, which estimated, when the daemon read it for this notice, that it lets the launch out at " + stallDueWord +
			": a change to the pacing's queues or to its pace can move that moment earlier or later, for example a wake ahead of it in its own queue that leaves moves it earlier, and a wake that joins and is let out ahead of it moves it later. " +
			"What the park settled is that launch queued and the claim waiting on it until the pacing lets it out. What the pacing lets out then may be nothing at all, or not the launch the park queued — a suspension waiting for this claim, " +
			"the lifecycle recheck every launch makes refusing this one, the tree's close dropping the queued launch, a take-back the store refuses when that launch comes due, a launch whose own write or start the daemon cannot make, " +
			"and an operator's task that runs this launch before it is due are among the things that can change it",
		process: stallProcessKept},
	supervise.EndRelaunchWaitsForPod: {
		did: "and queued the replacement launch at its issue's start gate",
		end: "the launch that replaces it waits at its issue's start gate behind the roles of the issue that start or load their sessions before it, one load at a time, " +
			"and the replacement starts when the gate grants it its start. A suspension of this claim, a close that retires it, " +
			"or the daemon's own shutdown, which the daemon's next start takes up, can come before that start, and a start refused until the claim's launch budget runs out leaves it failed with nothing started for it",
		process: stallProcessLetGo},
	supervise.EndRelaunchPending: {
		did: "and did not get a replacement started in its place",
		end: "the launch that replaces it has not started: either its write was refused, which the daemon tries again at its probe interval, or the daemon's own shutdown cut the launch short, which the daemon's next start takes up; " +
			"and a suspension waiting for this claim, a tree cleanup already reserved or the claim's launch budget running out leaves it suspended or failed with nothing started for it instead",
		process: stallProcessLetGo},
	supervise.EndSuspended: {
		did: "in the suspension that was already waiting for it",
		end: "a suspension that was already waiting for this claim ran instead of a replacement, and the claim is suspended with nothing queued for it: " +
			"what it waits on is a resume, or a close that retires it (its tree's, or, for a claim of a child, that child's close as done)",
		process: stallProcessLetGo},
	supervise.EndFailed: {
		did: "and could not make the replacement, which failed the claim",
		end: "every try at the replacement was refused, which ran the claim's launch budget out, so the claim is failed and nothing is queued for it: " +
			"what it waits on is a retry, a later start of its role (a child's next phase start starts that child's failed architect again), " +
			"or a close that retires it (its tree's, or, for a claim of a child, that child's close as done)",
		process: stallProcessLetGo},
}

// stallBackstopEnd is what the notice says of one end: the end's own half of the opening, the
// clause that says what is running for the claim now and what it waits on, and what the end did
// with the claim's process (stallBackstopEnds).
//
// An end the table has no row for is named rather than described, and claims nothing of what the
// daemon did: it adds no words of its own, so the notice opens with the clause an end nothing is
// known of leaves — the daemon's stall backstop acted on this turn — and a daemon whose machines
// reach an end its notices have no words for still tells the owner that and what the record
// said, which is what R5 asks of it, and a reader who meets this sentence has the value to look
// up. It says nothing of the process either (stallFateUnsaid), since an end this daemon cannot
// word is one it cannot say let a process go, and nothing of the turn beyond naming it
// (stallTurnClause). What the claim was charged it does say, as every end does, because that
// clause is read from the machine's own count and not from these words (stallChargeClause).
// The walk above keeps all of it unreachable for every end this daemon declares.
func stallBackstopEnd(made supervise.ProcessEnd) stallEndWords {
	if words, ok := stallBackstopEnds[made]; ok {
		return words
	}
	return stallEndWords{
		end: fmt.Sprintf("what became of it is recorded as %q, which this daemon has no sentence for", made)}
}

// stallInstant is a moment of the record as the notice and the log line write it, and "no time
// the daemon recorded" for a field the record does not hold.
func stallInstant(at time.Time) string {
	if at.IsZero() {
		return "no time the daemon recorded"
	}
	return at.UTC().Format(time.RFC3339)
}
