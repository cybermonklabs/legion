package daemon

// podupdatescheduling.go runs the update rounds of this project's issue pods on a goroutine of
// their own (schedulePodUpdates), apart from the orphan sweep (reconcileOrphans), and each
// replacement a walk decides on a goroutine of its own, so neither a slow step of the orphan sweep
// nor another issue's replacement holds back a round's ask or its decision (dispatch://INFRA-8862,
// which a 27-minute gap opened: a late ask and a decision at the bound waited behind the sweep's
// runtime work and another issue's replacement). Each replacement is registered active from its
// dispatch to its last end post (beginPodReplacement, endPodReplacement), the quiet replacements
// below too, so the finish of standing records (finishReplacements) does not read the
// record of a call that has not yet taken its pod's launch turn as an act that was not made, and
// the walk decides nothing of that issue again while the call runs.

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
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

// The quiet replacement replaces an issue's pod on an older image at a quiet moment (design row
// 28). A new image reaches the daemon only with the daemon's own start, so at its start the daemon
// writes one quiet replacement row due at once for each issue with a live claim
// (startQuietReplacements, store.Store.StartQuietReplacements). The end of a turn and a session's
// report that its own work stopped are each a write of a claim, which makes the issue's row due at
// once in its own transaction and wakes the loop once it commits (store.Store.TrackClaimEvents,
// claimEvent). Each wake judges the rows due (wakeDueQuiet, judgeQuietRow): the first judgment
// with a role process in the pod reads the pod's drift, and a pod whose drift holds the image
// (runtime.DriftImage) and opens no round is replaced where it is quiet, by a round's own call
// (replaceForRound) on a goroutine of its own, so one issue's replacement holds back no other
// issue's: the read of the workspace before it, the record written before the call, the last word
// under the pod's launch turn and the finish after it. Each role pushes its own work at the end of
// each turn, so the replacement saves nothing: a read that finds work origin does not hold, or that
// fails, keeps the pod (roundKeeps). A refusal that time ends moves the row to a retry a minute on,
// and a row is deleted only on evidence its obligation is over: the claims or the Sandbox name
// another pod, or none, or the pod's drift is not this path's. It asks no role anything, records no
// round on any claim and takes no part in the walk of the update rounds (walkPodUpdates). Every
// other kind of drift that drains waits for the pod to be next made.

// quietMarkedLine is the line of each pod a judgment finds on an older image.
const quietMarkedLine = "supervise: this issue's pod is on an older image; the daemon replaces it at its next quiet moment"

// quietReplacementLine is the line of each quiet replacement the daemon begins.
const quietReplacementLine = "supervise: this issue's pod is on an older image and quiet; the daemon reads its workspace and replaces it"

// quietReplacedLine is the line of a quiet replacement made (roundReplaced).
const quietReplacedLine = "supervise: this issue's pod on an older image was replaced at a quiet moment"

// quietGoneLine is the line of a quiet replacement whose call found the pod gone before it asked
// its last word (roundReplaced, yield): the call replaced nothing.
const quietGoneLine = "supervise: this issue's pod on an older image was gone before the quiet replacement's call, which replaced nothing"

// quietKeptLine is the line of a quiet replacement whose read of the workspace found work origin
// does not hold, or failed, which keeps the pod (keepPodForRound).
const quietKeptLine = "supervise: the read of this issue's pod on an older image found work origin does not hold, or failed; the pod and its roles keep working on the old image, and the next read waits for a role of the issue to start or run a turn, or an hour after a read that failed"

// quietKeptWorkerMessage is the message the worker of an open step gets where a quiet
// replacement's read of the workspace found work origin does not hold (recordPodKept). Each role
// pushes its own work at the end of its turn, so this names the work the read found and asks for
// it. The worker reads it in its session, so it follows ASD-STE100.
func quietKeptWorkerMessage(issue, pod string, work runtime.WorkspaceWork) string {
	found := append([]string{"The daemon did not replace this issue's pod (pod " + pod + "), which runs on an older image. " +
		"The read of the workspace before the replacement found work that no branch or tag on origin holds."}, workFound(work)...)
	return strings.Join(append(found,
		"The pod and its disk stay, and you keep working in this pod on its old image.",
		"The daemon does not push for you. Push the work that you keep to legion/"+issue+", and abandon the work that you do not keep.",
		"After a role of this issue starts or runs a turn, the daemon reads the workspace again, and replaces the pod if that read finds nothing that origin does not hold.",
		"You are told this once."), " ")
}

// quietKeptMessage is the issue's architect's workspace-kept notice for a quiet replacement whose
// read kept the pod (recordPodKept): the pod is kept, why, the claims' states, when the daemon reads
// again, and what lets the replacement go on. The hour applies only to a read that failed
// (pods.DeclineUnreadRetry), which the row's retry honours. The architect reads it in its session
// and people read it in its history, so it follows ASD-STE100.
func quietKeptMessage(issue, pod string, claims store.ClaimStates, failed error) string {
	states := "The claims of " + issue + " are: " + claims.String() + "."
	if len(claims) == 0 {
		states = "The daemon holds no claim of " + issue + "."
	}
	found := "The read found work that no branch or tag on origin holds."
	again := "After a role of " + issue + " starts or runs a turn, the daemon reads the workspace again, and replaces the pod if that read finds nothing that origin does not hold."
	if failed != nil {
		found = "The read failed. The error of the read, in quotes, is: " + readError(failed) + "."
		again = "The daemon reads the workspace again after a role of " + issue + " starts or runs a turn, or one hour after this read, and replaces the pod if that read finds nothing that origin does not hold."
	}
	return strings.Join([]string{
		"The daemon did not replace the pod of " + issue + " (pod " + pod + "), which runs on an older image.",
		"Before the daemon replaces such a pod, it reads the workspace.",
		found,
		states,
		"The pod and its roles keep working on the old image.",
		again,
		"To let the replacement go on, push the work of each working copy to its branch.",
	}, " ")
}

// claimEvent is store.Store.TrackClaimEvents' callback: a write of a claim of issue committed, a
// turn's end or a session's report among them, or a wait mark of issue cleared. Its own
// transaction already made the issue's rows due; this only wakes the two timers. It runs on the
// writer's goroutine, so it only queues.
func (s *supervision) claimEvent(string) {
	wakeDeadlines(s.quietWoken)
	s.wakeSilences()
}

// wakeDeadlines wakes the timer woken reaches without blocking; nil wakes nothing.
func wakeDeadlines(woken chan struct{}) {
	if woken == nil {
		return
	}
	select {
	case woken <- struct{}{}:
	default:
	}
}

// deadlineRetry is how long a row a pass could not judge, or that a refusal time ends held back,
// waits before it is judged again: the orphan sweep's interval, the minute the minute sweep
// retried at.
func (s *supervision) deadlineRetry() time.Duration {
	if s.plan.orphanSweep > 0 {
		return s.plan.orphanSweep
	}
	return orphanSweepInterval
}

// runDeadlines is the loop of one table of rows: it runs pass, which judges the rows due and
// answers the earliest moment one is due next, and sleeps until that moment or until woken, until
// ctx ends. A pass that answers no moment sleeps until woken.
func (s *supervision) runDeadlines(ctx context.Context, woken <-chan struct{}, pass func(context.Context) (time.Time, bool)) {
	for {
		next, ok := pass(ctx)
		var timer *time.Timer
		var after <-chan time.Time
		if ok {
			timer = time.NewTimer(max(next.Sub(s.plan.clock.Now()), 0))
			after = timer.C
		}
		select {
		case <-ctx.Done():
		case <-woken:
		case <-after:
		}
		if timer != nil {
			timer.Stop()
		}
		if ctx.Err() != nil {
			return
		}
	}
}

// runQuietReplacements writes the start's rows (startQuietReplacements), trying again each retry
// until they are written, and then runs the quiet replacement rows (runDeadlines, wakeDueQuiet)
// until ctx ends.
func (s *supervision) runQuietReplacements(ctx context.Context) {
	if s.quietWoken == nil {
		return
	}
	for !s.startQuietReplacements(ctx) {
		select {
		case <-ctx.Done():
			return
		case <-time.After(s.deadlineRetry()):
		}
	}
	s.runDeadlines(ctx, s.quietWoken, s.wakeDueQuiet)
}

// startQuietReplacements writes one row due at once for each issue with a live claim, and makes
// every row an earlier daemon life left due at once (store.Store.StartQuietReplacements). It reads
// no drift: each row is judged at its first wake with a role process in its pod. It answers false
// where a read or the write failed, which it logs.
func (s *supervision) startQuietReplacements(ctx context.Context) bool {
	claims, _, err := s.sweepClaims(ctx)
	if err != nil {
		if ctx.Err() == nil {
			s.log.Error("supervise: read the claims to write the quiet replacements of this start; the daemon tries again", "error", err)
		}
		return false
	}
	issues := map[string]bool{}
	for _, c := range claims {
		if c.Issue == "" || issues[c.Issue] {
			continue
		}
		if _, live, _ := s.liveGroupDeciding(claimsOf(claims, c.Issue)); len(live) > 0 {
			issues[c.Issue] = true
		}
	}
	if err := s.supervisor.store.StartQuietReplacements(ctx, s.plan.project, slices.Sorted(maps.Keys(issues))); err != nil {
		if ctx.Err() == nil {
			s.log.Error("supervise: write the quiet replacements of this start; the daemon tries again", "error", err)
		}
		return false
	}
	return true
}

// wakeDueQuiet judges each quiet replacement row due now, in issue order (judgeQuietRow), moves
// each to the moment it answers or deletes it, and answers the earliest row left. A judgment that
// lets a replacement through starts it on a goroutine of its own and goes on to the next row, so a
// replacement that waits its pod out holds back no other issue's. A move or a delete is made only
// where no event pulled the row since the pass read it (store.QuietDue.Pulls), so an event that came
// during a long judgment is not overwritten. A failed read, or a failed move or delete, makes the
// loop wait a retry before its next pass.
func (s *supervision) wakeDueQuiet(ctx context.Context) (time.Time, bool) {
	now := s.plan.clock.Now()
	retry := now.Add(s.deadlineRetry())
	due, err := s.supervisor.store.DueQuietReplacements(ctx, s.plan.project, now)
	if err != nil {
		if ctx.Err() == nil {
			s.log.Error("supervise: read the due quiet replacements", "error", err)
		}
		return retry, true
	}
	wrote := true
	for _, d := range due {
		if ctx.Err() != nil {
			return time.Time{}, false
		}
		next, keep := s.judgeQuietRow(ctx, &d)
		if keep {
			err = s.supervisor.store.MoveQuietDue(ctx, s.plan.project, d, next)
		} else {
			err = s.supervisor.store.CloseQuietDue(ctx, s.plan.project, d)
		}
		if err != nil {
			wrote = false
			if ctx.Err() == nil {
				s.log.Error("supervise: move a judged quiet replacement", "issue", d.Issue, "error", err)
			}
		}
	}
	next, ok, err := s.supervisor.store.NextQuietDue(ctx, s.plan.project)
	if err != nil {
		if ctx.Err() == nil {
			s.log.Error("supervise: read the next quiet replacement", "error", err)
		}
		return retry, true
	}
	if !wrote && (!ok || next.Before(retry)) {
		return retry, true
	}
	return next, ok
}

// judgeQuietRow judges one due row, d, whose pod and reasons it writes where it reads them, and
// answers when the row is judged next, or keep false where its obligation is over:
//
//  1. the claims cannot be read: a retry;
//  2. the row has a pod and the claims record another: over, the pod went;
//  3. the claims record no pod, or two: the runtime is asked by the issue
//     (runtime.IssuePodReader). A Sandbox with no pod, or another than the row's, is over; one that
//     still has it (any pod, for a row with no pod yet) is a retry, since a relaunch clears a
//     claim's locator for a while and is no evidence the pod went (letGo). A runtime that cannot
//     be asked runs no pod a drift could be read of, so the row is over;
//  4. no role process runs in the pod: a retry;
//  5. a row with no pod yet reads the pod's drift through that process: a failed read is a retry,
//     and drift that holds no new image, or that opens a round, is over;
//  6. a project's pause, a pod that is not quiet (quietReading: an update round a claim records
//     makes it not quiet, since the round owns the pod), a standing replacement record of the
//     issue, or a keep of the pod (podKeepStands): a retry;
//  7. a replacement of the issue's pod that runs now (beginPodReplacement): a retry;
//  8. the limit on openings (takeQuietOpening): the moment it frees;
//  9. otherwise the replacement is started on a goroutine of its own (replaceQuietPod), registered
//     active until its finish has returned, and the row is judged again a retry on: the claims or
//     the Sandbox then name the pod that replaced it, which ends the row, or the call took nothing
//     and the row tries again.
func (s *supervision) judgeQuietRow(ctx context.Context, d *store.QuietDue) (time.Time, bool) {
	retry := func() (time.Time, bool) { return s.plan.clock.Now().Add(s.deadlineRetry()), true }
	claims, err := s.supervisor.IssueClaims(ctx, d.Issue)
	if err != nil {
		if ctx.Err() == nil {
			s.log.Error("supervise: read this issue's claims for its quiet replacement; the daemon tries again", "issue", d.Issue, "error", err)
		}
		return retry()
	}
	group := claimsOf(claims, d.Issue)
	told, live, deciding := s.liveGroupDeciding(group)
	pod, split := groupPod(live)
	if d.Pod != "" && pod != "" && !split && pod != d.Pod {
		return time.Time{}, false
	}
	if pod == "" || split {
		reader, ok := s.runtime.(runtime.IssuePodReader)
		if !ok {
			return time.Time{}, false
		}
		held, read := reader.IssuePod(d.Issue)
		switch {
		case !read:
			return retry()
		case held == "", d.Pod != "" && held != d.Pod:
			return time.Time{}, false
		}
		return retry()
	}
	round := supervise.PodRound(pod)
	through, reached := podProcess(live, round)
	if !reached || awaitsRoundPod(through, round) {
		return retry()
	}
	if d.Pod == "" {
		reasons, err := s.runtime.PodDrift(ctx, podKnown(through))
		if err != nil {
			if ctx.Err() == nil {
				s.log.Warn("supervise: read the drift of this issue's pod for its quiet replacement; the daemon tries again", "issue", d.Issue, "pod", pod, "error", err)
			}
			return retry()
		}
		if !slices.Contains(reasons.Kinds(), runtime.DriftImage) || reasons.OpensRound() {
			return time.Time{}, false
		}
		d.Pod, d.Reasons = pod, reasons.String()
		s.log.Info(quietMarkedLine, "issue", d.Issue, "pod", pod, "kinds", reasons.Kinds())
	}
	clock := s.roundClockNow()
	if clock.held() {
		return retry()
	}
	if _, held := quietReading(live, deciding, round); held != "" {
		return retry()
	}
	standing, err := s.supervisor.store.PodReplacements(ctx, s.plan.project)
	if err != nil || slices.ContainsFunc(standing, func(r store.PodReplacement) bool { return r.Issue == d.Issue }) {
		if err != nil && ctx.Err() == nil {
			s.log.Error("supervise: read the standing replacement records before the quiet replacement of this issue's pod; the daemon tries again", "issue", d.Issue, "pod", pod, "error", err)
		}
		return retry()
	}
	if _, stands, err := s.podKeepStands(ctx, d.Issue, pod, group, time.Time{}, clock.now); err != nil || stands {
		if err != nil && ctx.Err() == nil {
			s.log.Error("supervise: read whether a keep of this issue's pod stands; the daemon tries again", "issue", d.Issue, "pod", pod, "error", err)
		}
		return retry()
	}
	if !s.beginPodReplacement(d.Issue) {
		return retry()
	}
	if frees, ok := s.takeQuietOpening(clock.now); !ok {
		s.endPodReplacement(d.Issue)
		return frees, true
	}
	// The loop that judges this row is counted in s.wg until it returns, so this Add is never
	// made after stop's Wait has seen the count reach zero.
	due := *d
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer s.endPodReplacement(due.Issue)
		s.replaceQuietPod(pg.Worker(ctx, pg.ClassSupervise), due, told, live, through, clock)
	}()
	return retry()
}

// takeQuietOpening takes one opening for a quiet replacement at now, under the one limit the walk
// keeps too (`pod_update_rounds_per_minute`, podUpdateOpenedAt, podUpdateMu): a window of
// podUpdateOpeningGap opens at the first opening of the walk or of a quiet replacement, a window the
// walk opened lets no quiet replacement in, and one a quiet replacement opened lets in as many as
// the key sets, and makes the walk's sweep open none (podUpdateSweepOf). It answers when the window
// ends where it holds the replacement back. No key, no limit.
func (s *supervision) takeQuietOpening(now time.Time) (time.Time, bool) {
	perMinute := s.cfg.PodUpdateRoundsPerMinute
	if perMinute == nil {
		return time.Time{}, true
	}
	s.podUpdateMu.Lock()
	defer s.podUpdateMu.Unlock()
	open := !s.podUpdateOpenedAt.IsZero() && now.Sub(s.podUpdateOpenedAt) <= podUpdateOpeningGap
	switch {
	case open && s.quietOpenings > 0 && s.quietOpenings < *perMinute:
		s.quietOpenings++
		return time.Time{}, true
	case open:
		return s.podUpdateOpenedAt.Add(podUpdateOpeningGap + time.Second), false
	case *perMinute <= 0:
		return now.Add(podUpdateOpeningGap), false
	}
	s.podUpdateOpenedAt, s.quietOpenings = now, 1
	return time.Time{}, true
}

// replaceQuietPod replaces d's pod through a role's process, through (ReplacePod), by the round's
// call (replaceForRound), whose last word reads the quiet again under the pod's launch turn
// (quietReplacementDue). Its caller registers it active while it runs (beginPodReplacement).
func (s *supervision) replaceQuietPod(ctx context.Context, d store.QuietDue, told, live []supervise.Claim, through supervise.Claim, clock roundClock) {
	round := supervise.PodRound(d.Pod)
	s.log.Info(quietReplacementLine, "issue", d.Issue, "round", round, "pod", d.Pod, "reasons", d.Reasons)
	s.replaceForRound(ctx, podReplacement{issue: d.Issue, round: round, pod: d.Pod, reasons: d.Reasons, quiet: true},
		s.plan.clock.Now(), told, live, nil, clock, roundCall{
			process: podKnown(through),
			name:    "quiet replacement",
			notDue:  "supervise: the quiet replacement of this issue's pod was no longer due when its pod's launch turn came; nothing was replaced",
			failed:  "supervise: replace this issue's quiet pod on an older image; the finish reads its record, and the row tries again a minute on",
			due:     s.quietReplacementDue,
			call: func(ctx context.Context, due func(context.Context) error) error {
				return s.runtime.ReplacePod(ctx, podKnown(through), due)
			},
		})
}

// quietReading is the claim whose process in round's pod a quiet replacement replaces the pod
// through, and "" where the pod is quiet, otherwise what holds it. A pod is quiet where no machine
// of the issue is deciding (deciding), every claim with a process in the pod is between turns
// (ready or idle), no claim of the issue runs a turn (workingClaims), every claim with a process in
// the pod reports nothing of its own running since its last turn began (backgroundClaims: a
// subagent, a background job, or no report at all), the claims record one pod (groupPod), no claim
// records an update round, and a role process runs in the pod (podProcess).
func quietReading(live, deciding []supervise.Claim, round string) (supervise.Claim, string) {
	if len(deciding) > 0 {
		return supervise.Claim{}, "the machine of " + strings.Join(namesOf(deciding), ", ") + " is deciding something"
	}
	for _, c := range live {
		if inRoundPod(c, round) && c.State != supervise.StateReady && c.State != supervise.StateIdle {
			return supervise.Claim{}, fmt.Sprintf("the %s is %s", c.Role, c.State)
		}
		if c.UpdateRound != "" {
			return supervise.Claim{}, fmt.Sprintf("the %s is in the update round %s", c.Role, c.UpdateRound)
		}
	}
	if working := workingClaims(live); len(working) > 0 {
		return supervise.Claim{}, "the turn of " + strings.Join(working, ", ") + " runs"
	}
	if background := backgroundClaims(live, round); background.holds() {
		return supervise.Claim{}, background.refusal()
	}
	if _, split := groupPod(live); split {
		return supervise.Claim{}, "the claims of the issue run in two pods"
	}
	through, reached := podProcess(live, round)
	if !reached || awaitsRoundPod(through, round) {
		return supervise.Claim{}, "no role process runs in the pod"
	}
	return through, ""
}

// quietReplacementDue is the last word of a quiet replacement, which the runtime asks under the
// pod's launch turn one statement before the suspension: the claims are read again from their
// machines' views (liveGroupDeciding, as replacementDue reads them), and the replacement is
// refused where a project's pause holds, where a claim of the issue started a turn after the read
// of the workspace began (turnsSince, read.at), or where the pod is no longer quiet (quietReading,
// which an update round opened since makes not quiet). A quiet replacement has no bound: nothing
// steps over a turn or a writer. Once every reading lets it through, it holds each claim whose
// process runs in the pod (holdRoundMembers), as a round's last word does. ended stays the zero
// roundEnd: no bound made this replacement.
func (s *supervision) quietReplacementDue(issue, round string, read workspaceRead, _ *roundEnd) func(context.Context) error {
	return func(ctx context.Context) error {
		claims, err := s.supervisor.IssueClaims(ctx, issue)
		if err != nil {
			return fmt.Errorf("%w: the claims of %s cannot be read: %w", errReplacementNotDue, issue, err)
		}
		told, live, deciding := s.liveGroupDeciding(claimsOf(claims, issue))
		if s.roundClockNow().held() {
			return fmt.Errorf("%w: a project's pause holds the pod of %s", errReplacementNotDue, issue)
		}
		if turned := turnsSince(live, read.at); len(turned) > 0 {
			return fmt.Errorf("%w: %s started a turn after the read of the workspace", errReplacementNotDue, strings.Join(turned, ", "))
		}
		if _, held := quietReading(live, deciding, round); held != "" {
			return fmt.Errorf("%w: %s", errReplacementNotDue, held)
		}
		return s.holdRoundMembers(ctx, round, read.operation, told)
	}
}
