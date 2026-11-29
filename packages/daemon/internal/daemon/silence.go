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
<<<<<<< cffbe2d4737e85e4d2b08531b086de9a51b9812f
// One reason for a quiet is the record's and not the live claim's: a merger the closed design
// gate holds, and a worker whose wait stands (dispatch://INFRA-2040 R1 and R3). The handler
// refuses both and leaves the fact unspent, so a fact minted for one would open a transaction on
// the fact lock every minute for as long as the hold or the wait stood. So the claims the filter
// lets through are put to the record once per sweep (supervision.quietByDesign, one read-only
// transaction of batched reads, made only where some claim got this far), and none of the claims
// it answers is minted a fact. A failed read mints nothing for the sweep and is logged: the next
// sweep reads again, and nothing of a silence is lost to it, since an unspent id is the same id.
||||||| 67bcd7c78
=======
// A claim of an issue the daemon records as waiting on another issue
// (record.Issue.ReleasedForWaitAt) gets no repair fact, whose handler would leave it unspent
// while that record stands, and gets the wait notice fact once its last step is past
// workflow.WaitSilenceBound (silenceFact). The mark is read once a pass, for the distinct issues
// of the claims past the bound whose report explains none of their quiet, and not at all for a
// pass with no such claim (store.Store.IssuesReleasedForWait), so such a worker costs no fact
// transaction a minute while it waits.
//
// Each claim's facts are minted in claim order, its silence fact before its background fact.
>>>>>>> 4495a98e0a960bdd76539592e69cfa2f4e962761
//
// A claim of no issue (the controller's) is skipped, since its fact would name no record. The
// fact's run is the claim's ServingRun, the issue generation its task came from, and not its
// Generation, which counts launches and goes into the id instead.
func (s *supervision) tellSilentPhaseWorkers(ctx context.Context, claims []supervise.Claim) {
	if s.applySweepFacts == nil {
		return
	}
	bound := s.cfg.WorkerSilence
	now := s.plan.clock.Now()
<<<<<<< cffbe2d4737e85e4d2b08531b086de9a51b9812f
	var quiet []supervise.Claim
	for _, c := range claims {
||||||| 67bcd7c78
	var facts []sweptFact
	for _, c := range claims {
=======
	// judgedClaim is a claim past the bound, by its index in claims, and whether it is silent:
	// whether its session's report explains none of its quiet. The handler refuses a claim whose
	// report explains its quiet, so no silence fact is minted for one.
	type judgedClaim struct {
		index  int
		silent bool
	}
	// judged is every claim past the bound, in claim order; silentIssues is the issue of each
	// silent one, which the wait mark is read for.
	var judged []judgedClaim
	var silentIssues []string
	for i := range claims {
		c := &claims[i]
>>>>>>> 4495a98e0a960bdd76539592e69cfa2f4e962761
		if c.Issue == "" || c.Role == "" || c.Role == claim.RoleArchitect {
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
<<<<<<< cffbe2d4737e85e4d2b08531b086de9a51b9812f
		// A claim whose own report explains its quiet, and that reports no background work past its
		// bound, is minted no fact whatever the record says, so the record is not read for it.
		if _, told := backgroundStalledFact(c, s.cfg.WorkerBackground, now); !told &&
			workflow.ReportExplainsQuiet(c.ActivityBackground, c.ActivityNextReminderAt, now) {
			continue
		}
		quiet = append(quiet, c)
	}
	if len(quiet) == 0 {
		return
	}
	explained, err := s.quietExplained(ctx, quiet)
	if err != nil {
		s.log.Warn("the silence sweep could not read which claims a wait or the design gate explains; it tells the workflow of none and reads them again at the next sweep",
			"claims", len(quiet), "error", err)
		return
	}
	var facts []sweptFact
	for _, c := range quiet {
		if _, held := explained[c.Token]; held {
			continue
		}
		last := c.Step.LastStep()
		// The handler refuses a claim whose report explains its quiet, so none is minted for it.
		if !workflow.ReportExplainsQuiet(c.ActivityBackground, c.ActivityNextReminderAt, now) {
			facts = append(facts, sweptFact{
				ID: workerSilentEventID(c.Token, c.Generation, last),
				Fact: intake.WorkerSilent{Issue: c.Issue, Role: c.Role, Generation: c.ServingRun(),
					LastStep: last, Bound: bound},
			})
||||||| 67bcd7c78
		// The handler refuses a claim whose report explains its quiet, so none is minted for it.
		if !workflow.ReportExplainsQuiet(c.ActivityBackground, c.ActivityNextReminderAt, now) {
			facts = append(facts, sweptFact{
				ID: workerSilentEventID(c.Token, c.Generation, last),
				Fact: intake.WorkerSilent{Issue: c.Issue, Role: c.Role, Generation: c.ServingRun(),
					LastStep: last, Bound: bound},
			})
=======
		silent := !workflow.ReportExplainsQuiet(c.ActivityBackground, c.ActivityNextReminderAt, now)
		judged = append(judged, judgedClaim{index: i, silent: silent})
		if silent {
			silentIssues = append(silentIssues, c.Issue)
		}
	}
	waiting := s.issuesReleasedForWait(ctx, silentIssues)
	var facts []sweptFact
	for _, j := range judged {
		c := &claims[j.index]
		if j.silent {
			if fact, told := silenceFact(c, bound, now, waiting[c.Issue]); told {
				facts = append(facts, fact)
			}
>>>>>>> 4495a98e0a960bdd76539592e69cfa2f4e962761
		}
		if fact, told := backgroundStalledFact(c, s.cfg.WorkerBackground, now); told {
			facts = append(facts, fact)
		}
	}
	if len(facts) == 0 {
		return
	}
	// workflowRuntime.applySweepFacts logs every failure, and the next sweep retries it.
	_ = s.applySweepFacts(ctx, facts)
}

<<<<<<< cffbe2d4737e85e4d2b08531b086de9a51b9812f
// quietExplained is, of claims, the ones the record gives a reason of the daemon's own for their
// quiet (supervision.quietByDesign), by token; none where no workflow answers that, which leaves
// every such claim to its handler, which refuses it all the same.
func (s *supervision) quietExplained(ctx context.Context, claims []supervise.Claim) (map[claim.Token]struct{}, error) {
	if s.quietByDesign == nil {
		return nil, nil
	}
	keys := make([]record.RoleRunKey, 0, len(claims))
	for _, c := range claims {
		keys = append(keys, record.RoleRunKey{Token: c.Token, Issue: c.Issue, Role: c.Role, Generation: c.ServingRun()})
	}
	return s.quietByDesign(ctx, keys)
||||||| 67bcd7c78
=======
// silenceFact is the fact for a claim past bound whose session's report explains none of its
// quiet. For a claim of an issue the daemon records as waiting on another issue (waits) it is the
// wait notice (intake.WorkerSilent.Waiting, workerSilentWaitEventID), and only once the last step
// is past workflow.WaitSilenceBound; inside that bound it is none. For every other claim it is
// the repair (workerSilentEventID).
func silenceFact(c *supervise.Claim, bound time.Duration, now time.Time, waits bool) (sweptFact, bool) {
	last := c.Step.LastStep()
	fact := intake.WorkerSilent{Issue: c.Issue, Role: c.Role, Generation: c.ServingRun(), LastStep: last, Bound: bound}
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
>>>>>>> 4495a98e0a960bdd76539592e69cfa2f4e962761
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
		Fact: intake.WorkerBackgroundStalled{Issue: c.Issue, Role: c.Role, Generation: c.ServingRun(),
			ReportedAt: reported, Kinds: c.ActivityKinds, Bound: bound},
	}, true
}
