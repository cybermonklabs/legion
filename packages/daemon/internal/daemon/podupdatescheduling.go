package daemon

import (
	"context"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// schedulePodUpdates runs the pod-update passes on a goroutine of their own, so neither the
// orphan sweep's steps nor any replacement holds them. It ticks every half sweep interval and
// alternates two passes: the tick between two walks only asks existing, live, round-bearing
// claims (podUpdateAskPass), and every second tick runs the full walk (podUpdateWalkPass). So the
// walk keeps its one-minute opening pace, the first walk comes one sweep interval after the
// start, and no walk shares a tick with an ask-only pass. A tick that a long pass overlaps is
// dropped, and the alternation goes on from the next tick taken, so every second pass is a walk.
// Recording a round is asynchronous: without the ask-only pass, a registration just after a full
// walk could need one minute to record the round and another full minute to enqueue its ask.
// Both passes share this flow and the controller's walk turn, preserving queued-ask deduplication.
// Each issue's standing replacement records that the walk hands on (standingReplacements), and
// each replacement it decides, run on a goroutine of their own, registered active until they
// return, so no read of the API server holds a pass. A finish after which no record it left
// standing holds its issue asks for a walk at once (rewalk), outside the alternation, so the issue
// is decided right after its records are, as when the walk finished them itself before its
// issues.
func (s *supervision) schedulePodUpdates(ctx context.Context) {
	tick := time.NewTicker(max(s.plan.orphanSweep/2, time.Millisecond))
	defer tick.Stop()
	rewalk := make(chan struct{}, 1)
	deadline := time.NewTimer(time.Hour)
	deadline.Stop()
	defer deadline.Stop()
	type quietWake struct {
		next             time.Time
		pending, started bool
	}
	quietResult := make(chan quietWake, 1)
	var quietDue <-chan time.Time
	quietEvents := (<-chan struct{})(s.quietWoken)
	quietStarted := false
	pollQuiet := func() {
		quietEvents, quietDue = nil, nil
		deadline.Stop()
		started := quietStarted
		s.goSupervised(func() {
			worker := pg.Worker(ctx, pg.ClassSupervise)
			started = started || s.startQuietReplacements(worker)
			result := quietWake{started: started, pending: true}
			if started {
				result.next, result.pending = s.wakeDueQuiet(worker, rewalk)
			} else {
				result.next = s.plan.clock.Now().Add(s.deadlineRetry())
			}
			quietResult <- result
		})
	}
	wakeDeadlines(s.quietWoken)
	for walk := true; ; {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			if walk = !walk; walk {
				s.podUpdateWalkPass(ctx, rewalk)
			} else {
				s.podUpdateAskPass(ctx)
			}
		case <-rewalk:
			s.podUpdateWalkPass(ctx, rewalk)
		case <-quietEvents:
			pollQuiet()
		case <-quietDue:
			pollQuiet()
		case result := <-quietResult:
			quietStarted, quietEvents = result.started, s.quietWoken
			if result.pending {
				deadline.Reset(max(result.next.Sub(s.plan.clock.Now()), 0))
				quietDue = deadline.C
			}
		}
	}
}

// podUpdateWalkPass is the scheduler's walk pass: the claims' read, the walk and the start of
// each operation it registered (walkAndStart), each on a supervised goroutine of its own.
func (s *supervision) podUpdateWalkPass(ctx context.Context, rewalk chan<- struct{}) {
	started := time.Now().UTC()
	claims, ok := s.passClaims(ctx)
	if !ok {
		return
	}
	claimsSeconds := time.Since(started).Seconds()
	walkSeconds, dispatchSeconds := s.walkAndStart(ctx, claims, rewalk, s.goSupervised)
	completed := time.Now().UTC()
	s.log.Info("supervise: pod update scheduling pass completed",
		"mode", "walk", "startedAt", started, "completedAt", completed, "seconds", completed.Sub(started).Seconds(),
		"claimsSeconds", claimsSeconds, "walkSeconds", walkSeconds, "dispatchSeconds", dispatchSeconds,
		"activeOperations", s.podOperationCount())
}

// podUpdateAskPass is the scheduler's ask-only pass (settlePodUpdateAsks).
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

// passClaims is the claims a pass reads (sweepClaims), and false where the read failed, which the
// pass logs and ends on.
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

// walkAndStart is the walk pass's work over claims: the walk (walkPodUpdates), then the start of
// each operation it registered under its turn (runPodOperation) through start, which the scheduler
// gives a supervised goroutine (goSupervised). Every registered operation starts, even once ctx
// has ended, since only its operation ends its registration. Each operation takes its connections
// under a guard mark of its own (pg.Worker): operations run side by side, and under one shared mark
// the pool would refuse an operation's connection while another held one. It answers how long the
// walk and the starts took.
func (s *supervision) walkAndStart(ctx context.Context, claims []supervise.Claim, rewalk chan<- struct{}, start func(func())) (walkSeconds, dispatchSeconds float64) {
	step := time.Now()
	operations := s.walkPodUpdates(ctx, claims)
	walkSeconds = time.Since(step).Seconds()
	step = time.Now()
	for _, op := range operations {
		start(func() { s.runPodOperation(pg.Worker(ctx, pg.ClassSupervise), op, rewalk) })
	}
	return walkSeconds, time.Since(step).Seconds()
}

// goSupervised runs f on a goroutine of its own that the daemon's stop waits for.
func (s *supervision) goSupervised(f func()) {
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		f()
	}()
}

// podOperation is one issue's standing-record finish, prompted replacement, or quiet image replacement.
type podOperation struct {
	issue   string
	finish  *standingRecords
	replace *podReplacement
	quiet   *quietPodOperation
}

type quietPodOperation struct {
	due        store.QuietDue
	told, live []supervise.Claim
	through    supervise.Claim
	clock      roundClock
}

// podOperationsOf is the operations a walk leaves the scheduler (walkPodUpdates): each issue's
// finish of its standing records, in issue order, and each replacement the walk decided. An issue
// holds one operation at a time, so the walk's replacement of an issue it decided before its
// records' finish (standingReplacements) goes first, and those records wait for a later walk.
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

// runPodOperation makes op, which the walk registered active (beginPodOperations), and ends that
// registration once op has returned, its record and round-end posts included. A finish after which
// no record it left standing holds its issue marks the issue for the next walk in the same step
// that ends the registration (endPodOperation), so a walk reads the issue as active or as marked,
// never as neither, and then asks for that walk at once.
func (s *supervision) runPodOperation(ctx context.Context, op podOperation, rewalk chan<- struct{}) {
	if q := op.quiet; q != nil {
		defer func() {
			s.endPodOperation(op.issue, false)
			select {
			case rewalk <- struct{}{}:
			default:
			}
		}()
		s.replaceQuietPod(ctx, q.due, q.told, q.live, q.through, q.clock)
		return
	}
	if op.replace != nil {
		defer s.endPodOperation(op.issue, false)
		s.makePodReplacement(ctx, *op.replace)
		return
	}
	decidable := !s.finishStanding(ctx, *op.finish)
	s.endPodOperation(op.issue, decidable)
	if decidable {
		select {
		case rewalk <- struct{}{}:
		default:
		}
	}
}

// settlePodUpdateAsks is the ask-only pass's work over claims: an ask of each live round-bearing
// claim that is due one (askLivePodRound), holding the walk's turn. While the project release
// holds the project it asks nothing, as the walk decides nothing (walkPodUpdates).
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
	clock := s.roundClockNow()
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

// beginPodOperations registers each of operations active, under the walk's turn, and answers the
// ones it registered: an issue holds one operation at a time, a finish of its standing records or
// a replacement of its pod. The walk decides nothing of an issue already active, so a registration
// that fails is a fault, which it logs, leaving that operation to a later walk. In the same step it
// takes the marks the walk read (marked, standingReplacements), at the walk's commit rather than
// its start, so a walk that ends early keeps them. No finish marks an issue the walk read marked
// before this step: only an operation this step registers can end in a new mark.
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

// endPodOperation ends the registration of the issue's operation (beginPodOperations), wakes each
// request waiting for that end (podOperationEnd), and marks the issue for the next walk where mark
// is set (runPodOperation), in one step.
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

// podOperationEnd is whether an operation on the issue's pod is registered active, and the channel
// its end closes (endPodOperation), so a caller can wait for that end without polling.
func (s *supervision) podOperationEnd(issue string) (<-chan struct{}, bool) {
	s.podUpdateActiveMu.Lock()
	defer s.podUpdateActiveMu.Unlock()
	end, active := s.podUpdateActive[issue]
	return end, active
}

// awaitPodUpdates waits, for a project release that has set its mark (projectReleaser.Start), for
// a pass of the scheduler that read the mark clear to end, and then for each operation registered
// by then to end (podUpdateActive), or for ctx, the release's request, to end, and answers ctx's
// error then. A pass reads the mark holding the walk's turn (walkPodUpdates, settlePodUpdateAsks),
// and operations register only under that turn (beginPodOperations), so once this has taken the
// turn every later pass reads the mark set and registers nothing, and the operations it reads
// under the turn are every operation there will be. So no replacement record is written after
// the release's settle has read the records of its pod, and no round ends as a replacement made
// over a pod the release deleted. The turn also covers a controller's request that holds it, which
// reads the mark there too (decideRequestedPodUpdate). It gives the turn back before it waits for
// the operations, which take no turn.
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
	return nil
}

// podOperationMarks answers, in one read, the issues with an operation in flight and the issues a
// finish marked since a walk last committed (endPodOperation), each a copy.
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
	for _, c := range group {
		if !awaitsAnswer(c, replace.round, clock) {
			continue
		}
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
