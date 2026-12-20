package daemon

import (
	"context"
	"maps"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// schedulePodUpdates runs the pod-update passes on a goroutine of their own, so neither the
// orphan sweep's steps nor any replacement holds them. It ticks every half sweep interval and
// alternates two passes: the tick between two walks only asks existing, live, round-bearing
// claims (settlePodUpdateAsks), and every second tick runs the full walk (walkPodUpdates). So the
// walk keeps its one-minute opening pace, the first walk comes one sweep interval after the
// start, and no walk shares a tick with an ask-only pass. A tick that a long pass overlaps is
// dropped, and the alternation goes on from the next tick taken, so every second pass is a walk.
// Recording a round is asynchronous: without the ask-only pass, a registration just after a full
// walk could need one minute to record the round and another full minute to enqueue its ask.
// Both passes share this flow and the controller's walk turn, preserving queued-ask deduplication.
// Each issue's standing replacement records that the walk hands on (standingReplacements), and
// each replacement it decides, run on a goroutine of their own, registered active until they
// return, so no read of the API server holds a pass. A finish that leaves no record of an open
// round of its issue standing asks for a walk at once (rewalk), outside the alternation, so the
// issue is decided right after its records are, as when the walk finished them itself before its
// issues.
func (s *supervision) schedulePodUpdates(ctx context.Context) {
	tick := time.NewTicker(s.plan.orphanSweep / 2)
	defer tick.Stop()
	rewalk := make(chan struct{}, 1)
	for full := true; ; {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			full = !full
			s.podUpdatePass(ctx, full, rewalk)
		case <-rewalk:
			s.podUpdatePass(ctx, true, rewalk)
		}
	}
}

// podUpdatePass is one pass of the scheduler (schedulePodUpdates): the full walk and the dispatch
// of what it hands on where full is set, else the ask-only pass. A finish it dispatches that
// leaves no record of an open round of its issue standing sends on rewalk.
func (s *supervision) podUpdatePass(ctx context.Context, full bool, rewalk chan<- struct{}) {
	started := time.Now().UTC()
	claims, err := s.sweepClaims(ctx)
	if err != nil {
		if ctx.Err() == nil {
			s.log.Error("supervise: read the claims for pod update scheduling", "error", err)
		}
		return
	}
	claimsSeconds := time.Since(started).Seconds()
	step := time.Now()
	walkSeconds, asksSeconds, dispatchSeconds := 0.0, 0.0, 0.0
	mode := "asks"
	if full {
		mode = "walk"
		replacements, finishing := s.walkPodUpdates(ctx, claims)
		walkSeconds = time.Since(step).Seconds()
		step = time.Now()
		// The walk registered each of these issues active under its turn; each goroutine ends
		// that registration, so none is skipped here, even once ctx has ended. It asks for the
		// walk only after that end, so the walk reads the issue as no longer active.
		for _, f := range finishing {
			s.wg.Add(1)
			go func(f standingRecords) {
				defer s.wg.Done()
				if s.finishStandingActive(pg.Worker(ctx, pg.ClassSupervise), f) {
					select {
					case rewalk <- struct{}{}:
					default:
					}
				}
			}(f)
		}
		for _, replace := range replacements {
			if ctx.Err() != nil {
				return
			}
			if !s.beginPodReplacement(replace.issue) {
				continue
			}
			// This loop remains counted until it can no longer Add. stop cancels ctx and
			// waits for it and every operation, including its completion/end posts.
			s.wg.Add(1)
			go func(replace podReplacement) {
				defer s.wg.Done()
				defer s.endPodReplacement(replace.issue)
				s.makePodReplacement(pg.Worker(ctx, pg.ClassSupervise), replace)
			}(replace)
		}
		dispatchSeconds = time.Since(step).Seconds()
	} else {
		s.settlePodUpdateAsks(ctx, claims)
		asksSeconds = time.Since(step).Seconds()
	}
	completed := time.Now().UTC()
	s.log.Info("supervise: pod update scheduling pass completed",
		"mode", mode, "startedAt", started, "completedAt", completed, "seconds", completed.Sub(started).Seconds(),
		"claimsSeconds", claimsSeconds, "walkSeconds", walkSeconds, "asksSeconds", asksSeconds,
		"dispatchSeconds", dispatchSeconds, "activeReplacements", s.activePodReplacementCount())
}

// finishStandingActive is the finish of one issue's standing records (finishStanding) under the
// registration the walk made for it. Where no record of an open round of the issue stands after
// it, it marks the issue for the next walk (standingReplacements) in the same step that ends the
// registration, so a walk reads the issue as active or as marked, never as neither, and answers
// true.
func (s *supervision) finishStandingActive(ctx context.Context, f standingRecords) bool {
	decidable := s.finishStanding(ctx, f)
	s.podUpdateActiveMu.Lock()
	defer s.podUpdateActiveMu.Unlock()
	delete(s.podUpdateActive, f.issue)
	if decidable {
		if s.podUpdateFinished == nil {
			s.podUpdateFinished = make(map[string]bool)
		}
		s.podUpdateFinished[f.issue] = true
	}
	return decidable
}

func (s *supervision) settlePodUpdateAsks(ctx context.Context, claims []supervise.Claim) {
	turn := s.podUpdateWalkTurn()
	select {
	case <-ctx.Done():
		return
	case turn <- struct{}{}:
	}
	defer func() { <-turn }()
	issues, groups := s.supervisor.podUpdateGroups(claims)
	for _, issue := range issues {
		if ctx.Err() != nil {
			return
		}
		if openPodRound(groups[issue]) != "" {
			s.askLivePodRound(ctx, issue)
		}
	}
}

// askLivePodRound never posts PodUpdateOpen. In particular an active replacement can end beside
// this read: roundOver prevents using its pending end, and the outbox rechecks under the machine
// lock before publication. Nothing here can reopen an ended round.
func (s *supervision) askLivePodRound(ctx context.Context, issue string) {
	claims, err := s.supervisor.IssueClaims(ctx, issue)
	if err != nil {
		if ctx.Err() == nil {
			s.log.Error("supervise: read live claims to settle an update round's asks", "issue", issue, "error", err)
		}
		return
	}
	group := s.noticeGroup(claims)
	round := openPodRound(group)
	if round == "" || s.roundOver(issue, group, round) {
		return
	}
	clock, err := s.clockWithHoldsNow(ctx, issue, group)
	if err != nil {
		if ctx.Err() == nil {
			s.log.Error("supervise: read pause holds to settle an update round's asks", "issue", issue, "round", round, "error", err)
		}
		return
	}
	if !clock.pastBound(group, round) {
		s.askRound(ctx, issue, group, round, strings.TrimPrefix(round, supervise.PodRoundPrefix), clock)
	}
}

func (s *supervision) makePodReplacement(ctx context.Context, replace podReplacement) {
	if replace.by == viaIssue {
		s.replaceIssuePodForRound(ctx, replace)
	} else {
		s.replacePodForRound(ctx, replace)
	}
}

func (s *supervision) beginPodReplacement(issue string) bool {
	s.podUpdateActiveMu.Lock()
	defer s.podUpdateActiveMu.Unlock()
	if s.podUpdateActive[issue] {
		return false
	}
	if s.podUpdateActive == nil {
		s.podUpdateActive = make(map[string]bool)
	}
	s.podUpdateActive[issue] = true
	return true
}

func (s *supervision) endPodReplacement(issue string) {
	s.podUpdateActiveMu.Lock()
	defer s.podUpdateActiveMu.Unlock()
	delete(s.podUpdateActive, issue)
}

func (s *supervision) activePodReplacements() map[string]bool {
	s.podUpdateActiveMu.Lock()
	defer s.podUpdateActiveMu.Unlock()
	active := make(map[string]bool, len(s.podUpdateActive))
	for issue := range s.podUpdateActive {
		active[issue] = true
	}
	return active
}

// takePodReplacementMarks answers, in one read, the issues with an operation in flight and the
// issues a finish marked since the last walk (finishStandingActive), and clears the marks: each
// mark is one walk's.
func (s *supervision) takePodReplacementMarks() (active, finished map[string]bool) {
	s.podUpdateActiveMu.Lock()
	defer s.podUpdateActiveMu.Unlock()
	active, finished = maps.Clone(s.podUpdateActive), s.podUpdateFinished
	s.podUpdateFinished = nil
	if active == nil {
		active = map[string]bool{}
	}
	return active, finished
}

func (s *supervision) activePodReplacementCount() int {
	s.podUpdateActiveMu.Lock()
	defer s.podUpdateActiveMu.Unlock()
	return len(s.podUpdateActive)
}

// logPodReplacementDecision runs only after the replacement's fresh claim and hold gates,
// before its workspace read or runtime call. A dispatched candidate is not a decision.
// A failed delivery-state read cannot hold an otherwise-authorized replacement.
func (s *supervision) logPodReplacementDecision(ctx context.Context, replace podReplacement, group []supervise.Claim, clock roundClock) {
	queued, err := s.supervisor.store.QueuedUpdateAsks(ctx, replace.issue, replace.round)
	if err != nil {
		if ctx.Err() == nil {
			s.log.Error("supervise: read ask delivery state before the update round's replacement decision",
				"issue", replace.issue, "round", replace.round, "error", err)
		}
	}
	type unansweredClaim struct {
		Claim         string    `json:"claim"`
		Role          string    `json:"role"`
		Session       string    `json:"session"`
		State         string    `json:"state"`
		LastReady     time.Time `json:"lastReady"`
		DeliveryState string    `json:"deliveryState"`
	}
	unanswered := make([]unansweredClaim, 0)
	for _, c := range unansweredClaims(group, replace.round, clock) {
		delivery := "unasked"
		if c.UpdateRound == replace.round && c.UpdateTaskedAt != nil {
			delivery = "delivered"
		} else if err != nil {
			delivery = "unknown"
		} else if queued.Of(c) {
			delivery = "queued"
		}
		unanswered = append(unanswered, unansweredClaim{
			Claim: string(c.Token), Role: string(c.Role), Session: c.Session, State: string(c.State), LastReady: c.LastReady.UTC(), DeliveryState: delivery,
		})
	}
	var opening, bound any
	if at := roundOpenedAt(group, replace.round); at != nil {
		opening = at.UTC()
	}
	if at := clock.roundBound(group, replace.round); at != nil {
		bound = at.UTC()
	}
	s.log.Info("supervise: pod update replacement decided",
		"issue", replace.issue, "round", replace.round, "pod", replace.pod,
		"decidedAt", s.plan.clock.Now().UTC(), "roundOpenedAt", opening,
		"effectiveBound", bound, "atTheBound", clock.pastBound(group, replace.round),
		"unanswered", unanswered, "deliveryStateError", err)
}
