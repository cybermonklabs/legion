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

// workerSilentEventID is the identity of one silence: the claim token, the claim's launch and the
// moment of its last step. intake.ApplyFact's applied mark then makes one silence one notice
// however many sweeps read it, and a step or a relaunch starts a new silence with a new notice.
// The launch is in it because a launch writes no step: without it, a relaunched worker's silence
// would reuse the id its last process spent and be skipped for good. The bound is not in it, so
// shortening the bound mid-silence tells nobody twice.
func workerSilentEventID(token claim.Token, generation uint64, lastStep time.Time) string {
	return silenceEventID("worker-silent", token, generation, lastStep)
}

// workerSilentWaitEventID is the identity of the wait notice of one silence: the fact the sweep
// mints for a claim of an issue the daemon records as waiting on another issue once its last
// step is past workflow.WaitSilenceBound (intake.WorkerSilent.Waiting). It is keyed as
// workerSilentEventID is, under a prefix of its own, so one silence has two facts: the repair,
// which its handler leaves unspent while the mark stands and which writes the start row once the
// mark clears, and this one, which writes the one notice of that silence and is spent.
func workerSilentWaitEventID(token claim.Token, generation uint64, lastStep time.Time) string {
	return silenceEventID("worker-silent-wait", token, generation, lastStep)
}

// silenceEventID is the one spelling of a silence's identity under prefix: the claim token, the
// claim's launch and the moment of its last step, as workerSilentEventID gives the reasons for.
func silenceEventID(prefix string, token claim.Token, generation uint64, lastStep time.Time) string {
	return fmt.Sprintf("%s:%s:%d:%s", prefix, token, generation, lastStep.UTC().Format(time.RFC3339Nano))
}

// workerBackgroundEventID is the identity of one standing report of background work: the claim
// token, the claim's launch and the moment of the report. An Oh My Pi session reports when its
// reading changes and at the end of each of its turns (packages/pi-legion/extensions/legion.ts:
// its five-second interval sends a reading when it changed, or when the last one did not reach
// the daemon, and its `session_stop` handler sends one whatever it says, unless that stop was
// aborted), and a Claude Code worker at its Stop hook alone
// (packages/claude-envoy/src/legion-phase-hook.ts, sendActivity). So a hung job of a worker that
// takes no turn leaves one report standing and one notice, and a turn the worker takes while the
// job runs leaves a report of a later moment, which is a notice of its own once it too has stood
// past the bound. It is not the last step, which a hung job freezes too: an id keyed on it would
// be spent the first minute the silence bound passed, hours before the background bound, and
// nobody would be told.
func workerBackgroundEventID(token claim.Token, generation uint64, reported time.Time) string {
	return fmt.Sprintf("worker-background:%s:%d:%s", token, generation, reported.UTC().Format(time.RFC3339Nano))
}

// tellSilentPhaseWorkers applies, over the claims the orphan sweep already read, one
// intake.WorkerSilent for each claim that is up and between turns, in no update round, with its
// last step past this deployment's bound (config.Config.WorkerSilence) and no report of its
// session's own explaining that quiet (workflow.ReportExplainsQuiet), and one
// intake.WorkerBackgroundStalled for each of those whose background report stands past the longer
// bound (backgroundStalledFact).
//
// The sweep filters on the live claim and the handler decides: the record can have moved since
// these claims were read, so each handler re-reads it inside the fact's own transaction and
// decides there (workflow.SilentPhaseWorker and the handlers in workflow's silence.go). The fact
// carries what the sweep read, the moment and the bound, so the handler judges against the bound
// the sweep used rather than one an operator changed since.
//
// A claim of an issue the daemon records as waiting on another issue
// (record.Issue.ReleasedForWaitAt) gets no repair fact, whose handler would leave it unspent
// while that record stands, and gets the wait notice fact once its last step is past
// workflow.WaitSilenceBound (silenceFact). The mark is read once a pass, for the distinct issues
// of the claims past the bound whose report explains none of their quiet, and not at all for a
// pass with no such claim (store.Store.IssuesReleasedForWait), so such a worker costs no fact
// transaction a minute while it waits.
//
// Each claim's facts are minted in claim order, its silence fact before its background fact.
//
// A claim of no issue (the controller's) is skipped, since its fact would name no record. The
// fact's run is the claim's ServingRun, the issue generation its task came from, and not its
// Generation, which counts launches and goes into the id instead.
//
// The claim of an owner of an acceptance, an architect's or a task's sub-owner's, is silent as an
// owner: its fact is minted only over a run that started and has not ended of a task that owner
// owns (openRuns: for an architect the newest open run of its issue whose task is no part, and for
// a sub-owner the run of its own acceptance, the first task whose acceptance it owns), once the
// owner's silence over that run is past the bound (workflow.OwnerSilentSince, OwnerSilentPast: from
// its last step, the run's start or the end of the run's last owner-step, whichever is latest), so
// the owner had the bound to answer the run's own notice (ownersSilent). For an owner whose issue
// the daemon records as waiting on another issue the bound is workflow.WaitSilenceBound, as the
// handler reads it (workflow.SilenceBound), so the sweep mints no fact the handler would judge
// inside its bound. Its id is the run's too, and names the moment the silence runs from
// (ownerSilentEventID): a run that starts, or a notice of the run that ends, while the owner stays
// silent is a silence of its own. The handler tells the owner its own acceptance again where that
// acceptance's run is open and the owner's silence over it is past the bound too (workflow's
// ownerSilent).
func (s *supervision) tellSilentPhaseWorkers(ctx context.Context, claims []supervise.Claim) {
	if s.applySweepFacts == nil {
		return
	}
	bound := s.cfg.WorkerSilence
	now := s.plan.clock.Now()
	// judgedClaim is a claim past the bound, by its index in claims, and whether it is silent:
	// whether its session's report explains none of its quiet. The handler refuses a claim whose
	// report explains its quiet, so no silence fact is minted for one.
	type judgedClaim struct {
		index  int
		silent bool
	}
	// judged is every claim past the bound, in claim order, but an owner's, an architect's or a
	// task's sub-owner's; silentIssues is the issue of each silent one, an owner's among them,
	// which the wait mark is read for.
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
		if !workflow.PastBound(c.Step.LastStep(), bound, now) {
			continue
		}
		silent := !workflow.ReportExplainsQuiet(c.ActivityBackground, c.ActivityNextReminderAt, now)
		if silent {
			silentIssues = append(silentIssues, c.Issue)
		}
		if workflow.OwnerRole(c.Role) {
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
	// workflowRuntime.applySweepFacts logs every failure, and the next sweep retries it.
	_ = s.applySweepFacts(ctx, facts)
}

// ownersSilent is the fact of each owner of owners, an architect or a task's sub-owner, every one
// idle past bound since its last step with no report of its own explaining that quiet, that has the
// open run its fact is keyed on (openRuns), and whose silence over that run is past its bound too
// (workflow.OwnerSilentSince, workflow.OwnerSilentPast): bound, or workflow.WaitSilenceBound where
// waiting holds the issue (the issues the daemon records as waiting on another issue). Each fact
// is keyed on the open run openRuns reads for its owner: an architect's on the newest open run of
// its issue whose task is no part, so where two tasks of the top level stand at their acceptances
// it is minted once the newer run is past the bound, and a part's newer run delays it nothing,
// since that run is the part's sub-owner's; a sub-owner's on the open run of its own acceptance,
// not the newest run of the parts it owns, so another task's newer run delays it nothing. In a run
// with no part, and in a run with no plan rows, an architect's key is the newest open run of its
// issue. The owner of that run had that bound to answer the run's notice. Each fact names its
// claim, so the handler weighs that claim's silence against that claim's own acceptance, the first
// task whose acceptance it owns, and that acceptance's run (workflow's ownerSilent). A failed read
// mints none and is logged, and the next sweep reads again.
func (s *supervision) ownersSilent(ctx context.Context, owners []supervise.Claim, bound time.Duration, now time.Time, waiting map[string]bool) []sweptFact {
	if len(owners) == 0 || s.openRuns == nil {
		return nil
	}
	runs, err := s.openRuns(ctx, owners)
	if err != nil {
		s.log.Warn("the silence sweep could not read the open runs the idle owners' silences are keyed on; none is told and the next sweep reads again",
			"owners", len(owners), "error", err)
		return nil
	}
	var facts []sweptFact
	for _, c := range owners {
		run, open := runs[c.Token]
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
			Fact: intake.WorkerSilent{Issue: c.Issue, Role: c.Role, Claim: c.Token, Generation: c.ServingRun(),
				LastStep: last, Bound: bound},
		})
	}
	return facts
}

// ownerSilentEventID is the identity of one silence of an owner over one run: the claim token, the
// claim's launch, since, the moment the owner has been silent since (workflow.OwnerSilentSince:
// its last step, the run's start or the end of the run's last owner-step, whichever is latest),
// and the run, its place and its count of starts, so a run that starts, or a notice that ends,
// while the owner stays silent is a silence of its own.
func ownerSilentEventID(token claim.Token, generation uint64, since time.Time, run record.IssueStepRun) string {
	return fmt.Sprintf("owner-silent:%s:%d:%s:%s/%s/%d/%d", token, generation, since.UTC().Format(time.RFC3339Nano),
		run.Place.Task, run.Place.Kind, run.Place.Place, run.Starts)
}

// silenceFact is the fact for a claim past bound whose session's report explains none of its
// quiet. For a claim of an issue the daemon records as waiting on another issue (waits) it is the
// wait notice (intake.WorkerSilent.Waiting, workerSilentWaitEventID), and only once the last step
// is past workflow.WaitSilenceBound; inside that bound it is none. For every other claim it is
// the repair (workerSilentEventID).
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

// issuesReleasedForWait is the set of those of issues the daemon records as waiting on another
// issue, which the silence sweep reads once a pass (tellSilentPhaseWorkers); it passes each issue
// once, and no issues make no read. A failed read is logged and read as no such issue: the
// handlers decide from the mark itself, inside each fact's own transaction (workflow's
// workerSilent), so a repair fact minted for such a worker writes nothing, and the next sweep
// reads the set again.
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

// backgroundStalledFact is the fact for a claim whose session reports background work of its own
// running with that report past bound (config.Config.WorkerBackground), and false for any other.
// It tells and never prompts, since nothing the daemon reads tells a long job from a hung one.
func backgroundStalledFact(c *supervise.Claim, bound time.Duration, now time.Time) (sweptFact, bool) {
	reported := c.ActivityAt
	if !c.ActivityBackground || !workflow.PastBound(reported, bound, now) {
		return sweptFact{}, false
	}
	return sweptFact{
		ID: workerBackgroundEventID(c.Token, c.Generation, reported),
		Fact: intake.WorkerBackgroundStalled{Issue: c.Issue, Role: c.Role, Claim: c.Token, Generation: c.ServingRun(),
			ReportedAt: reported, Kinds: c.ActivityKinds, Bound: bound},
	}, true
}
