package daemon

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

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
		named := s.cfg.StallBackstopFor(c.Role)
		unnamed := s.cfg.UnnamedStallBackstopFor(c.Role)
		if (named <= 0 || !last.Add(named).Before(now)) && (unnamed <= 0 || !last.Add(unnamed).Before(now)) {
			continue
		}
		bound, err := s.stallBackstopOf(ctx, c)
		if err != nil {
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

const stallNoticeBudget = 30 * time.Second

func (s *supervision) stallBackstopped(c supervise.Claim, stop supervise.StallBackstopStop) {
	go func() {
		ctx, cancel := context.WithTimeout(pg.Worker(context.Background(), pg.ClassSupervise), stallNoticeBudget)
		defer cancel()
		if !s.tellStallBackstopped(ctx, c, stop) {
			s.oweStallNotice(c, stop)
		}
	}()
}

func (s *supervision) oweStallNotice(c supervise.Claim, stop supervise.StallBackstopStop) {
	s.backstopMu.Lock()
	defer s.backstopMu.Unlock()
	if s.backstopOwed == nil {
		s.backstopOwed = map[claim.Token]stallNoticeOwed{}
	}
	s.backstopOwed[c.Token] = stallNoticeOwed{claim: c, stop: stop}
}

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

type stallNoticeOwed struct {
	claim supervise.Claim
	stop  supervise.StallBackstopStop
}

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

func (s *supervision) enqueueStallNotice(ctx context.Context, c supervise.Claim, stop supervise.StallBackstopStop, found string) (bool, error) {
	notice := record.Notice{Kind: stallBackstopNotice, Role: c.Role, Reason: found}
	rows := []record.OutboxPayload{notice}
	if claim.IsTreeArchitect(c.Role, c.Issue, c.Tree) && stop.End == supervise.EndFailed && stop.StopUnconfirmed {
		rows = append(rows, record.ControllerNotice(notice))
	}
	return s.plan.enqueue(ctx, c.Issue, rows...)
}

const stallBackstopNotice = "worker-stalled"

func stallBackstopRecord(c supervise.Claim, stop supervise.StallBackstopStop, silent time.Duration) string {
	words := stallBackstopEnd(stop.End)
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

const (
	stallTurnEnded         = "the daemon ended the " + stallRoleWord + "'s turn"
	stallTurnOffTheClaim   = "the daemon took the " + stallRoleWord + "'s turn off its claim"
	stallTurnTaskTakenBack = "the daemon took back the " + stallRoleWord + "'s task without ending its turn"
	stallTurnActedOn       = "the daemon's stall backstop acted on the " + stallRoleWord + "'s stalled turn"
)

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

const (
	stallProcessStopped    = "Its stalled process was stopped."
	stallProcessNotStopped = "The daemon made no stop of its stalled process, and the claim records that process still, so nothing the daemon has done has taken away what that process holds."
	stallStopRefused       = "The runtime did not confirm the stop of its stalled process, so that process may be running still and holding what it runs on."
)

func stallFill(c supervise.Claim, stop supervise.StallBackstopStop) *strings.Replacer {
	return strings.NewReplacer(stallRoleWord, string(c.Role), stallDueWord, stallInstant(stop.WakeDue))
}

const (
	stallRoleWord = "{role}"
	stallDueWord  = "{due}"
)

type stallEndWords struct {
	did, end string
	process  stallProcessFate
}

func (w stallEndWords) opening(stop supervise.StallBackstopStop) string {
	clause := stallTurnClause(w.process, stop)
	if w.did == "" {
		return clause
	}
	return clause + " " + w.did
}

type stallProcessFate int

const (
	stallFateUnsaid stallProcessFate = iota
	stallProcessKept
	stallProcessLetGo
)

const stallNothingCharged = "nothing was charged to the claim."

func stallChargeClause(stop supervise.StallBackstopStop) string {
	switch {
	case stop.LaunchFailures <= 0:
		return stallNothingCharged
	case stop.LaunchFailures == 1:
		return "the stall itself charged the claim nothing; the one launch failure the replacement charged is what it was charged."
	}
	return fmt.Sprintf("the stall itself charged the claim nothing; the %d launch failures the replacement charged are what it was charged.", stop.LaunchFailures)
}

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

func stallBackstopEnd(made supervise.ProcessEnd) stallEndWords {
	if words, ok := stallBackstopEnds[made]; ok {
		return words
	}
	return stallEndWords{
		end: fmt.Sprintf("what became of it is recorded as %q, which this daemon has no sentence for", made)}
}

func stallInstant(at time.Time) string {
	if at.IsZero() {
		return "no time the daemon recorded"
	}
	return at.UTC().Format(time.RFC3339)
}
