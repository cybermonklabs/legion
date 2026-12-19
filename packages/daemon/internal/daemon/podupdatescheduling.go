package daemon

// podupdatescheduling.go runs the update rounds of this project's issue pods on a goroutine of
// their own (schedulePodUpdates), apart from the orphan sweep (reconcileOrphans), and each
// replacement a walk decides on a goroutine of its own, so neither a slow step of the orphan sweep
// nor another issue's replacement holds back a round's ask or its decision (dispatch://INFRA-8862,
// which a 27-minute gap opened: a late ask and a decision at the bound waited behind the sweep's
// runtime work and another issue's replacement). Each replacement is registered active from its
// dispatch to its last end post (beginPodReplacement, endPodReplacement), the quiet replacements
// of podquiet.go too, so the finish of standing records (finishReplacements) does not read the
// record of a call that has not yet taken its pod's launch turn as an act that was not made, and
// the walk decides nothing of that issue again while the call runs.

import (
	"context"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// schedulePodUpdates runs the pod-update passes until ctx ends. It ticks every half sweep interval
// and alternates two passes: the tick between two walks only asks the claims of each open round
// (settlePodUpdateAsks), and every second tick runs the full walk (walkPodUpdates) and starts each
// replacement the walk decided on a goroutine of its own. So the walk keeps its one-minute opening
// pace, the first walk comes one sweep interval after the start, and no walk shares a tick with an
// ask-only pass. A tick that a long pass overlaps is dropped, and the alternation goes on from the
// next tick taken. A round is recorded on its claims after the walk's post lands, so without the
// ask-only pass, a registration just after a walk could wait one minute for the round and another
// for its ask. Both passes take the walk's turn (podUpdateWalkTurn), so the controller's request and
// the asks' read of the rows still queued (askRound) see one pass at a time.
func (s *supervision) schedulePodUpdates(ctx context.Context) {
	tick := time.NewTicker(max(s.plan.orphanSweep/2, time.Millisecond))
	defer tick.Stop()
	for full := false; ; full = !full {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		started := time.Now().UTC()
		claims, _, err := s.sweepClaims(ctx)
		if err != nil {
			if ctx.Err() == nil {
				s.log.Error("supervise: read the claims for pod update scheduling", "error", err)
			}
			continue
		}
		claimsSeconds := time.Since(started).Seconds()
		step := time.Now()
		walkSeconds, asksSeconds, dispatchSeconds := 0.0, 0.0, 0.0
		mode := "asks"
		if full {
			mode = "walk"
			replacements := s.walkPodUpdates(ctx, claims)
			walkSeconds = time.Since(step).Seconds()
			step = time.Now()
			for _, replace := range replacements {
				if ctx.Err() != nil {
					return
				}
				if !s.beginPodReplacement(replace.issue) {
					continue
				}
				// This goroutine is counted in s.wg until it returns, so the Add is never made
				// after stop's Wait has seen the count reach zero. stop cancels ctx and waits for
				// every replacement, its finish and its end posts included.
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
}

// settlePodUpdateAsks is the ask-only pass: for each issue whose claims in claims record an open
// round, it asks that round of the claims it owes an ask, as their machines hold them now
// (askLivePodRound). It opens no round, decides no replacement and ends nothing.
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

// askLivePodRound asks the open round of issue of each claim it owes an ask before the round's
// bound (askRound), over the issue's claims read again as their machines hold them now. It never
// posts PodUpdateOpen, so it neither opens a round nor opens again one that ended: a replacement
// can end the round beside this read, and roundOver keeps its pending end from being asked, while
// the outbox reads the round, the ask mark and the answer again under the machine's lock before it
// publishes (supervise's Machine.PublishUpdateAsk). The walk calls it for an issue whose
// replacement runs or whose record stands, which it decides nothing of, so a claim that starts in
// the pod meanwhile is still asked.
func (s *supervision) askLivePodRound(ctx context.Context, issue string) {
	claims, err := s.supervisor.IssueClaims(ctx, issue)
	if err != nil {
		if ctx.Err() == nil {
			s.log.Error("supervise: read live claims to settle an update round's asks", "issue", issue, "error", err)
		}
		return
	}
	group := s.noticeGroup(claimsOf(claims, issue))
	round := openPodRound(group)
	if round == "" || s.roundOver(issue, group, round) {
		return
	}
	if clock := s.roundClockNow(); !clock.pastBound(group, round) {
		s.askRound(ctx, issue, group, round, strings.TrimPrefix(round, supervise.PodRoundPrefix), clock)
	}
}

// makePodReplacement makes one replacement a walk decided: by issue (replaceIssuePodForRound) or
// through a process (replacePodForRound).
func (s *supervision) makePodReplacement(ctx context.Context, replace podReplacement) {
	if replace.by == viaIssue {
		s.replaceIssuePodForRound(ctx, replace)
	} else {
		s.replacePodForRound(ctx, replace)
	}
}

// beginPodReplacement registers a replacement of issue's pod as active, and answers false where
// one is active already, which registers nothing.
func (s *supervision) beginPodReplacement(issue string) bool {
	s.podUpdateActiveMu.Lock()
	defer s.podUpdateActiveMu.Unlock()
	if s.podUpdateActive[issue] {
		return false
	}
	if s.podUpdateActive == nil {
		s.podUpdateActive = map[string]bool{}
	}
	s.podUpdateActive[issue] = true
	return true
}

// endPodReplacement ends the registration beginPodReplacement made, once the replacement's
// record, its finish and its end posts have all returned.
func (s *supervision) endPodReplacement(issue string) {
	s.podUpdateActiveMu.Lock()
	defer s.podUpdateActiveMu.Unlock()
	delete(s.podUpdateActive, issue)
}

// activePodReplacements is a copy of the issues whose replacement is active now.
func (s *supervision) activePodReplacements() map[string]bool {
	s.podUpdateActiveMu.Lock()
	defer s.podUpdateActiveMu.Unlock()
	active := make(map[string]bool, len(s.podUpdateActive))
	for issue := range s.podUpdateActive {
		active[issue] = true
	}
	return active
}

// activePodReplacementCount is how many replacements are active now.
func (s *supervision) activePodReplacementCount() int {
	s.podUpdateActiveMu.Lock()
	defer s.podUpdateActiveMu.Unlock()
	return len(s.podUpdateActive)
}

// logPodReplacementDecision writes the line of a round's replacement that its fresh reads let
// through, before the read of its workspace and before its runtime call: the round's opening, its
// bound (the opening plus the grace), whether that bound has come, and each claim the round still
// waits on (waitingClaims) with the state of its ask: delivered where the claim records the ask's
// mark, queued where a row of it waits in the outbox, unasked otherwise, and unknown where the read
// of the queued rows failed. A failed read is logged and named on the line; it holds back no
// replacement. A walk's decision to dispatch a replacement is no decision: the replacement's own
// fresh reads can still hold it. A quiet replacement has no round, no bound and no ask, and writes
// its own line (quietReplacementLine).
func (s *supervision) logPodReplacementDecision(ctx context.Context, replace podReplacement, group []supervise.Claim, clock roundClock) {
	queued, err := s.supervisor.store.QueuedUpdateAsks(ctx, replace.issue, replace.round)
	if err != nil && ctx.Err() == nil {
		s.log.Error("supervise: read ask delivery state before the update round's replacement decision",
			"issue", replace.issue, "round", replace.round, "error", err)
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
	for _, c := range waitingClaims(group, replace.round, clock) {
		delivery := "unasked"
		switch {
		case c.UpdateRound == replace.round && c.UpdateTaskedAt != nil:
			delivery = "delivered"
		case err != nil:
			delivery = "unknown"
		case queued.Of(c):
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
