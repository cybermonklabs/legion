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

// workerBackgroundEventID is the identity of one stretch of background work: the claim token, the
// claim's launch and the moment the stretch began, when the session first reported the work
// running in the reports that have each said it runs since (supervise.Claim's
// ActivityBackgroundSince). An Oh My Pi session reports when its reading changes and at the end
// of each of its turns (packages/pi-legion/extensions/legion.ts: its five-second interval sends a
// reading when it changed, or when the last one did not reach the daemon, and its `session_stop`
// handler sends one whatever it says, unless that stop was aborted), and a Claude Code worker at
// its Stop hook alone (packages/claude-envoy/src/legion-phase-hook.ts, sendActivity). So a job
// that runs on while the session sends reading after reading is one stretch and one notice, and a
// report that nothing runs ends the stretch: the work reported running after it is a stretch of
// its own, and a notice of its own once it too has run past the bound. It is not the newest
// report's moment, which such readings move every few minutes, so a job that hangs while its
// session keeps reporting would never stand past the bound; and it is not the last step, which a
// hung job freezes too: an id keyed on it would be spent the first minute the silence bound
// passed, hours before the background bound, and nobody would be told.
func workerBackgroundEventID(token claim.Token, generation uint64, since time.Time) string {
	return fmt.Sprintf("worker-background:%s:%d:%s", token, generation, since.UTC().Format(time.RFC3339Nano))
}

// tellSilentPhaseWorkers applies, over claims whose silence deadline came (wakeDueSilences), one
// intake.WorkerSilent for each claim that is up and between turns, in no update round, with its
// last step past this deployment's bound (config.Config.WorkerSilence) and no report of its
// session's own explaining that quiet (workflow.ReportExplainsQuiet), and one
// intake.WorkerBackgroundStalled for each claim up and between turns, in no update round, whose
// session has reported background work running for longer than the longer bound
// (backgroundStalledFact), whatever its last step: a session reports at the end of every turn, so
// a worker whose agent takes a turn every few minutes while its job runs for hours is never past
// the silence bound, and the controller's tick names it all the same
// (workflow.BackgroundStalledWorker).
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
// pass with no such claim (store.Store.IssuesReleasedForWait).
//
// Each claim's facts are minted in claim order, its silence fact before its background fact.
//
// A claim of no issue (the controller's) is skipped, since its fact would name no record. The
// fact's run is the claim's ServingRun, the issue generation its task came from, and not its
// Generation, which counts launches and goes into the id instead.
//
// An architect's claim is the owner of its issue's acceptance, and its silence is an owner's: it
// is minted only over a run of its issue that started and has not ended (openRuns), once the
// owner's silence over that run is past the bound (workflow.OwnerSilentSince, OwnerSilentPast:
// from its last step, the run's start or the end of the run's last owner-step, whichever is
// latest), so the owner had the bound to answer the run's own notice (ownersSilent). For an owner
// whose issue the daemon records as waiting on another issue the bound is
// workflow.WaitSilenceBound, as the handler reads it (workflow.SilenceBound), so the sweep mints
// no fact the handler would judge inside its bound. Its id is the run's too, and names the moment
// the silence runs from (ownerSilentEventID): a run that starts, or a notice of the run that ends,
// while the owner stays silent is a silence of its own. The handler tells the owner the step
// again where the run is its acceptance (workflow's ownerSilent).
func (s *supervision) tellSilentPhaseWorkers(ctx context.Context, claims []supervise.Claim) map[claim.Token]bool {
	if s.applySweepFacts == nil {
		return nil
	}
	bound := s.cfg.WorkerSilence
	now := s.plan.clock.Now()
	// judgedClaim is a claim past the bound, or one whose session reports background work, by its
	// index in claims, and whether it is silent: whether its session's report explains none of
	// its quiet. The handler refuses a claim whose report explains its quiet, so no silence fact
	// is minted for one, and a claim reporting background work is never silent.
	type judgedClaim struct {
		index  int
		silent bool
	}
	// judged is every claim past the bound or reporting background work, in claim order, but an
	// architect's; silentIssues is the issue of each silent one, an architect's among them, which
	// the wait mark is read for.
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
		// A claim whose session reports background work is judged for its background fact
		// whatever its last step: a session reports at the end of every turn, so a worker whose
		// agent takes a turn every few minutes while its job runs for hours is never past the
		// silence bound, and the tick names it all the same (workflow.BackgroundStalledWorker).
		if !c.ActivityBackground && !workflow.PastBound(c.Step.LastStep(), bound, now) {
			continue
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
	retry := map[claim.Token]bool{}
	ownerFacts, read := s.ownersSilent(ctx, owners, bound, now, waiting)
	if !read {
		for _, c := range owners {
			retry[c.Token] = true
		}
	}
	facts = append(facts, ownerFacts...)
	if len(facts) == 0 {
		return retry
	}
	// workflowRuntime.applySweepFacts logs every failure; each fact that did not land is retried
	// at its claim's deadline a minute on (wakeDueSilences).
	unlanded, _ := s.applySweepFacts(ctx, facts)
	for _, fact := range facts {
		if unlanded[fact.ID] {
			retry[fact.token] = true
		}
	}
	return retry
}

// wakeSilences wakes the silence deadlines' timer (runSilenceDeadlines) without blocking: a claim
// event can have set a deadline due at once.
func (s *supervision) wakeSilences() {
	if s.silenceWoken == nil {
		return
	}
	select {
	case s.silenceWoken <- struct{}{}:
	default:
	}
}

// runSilenceDeadlines is the timer of the silence deadlines (store.SilenceDue): it judges the
// deadlines due (wakeDueSilences) and sleeps until the earliest one left, or until a claim event
// wakes it (wakeSilences), until ctx ends (runDeadlines). No pass reads every claim: a claim
// between turns holds one row, written due at once by each write of the claim, each report of its
// session and each clear of its issue's wait mark.
func (s *supervision) runSilenceDeadlines(ctx context.Context) {
	s.runDeadlines(ctx, s.silenceWoken, s.wakeDueSilences)
}

// wakeDueSilences judges each claim whose silence deadline has come (store.Store.DueSilences) as
// the silence pass judges it (tellSilentPhaseWorkers), from the claims of their issues read now,
// and moves each deadline, or deletes it where the claim is no longer between turns or is gone.
// A deadline moves to a retry a minute on (deadlineRetry) where its issue's claims could not be
// read, or where a fact of its claim did not land: the retry the handlers are written for
// (workflow's silence.go). Every other deadline moves to the claim's next moment
// (nextSilenceDue). A move or a delete is made only where no event pulled the row since this pass
// read it (store.SilenceDue.Pulls). It answers the earliest deadline left; a failed read, or a
// failed move or delete, makes the loop wait a retry before its next pass.
func (s *supervision) wakeDueSilences(ctx context.Context) (time.Time, bool) {
	now := s.plan.clock.Now()
	retryAt := now.Add(s.deadlineRetry())
	due, err := s.supervisor.store.DueSilences(ctx, s.plan.project, now)
	if err != nil {
		if ctx.Err() == nil {
			s.log.Error("silence deadlines: read the due deadlines", "error", err)
		}
		return retryAt, true
	}
	wrote := true
	if len(due) > 0 {
		byToken := map[claim.Token]supervise.Claim{}
		read, unread := map[string]bool{}, map[string]bool{}
		for _, d := range due {
			if read[d.Issue] || unread[d.Issue] {
				continue
			}
			claims, err := s.supervisor.IssueClaims(ctx, d.Issue)
			if err != nil {
				unread[d.Issue] = true
				if ctx.Err() == nil {
					s.log.Error("silence deadlines: read the claims of an issue with a due deadline; its deadlines are judged again a minute on", "issue", d.Issue, "error", err)
				}
				continue
			}
			read[d.Issue] = true
			for _, c := range claims {
				byToken[c.Token] = c
			}
		}
		var judged []supervise.Claim
		for _, d := range due {
			if c, ok := byToken[d.Token]; ok {
				judged = append(judged, c)
			}
		}
		retry := s.tellSilentPhaseWorkers(ctx, judged)
		moments, momentsUnread := s.ownerMoments(ctx, judged)
		for _, d := range due {
			c, ok := byToken[d.Token]
			switch {
			case unread[d.Issue]:
				err = s.supervisor.store.MoveSilenceDue(ctx, d, retryAt)
			case !ok || c.Issue == "" || (c.State != supervise.StateReady && c.State != supervise.StateIdle):
				err = s.supervisor.store.CloseSilenceDue(ctx, d)
			case retry[d.Token] || momentsUnread[d.Token]:
				err = s.supervisor.store.MoveSilenceDue(ctx, d, retryAt)
			default:
				err = s.supervisor.store.MoveSilenceDue(ctx, d, s.nextSilenceDue(c, now, moments[c.Token]))
			}
			if err != nil {
				wrote = false
				if ctx.Err() == nil {
					s.log.Error("silence deadlines: move a judged deadline", "claim", d.Token, "error", err)
				}
			}
		}
	}
	next, ok, err := s.supervisor.store.NextSilenceDue(ctx, s.plan.project)
	if err != nil {
		if ctx.Err() == nil {
			s.log.Error("silence deadlines: read the next deadline", "error", err)
		}
		return retryAt, true
	}
	if !wrote && (!ok || next.Before(retryAt)) {
		return retryAt, true
	}
	return next, ok
}

// ownerMoments is, for each architect of claims between turns, the moment its silence over each
// open run it owns comes past its bound (workflow.OwnerSilentSince plus the bound, or
// workflow.WaitSilenceBound for an issue that waits, as ownersSilent reads it): the moments
// nextSilenceDue weighs beside the claim's own. unread names the architects whose runs could not be
// read, whose deadlines are judged again a minute on.
func (s *supervision) ownerMoments(ctx context.Context, claims []supervise.Claim) (moments map[claim.Token][]time.Time, unread map[claim.Token]bool) {
	var owners []supervise.Claim
	var issues []string
	for _, c := range claims {
		if c.Role == claim.RoleArchitect && c.Issue != "" && (c.State == supervise.StateReady || c.State == supervise.StateIdle) {
			owners = append(owners, c)
			issues = append(issues, c.Issue)
		}
	}
	if len(owners) == 0 || s.openRuns == nil {
		return nil, nil
	}
	slices.Sort(issues)
	issues = slices.Compact(issues)
	runs, err := s.openRuns(ctx, issues)
	if err != nil {
		if ctx.Err() == nil {
			s.log.Warn("silence deadlines: read the open runs of the idle architects' issues; their deadlines are judged again a minute on",
				"issues", len(issues), "error", err)
		}
		unread = map[claim.Token]bool{}
		for _, c := range owners {
			unread[c.Token] = true
		}
		return nil, unread
	}
	waiting := s.issuesReleasedForWait(ctx, issues)
	moments = map[claim.Token][]time.Time{}
	for _, c := range owners {
		ownerBound := s.cfg.WorkerSilence
		if waiting[c.Issue] {
			ownerBound = workflow.WaitSilenceBound
		}
		last := c.Step.LastStep()
		for _, run := range runs[c.Issue] {
			if run.Role != claim.RoleArchitect || (run.Claim != "" && run.Claim != c.Token) {
				continue
			}
			moments[c.Token] = append(moments[c.Token], workflow.OwnerSilentSince(last, run).Add(ownerBound))
		}
	}
	return moments, nil
}

// nextSilenceDue is the next moment c's silence is judged, after now: the earliest of the moments
// a judgment of it can change at that is still to come — its last step past the bound
// (config.Config.WorkerSilence) and past workflow.WaitSilenceBound, its background report past
// config.Config.WorkerBackground, its session's next reminder, and owner, the moments its silence
// as an owner comes past its bound over each run it owns (ownerMoments) — and never later than a
// bound from now. Judged at least once a bound, a run that starts, or a notice of a run that ends,
// after a judgment has its own moment past that judgment plus the bound, so the deadline comes no
// later than that moment, and the owner's moment then makes it exact. A silence already told is
// judged again a bound later, which its fact's identity tells nobody twice (workerSilentEventID).
func (s *supervision) nextSilenceDue(c supervise.Claim, now time.Time, owner []time.Time) time.Time {
	last := c.Step.LastStep()
	moments := append([]time.Time{last.Add(s.cfg.WorkerSilence), last.Add(workflow.WaitSilenceBound)}, owner...)
	if c.ActivityBackground {
		moments = append(moments, c.ActivityAt.Add(s.cfg.WorkerBackground))
	}
	if !c.ActivityNextReminderAt.IsZero() {
		moments = append(moments, c.ActivityNextReminderAt)
	}
	next := now.Add(s.cfg.WorkerSilence)
	for _, at := range moments {
		if at.After(now) && at.Before(next) {
			next = at
		}
	}
	return next
}

// ownersSilent is the facts of each architect of owners, every one idle past bound since its last
// step with no report of its own explaining that quiet: one for each run of its issue that started
// and has not ended, that is the architect's own (the owner's acceptance of a task: the run's role
// is the architect's and its claim is this architect's), and whose silence is past its bound too
// (workflow.OwnerSilentSince, workflow.OwnerSilentPast): bound, or workflow.WaitSilenceBound where
// waiting holds the issue (the issues the daemon records as waiting on another issue). Each run is
// judged on its own, so a run of another task that starts later hides none of them. The owner of
// that run had that bound to answer the run's notice. A failed read mints none, is logged and
// answers read false, and each owner's deadline is judged again a minute on.
func (s *supervision) ownersSilent(ctx context.Context, owners []supervise.Claim, bound time.Duration, now time.Time, waiting map[string]bool) ([]sweptFact, bool) {
	if len(owners) == 0 || s.openRuns == nil {
		return nil, true
	}
	issues := make([]string, 0, len(owners))
	for _, c := range owners {
		issues = append(issues, c.Issue)
	}
	slices.Sort(issues)
	runs, err := s.openRuns(ctx, slices.Compact(issues))
	if err != nil {
		s.log.Warn("the silence sweep could not read the open runs of the idle architects' issues; none is told and each is judged again a minute on",
			"issues", len(issues), "error", err)
		return nil, false
	}
	var facts []sweptFact
	for _, c := range owners {
		ownerBound := bound
		if waiting[c.Issue] {
			ownerBound = workflow.WaitSilenceBound
		}
		last := c.Step.LastStep()
		for _, run := range runs[c.Issue] {
			if run.Role != claim.RoleArchitect || (run.Claim != "" && run.Claim != c.Token) {
				continue
			}
			since := workflow.OwnerSilentSince(last, run)
			if !workflow.OwnerSilentPast(since, ownerBound, now) {
				continue
			}
			facts = append(facts, sweptFact{
				ID: ownerSilentEventID(c.Token, c.Generation, since, run),
				Fact: intake.WorkerSilent{Issue: c.Issue, Role: c.Role, Generation: c.ServingRun(),
					LastStep: last, Bound: bound},
				token: c.Token,
			})
		}
	}
	return facts, true
}

// ownerSilentEventID is the identity of one silence of an owner over one run: the claim token, the
// claim's launch, since, the moment the owner has been silent since (workflow.OwnerSilentSince:
// its last step, the run's start or the end of the run's last owner-step, whichever is latest),
// and the run, its place and its count of starts, so a run that starts, or a notice that ends,
// while the owner stays silent is a silence of its own.
func ownerSilentEventID(token claim.Token, generation uint64, since time.Time, run record.Run) string {
	place := run.Ref.Place()
	return fmt.Sprintf("owner-silent:%s:%d:%s:%s/%s/%d/%d", token, generation, since.UTC().Format(time.RFC3339Nano),
		place.Task, place.Kind, place.Place, run.Ref.Starts())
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
		return sweptFact{ID: workerSilentEventID(c.Token, c.Generation, last), Fact: fact, token: c.Token}, true
	}
	if !workflow.PastBound(last, workflow.WaitSilenceBound, now) {
		return sweptFact{}, false
	}
	fact.Waiting = true
	return sweptFact{ID: workerSilentWaitEventID(c.Token, c.Generation, last), Fact: fact, token: c.Token}, true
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
// running, with the stretch of reports that have each said so begun more than bound ago
// (config.Config.WorkerBackground, supervise.Claim's ActivityBackgroundSince), and false for any
// other. It tells and never prompts, since nothing the daemon reads tells a long job from a hung
// one.
func backgroundStalledFact(c *supervise.Claim, bound time.Duration, now time.Time) (sweptFact, bool) {
	since := c.ActivityBackgroundSince
	if !c.ActivityBackground || !workflow.PastBound(since, bound, now) {
		return sweptFact{}, false
	}
	return sweptFact{
		ID: workerBackgroundEventID(c.Token, c.Generation, since),
		Fact: intake.WorkerBackgroundStalled{Issue: c.Issue, Role: c.Role, Claim: c.Token, Generation: c.ServingRun(),
			Since: since, Kinds: c.ActivityKinds, Bound: bound},
		token: c.Token,
	}, true
}
