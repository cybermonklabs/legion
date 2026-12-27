package daemon

import (
	"context"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func (s *supervision) schedulePodUpdates(ctx context.Context) {
	tick := time.NewTicker(s.plan.orphanSweep / 2)
	defer tick.Stop()
	rewalk := make(chan struct{}, 1)
	for walk := true; ; {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			if walk = !walk; walk {
				s.podUpdateWalkPass(ctx, rewalk, true)
			} else {
				s.podUpdateAskPass(ctx)
			}
		case <-rewalk:
			s.podUpdateWalkPass(ctx, rewalk, false)
		}
	}
}

func (s *supervision) podUpdateWalkPass(ctx context.Context, rewalk chan<- struct{}, periodic bool) {
	started := time.Now().UTC()
	claims, ok := s.passClaims(ctx)
	if !ok {
		return
	}
	claimsSeconds := time.Since(started).Seconds()
	walkSeconds, dispatchSeconds := s.walkAndStart(ctx, claims, rewalk, s.goSupervised, periodic)
	completed := time.Now().UTC()
	s.log.Info("supervise: pod update scheduling pass completed",
		"mode", "walk", "startedAt", started, "completedAt", completed, "seconds", completed.Sub(started).Seconds(),
		"claimsSeconds", claimsSeconds, "walkSeconds", walkSeconds, "dispatchSeconds", dispatchSeconds,
		"activeOperations", s.podOperationCount())
}

func (s *supervision) podUpdateAskPass(ctx context.Context) {
	started := time.Now().UTC()
	claims, ok := s.passClaims(ctx)
	if !ok {
		return
	}
	claimsSeconds := time.Since(started).Seconds()
	step := time.Now()
	s.settlePodUpdateAsks(ctx, claims)
	asksSeconds := time.Since(step).Seconds()
	completed := time.Now().UTC()
	s.log.Info("supervise: pod update scheduling pass completed",
		"mode", "asks", "startedAt", started, "completedAt", completed, "seconds", completed.Sub(started).Seconds(),
		"claimsSeconds", claimsSeconds, "asksSeconds", asksSeconds, "activeOperations", s.podOperationCount())
}

func (s *supervision) passClaims(ctx context.Context) ([]supervise.Claim, bool) {
	claims, _, err := s.sweepClaims(ctx)
	if err != nil {
		if ctx.Err() == nil {
			s.log.Error("supervise: read the claims for pod update scheduling", "error", err)
		}
		return nil, false
	}
	return claims, true
}

func (s *supervision) walkAndStart(ctx context.Context, claims []supervise.Claim, rewalk chan<- struct{}, start func(func()), periodic bool) (walkSeconds, dispatchSeconds float64) {
	step := time.Now()
	operations := s.walkPodUpdates(runtime.WithStoredReads(ctx, func() { askForWalk(rewalk) }), claims, periodic)
	walkSeconds = time.Since(step).Seconds()
	step = time.Now()
	for _, op := range operations {
		start(func() { s.runPodOperation(pg.Worker(ctx, pg.ClassSupervise), op, rewalk) })
	}
	return walkSeconds, time.Since(step).Seconds()
}

func (s *supervision) goSupervised(f func()) {
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		f()
	}()
}

type podOperation struct {
	issue   string
	finish  *standingRecords
	replace *podReplacement
}

func podOperationsOf(standing standingWalk, replacements []podReplacement) []podOperation {
	replaced := make(map[string]bool, len(replacements))
	for _, replace := range replacements {
		replaced[replace.issue] = true
	}
	operations := make([]podOperation, 0, len(standing.finishing)+len(replacements))
	for _, issue := range slices.Sorted(maps.Keys(standing.finishing)) {
		if replaced[issue] {
			continue
		}
		f := standing.finishing[issue]
		operations = append(operations, podOperation{issue: issue, finish: &f})
	}
	for _, replace := range replacements {
		operations = append(operations, podOperation{issue: replace.issue, replace: &replace})
	}
	return operations
}

func (s *supervision) runPodOperation(ctx context.Context, op podOperation, rewalk chan<- struct{}) {
	if op.replace != nil {
		again := s.makePodReplacement(ctx, *op.replace)
		s.endPodOperation(op.issue, false)
		if again {
			askForWalk(rewalk)
		}
		return
	}
	decidable := !s.finishStanding(ctx, *op.finish)
	s.endPodOperation(op.issue, decidable)
	if decidable {
		askForWalk(rewalk)
	}
}

func (s *supervision) settlePodUpdateAsks(ctx context.Context, claims []supervise.Claim) {
	turn := s.podUpdateWalkTurn()
	select {
	case <-ctx.Done():
		return
	case turn <- struct{}{}:
	}
	defer func() { <-turn }()
	if s.plan.release.held() {
		return
	}
	issues, groups := s.supervisor.podUpdateGroups(claims)
	for _, issue := range issues {
		if ctx.Err() != nil {
			return
		}
		if openPodRound(groups[issue]) != "" || openPodRound(s.noticeGroup(groups[issue])) != "" {
			s.askLivePodRound(ctx, issue)
		}
	}
}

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
	s.askOpenRound(ctx, issue, claims, group, round, s.roundClockNow())
}

func (s *supervision) askOpenRound(ctx context.Context, issue string, stored, group []supervise.Claim, round string, clock roundClock) {
	if s.roundOver(issue, group, round) || clock.pastBound(group, round) {
		return
	}
	s.postRoundOpen(issue, joiningClaims(stored, group, round),
		supervise.PodUpdateOpen{Round: round, Reasons: s.roundTerms(group, round), Repository: roundRepository(group, round)})
	s.askRound(ctx, issue, stored, group, round, strings.TrimPrefix(round, supervise.PodRoundPrefix), clock)
}

func joiningClaims(stored, group []supervise.Claim, round string) []supervise.Claim {
	var joining []supervise.Claim
	for _, c := range group {
		started := !memberOf(c, round) && (inRoundPod(c, round) || awaitsRoundPod(c, round))
		unsaved := memberOf(c, round) && !storesOpening(stored, c)
		if c.State != supervise.StateFailed && (started || unsaved) {
			joining = append(joining, c)
		}
	}
	return joining
}

func askForWalk(rewalk chan<- struct{}) {
	select {
	case rewalk <- struct{}{}:
	default:
	}
}

func (s *supervision) makePodReplacement(ctx context.Context, replace podReplacement) (rewalk bool) {
	hold := s.replacementCache(ctx, replace)
	if replace.by == viaIssue {
		return s.replaceIssuePodForRound(ctx, replace, hold)
	}
	return s.replacePodForRound(ctx, replace, hold)
}

func (s *supervision) beginPodOperations(operations []podOperation, marked map[string]bool) []podOperation {
	s.podUpdateActiveMu.Lock()
	defer s.podUpdateActiveMu.Unlock()
	for issue := range marked {
		delete(s.podUpdateFinished, issue)
	}
	if s.podUpdateActive == nil {
		s.podUpdateActive = make(map[string]chan struct{})
	}
	registered := operations[:0:0]
	for _, op := range operations {
		if _, active := s.podUpdateActive[op.issue]; active {
			s.log.Error("supervise: an operation on this issue's pod is in flight already; the walk leaves this one to a later walk",
				"issue", op.issue, "replacement", op.replace != nil)
			continue
		}
		s.podUpdateActive[op.issue] = make(chan struct{})
		registered = append(registered, op)
	}
	return registered
}

func (s *supervision) endPodOperation(issue string, mark bool) {
	s.podUpdateActiveMu.Lock()
	defer s.podUpdateActiveMu.Unlock()
	if end, active := s.podUpdateActive[issue]; active {
		close(end)
		delete(s.podUpdateActive, issue)
	}
	if mark {
		if s.podUpdateFinished == nil {
			s.podUpdateFinished = make(map[string]bool)
		}
		s.podUpdateFinished[issue] = true
	}
}

func (s *supervision) podOperationEnd(issue string) (<-chan struct{}, bool) {
	s.podUpdateActiveMu.Lock()
	defer s.podUpdateActiveMu.Unlock()
	end, active := s.podUpdateActive[issue]
	return end, active
}

func (s *supervision) awaitPodUpdates(ctx context.Context) error {
	turn := s.podUpdateWalkTurn()
	select {
	case turn <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	s.podUpdateActiveMu.Lock()
	ends := slices.Collect(maps.Values(s.podUpdateActive))
	s.podUpdateActiveMu.Unlock()
	<-turn
	for _, end := range ends {
		select {
		case <-end:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return s.supervisor.awaitUpdateTold(ctx)
}

func (s *supervision) podOperationMarks() (active, marked map[string]bool) {
	s.podUpdateActiveMu.Lock()
	defer s.podUpdateActiveMu.Unlock()
	active = make(map[string]bool, len(s.podUpdateActive))
	for issue := range s.podUpdateActive {
		active[issue] = true
	}
	return active, maps.Clone(s.podUpdateFinished)
}

func (s *supervision) podOperationCount() int {
	s.podUpdateActiveMu.Lock()
	defer s.podUpdateActiveMu.Unlock()
	return len(s.podUpdateActive)
}

func (s *supervision) readPodUpdateDelivery(ctx context.Context, replace podReplacement) (store.QueuedAsks, error) {
	queued, err := s.supervisor.store.QueuedUpdateAsks(ctx, replace.issue, replace.round)
	if err != nil {
		if ctx.Err() == nil {
			s.log.Error("supervise: read ask delivery state before the update round's replacement decision",
				"issue", replace.issue, "round", replace.round, "error", err)
		}
	}
	return queued, err
}

func (s *supervision) logPodReplacementDecision(replace podReplacement, group []supervise.Claim, clock roundClock, decided time.Time, queued store.QueuedAsks, err error) {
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
		if c.UpdateRound == replace.round && c.AskReached() {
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
	attrs := []any{"issue", replace.issue, "round", replace.round, "pod", replace.pod,
		"decidedAt", decided, "roundOpenedAt", opening,
		"effectiveBound", bound, "atTheBound", clock.pastBound(group, replace.round),
		"unanswered", unanswered, "deliveryStateError", err}
	if replace.by == viaLaunch {
		attrs = append(attrs, replace.by.String(), true)
	}
	s.log.Info("supervise: pod update replacement decided", attrs...)
}
