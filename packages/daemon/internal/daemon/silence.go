package daemon

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func workerSilentEventID(token claim.Token, generation uint64, lastStep time.Time) string {
	return silenceEventID("worker-silent", token, generation, lastStep)
}

func workerSilentWaitEventID(token claim.Token, generation uint64, lastStep time.Time) string {
	return silenceEventID("worker-silent-wait", token, generation, lastStep)
}

func silenceEventID(prefix string, token claim.Token, generation uint64, lastStep time.Time) string {
	return fmt.Sprintf("%s:%s:%d:%s", prefix, token, generation, lastStep.UTC().Format(time.RFC3339Nano))
}

func workerBackgroundEventID(token claim.Token, generation uint64, since time.Time) string {
	return fmt.Sprintf("worker-background:%s:%d:%s", token, generation, since.UTC().Format(time.RFC3339Nano))
}

func (s *supervision) tellSilentPhaseWorkers(ctx context.Context, claims []supervise.Claim) {
	if s.applySweepFacts == nil {
		return
	}
	bound := s.cfg.WorkerSilence
	now := s.plan.clock.Now()
	type judgedClaim struct {
		index  int
		silent bool
	}
	var judged []judgedClaim
	var silentIssues []string
	var owners []supervise.Claim
	for i := range claims {
		c := &claims[i]
		if c.Issue == "" || c.Role == "" {
			continue
		}
		if c.State != supervise.StateReady && c.State != supervise.StateIdle {
			continue
		}
		if c.UpdateRound != "" {
			continue
		}
		if !c.ActivityBackground && !workflow.PastBound(c.Step.LastStep(), bound, now) {
			continue
		}
		if s.supervisor != nil {
			frozen, err := supervise.ActorFrozen(ctx, s.supervisor.deps.Runtime, c.Locator)
			if err != nil {
				s.log.Warn("silence watchdog could not read actor state", "claim", c.Token, "error", err)
			}
			if err != nil || frozen {
				continue
			}
			thawed, err := supervise.ActorThawedAt(ctx, s.supervisor.deps.Runtime, c.Locator)
			if err != nil || (!thawed.IsZero() && !workflow.PastBound(thawed, bound, now)) {
				continue
			}
		}
		silent := !workflow.ReportExplainsQuiet(c.ActivityBackground, c.ActivityNextReminderAt, now)
		if silent {
			silentIssues = append(silentIssues, c.Issue)
		}
		if c.Role == claim.RoleArchitect {
			if silent {
				owners = append(owners, *c)
			}
			continue
		}
		judged = append(judged, judgedClaim{index: i, silent: silent})
	}
	waiting := s.issuesReleasedForWait(ctx, silentIssues)
	var facts []sweptFact
	for _, j := range judged {
		c := &claims[j.index]
		if j.silent {
			if fact, told := silenceFact(c, bound, now, waiting[c.Issue]); told {
				facts = append(facts, fact)
			}
		}
		if fact, told := backgroundStalledFact(c, s.cfg.WorkerBackground, now); told {
			facts = append(facts, fact)
		}
	}
	facts = append(facts, s.ownersSilent(ctx, owners, bound, now, waiting)...)
	if len(facts) == 0 {
		return
	}
	_ = s.applySweepFacts(ctx, facts)
}

func (s *supervision) ownersSilent(ctx context.Context, owners []supervise.Claim, bound time.Duration, now time.Time, waiting map[string]bool) []sweptFact {
	if len(owners) == 0 || s.openRuns == nil {
		return nil
	}
	issues := make([]string, 0, len(owners))
	for _, c := range owners {
		issues = append(issues, c.Issue)
	}
	slices.Sort(issues)
	runs, err := s.openRuns(ctx, slices.Compact(issues))
	if err != nil {
		s.log.Warn("the silence sweep could not read the open runs of the idle architects' issues; none is told and the next sweep reads again",
			"issues", len(issues), "error", err)
		return nil
	}
	var facts []sweptFact
	for _, c := range owners {
		run, open := runs[c.Issue]
		if !open {
			continue
		}
		last := c.Step.LastStep()
		since := workflow.OwnerSilentSince(last, run)
		ownerBound := bound
		if waiting[c.Issue] {
			ownerBound = workflow.WaitSilenceBound
		}
		if !workflow.OwnerSilentPast(since, ownerBound, now) {
			continue
		}
		facts = append(facts, sweptFact{
			ID: ownerSilentEventID(c.Token, c.Generation, since, run),
			Fact: intake.WorkerSilent{Issue: c.Issue, Role: c.Role, Generation: c.ServingRun(),
				LastStep: last, Bound: bound},
		})
	}
	return facts
}

func ownerSilentEventID(token claim.Token, generation uint64, since time.Time, run record.Run) string {
	place := run.Ref.Place()
	return fmt.Sprintf("owner-silent:%s:%d:%s:%s/%s/%d/%d", token, generation, since.UTC().Format(time.RFC3339Nano),
		place.Task, place.Kind, place.Place, run.Ref.Starts())
}

func silenceFact(c *supervise.Claim, bound time.Duration, now time.Time, waits bool) (sweptFact, bool) {
	last := c.Step.LastStep()
	fact := intake.WorkerSilent{Issue: c.Issue, Role: c.Role, Claim: c.Token, Generation: c.ServingRun(), LastStep: last, Bound: bound}
	if !waits {
		return sweptFact{ID: workerSilentEventID(c.Token, c.Generation, last), Fact: fact}, true
	}
	if !workflow.PastBound(last, workflow.WaitSilenceBound, now) {
		return sweptFact{}, false
	}
	fact.Waiting = true
	return sweptFact{ID: workerSilentWaitEventID(c.Token, c.Generation, last), Fact: fact}, true
}

func (s *supervision) issuesReleasedForWait(ctx context.Context, issues []string) map[string]bool {
	if len(issues) == 0 {
		return nil
	}
	slices.Sort(issues)
	waiting, err := s.supervisor.store.IssuesReleasedForWait(ctx, slices.Compact(issues))
	if err != nil {
		s.log.Warn("silence sweep: could not read the issues waiting on another issue; every quiet worker is judged by the configured bound this pass",
			"error", err)
		return nil
	}
	return waiting
}

func backgroundStalledFact(c *supervise.Claim, bound time.Duration, now time.Time) (sweptFact, bool) {
	since := c.ActivityBackgroundSince
	if !c.ActivityBackground || !workflow.PastBound(since, bound, now) {
		return sweptFact{}, false
	}
	return sweptFact{
		ID: workerBackgroundEventID(c.Token, c.Generation, since),
		Fact: intake.WorkerBackgroundStalled{Issue: c.Issue, Role: c.Role, Claim: c.Token, Generation: c.ServingRun(),
			Since: since, Kinds: c.ActivityKinds, Bound: bound},
	}, true
}
