package daemon

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/githubrate"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const callerPodUpdate = "pod_update"

func (s *supervision) walkPodUpdates(ctx context.Context, claims []supervise.Claim, periodic bool) []podOperation {
	issues, byIssue := s.supervisor.podUpdateGroups(claims)
	turn := s.podUpdateWalkTurn()
	select {
	case <-ctx.Done():
		return nil
	case turn <- struct{}{}:
	}
	defer func() { <-turn }()
	if s.plan.release.held() {
		return nil
	}
	now := s.plan.clock.Now()
	grouped := make([]supervise.Claim, 0, len(claims))
	for _, issue := range issues {
		grouped = append(grouped, byIssue[issue]...)
	}
	holds, err := s.podPauseHolds(ctx, "", grouped, now)
	if err != nil {
		if ctx.Err() == nil {
			s.log.Error("supervise: read the pods a project's pause holds; no update round is decided this sweep",
				"error", err)
		}
		return nil
	}
	standing, err := s.standingReplacements(ctx, claims)
	if err != nil {
		if ctx.Err() == nil {
			s.log.Error("supervise: read the records of the replacements of issue pods; no update round is decided this sweep",
				"error", err)
		}
		return nil
	}
	if !periodic {
		standing.finishing = nil
	}
	waiting, err := s.startsWaitingForPod(ctx)
	if err != nil {
		if ctx.Err() == nil {
			s.log.Error("supervise: read the starts that wait for their issue's pod; no update round is decided this sweep",
				"error", err)
		}
		return nil
	}
	s.noteBootRounds(claims)
	sweep := s.beginPodUpdateSweep(now, byIssue)
	defer s.finishPodOpeningHolds(ctx, byIssue)
	s.forgetLaunchRounds(byIssue)
	s.reviewRolePods.keepOnly(byIssue)
	s.forgetBootRounds(byIssue)
	visit := issues[:len(issues):len(issues)]
	for issue := range waiting {
		if _, grouped := byIssue[issue]; !grouped && holds[issue].holds.held() {
			visit = append(visit, issue)
		}
	}
	if len(visit) > len(issues) {
		slices.Sort(visit)
	}
	var replacements []podReplacement
	for _, issue := range visit {
		if ctx.Err() != nil {
			return nil
		}
		if standing.held[issue] {
			s.log.Info("supervise: the record of a replacement of this issue's pod stands unfinished, or a replacement of the pod is in flight; no update round of the issue is decided this sweep",
				"issue", issue)
			s.askLivePodRound(ctx, issue)
			continue
		}
		if replace := s.reconcileIssuePodUpdate(ctx, issue, byIssue[issue], waiting[issue], &sweep, s.roundClockAt(now, holds[issue])); replace != nil {
			replacements = append(replacements, *replace)
		}
	}
	if len(sweep.waiting) > 0 {
		s.log.Info("supervise: these drifted issues wait for an update round under this project's limits",
			"waiting", sweep.held())
	}
	s.recordPodUpdateSweep(issues, byIssue, sweep)
	return s.beginPodOperations(podOperationsOf(standing, replacements), standing.marked)
}

func (s *supervision) podUpdateWalkTurn() chan struct{} {
	s.podUpdateWalkOnce.Do(func() { s.podUpdateWalk = make(chan struct{}, 1) })
	return s.podUpdateWalk
}

func (s *supervisor) podUpdateGroups(claims []supervise.Claim) ([]string, map[string][]supervise.Claim) {
	byIssue := map[string][]supervise.Claim{}
	var issues []string
	for _, c := range claims {
		if c.Issue == "" || c.State == supervise.StateRetired {
			continue
		}
		if m, ok := s.Machine(c.Token); ok {
			if c.Locator == nil {
				c.AwaitsPod, c.AwaitsPodSince = m.AwaitsPod()
			}
			c.RegisteredPods = m.RegisteredPods()
		}
		if _, grouped := byIssue[c.Issue]; !grouped {
			issues = append(issues, c.Issue)
		}
		byIssue[c.Issue] = append(byIssue[c.Issue], c)
	}
	for _, group := range byIssue {
		slices.SortFunc(group, func(a, b supervise.Claim) int { return strings.Compare(string(a.Token), string(b.Token)) })
	}
	slices.Sort(issues)
	return issues, byIssue
}

type podHolds []store.PausePodHold

func (h podHolds) held() bool {
	for _, hold := range h {
		if hold.EndedAt.IsZero() && hold.UnusedSince.IsZero() {
			return true
		}
	}
	return false
}

func (h podHolds) unused() bool {
	return slices.ContainsFunc(h, func(hold store.PausePodHold) bool { return !hold.UnusedSince.IsZero() })
}

func (h podHolds) awaited(group []supervise.Claim) podHolds {
	pod, split := groupPod(group)
	if pod == "" || split {
		return h
	}
	round := supervise.PodRound(pod)
	waits := func(token claim.Token) bool {
		return slices.ContainsFunc(group, func(c supervise.Claim) bool { return c.Token == token && awaitsRoundPod(c, round) })
	}
	read := slices.Clone(h)
	for i, hold := range read {
		if hold.EndedAt.IsZero() && hold.UnusedSince.IsZero() && !hold.ClaimsOnlySince.IsZero() &&
			len(hold.ClaimsOnly) > 0 && !slices.ContainsFunc(hold.ClaimsOnly, func(token claim.Token) bool { return !waits(token) }) {
			read[i].UnusedSince = hold.ClaimsOnlySince
		}
	}
	return read
}

func (h podHolds) lacked(issue string, rt any) podHolds {
	if _, ok := rt.(runtime.IssuePodRoles); !ok {
		return h
	}
	var read podHolds
	for i, hold := range h {
		if hold.EndedAt.IsZero() && hold.UnusedSince.IsZero() && !hold.RolesOnlySince.IsZero() &&
			podLacksAllRoles(rt, issue, hold.RolesOnly) {
			if read == nil {
				read = slices.Clone(h)
			}
			read[i].UnusedSince = hold.RolesOnlySince
		}
	}
	if read == nil {
		return h
	}
	return read
}

func (h podHolds) keptForWaitingLaunch(view pods.IdleView, now time.Time) bool {
	return slices.ContainsFunc(h, func(hold store.PausePodHold) bool {
		decline := hold.Decline
		if view.PauseStopCovers() {
			decline.Confirmation = pods.ReleaseConfirmation{}
		}
		checked := decline.CheckedAt
		if checked.Before(decline.At) {
			checked = decline.At
		}
		told := decline.ControllerTold || decline.Reason == pods.DeclineWorkspaceNoReader
		return hold.EndedAt.IsZero() && !hold.ClaimsOnlySince.IsZero() && hold.UnusedSince.Equal(hold.ClaimsOnlySince) &&
			told && !decline.At.IsZero() && (decline.PodUID == "" || decline.PodUID == view.PodUID) &&
			!checked.Before(hold.ClaimsOnlySince) && !decline.RetryDue(now) && !decline.Confirmed(view)
	})
}

func (h podHolds) since(opened, now time.Time) time.Duration {
	var held time.Duration
	for _, hold := range h {
		start, end := hold.HeldAt, heldUntil(hold, now)
		if start.Before(opened) {
			start = opened
		}
		if end.After(start) {
			held += end.Sub(start)
		}
	}
	return held
}

func heldUntil(hold store.PausePodHold, now time.Time) time.Time {
	switch {
	case !hold.UnusedSince.IsZero():
		return hold.UnusedSince
	case hold.EndedAt.IsZero():
		return now
	case hold.End == store.PausePodHoldDeleted || !hold.LetOut.After(hold.EndedAt):
		return hold.EndedAt
	default:
		return hold.LetOut
	}
}

func (h podHolds) owes(c supervise.Claim, round string) bool {
	return h.owedLaunch(c.Role) && !answered(c, round) && (c.Released() || c.Locator == nil && !c.Gone())
}

func (h podHolds) owedLaunch(role claim.Role) bool {
	for _, hold := range h {
		if hold.End != store.PausePodHoldDeleted && slices.Contains(hold.Owed, role) {
			return true
		}
	}
	return false
}

type podPause struct {
	holds    podHolds
	stops    pods.PauseStopPods
	deciding decidingClaim
}

func (s *supervision) podPauseHolds(ctx context.Context, forIssue string, claims []supervise.Claim, now time.Time) (map[string]podPause, error) {
	views := s.claimStopViews("", "")
	if s.afterMachinesRead != nil {
		s.afterMachinesRead()
	}
	since := now
	groups := map[string][]supervise.Claim{}
	for _, c := range claims {
		if c.UpdateOpenedAt != nil && c.UpdateOpenedAt.Before(since) {
			since = *c.UpdateOpenedAt
		}
		groups[c.Issue] = append(groups[c.Issue], c)
	}
	owed := s.owedStopHolds(views.owed, now)
	var issues []string
	if forIssue != "" {
		issues = []string{forIssue}
	}
	read, err := s.supervisor.store.PausePodHoldsSince(ctx, s.cfg.Project, since, now, issues)
	if s.afterPauseHoldsRead != nil {
		s.afterPauseHoldsRead()
	}
	if err != nil {
		return nil, err
	}
	holds := map[string]podHolds{}
	for _, hold := range read {
		holds[hold.Issue] = append(holds[hold.Issue], hold)
	}
	for issue, of := range holds {
		holds[issue] = of.awaited(groups[issue]).lacked(issue, s.supervisor.deps.Runtime)
	}
	for issue, of := range owed {
		holds[issue] = append(holds[issue], of...)
	}
	asked := slices.Collect(maps.Keys(groups))
	if _, named := groups[forIssue]; forIssue != "" && !named {
		asked = append(asked, forIssue)
	}
	stops, err := s.pauseStopPods(ctx, asked, views.covers)
	if err != nil {
		return nil, err
	}
	byIssue := make(map[string]podPause, len(holds)+len(stops)+len(views.deciding))
	for issue, of := range holds {
		byIssue[issue] = podPause{holds: of}
	}
	for issue, of := range stops {
		pause := byIssue[issue]
		pause.stops = of
		byIssue[issue] = pause
	}
	for issue, deciding := range views.deciding {
		pause := byIssue[issue]
		pause.deciding = deciding
		byIssue[issue] = pause
	}
	return byIssue, nil
}

const pauseStopsBoundLine = "supervise: stops of a project's pause that stopped a role of this issue name no pod; they now name the pod the issue runs, which they cover until that pod goes"

func (s *supervision) pauseStopPods(ctx context.Context, issues []string, owed map[string]pods.PauseStopPods) (map[string]pods.PauseStopPods, error) {
	issues = slices.DeleteFunc(issues, func(issue string) bool { return issue == "" })
	if len(issues) == 0 {
		return nil, nil
	}
	stops, err := s.supervisor.store.PauseStopPodsOf(ctx, s.cfg.Project, issues)
	if err != nil {
		return nil, err
	}
	if reader, ok := s.runtime.(runtime.IssuePodReader); ok {
		for issue, of := range stops {
			if !of.Unbound {
				continue
			}
			pod, read := reader.IssuePod(issue)
			if !read {
				continue
			}
			if err := s.supervisor.store.BindPauseStopPods(ctx, s.cfg.Project, issue, pod); err != nil {
				if ctx.Err() == nil {
					s.log.Error("supervise: bind the stops of a project's pause that name no pod to the issue's live pod; they cover whatever pod the issue has until a later read binds them",
						"issue", issue, "pod", pod, "error", err)
				}
				continue
			}
			s.log.Info(pauseStopsBoundLine, "issue", issue, "pod", pod)
			of.Unbound = false
			if pod != "" {
				of = of.With(pod)
			}
			stops[issue] = of
		}
	}
	for _, issue := range issues {
		of, owes := owed[issue]
		if !owes {
			continue
		}
		if stops == nil {
			stops = map[string]pods.PauseStopPods{}
		}
		stops[issue] = stops[issue].Merge(of)
	}
	return stops, nil
}

const owedStopHoldsLine = "supervise: a project's pause stopped a role of this issue and the store has not taken the stop's record, which the claim's machine owes it; the stop holds the issue's pod as the pause's hold does, so no update round reads or replaces the pod while a pause of the project is in force"

func (s *supervision) owedStopHolds(owedBy map[claim.Token]owedClaimStops, now time.Time) map[string]podHolds {
	s.forgetRepairedOwedStops()
	if !s.pauseInForce() {
		return nil
	}
	var holds map[string]podHolds
	for token, c := range owedBy {
		owed := c.stops
		newly := s.noteOwedStops(token, owed)
		if holds == nil {
			holds = map[string]podHolds{}
		}
		for _, stop := range owed {
			at := stop.At
			if at.IsZero() {
				at = now
			}
			holds[c.issue] = append(holds[c.issue], store.PausePodHold{Pause: stop.Pause, Project: s.cfg.Project, Issue: c.issue, HeldAt: at})
		}
		for _, stop := range newly {
			s.log.Info(owedStopHoldsLine, "issue", c.issue, "claim", token, "role", c.role, "pause", stop.Pause,
				"pod", stop.PodUID, "stoppedAt", stop.At)
		}
	}
	return holds
}

func (s *supervision) forgetRepairedOwedStops() {
	s.owedStopsLoggedMu.Lock()
	defer s.owedStopsLoggedMu.Unlock()
	for token, logged := range s.owedStopsLogged {
		var owed []supervise.PauseStop
		if m, ok := s.supervisor.supervisedMachine(token); ok {
			owed = m.OwedPauseStops()
		}
		if kept := stillOwed(logged, owed); len(kept) > 0 {
			s.owedStopsLogged[token] = kept
		} else {
			delete(s.owedStopsLogged, token)
		}
	}
}

func (s *supervision) noteOwedStops(token claim.Token, owed []supervise.PauseStop) []supervise.PauseStop {
	s.owedStopsLoggedMu.Lock()
	defer s.owedStopsLoggedMu.Unlock()
	logged := s.owedStopsLogged[token]
	var newly []supervise.PauseStop
	var current []supervise.PauseStop
	for _, stop := range owed {
		if slices.Contains(logged, stop.Pause) {
			continue
		}
		if current == nil {
			m, ok := s.supervisor.supervisedMachine(token)
			if !ok {
				return nil
			}
			current = m.OwedPauseStops()
			if len(current) == 0 {
				return nil
			}
		}
		if !slices.ContainsFunc(current, func(owed supervise.PauseStop) bool { return owed.Pause == stop.Pause }) {
			continue
		}
		logged = append(logged, stop.Pause)
		newly = append(newly, stop)
	}
	if len(newly) == 0 {
		return nil
	}
	if s.owedStopsLogged == nil {
		s.owedStopsLogged = map[claim.Token][]int64{}
	}
	s.owedStopsLogged[token] = logged
	return newly
}

func stillOwed(logged []int64, owed []supervise.PauseStop) []int64 {
	return slices.DeleteFunc(logged, func(pause int64) bool {
		return !slices.ContainsFunc(owed, func(stop supervise.PauseStop) bool { return stop.Pause == pause })
	})
}

func (s *supervision) reconcileIssuePodUpdate(ctx context.Context, issue string, group []supervise.Claim, waiting []record.WaitingStart, sweep *podUpdateSweep, clock roundClock) *podReplacement {
	if sweep.ended[issue] != "" {
		group = sweep.asEnded(issue, group)
		if openPodRound(group) == "" {
			return nil
		}
	}
	ownership, pod := walkOwnsPod(group, clock.held())
	switch ownership {
	case walkOwnsNoPod:
		return nil
	case walkOwnsSplitPods:
		s.log.Info("supervise: the claims of this issue run in two pods; their update round waits for the replacement in flight",
			"issue", issue)
		if open := openPodRound(group); open != "" {
			s.askOpenRound(ctx, issue, s.noticeGroup(group), open, clock)
		}
		return nil
	case walkOwnsPodlessRound:
		return s.podlessRound(ctx, issue, group, openPodRound(group), waiting, clock)
	case walkOwnsHeldPod:
		s.tellPodlessPauseHeldWait(ctx, issue, group, waiting, clock.holds)
		return nil
	case walkOwnsRecordedPod:
	default:
		s.log.Error("supervise: walkOwnsPod answered a way of owning a pod the walk has no case for; the walk decides nothing for this issue",
			"issue", issue, "ownership", int(ownership))
		return nil
	}
	open := openPodRound(group)
	round := supervise.PodRound(pod)
	if open != "" && open != round {
		s.endRoundWhosePodWent(ctx, issue, group, open, pod, podWentOverLine)
		return nil
	}
	drift := s.groupDrift(ctx, issue, group, pod, waiting)
	if drift.reading == podGone {
		delete(s.podOpeningHolds, issue)
		s.endRoundOverAGonePod(ctx, issue, group, open, pod)
		return nil
	}
	if drift.reading == podRead && (drift.recordUnread || drift.plans.err() != nil) && !drift.reasons.OpensRound() && open != "" && s.bootRoundUnread(group, open) {
		drift.reading = podUnread
	}
	if drift.reading != podRead {
		if open != "" {
			told := s.noticeGroup(group)
			if drift.reading == podUnread && ctx.Err() == nil && lateRoundUntold(group, open, clock) {
				s.tellUnreadPod(ctx, issue, told, open, pod, s.roundTerms(group, open), heldClaims(told, open, clock), clock)
			}
			s.askOpenRound(ctx, issue, told, open, clock)
		}
		return nil
	}
	if open != "" && s.bootRoundUnread(group, open) {
		if !drift.reasons.OpensRound() {
			s.endRoundOverDrainingDrift(issue, group, open, pod, drift.reasons)
			s.takeBootRound(open)
			return nil
		}
		s.restateRoundReasons(issue, group, open, drift.reasons)
		s.takeBootRound(open)
	}
	if !drift.recordUnread && !drift.reasons.Breaks() {
		delete(s.podOpeningHolds, issue)
	}
	if open == "" && !drift.reasons.OpensRound() {
		return nil
	}
	holds := s.reviewRolePods.held(issue, pod)
	if open == "" && !drift.reasons.Breaks() {
		if drift.plans.err() != nil {
			return nil
		}
		declined, stands, err := s.podKeepStands(ctx, issue, pod, group, waitBegan(s.runtime, issue, pod, group, waiting, drift.plans, holds), clock)
		if err != nil {
			if ctx.Err() == nil {
				s.log.Error("supervise: read whether a decline of this issue's pod stands; no round opens over it this sweep for the starts and claims that wait on it",
					"issue", issue, "pod", pod, "error", err)
			}
			return nil
		}
		if stands {
			s.tellWaitHeld(ctx, issue, pod, group, waiting, drift.plans, holds, declined)
			return nil
		}
	}
	terms := drift.reasons.String()
	told, live := s.liveGroup(group)
	if open != "" {
		terms, repository := s.roundTerms(group, open), roundRepository(group, open)
		if replace, decided := s.completePodUpdate(ctx, issue, group, live, open, pod, terms, clock); decided {
			s.askOpenRound(ctx, issue, told, open, clock)
			return replace
		}
		s.openPodUpdate(ctx, issue, told, pod, terms, repository, clock)
		return nil
	}
	if len(clock.holds) > 0 {
		view := declineView(issue, pod, group)
		view.PauseStops = clock.stops
		if clock.holds.keptForWaitingLaunch(view, clock.now) {
			s.log.Info(keptForWaitingLaunchLine, "issue", issue, "pod", pod, "kinds", drift.reasons.Kinds(), "reasons", terms)
			return nil
		}
	}
	if drift.reasons.Breaks() && !clock.held() && clock.stopCovers(pod) {
		view := declineView(issue, pod, group)
		view.PauseStops = clock.stops
		declined, stands, err := s.podDeclineStands(ctx, view, clock.now)
		if err != nil {
			if ctx.Err() == nil {
				s.log.Error("supervise: read whether a decline of this issue's pod stands; no round opens this sweep over this pod, in which a project's pause stopped a role",
					"issue", issue, "pod", pod, "error", err)
			}
			return nil
		}
		if stands && (declined.ControllerTold || declined.Reason == pods.DeclineWorkspaceNoReader ||
			!slices.ContainsFunc(group, func(c supervise.Claim) bool { return awaitsRoundPod(c, round) })) {
			s.logStoppedPodKept(issue, pod, declined, drift.reasons, terms)
			return nil
		}
	}
	switch step := s.openPodUpdateUnderLimits(ctx, sweep, issue, told, pod, terms, drift.repository, clock); {
	case step.pauseHeld:
		s.log.Info("supervise: a project's pause holds this drifted issue's pod; no update round opens over it until the hold ends",
			"issue", issue, "pod", pod, "kinds", drift.reasons.Kinds(), "reasons", terms)
		s.tellPauseHeldWait(ctx, issue, pod, group, waiting, drift.plans, holds, clock.holds)
	case step.repositoryUnread != nil:
		s.log.Info("supervise: no update round opens while the replacement's repository is unread",
			"issue", issue, "pod", pod, "error", step.repositoryUnread)
		waiters := s.waitingRoles(issue, pod, group, waiting, drift.plans, holds)
		if len(waiters) == 0 {
			if drift.reasons.Breaks() {
				s.tellPodOpeningHeld(ctx, issue, pod, drift.reasons, openingNeedsRepo, step.repositoryUnread, clock)
			}
			return nil
		}
		holder := podWaitHeld{pod: pod, holder: "the replacement repository read", at: clock.now,
			since: waitBegan(s.runtime, issue, pod, group, waiting, drift.plans, holds)}
		s.tellWaitOnce(ctx, issue, pod, holder, waiters,
			func(waiters []podWaiter) string {
				return podWaitLead(issue, pod, waiters) +
					" The daemon cannot read the repository the replacement will use: " + readError(step.repositoryUnread) + "."
			}, "supervise: an unread repository holds back the round a role waits for; the controller is told")
	case step.cacheWait != nil:
		s.log.Info("supervise: the pod update round waits for the replacement repository cache before opening",
			"issue", issue, "pod", pod, "reason", step.cacheWait)
		if drift.reasons.Breaks() {
			s.tellPodOpeningHeld(ctx, issue, pod, drift.reasons, openingNeedsCache, step.cacheWait, clock)
		}
		holder := podWaitHeld{pod: pod, holder: "the replacement repository cache", at: clock.now,
			since: waitBegan(s.runtime, issue, pod, group, waiting, drift.plans, holds)}
		s.tellWaitOnce(ctx, issue, pod, holder, s.waitingRoles(issue, pod, group, waiting, drift.plans, holds),
			func(waiters []podWaiter) string {
				return podWaitLead(issue, pod, waiters) +
					" The daemon waits for the replacement repository cache before it opens the update round. " +
					"The cache check returned: " + readError(step.cacheWait) + "."
			}, "supervise: a repository cache holds back the round a role waits for; the controller is told")
	case step.held != "":
		s.tellLimitHeldWait(ctx, issue, pod, group, waiting, drift.plans, holds, step.held, step.heldSet, clock.now)
	case step.opened:
		s.log.Info(roundOpensLine, "issue", issue, "round", round, "pod", pod, "kinds", drift.reasons.Kinds(), "reasons", terms)
	}
	return nil
}

const roundOpensLine = "supervise: an update round opens over this issue's pod for drift that breaks it or that a start waits on"

const keptForWaitingLaunchLine = "supervise: a read of this held pod's disk since its project's pause found work that origin lacks, or failed, and only a launch that waits for the pod's round keeps it; the sweep opens no round over the pod, and the controller was told when the round kept it"

const stoppedPodKeptOpensNoRoundLine = "supervise: a project's pause stopped a role in this issue's pod, and the issue's decline of the pod stands, after a read found work that origin lacks or could not be made; the sweep opens no update round over the pod until a live claim of the issue starts a turn, a claim's process is started again, the claims record another pod, or, for a read that could not be made, the retry time passes"

func (s *supervision) logStoppedPodKept(issue, pod string, declined pods.IdleDecline, reasons runtime.DriftReasons, terms string) {
	checked := declined.Checked()
	attrs := []any{"issue", issue, "pod", pod, "decline", declined.Reason, "declinePod", declined.PodUID, "lastRead", checked}
	if declined.Reason == pods.DeclineWorkspaceUnread {
		attrs = append(attrs, "retryAt", checked.Add(pods.DeclineUnreadRetry))
	}
	s.log.Info(stoppedPodKeptOpensNoRoundLine, append(attrs, "kinds", reasons.Kinds(), "reasons", terms)...)
}

const roundEndsOverDrainingDriftLine = "supervise: the update round open at the daemon's boot is over drift its pod's roles keep working under; it ends with no replacement and the pod keeps working"

func (s *supervision) noteBootRounds(claims []supervise.Claim) {
	s.podUpdateBootMu.Lock()
	defer s.podUpdateBootMu.Unlock()
	if s.podUpdateBootSwept {
		return
	}
	s.podUpdateBootSwept = true
	s.podUpdateBootRounds = map[string]bool{}
	for _, c := range claims {
		if supervise.IsPodRound(c.UpdateRound) && !keepsItsTermsAtBoot(c.UpdateReasons) {
			s.podUpdateBootRounds[c.UpdateRound] = true
		}
	}
}

func (s *supervision) bootRoundUnread(group []supervise.Claim, round string) bool {
	if keepsItsTermsAtBoot(roundReasons(group, round)) {
		return false
	}
	s.podUpdateBootMu.Lock()
	defer s.podUpdateBootMu.Unlock()
	return !s.podUpdateBootSwept || s.podUpdateBootRounds[round]
}

func keepsItsTermsAtBoot(reasons string) bool {
	return controllerAskedRound(reasons) || runtime.Breaks(reasons)
}

func controllerAskedRound(reasons string) bool {
	return reasons == requestedPodUpdateReasons
}

func (s *supervision) takeBootRound(round string) bool {
	s.podUpdateBootMu.Lock()
	defer s.podUpdateBootMu.Unlock()
	if !s.podUpdateBootRounds[round] {
		return false
	}
	delete(s.podUpdateBootRounds, round)
	return true
}

func (s *supervision) forgetBootRounds(byIssue map[string][]supervise.Claim) {
	s.podUpdateBootMu.Lock()
	defer s.podUpdateBootMu.Unlock()
	recorded := func(round string) bool {
		for _, group := range byIssue {
			if slices.ContainsFunc(group, func(c supervise.Claim) bool { return c.UpdateRound == round }) {
				return true
			}
		}
		return false
	}
	for round := range s.podUpdateBootRounds {
		if !recorded(round) {
			delete(s.podUpdateBootRounds, round)
		}
	}
	for round := range s.podUpdateRestated {
		if !recorded(round) {
			delete(s.podUpdateRestated, round)
		}
	}
}

func (s *supervision) endRoundOverDrainingDrift(issue string, group []supervise.Claim, round, pod string, reasons runtime.DriftReasons) {
	s.log.Info(roundEndsOverDrainingDriftLine, "issue", issue, "round", round, "pod", pod,
		"kinds", reasons.Kinds(), "reasons", reasons.String(), "terms", roundReasons(group, round))
	s.endPodUpdates(issue, round)
}

const restateRoundLine = "supervise: the update round open at the daemon's boot goes on over drift that breaks its pod; its reasons are written again with the marker of a drift that breaks"

func (s *supervision) restateRoundReasons(issue string, group []supervise.Claim, round string, reasons runtime.DriftReasons) string {
	terms := reasons.String()
	s.log.Info(restateRoundLine, "issue", issue, "round", round, "kinds", reasons.Kinds(),
		"was", roundReasons(group, round), "reasons", terms)
	s.podUpdateBootMu.Lock()
	if s.podUpdateRestated == nil {
		s.podUpdateRestated = map[string]string{}
	}
	s.podUpdateRestated[round] = terms
	s.podUpdateBootMu.Unlock()
	for _, c := range group {
		if !memberOf(c, round) {
			continue
		}
		s.supervisor.post(c.Token, supervise.PodUpdateOpen{Claim: c.Token, Round: round, Reasons: terms, Restate: true})
	}
	return terms
}

func (s *supervision) roundTerms(group []supervise.Claim, round string) string {
	s.podUpdateBootMu.Lock()
	terms := s.podUpdateRestated[round]
	s.podUpdateBootMu.Unlock()
	return cmp.Or(terms, roundReasons(group, round))
}

func (s *supervision) completePodUpdate(ctx context.Context, issue string, snapshot, live []supervise.Claim, round, pod, reasons string, clock roundClock) (*podReplacement, bool) {
	reading := readReplacement(live, round, clock)
	switch reading.wait {
	case waitsForResume:
		s.waitForResume(ctx, issue, live, round, pod, reasons, reading.held, clock)
		return nil, false
	case waitsForPause:
		s.log.Info("supervise: a project's pause holds the pod of this update round; the replacement waits for the hold to end",
			"issue", issue, "round", round, "pod", pod)
		return nil, false
	case waitsForAnswer:
		if len(unansweredClaims(snapshot, round, clock)) == 0 {
			s.log.Info("supervise: every worker of this update round had answered in the sweep's snapshot, and the fresh read finds one that has not answered or whose machine was deciding something; the replacement waits for the next sweep or for the round's bound",
				"issue", issue, "round", round, "waiting", namesOf(reading.unanswered))
		}
		return nil, false
	case waitsForProcessInItsPod:
		return s.roundWithNoProcessInItsPod(ctx, issue, snapshot, live, round, pod, reasons, reading.held, clock)
	case waitsForTurn:
		s.log.Info("supervise: every worker of this update round has answered; the replacement waits for the turns still running, or for the round's bound",
			"issue", issue, "round", round, "working", reading.working)
		return nil, true
	case waitsForBackground:
		s.log.Info("supervise: every worker of this update round has answered and no turn runs; the replacement waits for the background work its roles report, or for the round's bound",
			append([]any{"issue", issue, "round", round}, reading.background.attributes()...)...)
		return nil, true
	case waitsForPodInFlight:
		s.log.Info("supervise: the claims of this issue run in two pods now; this round's replacement waits for the one in flight",
			"issue", issue, "round", round, "pod", pod)
		s.tellLateRound(ctx, issue, live, round, pod, reasons, twoPodsReason, clock)
		return nil, true
	case replacementReady:
		return &podReplacement{issue: issue, round: round, pod: pod, reasons: reasons, origin: roundRepository(snapshot, round)}, true
	default:
		s.log.Error("supervise: this update round's replacement was held back by a reading this sweep cannot name; nothing is replaced and the round stays open for the next sweep",
			"issue", issue, "round", round, "pod", pod, "reading", int(reading.wait))
		return nil, true
	}
}

type replacementWait int

const (
	waitsForAnswer replacementWait = iota
	waitsForResume
	waitsForProcessInItsPod
	waitsForTurn
	waitsForBackground
	waitsForPodInFlight
	waitsForPause
	replacementReady
)

type replacementReading struct {
	wait       replacementWait
	through    supervise.Claim
	unanswered []supervise.Claim
	held       []supervise.Claim
	working    []string
	background backgroundHold
}

type roundEnd struct {
	past        bool
	answered    []supervise.Claim
	unanswered  []supervise.Claim
	working     []string
	background  backgroundHold
	lineWritten bool
}

func (e roundEnd) holding() (unanswered []supervise.Claim, working []string, background backgroundHold) {
	if e.past {
		return nil, nil, backgroundHold{}
	}
	return e.unanswered, e.working, e.background
}

func (e roundEnd) bounded() bool {
	return e.past && (len(e.unanswered) > 0 || len(e.working) > 0 || e.background.holds())
}

func readRoundEnd(group []supervise.Claim, round string, clock roundClock) roundEnd {
	return roundEnd{
		past:       clock.pastBound(group, round),
		answered:   answeredClaims(group, round, clock),
		unanswered: unansweredClaims(group, round, clock),
		working:    workingClaims(group),
		background: backgroundClaims(group, round),
	}
}

type roundClock struct {
	now      time.Time
	grace    time.Duration
	holds    podHolds
	stops    pods.PauseStopPods
	deciding decidingClaim
}

func (s *supervision) roundClockAt(now time.Time, pause podPause) roundClock {
	return roundClock{now: now, grace: s.cfg.PodUpdateGrace, holds: pause.holds, stops: pause.stops, deciding: pause.deciding}
}

func (c roundClock) held() bool {
	return c.holds.held()
}

func (c roundClock) stopCovers(pod string) bool {
	return c.stops.Covers(pod)
}

func (c roundClock) needsAllHeads(pod string) bool {
	return c.holds.unused() || c.stopCovers(pod)
}

func (c roundClock) roundBound(group []supervise.Claim, round string) *time.Time {
	opened := roundOpenedAt(group, round)
	if opened == nil {
		return nil
	}
	bound := opened.Add(c.grace + c.holds.since(*opened, c.now))
	return &bound
}

func (c roundClock) pastBound(group []supervise.Claim, round string) bool {
	return c.pastBoundBy(group, round, 0)
}

func (c roundClock) pastBoundBy(group []supervise.Claim, round string, d time.Duration) bool {
	bound := c.roundBound(group, round)
	return bound != nil && !c.now.Before(bound.Add(d))
}

func (c roundClock) passesOver(of supervise.Claim, round string) bool {
	return of.PassedOverByRound() && !c.holds.owes(of, round)
}

func readReplacement(live []supervise.Claim, round string, clock roundClock) replacementReading {
	through, reached := podProcess(live, round)
	if held := heldClaims(live, round, clock); len(held) > 0 {
		if !reached {
			return replacementReading{wait: waitsForProcessInItsPod, held: held}
		}
		return replacementReading{wait: waitsForResume, held: held}
	}
	if clock.held() {
		if !reached {
			return replacementReading{wait: waitsForProcessInItsPod}
		}
		return replacementReading{wait: waitsForPause}
	}
	unanswered, working, background := readRoundEnd(live, round, clock).holding()
	if len(unanswered) > 0 {
		return replacementReading{wait: waitsForAnswer, unanswered: unanswered}
	}
	if !reached {
		return replacementReading{wait: waitsForProcessInItsPod}
	}
	if len(working) > 0 {
		return replacementReading{wait: waitsForTurn, working: working}
	}
	if background.holds() {
		return replacementReading{wait: waitsForBackground, background: background}
	}
	if _, split := groupPod(live); split {
		return replacementReading{wait: waitsForPodInFlight}
	}
	return replacementReading{wait: replacementReady, through: through}
}

type roundReplacer int

const (
	viaProcess roundReplacer = iota
	viaIssue
	viaLaunch
)

func (r roundReplacer) String() string {
	switch r {
	case viaIssue:
		return "byIssue"
	case viaLaunch:
		return "atLaunch"
	}
	return ""
}

type podReplacement struct {
	issue   string
	round   string
	pod     string
	reasons string
	by      roundReplacer
	origin  ghrepo.Repository
}

func (s *supervision) replacePodForRound(ctx context.Context, replace podReplacement, hold cacheHold) (rewalk bool) {
	issue, round, pod, reasons := replace.issue, replace.round, replace.pod, replace.reasons
	at := s.plan.clock.Now()
	claims, err := s.supervisor.IssueClaims(ctx, issue)
	if err != nil {
		if ctx.Err() == nil {
			s.log.Error("supervise: read this issue's claims again before its update round's replacement; nothing was replaced and the round stays open",
				"issue", issue, "round", round, "pod", pod, "error", err)
		}
		return false
	}
	told, live, deciding := s.liveGroupDeciding(claimsOf(claims, issue))
	clock, err := s.clockWithHoldsNow(ctx, issue, live)
	if err != nil {
		if ctx.Err() == nil {
			s.log.Error("supervise: read the pods a project's pause holds again before this issue's update round's replacement; nothing was replaced and the round stays open",
				"issue", issue, "round", round, "pod", pod, "error", err)
		}
		return false
	}
	reading := readReplacement(live, round, clock)
	switch reading.wait {
	case waitsForResume:
		s.log.Info("supervise: a suspension that only a resume lifts holds this update round now the sweep has reached its replacement; nothing was replaced and the round stays open",
			"issue", issue, "round", round, "pod", pod, "held", holdNames(reading.held))
		s.tellLateRound(ctx, issue, live, round, pod, reasons, reasonOver(reading.held, holdReason), clock)
		return false
	case waitsForPause:
		s.log.Info("supervise: a project's pause holds this update round's pod now the sweep has reached its replacement; nothing was replaced and the round stays open",
			"issue", issue, "round", round, "pod", pod)
		return false
	case waitsForAnswer:
		s.log.Info("supervise: a worker of this update round has not answered, or its machine was deciding something, now the sweep has reached its replacement, and the round's bound has not come; nothing was replaced and the round stays open",
			"issue", issue, "round", round, "pod", pod, "waiting", namesOf(reading.unanswered))
		return false
	case waitsForProcessInItsPod:
		s.log.Info("supervise: no claim of this issue records a process in this update round's pod now the sweep has reached its replacement; nothing was replaced and the round stays open",
			"issue", issue, "round", round, "pod", pod, "held", holdNames(reading.held))
		return false
	case waitsForTurn:
		s.log.Info("supervise: a turn of this issue runs now the sweep has reached this update round's replacement, and the round's bound has not come; nothing was replaced and the round stays open",
			"issue", issue, "round", round, "pod", pod, "working", reading.working)
		return false
	case waitsForBackground:
		s.log.Info("supervise: a role of this issue reports background work now the sweep has reached this update round's replacement, and the round's bound has not come; nothing was replaced and the round stays open",
			append([]any{"issue", issue, "round", round, "pod", pod}, reading.background.attributes()...)...)
		return false
	case waitsForPodInFlight:
		s.log.Info("supervise: the claims of this issue run in two pods now the sweep has reached this update round's replacement; nothing was replaced and the round stays open",
			"issue", issue, "round", round, "pod", pod)
		s.tellLateRound(ctx, issue, live, round, pod, reasons, twoPodsReason, clock)
		return false
	case replacementReady:
	default:
		s.log.Error("supervise: this update round's replacement was held back by a reading this sweep cannot name; nothing was replaced and the round stays open",
			"issue", issue, "round", round, "pod", pod, "reading", int(reading.wait))
		return false
	}
	if s.decidingWhilePaused(clock.deciding) {
		s.log.Info("supervise: a claim of this issue was in a decision of its machine while the project is paused, which can be the pause's stop with the pod's hold not written yet, now the sweep has reached this update round's replacement; nothing was replaced and the round stays open",
			"issue", issue, "round", round, "pod", pod, "deciding", []string{roundClaimName(clock.deciding.role, clock.deciding.token)})
		return false
	}
	earlierWork := s.roundPodHoldsEarlierWork(ctx, issue, round)
	process, lost := podKnown(reading.through), notAskedToPush(told, round, clock, earlierWork)
	if awaitsRoundPod(reading.through, round) {
		process, lost = runtime.Known{}, lostClaims(told, round, earlierWork)
	}
	return s.replaceForRound(ctx, replace, hold, at, told, live, deciding, clock, roundCall{
		process:     process,
		name:        "replacement through a process",
		notDue:      "supervise: this update round's replacement was no longer due when its pod's launch turn came; nothing was replaced and the round stays open",
		failed:      "supervise: replace the pod of a finished update round; retrying at the next sweep, which finishes the replacement from its record where its suspension landed",
		due:         s.replacementDue,
		named:       notWaitedFor(told, round, clock, earlierWork),
		lost:        lost,
		earlierWork: earlierWork,
		call: func(ctx context.Context, due func(context.Context) error) error {
			return s.runtime.ReplacePod(ctx, podKnown(reading.through), due)
		},
	})
}

type roundCall struct {
	process              runtime.Known
	name, notDue, failed string
	due                  func(issue, round string, read workspaceRead, ended *roundEnd) func(context.Context) error
	named, lost          []supervise.Claim
	earlierWork          bool
	call                 func(ctx context.Context, due func(context.Context) error) error
}

func (s *supervision) replaceForRound(ctx context.Context, replace podReplacement, hold cacheHold, at time.Time, told, live, deciding []supervise.Claim,
	clock roundClock, rc roundCall) (rewalk bool) {
	issue, round, pod := replace.issue, replace.round, replace.pod
	if s.roundOver(issue, told, round) {
		return false
	}
	if waiting := decidingNamed(deciding, rc.named, rc.lost); len(waiting) > 0 && !clock.pastBound(told, round) {
		s.log.Info("supervise: a claim this update round's replacement would name as not having answered was in a decision of its machine, which may be its answer, and the round's bound has not come; nothing was replaced and the round stays open",
			"issue", issue, "round", round, "pod", pod, "deciding", namesOf(waiting))
		return false
	}
	allHeads := clock.needsAllHeads(pod)
	if hold.holds() {
		if runtime.Breaks(replace.reasons) && !allHeads {
			s.waitForReplacementCache(ctx, replace, live, clock, hold)
			return false
		}
		return s.probeRound(ctx, replace, hold, at, told, live, clock, rc.process, allHeads)
	}
	decided := s.plan.clock.Now().UTC()
	s.logPodReplacementDecision(ctx, replace, told, clock, decided)
	operation, outcome, err := s.replaceRoundPod(ctx, replace, at, told, live, clock, rc, allHeads)
	s.logPodOperation(replace, decided, operation, outcome, err)
	return false
}

func (s *supervision) logPodOperation(replace podReplacement, started time.Time, operation, outcome string, err error) {
	completed := s.plan.clock.Now().UTC()
	attrs := []any{"issue", replace.issue, "round", replace.round, "pod", replace.pod, "operation", operation,
		"startedAt", started, "completedAt", completed, "seconds", completed.Sub(started).Seconds(), "outcome", outcome}
	if err != nil {
		attrs = append(attrs, "error", err)
	}
	s.log.Info("supervise: pod update replacement operation completed", attrs...)
}

type cacheHold struct {
	wait, unread error
}

func (h cacheHold) holds() bool { return h.wait != nil || h.unread != nil }

const (
	podUpdateCacheTimer      supervise.TimerKind = "pod_update_cache"
	podUpdateCacheCheckTimer supervise.TimerKind = "pod_update_cache_check"
)

func (s *supervision) replacementCache(ctx context.Context, replace podReplacement) cacheHold {
	if hold := s.podUpdateCacheWait(ctx, replace.issue, replace.origin, false); hold.holds() {
		return hold
	}
	bound := s.plan.orphanSweep / 6
	checking, cancel := context.WithCancel(ctx)
	defer cancel()
	expiry := s.afterKind(podUpdateCacheCheckTimer, bound, cancel)
	defer expiry.Stop()
	hold := s.podUpdateCacheWait(checking, replace.issue, replace.origin, true)
	if hold.holds() && checking.Err() != nil && ctx.Err() == nil {
		return cacheHold{wait: fmt.Errorf("the live check of the replacement repository cache did not answer within %s", bound)}
	}
	return hold
}

func (s *supervision) logCacheHold(replace podReplacement, hold cacheHold) {
	if hold.unread != nil {
		s.log.Info("supervise: the update round keeps its pod while the replacement's repository is unread",
			"issue", replace.issue, "round", replace.round, "pod", replace.pod, "error", hold.unread)
		return
	}
	s.log.Info("supervise: the pod update round waits for the replacement repository cache",
		"issue", replace.issue, "round", replace.round, "pod", replace.pod, "reason", hold.wait)
}

func (s *supervision) waitForReplacementCache(ctx context.Context, replace podReplacement, live []supervise.Claim, clock roundClock, hold cacheHold) {
	s.logCacheHold(replace, hold)
	if hold.wait != nil {
		s.tellLateRound(ctx, replace.issue, live, replace.round, replace.pod, replace.reasons, cacheHeldReason(hold.wait), clock)
	}
}

func (s *supervision) afterKind(kind supervise.TimerKind, after time.Duration, f func()) supervise.Cancel {
	if clock, ok := s.plan.clock.(supervise.KindClock); ok {
		return clock.AfterFuncKind(kind, after, f)
	}
	return s.plan.clock.AfterFunc(after, f)
}

func (s *supervision) keepRoundPod(ctx context.Context, replace podReplacement, read *workspaceRead, told []supervise.Claim, clock roundClock) (keeps bool, err error) {
	stopped := clock.stopCovers(replace.pod)
	if !roundKeeps(replace.reasons, *read) || (!stopped && s.roundConfirmed(ctx, replace.issue, replace.pod, read)) {
		return false, nil
	}
	return true, s.keepPodForRound(ctx, replace.issue, replace.round, replace.pod, replace.reasons, *read, told, stopped)
}

func podKeptOutcome(err error) string {
	if err != nil {
		return "unrecorded"
	}
	return "kept"
}

func (s *supervision) probeClock(ctx context.Context, replace podReplacement, live []supervise.Claim, read roundClock) roundClock {
	clock, err := s.clockWithHoldsNow(ctx, replace.issue, live)
	if err == nil {
		return clock
	}
	if ctx.Err() == nil {
		s.log.Error("supervise: read the pods a project's pause holds again during this update round's probe; its late notice uses the pause clock its operation read",
			"issue", replace.issue, "round", replace.round, "pod", replace.pod, "error", err)
	}
	return read
}

func (s *supervision) probeRound(ctx context.Context, replace podReplacement, hold cacheHold, at time.Time, told, live []supervise.Claim,
	clock roundClock, process runtime.Known, allHeads bool) (rewalk bool) {
	issue, round, pod, reasons := replace.issue, replace.round, replace.pod, replace.reasons
	started := s.plan.clock.Now().UTC()
	notified := roundTold(live, round)
	tellLate := func(now func() roundClock) {
		if notified || hold.wait == nil {
			return
		}
		if at := now(); at.pastBound(live, round) {
			notified = s.tellLateRound(ctx, issue, live, round, pod, reasons, cacheHeldReason(hold.wait), at)
		}
	}
	fresh := func() roundClock { return s.probeClock(ctx, replace, live, clock) }
	tellLate(func() roundClock { return clock })
	reading, cancel := context.WithCancel(pg.Worker(ctx, pg.ClassSupervise))
	defer cancel()
	done := make(chan workspaceRead, 1)
	s.goSupervised(func() { done <- s.readPodWorkspace(reading, issue, round, process, replace.by, at, allHeads) })
	for {
		tick := make(chan struct{})
		watch := s.afterKind(podUpdateCacheTimer, s.plan.orphanSweep/4, func() { close(tick) })
		select {
		case <-ctx.Done():
			watch.Stop()
			s.logPodOperation(replace, started, "", "error", ctx.Err())
			return false
		case read := <-done:
			watch.Stop()
			if ctx.Err() != nil {
				s.logPodOperation(replace, started, "", "error", ctx.Err())
				return false
			}
			read.origin = replace.origin
			if keeps, err := s.keepRoundPod(ctx, replace, &read, told, clock); keeps {
				s.logPodOperation(replace, started, "", podKeptOutcome(err), err)
				return false
			}
			tellLate(fresh)
			hold = s.replacementCache(ctx, replace)
			switch {
			case ctx.Err() != nil:
				s.logPodOperation(replace, started, "", "error", ctx.Err())
				return false
			case !hold.holds():
				s.logPodOperation(replace, started, "", "cancelled", nil)
				return true
			}
			s.logCacheHold(replace, hold)
			s.logPodOperation(replace, started, "", "cache-wait", nil)
			return false
		case <-tick:
			if hold = s.replacementCache(ctx, replace); !hold.holds() {
				s.logPodOperation(replace, started, "", "cancelled", nil)
				return true
			}
			tellLate(fresh)
		}
	}
}

func (s *supervision) replaceRoundPod(ctx context.Context, replace podReplacement, at time.Time, told, live []supervise.Claim, clock roundClock,
	rc roundCall, allHeads bool) (operation, outcome string, err error) {
	issue, round, pod, reasons := replace.issue, replace.round, replace.pod, replace.reasons
	origin := replace.origin
	read := s.readPodWorkspace(ctx, issue, round, rc.process, replace.by, at, allHeads)
	read.origin = origin
	if keeps, err := s.keepRoundPod(ctx, replace, &read, told, clock); keeps {
		return "", podKeptOutcome(err), err
	}
	if hold := s.podUpdateCacheWait(ctx, issue, origin, false); hold.holds() {
		s.waitForReplacementCache(ctx, replace, live, clock, hold)
		return "", "cache-wait", nil
	}
	recorded, err := s.recordRoundReplacement(ctx, issue, round, pod, reasons, read)
	if err != nil {
		return "", "unrecorded", err
	}
	read.operation = recorded.Operation
	limited, done := context.WithTimeout(ctx, s.plan.orphanSweep)
	defer done()
	var (
		ended    roundEnd
		asked    bool
		cacheErr error
	)
	due := rc.due(issue, round, read, &ended)
	check := func(ctx context.Context) error {
		hold := s.podUpdateCacheWait(ctx, issue, origin, true)
		cacheErr = hold.wait
		if hold.unread != nil {
			return fmt.Errorf("%w: %w", errReplacementNotDue, hold.unread)
		}
		if cacheErr != nil {
			return fmt.Errorf("%w: %w", errReplacementNotDue, cacheErr)
		}
		return due(ctx)
	}
	if err := rc.call(limited, s.recordedDue(recorded, &asked, check)); err != nil {
		if errors.Is(err, errReplacementNotDue) {
			s.log.Info(rc.notDue, "issue", issue, "round", round, "pod", pod, "reason", err)
			if cacheErr != nil {
				s.tellLateRound(ctx, issue, live, round, pod, reasons, cacheHeldReason(cacheErr), clock)
			} else if errors.Is(err, supervise.ErrMachineBusy) && clock.pastBoundBy(live, round, s.plan.orphanSweep) {
				s.tellLateRound(ctx, issue, live, round, pod, reasons, busyMemberReason(err), clock)
			}
			return recorded.Operation, "refused", err
		}
		if errors.Is(err, runtime.ErrProjectReleased) {
			s.forgetReplacement(ctx, recorded)
			s.log.Info("supervise: the project release holds this update round's pod; the round's replacement took nothing and the round stays open",
				"issue", issue, "round", round, "pod", pod, "reason", err)
			return recorded.Operation, "released", err
		}
		if ctx.Err() == nil {
			s.log.Error(rc.failed, "issue", issue, "round", round, "pod", pod, "error", err)
			s.tellLateRound(ctx, issue, live, round, pod, reasons, failedReplacementReason(err), clock)
		}
		return recorded.Operation, "error", err
	}
	if s.overtakenByLaunch(ctx, recorded, round, asked, rc.name) {
		return recorded.Operation, "refused", nil
	}
	if _, err := s.roundReplaced(ctx, issue, round, pod, reasons, ended, rc.named, rc.lost, read, told, rc.earlierWork, recorded, !asked); err != nil {
		return recorded.Operation, "error", err
	}
	return recorded.Operation, "completed", nil
}

func cacheHeldReason(err error) stallReason {
	return func() string {
		return boundPastReason + "The daemon does not replace the pod until its repository cache is ready. " +
			"The cache check returned: " + readError(err) + "."
	}
}

func decidingNamed(deciding []supervise.Claim, named ...[]supervise.Claim) []supervise.Claim {
	var of []supervise.Claim
	for _, c := range deciding {
		for _, set := range named {
			if slices.ContainsFunc(set, func(n supervise.Claim) bool { return n.Token == c.Token }) {
				of = append(of, c)
				break
			}
		}
	}
	return of
}

func (s *supervision) overtakenByLaunch(ctx context.Context, recorded store.PodReplacement, round string, asked bool, which string) bool {
	if _, launched := s.launchReplaced(recorded.Issue, round); asked || !launched {
		return false
	}
	s.forgetReplacement(ctx, recorded)
	s.log.Info("supervise: a launch replaced the pod of this update round as the round's own replacement while the round's call waited; the call took nothing, and the round ends as the launch's",
		"issue", recorded.Issue, "round", round, "pod", recorded.PodUID, "call", which)
	return true
}

func (s *supervision) roundReplaced(ctx context.Context, issue, round, pod, reasons string, ended roundEnd,
	named, lost []supervise.Claim, read workspaceRead, members []supervise.Claim, earlierWork bool, recorded store.PodReplacement,
	yield bool) (store.PodReplacementFinish, error) {
	bounded := ended.bounded()
	kept := s.roundKeptVolume(issue, members, round)
	line := []any{"issue", issue, "round", round, "pod", pod, "atTheBound", bounded}
	if read.by == viaProcess {
		line = append(line, "notWaitedFor", namesOf(named),
			"waitingOnThePodNotWaitedFor", namesOf(unwaitedOnThePod(members, round, earlierWork)))
	} else {
		line = append(line, read.by.String(), true, "unansweredMembers", namesOf(named))
	}
	if kept {
		line = append(line, "keptVolume", true)
	}
	moved := s.roundMove(ctx, issue, read.origin)
	message := func(told recordedRead) string {
		return workspaceTakenMessage(issue, round, pod, reasons, lost, told, kept, moved)
	}
	if bounded && !ended.lineWritten {
		s.log.Info("supervise pod update replaced at the bound",
			append([]any{"issue", issue, "round", round, "pod", pod,
				"answered", namesOf(ended.answered), "unanswered", namesOf(ended.unanswered), "working", ended.working},
				ended.background.attributes()...)...)
	}
	finish, err := s.finishReplacement(ctx, recorded.Operation, issue, pod, yield, message, "round", round)
	switch {
	case err != nil:
		s.log.Info("supervise: the pod of this update round is replaced, and the round stays open: the store refused to finish the replacement's record and to queue the architect's workspace-taken notice with it; a later sweep finishes it",
			"issue", issue, "round", round, "pod", pod)
		return finish, err
	case !finish.Found:
		s.log.Info("supervise: the record of this update round's replacement was taken by the finish of another act on its pod, which ends the round as that act",
			"issue", issue, "round", round, "pod", pod)
		return finish, nil
	case finish.Yielded:
		s.log.Info("supervise: a launch's delete of the issue's Sandbox and its kept volume took the pod of this update round before the round's call; the call took nothing, and the round is over with no notice of its own, since the launch's finish tells the architect from the read of this record and its own",
			"issue", issue, "round", round, "pod", pod)
	case s.roundOver(issue, members, round):
		s.log.Info("supervise: the record of this update round's replacement is finished, and the round was over already", append(line, read.attrs()...)...)
		return finish, nil
	default:
		s.log.Info("supervise: the pod of this update round is replaced and the round is over", append(line, read.attrs()...)...)
	}
	s.endPodUpdates(issue, round)
	return finish, nil
}

type workspaceRead struct {
	round     string
	by        roundReplacer
	role      claim.Role
	pod       string
	at        time.Time
	work      runtime.WorkspaceWork
	err       error
	origin    ghrepo.Repository
	allHeads  bool
	confirmed *heldConfirmation
	operation string
}

func (r workspaceRead) clean() bool {
	return r.err == nil && !r.work.HoldsWork()
}

func (r workspaceRead) authorized() bool {
	return r.clean() || (r.confirmed != nil && noReaderOf(r.err) != nil)
}

var (
	errNoRoleReader     = errors.New("this runtime cannot read the issue workspace through a role")
	errNoLauncherReader = errors.New("this runtime cannot have the pod's launcher read the issue workspace")
)

const roundWorkspaceReadMinimum = 30 * time.Minute

func (s *supervision) readPodWorkspace(ctx context.Context, issue, round string, process runtime.Known, by roundReplacer, at time.Time, allHeads bool) workspaceRead {
	ctx = githubrate.WithCaller(ctx, callerPodUpdate)
	pod := strings.TrimPrefix(round, supervise.PodRoundPrefix)
	read := workspaceRead{round: round, by: by, at: at, allHeads: allHeads, pod: pod}
	budget := max(s.cfg.SlowCommandTimeout, roundWorkspaceReadMinimum)
	limited, done := context.WithTimeout(runtime.WithWorkspaceReadBudget(ctx, budget), budget+s.plan.orphanSweep)
	defer done()
	if process != (runtime.Known{}) && !allHeads {
		reader, ok := s.runtime.(runtime.WorkspaceWorkReader)
		slot, named := process.Claim.Slot()
		switch {
		case !ok:
			read.err = errNoRoleReader
			return read
		case !named:
			read.err = fmt.Errorf("the claim %s names no role to read the workspace through", process.Claim)
			return read
		}
		read.role = claim.Role(slot)
		read.work, read.err = readWithMergedHeads(limited, s.supervisor.store, s.plan.project, issue, func(heads []string) (runtime.WorkspaceWork, error) {
			return reader.WorkspaceWork(limited, issue, process.Claim, heads)
		})
		read.err = noReaderOfPod(pod, read.err)
		return read
	}
	reader, ok := s.runtime.(runtime.PodWorkspaceReader)
	if !ok {
		read.err = errNoLauncherReader
		return read
	}
	read.work, read.err = readWithMergedHeads(limited, s.supervisor.store, s.plan.project, issue, func(heads []string) (runtime.WorkspaceWork, error) {
		return reader.PodWorkspaceWork(limited, issue, allHeads, heads)
	})
	if read.work.PodUID != "" {
		read.pod = read.work.PodUID
	}
	if read.err == nil && read.work.PodUID != "" && read.work.PodUID != pod {
		read.err = fmt.Errorf("the pod's launcher read pod %s, not the round's pod %s", read.work.PodUID, pod)
	}
	read.err = noReaderOfPod(pod, read.err)
	return read
}

func noReaderOfPod(pod string, failed error) error {
	if noReader := noReaderOf(failed); noReader != nil && noReader.PodUID != pod {
		return fmt.Errorf("the read found no reader of pod %s, not the round's pod %s: %s", noReader.PodUID, pod, noReaderReason(noReader))
	}
	return failed
}

func (r workspaceRead) attrs() []any {
	by := "launcher"
	if r.role != "" {
		by = string(r.role)
	}
	attrs := runtime.ReadAttrs(by, r.allHeads, r.pod, r.work, r.err)
	if r.confirmed != nil {
		attrs = append(attrs, confirmationAttrs(*r.confirmed)...)
	}
	return attrs
}

const boundPastReason = "The bound of the update round is past. "

var (
	noProcessReason = fixedReason(boundPastReason + "No claim of the issue records a process in the pod of the round. The daemon has no process to replace the pod through.")
	twoPodsReason   = fixedReason(boundPastReason + "The claims of the issue record two pods. A replacement is in flight, and the round waits for it.")
	unreadPodReason = fixedReason(boundPastReason + "The daemon cannot read the pod of the round from the runtime. The round waits until the daemon can read the pod.")
)

func holdReason(held []supervise.Claim) string {
	return boundPastReason + holdSentences(held) + " The daemon does not replace the pod until a resume lifts each of these suspensions."
}

var holdWords = []struct {
	by                               supervise.SuspendSource
	suspended, resumes, suspensionOf string
}{
	{supervise.SuspendedByOperator, "An operator suspended", "Only the operator can resume", "an operator's suspension"},
	{supervise.SuspendedByController, "The controller suspended", "The controller can resume", "the controller's suspension"},
}

func holdSentences(held []supervise.Claim) string {
	var sentences []string
	for _, holder := range holdWords {
		var of []supervise.Claim
		for _, c := range held {
			if c.Holder() == holder.by {
				of = append(of, c)
			}
		}
		if len(of) == 0 {
			continue
		}
		them := "it"
		if len(of) > 1 {
			them = "them"
		}
		sentences = append(sentences, fmt.Sprintf("%s %s. %s %s.", holder.suspended, roleStates(of), holder.resumes, them))
	}
	return strings.Join(sentences, " ")
}

func holdNames(held []supervise.Claim) []string {
	var named []string
	for _, holder := range holdWords {
		for _, c := range held {
			if c.Holder() == holder.by {
				named = append(named, holder.suspensionOf+" holds "+roundClaimName(c.Role, c.Token))
			}
		}
	}
	return named
}

func failedReplacementReason(err error) stallReason {
	return func() string {
		return boundPastReason + "The pod replacement failed. The runtime can fail after it suspended the pod. So the pod may be gone, " +
			"and if it is, the daemon ends the round as that replacement at a later sweep. The error of the runtime, in quotes, is: " + readError(err) + "."
	}
}

func busyMemberReason(err error) stallReason {
	return func() string {
		return boundPastReason + "The pod replacement waits for a role's machine, which was deciding something when the replacement tried to hold the role's process. " +
			"The daemon tries again at each sweep. The refusal, in quotes, is: " + readError(err) + "."
	}
}

func (s *supervision) roundWithNoProcessInItsPod(ctx context.Context, issue string, snapshot, live []supervise.Claim, round, pod, reasons string,
	held []supervise.Claim, clock roundClock) (*podReplacement, bool) {
	recorded, _ := podProcess(snapshot, round)
	switch _, err := s.runtime.PodDrift(ctx, podKnown(recorded)); {
	case errors.Is(err, runtime.ErrPodGone):
		s.endRoundOverAGonePod(ctx, issue, snapshot, round, pod)
		return nil, true
	case errors.Is(err, runtime.ErrReadPending):
		s.log.Info("supervise: whether the pod of an update round is still there waits on a read the runtime makes off the walk; the round stays open and that read asks for a walk once it lands",
			"issue", issue, "round", round, "pod", pod)
	case err != nil:
		if ctx.Err() == nil {
			s.log.Error("supervise: read whether the pod of an update round is still there; the round stays open and the next sweep reads it again",
				"issue", issue, "round", round, "pod", pod, "error", err)
			s.tellUnreadPod(ctx, issue, live, round, pod, reasons, held, clock)
		}
	case len(held) > 0:
		s.waitForResume(ctx, issue, live, round, pod, reasons, held, clock)
	case clock.held():
		s.log.Info("supervise: no claim of this update round records a process in its pod, and a project's pause holds the pod; the round waits for the hold to end",
			"issue", issue, "round", round, "pod", pod)
	default:
		if replace := s.replacementByIssue(issue, live, round, pod, reasons, clock); replace != nil {
			return replace, true
		}
		s.log.Info("supervise: no claim of this update round records a process in its pod now; the pod is there, and the round waits for a claim to record it again",
			"issue", issue, "round", round, "pod", pod)
		s.tellLateRound(ctx, issue, live, round, pod, reasons, noProcessReason, clock)
	}
	return nil, len(held) == 0 && !clock.held()
}

func (s *supervision) waitForResume(ctx context.Context, issue string, live []supervise.Claim, round, pod, reasons string,
	held []supervise.Claim, clock roundClock) {
	s.log.Info("supervise: a suspension that only a resume lifts holds this update round; the replacement waits for that resume, whatever the round's bound",
		"issue", issue, "round", round, "pod", pod, "held", holdNames(held))
	s.tellLateRound(ctx, issue, live, round, pod, reasons, reasonOver(held, holdReason), clock)
}

func (s *supervision) tellUnreadPod(ctx context.Context, issue string, live []supervise.Claim, round, pod, reasons string,
	held []supervise.Claim, clock roundClock) {
	if len(held) > 0 {
		s.tellLateRound(ctx, issue, live, round, pod, reasons, reasonOver(held, holdReason), clock)
		return
	}
	if !clock.held() {
		s.tellLateRound(ctx, issue, live, round, pod, reasons, unreadPodReason, clock)
	}
}

var errReplacementNotDue = errors.New("the pod replacement is no longer due")

func (s *supervision) replacementDue(issue, round string, read workspaceRead, ended *roundEnd) func(context.Context) error {
	return func(ctx context.Context) error {
		current, err := s.readReplacementEligibility(ctx, issue, round, read)
		if err != nil {
			return err
		}
		if confirmed := current.waived; len(confirmed) > 0 {
			if err := s.confirmEndsWithoutReports(ctx, confirmed); err != nil {
				return err
			}
			current, err = s.readReplacementEligibility(ctx, issue, round, read)
			if err != nil {
				return err
			}
			for _, c := range current.waived {
				if !slices.ContainsFunc(confirmed, func(prior supervise.Claim) bool {
					return prior.Token == c.Token && prior.Generation == c.Generation && prior.Locator.Incarnation == c.Locator.Incarnation
				}) {
					return fmt.Errorf("%w: the exit of %s has not been confirmed for its missing activity report", errReplacementNotDue, roundClaimName(c.Role, c.Token))
				}
			}
		}
		*ended = current.ended
		if err := s.useRoundConfirmation(ctx, issue, round, read); err != nil {
			return err
		}
		return s.holdRoundMembers(ctx, round, read.operation, current.members)
	}
}

type replacementEligibility struct {
	members, waived []supervise.Claim
	ended           roundEnd
}

func (s *supervision) readReplacementEligibility(ctx context.Context, issue, round string, read workspaceRead) (replacementEligibility, error) {
	claims, err := s.supervisor.IssueClaims(ctx, issue)
	if err != nil {
		return replacementEligibility{}, fmt.Errorf("%w: the claims of %s cannot be read: %w", errReplacementNotDue, issue, err)
	}
	told, live := s.liveGroup(claimsOf(claims, issue))
	clock, err := s.clockWithHoldsNow(ctx, issue, live)
	if err != nil {
		return replacementEligibility{}, fmt.Errorf("%w: the holds of a project's pause on the pod of %s cannot be read: %w", errReplacementNotDue, issue, err)
	}
	if held := heldClaims(live, round, clock); len(held) > 0 {
		return replacementEligibility{}, fmt.Errorf("%w: %s", errReplacementNotDue, strings.Join(holdNames(held), ", "))
	}
	if clock.held() {
		return replacementEligibility{}, fmt.Errorf("%w: a project's pause holds the pod of %s", errReplacementNotDue, issue)
	}
	if s.decidingWhilePaused(clock.deciding) {
		return replacementEligibility{}, fmt.Errorf("%w: %s", errReplacementNotDue, decidingWhilePausedKeeps(clock.deciding.role))
	}
	if err := allHeadsRefusal(issue, strings.TrimPrefix(round, supervise.PodRoundPrefix), clock, read); err != nil {
		return replacementEligibility{}, err
	}
	if turned := turnsSince(live, read.at); len(turned) > 0 {
		return replacementEligibility{}, fmt.Errorf("%w: %s started a turn after the read of the workspace", errReplacementNotDue, strings.Join(turned, ", "))
	}
	liveEnd := readRoundEnd(live, round, clock)
	unanswered, working, background := liveEnd.holding()
	if len(unanswered) > 0 {
		return replacementEligibility{}, fmt.Errorf("%w: %s has not answered it, or its machine was deciding something", errReplacementNotDue, strings.Join(namesOf(unanswered), ", "))
	}
	if len(working) > 0 {
		return replacementEligibility{}, fmt.Errorf("%w: the turn of %s runs now", errReplacementNotDue, strings.Join(working, ", "))
	}
	if background.holds() {
		return replacementEligibility{}, fmt.Errorf("%w: %s", errReplacementNotDue, background.refusal())
	}
	current := replacementEligibility{members: told, ended: readRoundEnd(told, round, clock)}
	if !liveEnd.past {
		for _, c := range live {
			if inRoundPod(c, round) && reportWaivedByProcessEnd(c) {
				current.waived = append(current.waived, c)
			}
		}
	}
	return current, nil
}

func (s *supervision) confirmEndsWithoutReports(ctx context.Context, waived []supervise.Claim) error {
	for _, c := range waived {
		observation, err := s.runtime.Probe(ctx, *c.Locator)
		if err != nil {
			return fmt.Errorf("%w: cannot confirm the exit of %s, whose activity report is missing: %w", errReplacementNotDue, roundClaimName(c.Role, c.Token), err)
		}
		if observation.Kind != runtime.Gone || observation.Locator.Claim != c.Token || observation.Locator.Incarnation != c.Locator.Incarnation {
			return fmt.Errorf("%w: the runtime did not confirm the exit of %s, whose activity report is missing (read %q)", errReplacementNotDue, roundClaimName(c.Role, c.Token), observation.Kind)
		}
	}
	return nil
}

func (s *supervision) holdRoundMembers(ctx context.Context, round, operation string, group []supervise.Claim) (result error) {
	attempted := 0
	defer func() {
		if result != nil {
			for i := range attempted {
				c := &group[i]
				if inRoundPod(*c, round) {
					hold := supervise.PodReplacementHold{Operation: operation, Incarnation: c.Locator.Incarnation, PodUID: c.Locator.Sandbox.PodUID}
					result = errors.Join(result, s.releasePodReplacementHold(ctx, c.Token, hold))
				}
			}
		}
	}()
	for i := range group {
		c := &group[i]
		if !inRoundPod(*c, round) {
			continue
		}
		m, ok := s.supervisor.supervisedMachine(c.Token)
		if !ok {
			return fmt.Errorf("%w: the %s has no machine", errReplacementNotDue, roundClaimName(c.Role, c.Token))
		}
		var opened time.Time
		if c.UpdateRound == round && c.UpdateOpenedAt != nil {
			opened = *c.UpdateOpenedAt
		}
		attempted = i + 1
		if err := m.HoldForPodReplacement(ctx, round, opened, c.Locator.Incarnation, operation); err != nil {
			return fmt.Errorf("%w: the %s's process cannot be held for the replacement: %w", errReplacementNotDue, roundClaimName(c.Role, c.Token), err)
		}
	}
	return nil
}

func (s *supervision) releasePodReplacementHold(ctx context.Context, token claim.Token, hold supervise.PodReplacementHold) error {
	if err := s.supervisor.deps.Store.ReleasePodReplacement(ctx, token, hold); err != nil {
		return fmt.Errorf("release pod replacement preparation %s for %s: %w", hold.Operation, token, err)
	}
	s.supervisor.post(token, supervise.RoundHoldReleased{Claim: token, Hold: hold})
	return nil
}

func (s *supervision) releaseRoundMembers(ctx context.Context, issue, operation string) error {
	var result error
	for _, c := range s.machinesGroup(issue) {
		if hold := c.PodReplacement; hold.Operation == operation && hold.Matches(c.Locator) {
			result = errors.Join(result, s.releasePodReplacementHold(ctx, c.Token, hold))
		}
	}
	return result
}

func (s *supervision) roundConfirmed(ctx context.Context, issue, pod string, read *workspaceRead) bool {
	if noReader := noReaderOf(read.err); noReader == nil || noReader.PodUID != pod {
		return false
	}
	confirmed, holds, err := s.supervisor.store.PodReleaseConfirmationNow(ctx, s.plan.project, issue, pod)
	if err != nil {
		if ctx.Err() == nil {
			s.log.Error("supervise: read the confirmation of the release of this update round's pod, which no path can read; the round keeps the pod",
				"issue", issue, "round", read.round, "pod", pod, "error", err)
		}
		return false
	}
	if !holds {
		return false
	}
	held := heldConfirmationOf(confirmed)
	read.confirmed = &held
	return true
}

func (s *supervision) useRoundConfirmation(ctx context.Context, issue, round string, read workspaceRead) error {
	if read.confirmed == nil {
		return nil
	}
	pod := strings.TrimPrefix(round, supervise.PodRoundPrefix)
	used, err := s.supervisor.store.UsePodReleaseConfirmation(ctx, s.plan.project, issue, pod, read.confirmed.ID, store.PodReleaseUpdateRound, s.plan.clock.Now().UTC())
	switch {
	case err != nil:
		return fmt.Errorf("%w: the use of the confirmation %d of the release of pod %s of %s cannot be recorded: %w", errReplacementNotDue, read.confirmed.ID, pod, issue, err)
	case !used:
		return fmt.Errorf("%w: the confirmation %d of the release of pod %s of %s no longer holds: a claim of the issue started or started a turn after it, or the decline on record names work",
			errReplacementNotDue, read.confirmed.ID, pod, issue)
	}
	return nil
}

func allHeadsRefusal(issue, pod string, clock roundClock, read workspaceRead) error {
	if clock.stopCovers(pod) && !allHeadsClean(read) {
		return fmt.Errorf("%w: a project's pause stopped a role in pod %s of %s, which needs a clean read of every head of its disk",
			errReplacementNotDue, pod, issue)
	}
	return unusedDiskRefusal(issue, clock, read)
}

func unusedDiskRefusal(issue string, clock roundClock, read workspaceRead) error {
	if clock.holds.unused() && (!read.allHeads || !read.authorized()) {
		return fmt.Errorf("%w: the unused post-pause disk of %s needs an all-head clean read, or a person's confirmation over an all-head read that found no reader", errReplacementNotDue, issue)
	}
	return nil
}

func (s *supervision) clockWithHoldsNow(ctx context.Context, issue string, group []supervise.Claim) (roundClock, error) {
	now := s.plan.clock.Now()
	holds, err := s.podPauseHolds(ctx, issue, group, now)
	if err != nil {
		return roundClock{}, err
	}
	return s.roundClockAt(now, holds[issue]), nil
}

func (s *supervision) replacementByIssue(issue string, live []supervise.Claim, round, pod, reasons string, clock roundClock) *podReplacement {
	if _, ok := s.runtime.(runtime.IssuePodReplacer); !ok {
		return nil
	}
	if ends, _ := roundPodEnds(live, round, clock); !ends {
		return nil
	}
	return &podReplacement{issue: issue, round: round, pod: pod, reasons: reasons, by: viaIssue, origin: roundRepository(live, round)}
}

func roundPodEnds(group []supervise.Claim, round string, clock roundClock) (bool, string) {
	if held := heldClaims(group, round, clock); len(held) > 0 {
		return false, strings.Join(holdNames(held), ", ")
	}
	if clock.held() {
		return false, "a project's pause holds the pod"
	}
	if clock.pastBound(group, round) {
		return true, ""
	}
	var owed []supervise.Claim
	for _, c := range group {
		if clock.holds.owes(c, round) {
			owed = append(owed, c)
		}
	}
	if len(owed) > 0 {
		return false, "a project's pause owes the " + strings.Join(namesOf(owed), ", ") +
			" a launch, and it keeps the pod for their work until each runs again"
	}
	var asked []supervise.Claim
	for _, c := range waitingClaims(group, round, clock) {
		if holdsUnansweredAsk(c, round) {
			asked = append(asked, c)
		}
	}
	if len(asked) > 0 {
		return false, strings.Join(namesOf(asked), ", ") + " holds the ask of the round and has not answered it"
	}
	return true, ""
}

func issuePodKept(group []supervise.Claim, round string, clock roundClock) error {
	if deciding := clock.deciding; deciding.token != "" {
		return fmt.Errorf("%w: the machine of the %s is in a decision", errReplacementNotDue, roundClaimName(deciding.role, deciding.token))
	}
	if through, reached := podProcess(group, round); reached {
		return fmt.Errorf("%w: the claim %s records a process in the pod or its launch waits on it", errReplacementNotDue, roundClaimName(through.Role, through.Token))
	}
	if ends, held := roundPodEnds(group, round, clock); !ends {
		return fmt.Errorf("%w: %s", errReplacementNotDue, held)
	}
	return nil
}

func (s *supervision) replaceIssuePodForRound(ctx context.Context, replace podReplacement, hold cacheHold) (rewalk bool) {
	issue, round, pod := replace.issue, replace.round, replace.pod
	replacer, ok := s.runtime.(runtime.IssuePodReplacer)
	if !ok {
		s.log.Error("supervise: this runtime cannot replace a pod by issue; nothing was replaced and the round stays open",
			"issue", issue, "round", round, "pod", pod)
		return false
	}
	at := s.plan.clock.Now()
	claims, err := s.supervisor.IssueClaims(ctx, issue)
	if err != nil {
		if ctx.Err() == nil {
			s.log.Error("supervise: read this issue's claims again before its update round's replacement by issue; nothing was replaced and the round stays open",
				"issue", issue, "round", round, "pod", pod, "error", err)
		}
		return false
	}
	told, live, deciding := s.liveGroupDeciding(claimsOf(claims, issue))
	clock, err := s.clockWithHoldsNow(ctx, issue, live)
	if err != nil {
		if ctx.Err() == nil {
			s.log.Error("supervise: read the pods a project's pause holds again before this issue's update round's replacement by issue; nothing was replaced and the round stays open",
				"issue", issue, "round", round, "pod", pod, "error", err)
		}
		return false
	}
	if err := issuePodKept(live, round, clock); err != nil {
		s.log.Info("supervise: the pod of this update round is kept now the sweep has reached its replacement by issue; nothing was replaced and the round stays open",
			"issue", issue, "round", round, "pod", pod, "reason", err)
		return false
	}
	earlierWork := s.roundPodHoldsEarlierWork(ctx, issue, round)
	lost := lostClaims(told, round, earlierWork)
	return s.replaceForRound(ctx, replace, hold, at, told, live, deciding, clock, roundCall{
		name:        "replacement by issue",
		notDue:      "supervise: this update round's replacement by issue was no longer due when its pod's launch turn came; nothing was replaced and the round stays open",
		failed:      "supervise: replace by issue the pod of an update round with no process in it; retrying at the next sweep",
		due:         s.issueReplacementDue,
		named:       lost,
		lost:        lost,
		earlierWork: earlierWork,
		call: func(ctx context.Context, due func(context.Context) error) error {
			return replacer.ReplaceIssuePod(ctx, issue, pod, due)
		},
	})
}

func (s *supervision) issueReplacementDue(issue, round string, read workspaceRead, ended *roundEnd) func(context.Context) error {
	return func(ctx context.Context) error {
		claims, err := s.supervisor.IssueClaims(ctx, issue)
		if err != nil {
			return fmt.Errorf("%w: the claims of %s cannot be read: %w", errReplacementNotDue, issue, err)
		}
		told, live := s.liveGroup(claimsOf(claims, issue))
		clock, err := s.clockWithHoldsNow(ctx, issue, live)
		if err != nil {
			return fmt.Errorf("%w: the holds of a project's pause on the pod of %s cannot be read: %w", errReplacementNotDue, issue, err)
		}
		if err := issuePodKept(live, round, clock); err != nil {
			return err
		}
		if err := allHeadsRefusal(issue, strings.TrimPrefix(round, supervise.PodRoundPrefix), clock, read); err != nil {
			return err
		}
		if turned := turnsSince(live, read.at); len(turned) > 0 {
			return fmt.Errorf("%w: %s started a turn after the read of the workspace", errReplacementNotDue, strings.Join(turned, ", "))
		}
		*ended = readRoundEnd(told, round, clock)
		return s.useRoundConfirmation(ctx, issue, round, read)
	}
}

func (s *supervision) roundPodEndsAtLaunch(ctx context.Context, token claim.Token, podUID string, repo ghrepo.Repository) (bool, error) {
	own, ok := s.supervisor.Machine(token)
	if !ok {
		return false, nil
	}
	issue := own.View().Issue
	if issue == "" {
		return false, nil
	}
	round := supervise.PodRound(podUID)
	if !s.viewsRecordRound(issue, round) {
		return false, nil
	}
	at := s.plan.clock.Now()
	claims, err := s.supervisor.IssueClaims(ctx, issue)
	if err != nil {
		return false, fmt.Errorf("read the claims of the update round over pod %s: %w", podUID, err)
	}
	group := s.noticeGroup(claimsOf(claims, issue))
	if !recordsRound(group, round) {
		return false, nil
	}
	if s.bootRoundUnread(group, round) {
		if keep, why := s.bootReadingAtLaunch(ctx, issue, group, round, podUID); keep {
			return s.keepAtLaunch(issue, round, token, why)
		}
	}
	if s.sweepEnded(issue, round) {
		return s.keepAtLaunch(issue, round, token, "the sweep has ended the round, and its end has not reached every member yet")
	}
	launching, why := s.launchSiblingKeeps(issue, round, token, group)
	if why != "" {
		return s.keepAtLaunch(issue, round, token, why)
	}
	clock, err := s.clockWithHoldsNow(ctx, issue, group)
	if err != nil {
		s.log.Error("supervise: read the pods a project's pause holds; the launch keeps the pod of the update round over it",
			"issue", issue, "round", round, "claim", token, "error", err)
		return s.keepAtLaunch(issue, round, token, "the holds of a project's pause cannot be read")
	}
	if ends, held := launchRoundPodEnds(group, launching, round, clock); !ends {
		return s.keepAtLaunch(issue, round, token, held)
	}
	reasons := s.roundTerms(group, round)
	origin := roundRepository(group, round)
	allHeads := clock.needsAllHeads(podUID)
	caches, _ := s.runtime.(runtime.RepositoryCacheGate)
	if caches != nil && runtime.Breaks(reasons) && !allHeads {
		if err := caches.IssueRepositoryCacheWait(issue, repo); err != nil {
			return s.keepAtLaunch(issue, round, token, err.Error())
		}
	}
	read := s.readPodWorkspace(ctx, issue, round, runtime.Known{}, viaLaunch, at, allHeads)
	read.origin = origin
	if roundKeeps(reasons, read) && (clock.stopCovers(podUID) || !s.roundConfirmed(ctx, issue, podUID, &read)) {
		_ = s.keepPodForRound(ctx, issue, round, podUID, reasons, read, group, clock.stopCovers(podUID))
		return s.keepAtLaunch(issue, round, token, "the read of the pod's workspace found work that no branch or tag on origin holds, could not be made, or found no path of the pod that can read it")
	}
	group, clock, why, err = s.launchReadAgain(ctx, issue, round, token, read)
	if err != nil {
		return false, err
	}
	if why != "" {
		return s.keepAtLaunch(issue, round, token, why)
	}
	if caches != nil {
		if err := caches.CheckIssueRepositoryCache(ctx, issue, repo); err != nil {
			return s.keepAtLaunch(issue, round, token, err.Error())
		}
	}
	recorded, err := s.recordRoundReplacement(ctx, issue, round, podUID, reasons, read)
	switch {
	case errors.Is(err, runtime.ErrPauseStopCovers):
		return s.keepAtLaunch(issue, round, token, launchRecordFencedReason)
	case err != nil:
		return s.keepAtLaunch(issue, round, token, "the record of the replacement cannot be written")
	}
	if s.plan.release.held() {
		s.forgetReplacement(ctx, recorded)
		return false, fmt.Errorf("launch into the pod of round %s: %w", round, runtime.ErrProjectReleased)
	}
	if err := s.useRoundConfirmation(ctx, issue, round, read); err != nil {
		s.forgetReplacement(ctx, recorded)
		return s.keepAtLaunch(issue, round, token, err.Error())
	}
	s.replacedAtLaunch(issue, round, replacedLaunch{ended: readRoundEnd(group, round, clock), read: read, record: recorded})
	s.log.Info("supervise: no role process runs in the pod of this update round, and nothing holds the pod; the launch replaces the pod and starts its role in a new pod",
		append([]any{"issue", issue, "round", round, "pod", podUID, "claim", token}, read.attrs()...)...)
	return true, nil
}

func (s *supervision) pauseStopCovers(ctx context.Context, token claim.Token, issue, podUID string) (runtime.PauseStopAnswer, error) {
	machines, deciding := s.decidingSiblingWhilePaused(token, issue)
	if deciding {
		return runtime.PauseStopAnswer{Outcome: runtime.PauseStopKeepNow, Why: decidingWhilePausedKeeps(machines.deciding[issue].role)}, nil
	}
	stops, err := s.pauseStopPods(ctx, []string{issue}, machines.covers)
	if err != nil {
		return runtime.PauseStopAnswer{}, fmt.Errorf("read the stops of a project's pause that stopped a role of %s: %w", issue, err)
	}
	if !stops[issue].Covers(podUID) {
		return runtime.PauseStopAnswer{Outcome: runtime.PauseStopNone}, nil
	}
	view := launchDeclineView(issue, podUID, s.machinesGroup(issue))
	view.PauseStops = stops[issue]
	declined, stands, err := s.podDeclineStands(ctx, view, s.plan.clock.Now())
	if err != nil {
		return runtime.PauseStopAnswer{}, fmt.Errorf("read the decline of %s's pod %s: %w", issue, podUID, err)
	}
	if stands {
		return runtime.PauseStopAnswer{Outcome: runtime.PauseStopKeepNow, Why: declineKeepsLaunch(declined)}, nil
	}
	return runtime.PauseStopAnswer{Outcome: runtime.PauseStopReadEveryHead}, nil
}

func declineKeepsLaunch(declined pods.IdleDecline) string {
	checked := declined.Checked().UTC()
	const ends = "a turn that a live claim of the issue started after then has ended, a claim's process is started again or the issue has another pod"
	if declined.Reason == pods.DeclineWorkspaceNoReader {
		return fmt.Sprintf("the issue's decline of the pod stands: no path could read its workspace at %s, and it is read again once %s",
			checked.Format(time.RFC3339), ends)
	}
	if declined.Reason == pods.DeclineWorkspaceUnread {
		return fmt.Sprintf("the issue's decline of the pod stands: the read of its disk at %s could not be made, and it is read again at %s, or once %s",
			checked.Format(time.RFC3339), checked.Add(pods.DeclineUnreadRetry).Format(time.RFC3339), ends)
	}
	return fmt.Sprintf("the issue's decline of the pod stands: the read of its disk at %s found work that origin lacks, and it is read again once %s",
		checked.Format(time.RFC3339), ends)
}

func (s *supervision) launchSiblingKeeps(issue, round string, token claim.Token, group []supervise.Claim) (supervise.Claim, string) {
	var launching supervise.Claim
	for _, c := range group {
		m, held := s.supervisor.Machine(c.Token)
		switch {
		case c.Token == token:
			launching = c
		case inRoundPod(c, round):
			return launching, fmt.Sprintf("the claim %s records a process in the pod", roundClaimName(c.Role, c.Token))
		case held && m.Deciding() != nil && s.launchKept(issue, round, c.Token):
			return launching, fmt.Sprintf("the launch of the %s into the pod is in a decision", roundClaimName(c.Role, c.Token))
		}
	}
	return launching, ""
}

func (s *supervision) launchReadAgain(ctx context.Context, issue, round string, token claim.Token, read workspaceRead) ([]supervise.Claim, roundClock, string, error) {
	const after = "read again after the read of the pod's workspace: "
	claims, err := s.supervisor.IssueClaims(ctx, issue)
	if err != nil {
		return nil, roundClock{}, "", fmt.Errorf("read the claims of the update round %s again after the read of its pod's workspace: %w", round, err)
	}
	group := s.noticeGroup(claimsOf(claims, issue))
	if !recordsRound(group, round) {
		return group, roundClock{}, after + "no claim of the issue records the round any more", nil
	}
	launching, why := s.launchSiblingKeeps(issue, round, token, group)
	if why != "" {
		return group, roundClock{}, after + why, nil
	}
	if machines, deciding := s.decidingSiblingWhilePaused(token, issue); deciding {
		return group, roundClock{}, after + decidingWhilePausedKeeps(machines.deciding[issue].role), nil
	}
	clock, err := s.clockWithHoldsNow(ctx, issue, group)
	if err != nil {
		s.log.Error("supervise: read the pods a project's pause holds again after the read of the pod's workspace; the launch keeps the pod of the update round over it",
			"issue", issue, "round", round, "claim", token, "error", err)
		return group, roundClock{}, after + "the holds of a project's pause cannot be read", nil
	}
	if ends, held := launchRoundPodEnds(group, launching, round, clock); !ends {
		return group, clock, after + held, nil
	}
	if err := allHeadsRefusal(issue, strings.TrimPrefix(round, supervise.PodRoundPrefix), clock, read); err != nil {
		return group, clock, after + err.Error(), nil
	}
	return group, clock, "", nil
}

func (s *supervision) decidingSiblingWhilePaused(token claim.Token, issue string) (claimStops, bool) {
	if issue == "" {
		return claimStops{}, false
	}
	machines := s.claimStopViews(issue, token)
	return machines, s.decidingWhilePaused(machines.deciding[issue])
}

func (s *supervision) decidingWhilePaused(deciding decidingClaim) bool {
	return deciding.token != "" && s.pauseInForce()
}

func decidingWhilePausedKeeps(role claim.Role) string {
	return fmt.Sprintf("a project's pause is in force and the machine of the %s is in a decision, which can be the pause's stop of it, not yet published", role)
}

func (s *supervision) pauseInForce() bool {
	paused := s.supervisor.deps.Paused
	if paused == nil {
		return false
	}
	_, inForce := paused()
	return inForce
}

func launchRoundPodEnds(group []supervise.Claim, launching supervise.Claim, round string, clock roundClock) (bool, string) {
	if ends, held := roundPodEnds(group, round, clock); !ends {
		return false, held
	}
	if !clock.pastBound(group, round) && holdsUnansweredAsk(launching, round) {
		return false, "the launching claim holds the ask of the round and has not answered it"
	}
	return true, ""
}

func (s *supervision) keepAtLaunch(issue, round string, token claim.Token, why string) (bool, error) {
	s.launchRecord(issue, round, func(at *launchRound) { at.kept[token] = true })
	s.log.Info("supervise: a launch goes into the pod of an update round that keeps its pod",
		"issue", issue, "round", round, "claim", token, "reason", why)
	return false, nil
}

func (s *supervision) bootReadingAtLaunch(ctx context.Context, issue string, group []supervise.Claim, round, podUID string) (bool, string) {
	reader, ok := s.runtime.(runtime.IssuePodDriftReader)
	if !ok {
		return true, "the round was open at the daemon's boot, and its pod's drift cannot be read at a launch"
	}
	waiting, err := s.startsWaitingForPod(ctx)
	if err != nil {
		return true, "the round was open at the daemon's boot, and the starts that wait for its pod cannot be read: " + err.Error()
	}
	reasons, err := s.bootIssuePodDrift(ctx, reader, issue, group, round, podUID, waiting[issue])
	switch {
	case err != nil:
		return true, "the round was open at the daemon's boot, and its pod's drift cannot be read: " + err.Error()
	case !reasons.OpensRound():
		return true, "the round was open at the daemon's boot over drift its pod's roles keep working under; the first sweep that reads it ends it with no replacement"
	}
	s.restateRoundReasons(issue, group, round, reasons)
	s.takeBootRound(round)
	return false, ""
}

func (s *supervision) bootIssuePodDrift(ctx context.Context, reader runtime.IssuePodDriftReader, issue string, group []supervise.Claim, round, pod string, waiting []record.WaitingStart) (runtime.DriftReasons, error) {
	roles := groupRoles(group)
	reasons, err := reader.IssuePodDrift(ctx, issue, pod, roles)
	if err != nil {
		return nil, err
	}
	slotReasons, err := s.planSlotsDrift(ctx, issue, pod)
	if err != nil {
		return nil, err
	}
	reasons = reasons.Union(slotReasons...)
	plans := s.readPodPlanRoles(ctx, issue, waiting, roles)
	reasons = reasons.Union(s.waitingStartDrift(issue, pod, waiting, plans)...)
	reasons = reasons.Union(reviewCommitsDrift(s.runtime, issue, pod, roles, plans)...)
	reasons = reasons.Union(sha256ReviewHeadsDrift(s.runtime, issue, pod, group)...)
	merged, err := s.mergedHeadsDrift(ctx, issue, pod)
	if err != nil {
		return nil, err
	}
	reasons = reasons.Union(merged...)
	built := roundRepository(group, round)
	recorded, read := s.recordedLeft(ctx, issue, built)
	if !read && !reasons.OpensRound() {
		return nil, errBootRecordUnread
	}
	if !recorded.IsZero() {
		reasons = reasons.Union(runtime.DriftReason{Kind: runtime.DriftRepository, Text: repositoryReason(built, recorded)})
	}
	if err := plans.err(); err != nil {
		if !reasons.OpensRound() {
			return nil, fmt.Errorf("%w: %w", errBootPlanUnread, err)
		}
		if ctx.Err() == nil {
			s.log.Warn("supervise: read by the issue the plan's role of a start that waits on this issue's pod or of a claim of the issue, for the first reading of an update round open at the daemon's boot; the round goes on over its other reasons, without those that role decides, and the next sweep reads the plan again",
				"issue", issue, "round", round, "error", err)
		}
	}
	return reasons, nil
}

var errBootRecordUnread = errors.New("the repository this issue's record holds cannot be read, so whether the issue has left the pod's repository is unknown")

var errBootPlanUnread = errors.New("the plan's role of a start that waits on this issue's pod, or of a claim of the issue, cannot be read, so whether that start or claim waits on the pod is unknown")

func (s *supervision) sweepEnded(issue, round string) bool {
	s.podUpdateEndedMu.Lock()
	defer s.podUpdateEndedMu.Unlock()
	return s.podUpdateEnded[issue] == round
}

func groupRoles(group []supervise.Claim) []claim.Role {
	roles := make([]claim.Role, 0, len(group))
	for _, c := range group {
		roles = append(roles, c.Role)
	}
	return roles
}

func podClaimRoles(group []supervise.Claim) []claim.Role {
	var roles []claim.Role
	for _, c := range group {
		if podLocator(c) != nil {
			roles = append(roles, c.Role)
		}
	}
	return roles
}

type launchRound struct {
	round    string
	replaced *replacedLaunch
	kept     map[claim.Token]bool
}

type replacedLaunch struct {
	ended  roundEnd
	read   workspaceRead
	record store.PodReplacement
}

func (s *supervision) launchRecord(issue, round string, write func(*launchRound)) {
	s.podUpdateLaunchMu.Lock()
	defer s.podUpdateLaunchMu.Unlock()
	if s.podUpdateLaunchReplaced == nil {
		s.podUpdateLaunchReplaced = map[string]*launchRound{}
	}
	at := s.podUpdateLaunchReplaced[issue]
	if at == nil || at.round != round {
		at = &launchRound{round: round, kept: map[claim.Token]bool{}}
		s.podUpdateLaunchReplaced[issue] = at
	}
	write(at)
}

func (s *supervision) replacedAtLaunch(issue, round string, launch replacedLaunch) {
	s.launchRecord(issue, round, func(at *launchRound) { at.replaced = &launch })
}

func (s *supervision) launchKept(issue, round string, token claim.Token) bool {
	s.podUpdateLaunchMu.Lock()
	defer s.podUpdateLaunchMu.Unlock()
	at := s.podUpdateLaunchReplaced[issue]
	return at != nil && at.round == round && at.kept[token]
}

func (s *supervision) launchReplaced(issue, round string) (replacedLaunch, bool) {
	s.podUpdateLaunchMu.Lock()
	defer s.podUpdateLaunchMu.Unlock()
	at := s.podUpdateLaunchReplaced[issue]
	if at == nil || at.round != round || at.replaced == nil {
		return replacedLaunch{}, false
	}
	return *at.replaced, true
}

func (s *supervision) launchBoundLineWritten(issue, round string) {
	s.podUpdateLaunchMu.Lock()
	defer s.podUpdateLaunchMu.Unlock()
	if at := s.podUpdateLaunchReplaced[issue]; at != nil && at.round == round && at.replaced != nil {
		at.replaced.ended.lineWritten = true
	}
}

func (s *supervision) forgetLaunchRound(issue, round string) {
	s.podUpdateLaunchMu.Lock()
	defer s.podUpdateLaunchMu.Unlock()
	if at := s.podUpdateLaunchReplaced[issue]; at != nil && at.round == round {
		delete(s.podUpdateLaunchReplaced, issue)
	}
}

func (s *supervision) forgetLaunchRounds(byIssue map[string][]supervise.Claim) {
	s.podUpdateLaunchMu.Lock()
	defer s.podUpdateLaunchMu.Unlock()
	for issue := range s.podUpdateLaunchReplaced {
		if len(byIssue[issue]) == 0 {
			delete(s.podUpdateLaunchReplaced, issue)
		}
	}
}

func (s *supervision) endRoundALaunchReplaced(ctx context.Context, issue string, group []supervise.Claim, round string, launch replacedLaunch,
	earlierWork bool) {
	told := s.noticeGroup(group)
	lost := lostClaims(told, round, earlierWork)
	if _, err := s.roundReplaced(ctx, issue, round, strings.TrimPrefix(round, supervise.PodRoundPrefix), s.roundTerms(told, round), launch.ended,
		lost, lost, launch.read, told, earlierWork, launch.record, false); err != nil {
		s.launchBoundLineWritten(issue, round)
	}
}

func (s *supervision) viewsRecordRound(issue, round string) bool {
	for _, m := range s.supervisor.supervised() {
		c := m.Published()
		if c.Issue == issue && c.State != supervise.StateRetired && memberOf(c, round) {
			return true
		}
	}
	return false
}

func claimsOf(claims []supervise.Claim, issue string) []supervise.Claim {
	var of []supervise.Claim
	for _, c := range claims {
		if c.Issue == issue {
			of = append(of, c)
		}
	}
	return of
}

func (s *supervision) liveGroup(group []supervise.Claim) (told, live []supervise.Claim) {
	told, deciding := s.roundGroup(group)
	return told, masked(told, deciding)
}

func (s *supervision) liveGroupDeciding(group []supervise.Claim) (told, live, deciding []supervise.Claim) {
	told, at := s.roundGroup(group)
	for _, i := range at {
		deciding = append(deciding, told[i])
	}
	return told, masked(told, at), deciding
}

func (s *supervision) noticeGroup(group []supervise.Claim) []supervise.Claim {
	read, _ := s.roundGroup(group)
	return read
}

func (s *supervision) machinesGroup(issue string) []supervise.Claim {
	var group []supervise.Claim
	for _, m := range s.supervisor.supervised() {
		if view := m.View().Claim; view.Issue == issue {
			group = append(group, view)
		}
	}
	slices.SortFunc(group, func(a, b supervise.Claim) int { return strings.Compare(string(a.Token), string(b.Token)) })
	return s.noticeGroup(group)
}

func (s *supervision) roundGroup(group []supervise.Claim) (read []supervise.Claim, deciding []int) {
	read = make([]supervise.Claim, 0, len(group))
	for _, c := range group {
		viewed, busy := c, false
		if m, ok := s.supervisor.Machine(c.Token); ok {
			viewed = m.View().Claim
			if viewed.Generation == c.Generation {
				viewed.ActivityAt, viewed.ActivityBackground = c.ActivityAt, c.ActivityBackground
				viewed.ActivityBackgroundSince, viewed.ActivityKinds = c.ActivityBackgroundSince, c.ActivityKinds
				viewed.ActivityNextReminderAt = c.ActivityNextReminderAt
			} else {
				viewed.ActivityAt, viewed.ActivityBackground = time.Time{}, false
				viewed.ActivityBackgroundSince, viewed.ActivityKinds = time.Time{}, nil
				viewed.ActivityNextReminderAt = time.Time{}
			}
			busy = m.Deciding() != nil
		}
		if viewed.State == supervise.StateRetired {
			continue
		}
		if busy {
			deciding = append(deciding, len(read))
		}
		read = append(read, viewed)
	}
	return read, deciding
}

func masked(read []supervise.Claim, deciding []int) []supervise.Claim {
	if deciding == nil {
		return read
	}
	live := slices.Clone(read)
	for _, i := range deciding {
		live[i].UpdateSignalledAt, live[i].UpdateHead = nil, ""
	}
	return live
}

func (s *supervision) tellLateRound(ctx context.Context, issue string, group []supervise.Claim, round, pod, reasons string, why stallReason,
	clock roundClock) (done bool) {
	if !clock.pastBound(group, round) {
		return false
	}
	if roundTold(group, round) {
		return true
	}
	told := s.noticeGroup(group)
	waiting := waitingOf(round, noticeClaims(told, round))
	if len(waiting) == 0 {
		return true
	}
	return s.tellUpdateStalled(ctx, updateStall{
		issue: issue, round: round, pod: pod, reasons: reasons, group: told,
		waiting: waiting,
		reason:  why,
	})
}

func lateRoundUntold(group []supervise.Claim, round string, clock roundClock) bool {
	return clock.pastBound(group, round) && !roundTold(group, round)
}

func (s *supervision) podlessRound(ctx context.Context, issue string, group []supervise.Claim, round string, waiting []record.WaitingStart, clock roundClock) *podReplacement {
	if pods, ok := s.runtime.(runtime.IssuePodReader); ok {
		sandboxPod, read := pods.IssuePod(issue)
		if read && supervise.PodRound(sandboxPod) != round {
			s.log.Info("supervise: no claim of this issue records a pod, and the issue's Sandbox no longer holds the pod its update round was opened over",
				"issue", issue, "round", round, "sandboxPod", sandboxPod)
			s.endRoundOverAGonePod(ctx, issue, group, round, strings.TrimPrefix(round, supervise.PodRoundPrefix))
			return nil
		}
		if read {
			terms, decided := s.podlessBootReading(ctx, issue, group, round, sandboxPod, waiting, clock)
			if decided {
				return nil
			}
			_, live := s.liveGroup(group)
			if replace := s.replacementByIssue(issue, live, round, sandboxPod, cmp.Or(terms, s.roundTerms(group, round)), clock); replace != nil {
				return replace
			}
		}
	}
	if clock.held() {
		s.log.Info("supervise: no claim of this issue records a pod, and a project's pause holds it; its update round waits for the hold to end",
			"issue", issue, "round", round)
		s.tellPodlessPauseHeldWait(ctx, issue, group, waiting, clock.holds)
		return nil
	}
	s.log.Info("supervise: no claim of this issue records a pod; its update round waits for one to run again",
		"issue", issue, "round", round)
	s.tellPodlessRound(ctx, issue, group, round, clock)
	return nil
}

func (s *supervision) podlessBootReading(ctx context.Context, issue string, group []supervise.Claim, round, pod string, waiting []record.WaitingStart, clock roundClock) (string, bool) {
	reader, ok := s.runtime.(runtime.IssuePodDriftReader)
	if !ok || !s.bootRoundUnread(group, round) {
		return "", false
	}
	reasons, err := s.bootIssuePodDrift(ctx, reader, issue, group, round, pod, waiting)
	switch {
	case errors.Is(err, runtime.ErrPodGone):
		s.endRoundOverAGonePod(ctx, issue, group, round, pod)
		s.takeBootRound(round)
		return "", true
	case errors.Is(err, runtime.ErrReadPending):
		s.log.Info("supervise: the drift of the pod of this update round, open at the daemon's boot, waits on a read the runtime makes off the walk; nothing is decided of the round until that read lands, which asks for a walk",
			"issue", issue, "round", round)
		return "", true
	case err != nil:
		if ctx.Err() != nil {
			return "", true
		}
		s.log.Error("supervise: read by the issue whether the pod of this update round, open at the daemon's boot, has drifted; nothing is decided of the round until a sweep reads it",
			"issue", issue, "round", round, "error", err)
		if lateRoundUntold(group, round, clock) {
			told := s.noticeGroup(group)
			s.tellUnreadPod(ctx, issue, told, round, pod, s.roundTerms(group, round), heldClaims(told, round, clock), clock)
		}
		return "", true
	}
	if reasons.OpensRound() {
		terms := s.restateRoundReasons(issue, group, round, reasons)
		s.takeBootRound(round)
		return terms, false
	}
	s.endRoundOverDrainingDrift(issue, group, round, pod, reasons)
	s.takeBootRound(round)
	return "", true
}

func (s *supervision) tellPodlessRound(ctx context.Context, issue string, group []supervise.Claim, round string, clock roundClock) {
	if !lateRoundUntold(group, round, clock) {
		return
	}
	told := s.noticeGroup(group)
	held := heldClaims(told, round, clock)
	if len(held) == 0 && len(unansweredClaims(told, round, clock)) == 0 {
		return
	}
	s.tellLateRound(ctx, issue, group, round, "", s.roundTerms(group, round), reasonOver(held, podlessReason), clock)
}

func podlessReason(held []supervise.Claim) string {
	const noPod = boundPastReason + "No claim of this issue records a process in a pod. "
	if len(held) == 0 {
		return noPod + "The round waits for a claim of the issue to run again."
	}
	return noPod + holdSentences(held) + " The round waits for a resume of one of these agents."
}

func (s *supervision) podWentWithoutItsRound(ctx context.Context, issue string, group []supervise.Claim, round, pod string, lost []supervise.Claim) {
	reasons := s.roundTerms(group, round)
	kept := s.roundKeptVolume(issue, group, round)
	if kept {
		s.log.Warn("supervise: the pod of an open update round is gone; its disk is a kept volume, so what the roles that had not answered did not push is still on it",
			"issue", issue, "round", round, "pod", pod, "lost", namesOf(lost))
	} else {
		s.log.Warn(podWentLostLine,
			"issue", issue, "round", round, "pod", pod, "lost", namesOf(lost))
	}
	moved := s.roundMove(ctx, issue, roundRepository(group, round))
	written, err := s.plan.writeOnIssue(ctx, issue, record.MessagePost{Body: podWentMessage(issue, round, reasons, lost, kept, moved)})
	switch {
	case err != nil:
		s.log.Error("supervise: write on the issue that its pod went without its update round",
			"issue", issue, "round", round, "error", err)
	case !written:
		s.log.Info("supervise: nothing is written on the issue that its pod went without its update round: its issue is another project's, whose rows this daemon writes none of",
			"issue", issue, "round", round)
	}
	s.endPodUpdates(issue, round)
}

func (s *supervision) endRoundWhosePodWent(ctx context.Context, issue string, group []supervise.Claim, round, pod, over string) {
	earlierWork := s.roundPodHoldsEarlierWork(ctx, issue, round)
	if launch, replaced := s.launchReplaced(issue, round); replaced {
		s.endRoundALaunchReplaced(ctx, issue, group, round, launch, earlierWork)
		return
	}
	if lost := lostClaims(group, round, earlierWork); len(lost) > 0 {
		s.podWentWithoutItsRound(ctx, issue, group, round, pod, lost)
		return
	}
	if unanswered := unansweredMembers(group, round); len(unanswered) > 0 {
		s.log.Info(podWentNoWorkerLine, "issue", issue, "round", round, "pod", pod, "ranNoWorkerInPod", namesOf(unanswered))
	} else {
		s.log.Info(over, "issue", issue, "round", round, "pod", pod)
	}
	s.endPodUpdates(issue, round)
}

type repositoryMove struct {
	from, to ghrepo.Repository
}

func (m repositoryMove) unread() bool {
	return !m.from.IsZero() && m.to.IsZero()
}

func (s *supervision) roundMove(ctx context.Context, issue string, built ghrepo.Repository) repositoryMove {
	recorded, read := s.recordedLeft(ctx, issue, built)
	if !read {
		return repositoryMove{from: built}
	}
	if recorded.IsZero() {
		return repositoryMove{}
	}
	return repositoryMove{from: built, to: recorded}
}

const (
	podWentOverLine     = "supervise: the pod this issue's update round was opened over is gone; the round is over"
	podNotThereOverLine = "supervise: the pod of this issue's update round is not there, and every claim of the round had answered; nothing was lost and the round is over"
	podWentNoWorkerLine = "supervise: the pod of this issue's update round is gone, and each member of the round that had not answered ran no worker in that pod; nothing was lost and the round is over"
	podWentLostLine     = "supervise: the pod of an open update round is gone; the roles that had not answered lost what they had not pushed"
)

func (s *supervision) roundKeptVolume(issue string, group []supervise.Claim, round string) bool {
	volumes, ok := s.runtime.(runtime.IssueVolumeReader)
	if !ok {
		return false
	}
	opened := roundOpenedAt(group, round)
	if opened == nil {
		return false
	}
	return volumes.IssueKeepsVolume(issue, *opened)
}

func (s *supervision) endRoundOverAGonePod(ctx context.Context, issue string, group []supervise.Claim, round, pod string) {
	if round == "" {
		s.log.Info("supervise: the pod this issue's claims record is not there, and no update round is open over it; nothing is decided of this issue",
			"issue", issue, "pod", pod)
		return
	}
	s.endRoundWhosePodWent(ctx, issue, s.noticeGroup(group), round, pod, podNotThereOverLine)
}

type podOpeningStep struct {
	pauseHeld        bool
	cacheWait        error
	repositoryUnread error
	reasons          string
	opened           bool
	held             podUpdateLimit
	heldSet          int
}

func (s *supervision) openPodUpdateUnderLimits(ctx context.Context, sweep *podUpdateSweep, issue string,
	told []supervise.Claim, pod, reasons string, repository ghrepo.Repository, clock roundClock) podOpeningStep {
	if clock.held() {
		return podOpeningStep{pauseHeld: true}
	}
	round := supervise.PodRound(pod)
	if inFlight, again := sweep.reposts(issue, round); again {
		s.openPodUpdate(ctx, issue, told, pod, inFlight.reasons, repository, clock)
		return podOpeningStep{reasons: inFlight.reasons}
	}
	if limit, set, held := sweep.holds(issue); held {
		return podOpeningStep{held: limit, heldSet: set}
	}
	if !controllerAskedRound(reasons) {
		if hold := s.podUpdateCacheWait(ctx, issue, repository, false); hold.holds() {
			return podOpeningStep{cacheWait: hold.wait, repositoryUnread: hold.unread}
		}
		delete(s.podOpeningHolds, issue)
	}
	opened := s.openPodUpdate(ctx, issue, told, pod, reasons, repository, clock)
	if opened {
		delete(s.podOpeningHolds, issue)
		s.recordPodUpdateOpening(sweep, issue, round, reasons, clock.now)
	}
	return podOpeningStep{reasons: reasons, opened: opened}
}

func (s *supervision) podUpdateCacheWait(ctx context.Context, issue string, repo ghrepo.Repository, confirm bool) cacheHold {
	caches, ok := s.runtime.(runtime.RepositoryCacheGate)
	if !ok {
		return cacheHold{}
	}
	if s.plan.recordedRepository != nil {
		recorded, err := s.plan.recordedRepository(ctx, issue)
		if err != nil {
			return cacheHold{unread: fmt.Errorf("read the replacement pod's repository: %w", err)}
		}
		if recorded != "" {
			repo, err = ghrepo.Parse("the replacement pod's repository", recorded)
			if err != nil {
				return cacheHold{unread: err}
			}
		}
	}
	if confirm {
		return cacheHold{wait: caches.CheckIssueRepositoryCache(ctx, issue, repo)}
	}
	return cacheHold{wait: caches.IssueRepositoryCacheWait(issue, repo)}
}

func (s *supervision) openPodUpdate(ctx context.Context, issue string, group []supervise.Claim, pod, reasons string,
	repository ghrepo.Repository, clock roundClock) bool {
	round := supervise.PodRound(pod)
	posted := postedClaims(group, round)
	reached := len(noticeClaims(group, round)) > 0
	s.askRound(ctx, issue, group, round, pod, clock)
	for _, c := range posted {
		s.supervisor.post(c.Token, supervise.PodUpdateOpen{Claim: c.Token, Round: round, Reasons: reasons, Repository: repository})
	}
	return reached
}

type updateStall struct {
	issue   string
	round   string
	pod     string
	reasons string
	waiting []record.UpdateWaiting
	reason  stallReason
	group   []supervise.Claim
}

type stallReason func() string

func fixedReason(why string) stallReason {
	return func() string { return why }
}

func reasonOver(held []supervise.Claim, words func(held []supervise.Claim) string) stallReason {
	return func() string { return words(held) }
}

func (s *supervision) tellUpdateStalled(ctx context.Context, stall updateStall) (done bool) {
	if roundTold(stall.group, stall.round) {
		return true
	}
	reason := stall.reason()
	if s.plan.enqueue == nil {
		s.log.Warn("supervise: an update round is held past its bound, and this deployment has no workflow to tell the controller through",
			"issue", stall.issue, "round", stall.round, "reason", reason)
		return true
	}
	written, err := s.plan.enqueue(ctx, stall.issue, record.ControllerNotice{
		Kind:   record.UpdateStalledNotice,
		Reason: reason,
		Update: &record.UpdateStalled{Round: stall.round, Pod: stall.pod, Reasons: stall.reasons, Waiting: stall.waiting},
	})
	if err != nil {
		if ctx.Err() == nil {
			s.log.Error("supervise: tell the controller that an update round is held past its bound; telling again at the next sweep",
				"issue", stall.issue, "round", stall.round, "error", err)
		}
		return false
	}
	if written {
		s.log.Warn("supervise: an update round is held past its bound; the controller is told",
			"issue", stall.issue, "round", stall.round, "pod", stall.pod, "reason", reason, "waiting", stall.waiting)
	} else {
		s.log.Warn("supervise: an update round is held past its bound; its issue is another project's, whose rows this daemon writes none of, so the controller is told nothing and this line is the whole of the telling",
			"issue", stall.issue, "round", stall.round, "pod", stall.pod, "reason", reason, "waiting", stall.waiting)
	}
	s.markUpdateTold(ctx, stall.group, stall.round)
	return true
}

func (s *supervision) markUpdateTold(ctx context.Context, group []supervise.Claim, round string) {
	for _, c := range group {
		if c.UpdateRound != round {
			continue
		}
		m, ok := s.supervisor.Machine(c.Token)
		if !ok {
			continue
		}
		if _, err := m.PodUpdateTold(ctx, round); err != nil && !errors.Is(err, supervise.ErrMachineBusy) && ctx.Err() == nil {
			s.log.Error("supervise: record that this claim's update round was told", "claim", c.Token, "round", round, "error", err)
		}
	}
}

func (s *supervision) askRound(ctx context.Context, issue string, group []supervise.Claim, round, pod string, clock roundClock) {
	var asking []supervise.Claim
	for _, c := range unaskedClaims(group, round, clock) {
		if !supervise.SaidReady(c.State) {
			continue
		}
		if _, ok := s.supervisor.Machine(c.Token); !ok {
			continue
		}
		asking = append(asking, c)
	}
	if len(asking) == 0 {
		return
	}
	if s.plan.enqueue == nil {
		s.log.Debug("supervise: this deployment has no outbox, so the update round's ask is published to no role",
			"issue", issue, "round", round, "roles", namesOf(asking))
		return
	}
	bound := clock.roundBound(group, round)
	if bound == nil {
		s.log.Error("supervise: no claim of this update round records when the round opened, so its ask has no end to state; the ask is published to no role",
			"issue", issue, "round", round, "roles", namesOf(asking))
		return
	}
	queued, err := s.supervisor.store.QueuedUpdateAsks(ctx, issue, round)
	if err != nil {
		if ctx.Err() == nil {
			s.log.Error("supervise: read the update round's asks still queued; asking again at the next sweep",
				"issue", issue, "round", round, "roles", namesOf(asking), "error", err)
		}
		return
	}
	asking = slices.DeleteFunc(asking, queued.Of)
	if len(asking) == 0 {
		return
	}
	if s.roundOver(issue, group, round) {
		return
	}
	unread := s.bootRoundUnread(group, round)
	terms := s.roundTerms(group, round)
	text := supervise.UpdateTask(round, terms, *bound)
	if unread {
		text = supervise.UnreadUpdateTask(round, terms, *bound)
	}
	rows := make([]record.OutboxPayload, len(asking))
	for i, c := range asking {
		rows[i] = record.UpdateAsk{Role: c.Role, Claim: intake.NamedClaim(c), Round: round, Pod: pod, Text: text}
	}
	written, err := s.plan.enqueue(ctx, issue, rows...)
	if err != nil {
		if ctx.Err() == nil {
			s.log.Error("supervise: enqueue the update round's ask to its roles; asking again at the next sweep",
				"issue", issue, "round", round, "roles", namesOf(asking), "error", err)
		}
		return
	}
	if !written {
		s.log.Debug("supervise: the update round's ask is published to no role: its issue is another project's, whose rows this daemon writes none of",
			"issue", issue, "round", round, "roles", namesOf(asking))
		return
	}
	enqueued := time.Now().UTC()
	opened := roundOpenedAt(group, round)
	for _, c := range asking {
		s.log.Info("supervise: pod update ask enqueued",
			"issue", issue, "round", round, "pod", pod, "claim", c.Token, "role", c.Role, "session", c.Session,
			"enqueuedAt", enqueued, "roundOpenedAt", opened.UTC(), "lastReady", c.LastReady.UTC())
	}
}

func unaskedClaims(group []supervise.Claim, round string, clock roundClock) []supervise.Claim {
	var asking []supervise.Claim
	for _, c := range group {
		if roundAsks(c, round, clock) && c.UpdateRound == round && c.UpdateTaskedAt == nil && !answered(c, round) {
			asking = append(asking, c)
		}
	}
	return asking
}

func (s *supervision) endPodUpdates(issue, round string) {
	s.forgetLaunchRound(issue, round)
	s.podUpdateEndedMu.Lock()
	defer s.podUpdateEndedMu.Unlock()
	if s.podUpdateEnded == nil {
		s.podUpdateEnded = map[string]string{}
	}
	s.podUpdateEnded[issue] = round
	for _, c := range s.machinesGroup(issue) {
		s.supervisor.post(c.Token, supervise.PodUpdateEnded{Claim: c.Token, Round: round})
	}
}

func (s *supervision) postRoundOpen(issue string, joining []supervise.Claim, open supervise.PodUpdateOpen) {
	if len(joining) == 0 {
		return
	}
	s.podUpdateEndedMu.Lock()
	defer s.podUpdateEndedMu.Unlock()
	if s.podUpdateEnded[issue] == open.Round {
		return
	}
	for _, c := range joining {
		open.Claim = c.Token
		s.supervisor.post(c.Token, open)
	}
	s.log.Info("supervise: claims started in the pod of an open update round join it",
		"issue", issue, "round", open.Round, "claims", namesOf(joining))
}

func (s *supervision) endedRounds(byIssue map[string][]supervise.Claim, prune bool) map[string]string {
	s.podUpdateEndedMu.Lock()
	defer s.podUpdateEndedMu.Unlock()
	ended := make(map[string]string, len(s.podUpdateEnded))
	for issue, round := range s.podUpdateEnded {
		if recordsRound(byIssue[issue], round) {
			ended[issue] = round
		} else if prune {
			delete(s.podUpdateEnded, issue)
		}
	}
	return ended
}

func (s *supervision) roundOver(issue string, group []supervise.Claim, round string) bool {
	if !recordsRound(group, round) {
		return true
	}
	s.podUpdateEndedMu.Lock()
	defer s.podUpdateEndedMu.Unlock()
	return s.podUpdateEnded[issue] == round
}

type podReading int

const (
	podUnread podReading = iota
	podRead
	podGone
	podPending
)

type podDrift struct {
	reasons      runtime.DriftReasons
	repository   ghrepo.Repository
	reading      podReading
	recordUnread bool
	plans        podPlanRoles
}

func (s *supervision) groupDrift(ctx context.Context, issue string, group []supervise.Claim, pod string, waiting []record.WaitingStart) podDrift {
	var reasons runtime.DriftReasons
	unread, pending := false, false
	for _, c := range group {
		loc := podLocator(c)
		if loc == nil {
			continue
		}
		drift, err := s.runtime.PodDrift(ctx, runtime.Known{Claim: c.Token, Locator: loc})
		switch {
		case errors.Is(err, runtime.ErrPodGone):
			return podDrift{reading: podGone}
		case errors.Is(err, runtime.ErrReadPending):
			pending = true
		case err != nil:
			if ctx.Err() != nil {
				return podDrift{reading: podUnread}
			}
			s.log.Error("supervise: read whether this issue's pod has drifted", "issue", issue, "claim", c.Token, "error", err)
			unread = true
		default:
			reasons = reasons.Union(drift...)
		}
	}
	if unread {
		return podDrift{reading: podUnread}
	}
	if pending {
		s.log.Info("supervise: the drift of this issue's pod waits on a read the runtime makes off the walk; nothing of its round is decided until that read lands, which asks for a walk",
			"issue", issue, "pod", pod)
		return podDrift{reading: podPending}
	}
	slotReasons, err := s.planSlotsDrift(ctx, issue, pod)
	if err != nil {
		if ctx.Err() == nil {
			s.log.Error("supervise: read whether this issue's pod lacks a slot of its plan", "issue", issue, "error", err)
		}
		return podDrift{reading: podUnread}
	}
	reasons = reasons.Union(slotReasons...)
	claimRoles := podClaimRoles(group)
	plans := s.readPodPlanRoles(ctx, issue, waiting, claimRoles)
	if err := plans.err(); err != nil && ctx.Err() == nil {
		s.log.Warn("supervise: read the plan's role of a start that waits on this issue's pod or of a claim on it; this sweep reads no reason that role decides, opens no round over drift that does not break and ends no round found open at the boot, and the next sweep reads the plan again",
			"issue", issue, "error", err)
	}
	reasons = reasons.Union(s.waitingStartDrift(issue, pod, waiting, plans)...)
	reasons = reasons.Union(reviewCommitsDrift(s.runtime, issue, pod, claimRoles, plans)...)
	reasons = reasons.Union(sha256ReviewHeadsDrift(s.runtime, issue, pod, group)...)
	merged, err := s.mergedHeadsDrift(ctx, issue, pod)
	if err != nil {
		if ctx.Err() == nil {
			s.log.Error("supervise: read the merged heads of this issue's record for its pod made below the workspace-merged-heads entry",
				"issue", issue, "pod", pod, "error", err)
		}
		return podDrift{reading: podUnread}
	}
	reasons = reasons.Union(merged...)
	repository, err := podRepository(ctx, s.runtime, slices.Values(group))
	if err != nil {
		if ctx.Err() == nil {
			s.log.Error("supervise: read the repository this issue's pod was built from", "issue", issue, "error", err)
		}
		return podDrift{reading: podUnread}
	}
	built, reason, read := s.repositoryDrift(ctx, issue, repository)
	if reason != "" {
		reasons = reasons.Union(runtime.DriftReason{Kind: runtime.DriftRepository, Text: reason})
	}
	return podDrift{reasons: reasons, repository: built, reading: podRead, recordUnread: !read, plans: plans}
}

func (s *supervision) planSlotsDrift(ctx context.Context, issue, podUID string) (runtime.DriftReasons, error) {
	slots, ok := s.runtime.(runtime.PlanSlotsDrift)
	if !ok {
		return nil, nil
	}
	return slots.PodSlotsDrift(ctx, issue, podUID)
}

func (s *supervision) startsWaitingForPod(ctx context.Context) (map[string][]record.WaitingStart, error) {
	return store.ReadOnly(ctx, s.supervisor.store.Pool(), "read the starts that wait for their issue's pod", func(ctx context.Context, tx pgx.Tx) (map[string][]record.WaitingStart, error) {
		return record.NewStore().StartsWaitingForPodSince(ctx, tx, s.cfg.Project)
	})
}

func (s *supervision) waitingStartDrift(issue, pod string, waiting []record.WaitingStart, plans podPlanRoles) runtime.DriftReasons {
	var reasons runtime.DriftReasons
	for _, start := range waiting {
		reasons = append(reasons, waitReasons(s.runtime, issue, pod, start, plans)...)
	}
	return reasons
}

func waitReasons(rt runtime.Runtime, issue, pod string, start record.WaitingStart, plans podPlanRoles) runtime.DriftReasons {
	lack := startPodLack(rt, issue, pod, start.Slot, start.Role, plans)
	var reasons runtime.DriftReasons
	if lack.Any() {
		judged, _ := plans.judged(start.Slot, start.Role)
		reasons = append(reasons, runtime.DriftReason{Kind: runtime.DriftRoles, Text: waitingStartReason(start.Slot, judged, start.Role, lack, pod)})
	}
	if reason, waits := reviewCommitsLack(rt, issue, pod, start.Role, plans); waits {
		reasons = append(reasons, reason)
	}
	return reasons
}

func reviewCommitsDrift(rt runtime.Runtime, issue, pod string, roles []claim.Role, plans podPlanRoles) runtime.DriftReasons {
	var reasons runtime.DriftReasons
	for _, role := range roles {
		if reason, waits := reviewCommitsLack(rt, issue, pod, role, plans); waits {
			reasons = reasons.Union(reason)
		}
	}
	return reasons
}

func reviewCommitsLack(rt runtime.Runtime, issue, pod string, role claim.Role, plans podPlanRoles) (runtime.DriftReason, bool) {
	podReviews, ok := rt.(runtime.IssuePodReviewCommits)
	if !ok || !plans.reviews[role] {
		return runtime.DriftReason{}, false
	}
	live, reason, lacks := podReviews.PodLacksReviewCommits(issue, role)
	return reason, lacks && live == pod
}

func sha256ReviewHeadsDrift(rt runtime.Runtime, issue, pod string, group []supervise.Claim) runtime.DriftReasons {
	var reasons runtime.DriftReasons
	for _, c := range group {
		if reason, waits := sha256ReviewHeadLack(rt, issue, pod, c); waits {
			reasons = reasons.Union(reason)
		}
	}
	return reasons
}

// sha256ReviewHeadLack says whether c's launch waits on pod because it reviews a SHA-256
// repository's 64-digit head and the pod's role-init cannot prepare one (the sandbox's
// reviewRoleAwaitsCommits refuses that launch until a round replaces the pod).
func sha256ReviewHeadLack(rt runtime.Runtime, issue, pod string, c supervise.Claim) (runtime.DriftReason, bool) {
	heads, ok := rt.(runtime.IssuePodSHA256ReviewHeads)
	if !ok || pod == "" || c.Locator != nil || podOf(c.AwaitsPod) != pod || len(c.ReviewLaunchHead) != 64 || !commitid.Valid(c.ReviewLaunchHead) {
		return runtime.DriftReason{}, false
	}
	live, reason, lacks := heads.PodLacksSHA256ReviewHeads(issue)
	return reason, lacks && live == pod
}

type podPlanRoles struct {
	planned map[claim.Role]bool
	unread  map[claim.Role]bool
	reviews map[claim.Role]bool
	errs    []error
}

func (p podPlanRoles) judged(slot claim.Agent, role claim.Role) (judged claim.Role, read bool) {
	if !runtime.OtherSlot(slot, role) {
		return role, true
	}
	return runtime.JudgedRole(p.planned[role], slot, role), !p.unread[role]
}

func (p podPlanRoles) err() error {
	return errors.Join(p.errs...)
}

func (s *supervision) readPodPlanRoles(ctx context.Context, issue string, waiting []record.WaitingStart, claims []claim.Role) podPlanRoles {
	plans := podPlanRoles{planned: map[claim.Role]bool{}, unread: map[claim.Role]bool{}, reviews: map[claim.Role]bool{}}
	podReviews, _ := s.runtime.(runtime.IssuePodReviewCommits)
	var deployment *stepplan.Deployment
	read := func(role claim.Role, otherSlot bool) {
		if _, asked := plans.planned[role]; asked || plans.unread[role] {
			return
		}
		gap := false
		if podReviews != nil {
			_, _, gap = podReviews.PodLacksReviewCommits(issue, role)
		}
		if !otherSlot && !gap {
			return
		}
		row, found, err := s.planRole.of(ctx, issue, role)
		if err != nil {
			plans.unread[role] = true
			plans.errs = append(plans.errs, fmt.Errorf("read whether the plan of %s defines the role %s: %w", issue, role, err))
			return
		}
		plans.planned[role] = found
		if !gap {
			return
		}
		var planned *stepplan.PlanRole
		if found {
			defined := row.PlanRole()
			planned = &defined
		}
		if deployment == nil {
			d := s.cfg.Deployment()
			deployment = &d
		}
		plans.reviews[role] = deployment.ReviewsRecordedHead(role, planned)
	}
	for _, w := range waiting {
		read(w.Role, runtime.OtherSlot(w.Slot, w.Role))
	}
	for _, role := range claims {
		read(role, false)
	}
	return plans
}

func startPodLack(rt any, issue, pod string, slot claim.Agent, role claim.Role, plans podPlanRoles) runtime.PodLack {
	if pod == "" {
		return runtime.PodLack{}
	}
	if podRoles, ok := rt.(runtime.IssuePodRoles); ok {
		if judged, read := plans.judged(slot, role); read {
			if live, names := podRoles.PodLacks(issue, slot, judged); live == pod {
				return runtime.JudgedLack(names, judged, role)
			}
		}
	}
	return runtime.PodLack{}
}

func waitBegan(rt runtime.Runtime, issue, pod string, group []supervise.Claim, waiting []record.WaitingStart, plans podPlanRoles, holds reviewHolds) time.Time {
	var oldest time.Time
	older := func(at time.Time) {
		if !at.IsZero() && (oldest.IsZero() || at.Before(oldest)) {
			oldest = at
		}
	}
	for _, start := range waiting {
		if len(waitReasons(rt, issue, pod, start, plans)) > 0 {
			older(start.Since)
		}
	}
	for _, c := range group {
		if c.Locator != nil {
			if _, waits := reviewCommitsLack(rt, issue, pod, c.Role, plans); waits && podOf(c.Locator) == pod {
				older(holds[c.Token])
			}
			continue
		}
		if podOf(c.AwaitsPod) != pod {
			continue
		}
		waits := startPodLack(rt, issue, pod, c.Slot(), c.Role, podPlanRoles{}).Any()
		if !waits {
			_, waits = reviewCommitsLack(rt, issue, pod, c.Role, plans)
		}
		if !waits {
			_, waits = sha256ReviewHeadLack(rt, issue, pod, c)
		}
		if waits {
			older(c.AwaitsPodSince)
		}
	}
	return oldest
}

func waitingStartReason(slot claim.Agent, judged, stepRole claim.Role, lack runtime.PodLack, pod string) string {
	return "start of " + string(judged) + " waits for pod " + pod + ", built without " + lack.Names(slot, stepRole)
}

func (s *supervision) mergedHeadsDrift(ctx context.Context, issue, pod string) (runtime.DriftReasons, error) {
	reader, ok := s.runtime.(runtime.IssuePodMergedHeads)
	if !ok || pod == "" {
		return nil, nil
	}
	if live, lacks := reader.PodLacksMergedHeads(issue); !lacks || live != pod {
		return nil, nil
	}
	heads, err := s.supervisor.store.MergedHeads(ctx, s.plan.project, issue)
	if err != nil || len(heads) == 0 {
		return nil, err
	}
	return runtime.DriftReasons{{Kind: runtime.DriftMergedHeads, Text: mergedHeadsReason(pod, len(heads))}}, nil
}

func mergedHeadsReason(pod string, heads int) string {
	return fmt.Sprintf("pod %s was made before workspace-merged-heads (contract %d), and the issue's record names %d merged head(s)",
		pod, api.DaemonAPIWorkspaceMergedHeads(), heads)
}

func (s *supervision) repositoryDrift(ctx context.Context, issue, pod string) (ghrepo.Repository, string, bool) {
	built := s.parsePodRepository(issue, pod)
	if built.IsZero() {
		return ghrepo.Repository{}, "", true
	}
	recorded, read := s.recordedLeft(ctx, issue, built)
	if recorded.IsZero() {
		return built, "", read
	}
	return built, repositoryReason(built, recorded), true
}

func (s *supervision) parsePodRepository(issue, pod string) ghrepo.Repository {
	if pod == "" {
		return ghrepo.Repository{}
	}
	built, err := ghrepo.Parse("the repository this issue's pod was built from", pod)
	if err != nil {
		s.log.Error("supervise: the repository this issue's pod names is no repository; the pod is read as built from none",
			"issue", issue, "error", err)
		return ghrepo.Repository{}
	}
	return built
}

func (s *supervision) recordedLeft(ctx context.Context, issue string, pod ghrepo.Repository) (left ghrepo.Repository, read bool) {
	if pod.IsZero() || s.plan.recordedRepository == nil {
		return ghrepo.Repository{}, true
	}
	recorded, err := s.plan.recordedRepository(ctx, issue)
	if err != nil {
		if ctx.Err() == nil {
			s.log.Error("supervise: read the repository this issue's record holds", "issue", issue, "pod", pod.String(), "error", err)
		}
		return ghrepo.Repository{}, false
	}
	if !s.plan.repositories.left(pod.String(), recorded) {
		return ghrepo.Repository{}, true
	}
	left, err = ghrepo.Parse("the repository this issue's record holds", recorded)
	if err != nil {
		s.log.Error("supervise: the repository this issue's record holds is no repository; it is read as unknown",
			"issue", issue, "pod", pod.String(), "error", err)
		return ghrepo.Repository{}, false
	}
	return left, true
}

func repositoryReason(pod, recorded ghrepo.Repository) string {
	return "repository " + pod.String() + ", now " + recorded.String()
}

func recordedRepositoryOf(read func(ctx context.Context, key string) (*record.Issue, error)) func(context.Context, string) (string, error) {
	return func(ctx context.Context, issue string) (string, error) {
		recorded, err := read(ctx, issue)
		if err != nil || recorded == nil {
			return "", err
		}
		return recorded.Repo, nil
	}
}

func groupPod(group []supervise.Claim) (string, bool) {
	pod := ""
	for _, c := range group {
		found := podOf(podLocator(c))
		if found == "" {
			continue
		}
		if pod != "" && pod != found {
			return "", true
		}
		pod = found
	}
	return pod, false
}

func podOf(locator *runtime.Locator) string {
	if locator == nil || locator.Sandbox == nil {
		return ""
	}
	return locator.Sandbox.PodUID
}

func podLocator(c supervise.Claim) *runtime.Locator {
	if c.Locator != nil {
		return c.Locator
	}
	return c.AwaitsPod
}

func awaitsRoundPod(c supervise.Claim, round string) bool {
	return c.Locator == nil && c.AwaitsPod != nil && supervise.PodRound(podOf(c.AwaitsPod)) == round
}

func inRoundPod(c supervise.Claim, round string) bool {
	return c.Locator != nil && supervise.PodRound(podOf(c.Locator)) == round
}

func openPodRound(group []supervise.Claim) string {
	for _, c := range group {
		if c.InPodRound() {
			return c.UpdateRound
		}
	}
	return ""
}

type podOwnership int

const (
	walkOwnsNoPod podOwnership = iota
	walkOwnsSplitPods
	walkOwnsRecordedPod
	walkOwnsPodlessRound
	walkOwnsHeldPod
)

func walkOwnsPod(group []supervise.Claim, held bool) (podOwnership, string) {
	pod, split := groupPod(group)
	switch {
	case split:
		return walkOwnsSplitPods, ""
	case pod != "":
		return walkOwnsRecordedPod, pod
	case openPodRound(group) != "":
		return walkOwnsPodlessRound, ""
	case held:
		return walkOwnsHeldPod, ""
	}
	return walkOwnsNoPod, ""
}

func roundReasons(group []supervise.Claim, round string) string {
	for _, c := range group {
		if c.UpdateRound == round && c.UpdateReasons != "" {
			return c.UpdateReasons
		}
	}
	return ""
}

func roundRepository(group []supervise.Claim, round string) ghrepo.Repository {
	for _, c := range group {
		if c.UpdateRound == round && !c.UpdateRepository.IsZero() {
			return c.UpdateRepository
		}
	}
	return ghrepo.Repository{}
}

func roundOpenedAt(group []supervise.Claim, round string) *time.Time {
	var opened *time.Time
	for _, c := range group {
		if c.UpdateRound != round || c.UpdateOpenedAt == nil {
			continue
		}
		if opened == nil || c.UpdateOpenedAt.Before(*opened) {
			opened = c.UpdateOpenedAt
		}
	}
	return opened
}

func answered(c supervise.Claim, round string) bool {
	return c.UpdateRound == round && c.UpdateSignalledAt != nil
}

func answeredClaims(group []supervise.Claim, round string, clock roundClock) []supervise.Claim {
	var of []supervise.Claim
	for _, c := range group {
		if roundAsks(c, round, clock) && answered(c, round) {
			of = append(of, c)
		}
	}
	return of
}

func heldClaims(group []supervise.Claim, round string, clock roundClock) []supervise.Claim {
	var held []supervise.Claim
	for _, c := range group {
		if roundAsks(c, round, clock) && c.RuleHolds() {
			held = append(held, c)
		}
	}
	return held
}

func roundTold(group []supervise.Claim, round string) bool {
	return slices.ContainsFunc(group, func(c supervise.Claim) bool { return c.UpdateRound == round && c.UpdateToldAt != nil })
}

func sessionClaims(group []supervise.Claim) []supervise.Claim {
	var sessions []supervise.Claim
	for _, c := range group {
		if c.Session != "" {
			sessions = append(sessions, c)
		}
	}
	return sessions
}

func postedClaims(group []supervise.Claim, round string) []supervise.Claim {
	var posted []supervise.Claim
	for _, c := range group {
		if c.Session != "" || awaitsRoundPod(c, round) {
			posted = append(posted, c)
		}
	}
	return posted
}

func waitingClaims(group []supervise.Claim, round string, clock roundClock) []supervise.Claim {
	var waiting []supervise.Claim
	for _, c := range group {
		if awaitsAnswer(c, round, clock) {
			waiting = append(waiting, c)
		}
	}
	return waiting
}

func unansweredClaims(group []supervise.Claim, round string, clock roundClock) []supervise.Claim {
	var of []supervise.Claim
	for _, c := range group {
		if awaitsAnswer(c, round, clock) || clock.holds.owes(c, round) {
			of = append(of, c)
		}
	}
	return of
}

func awaitsAnswer(c supervise.Claim, round string, clock roundClock) bool {
	return roundAsks(c, round, clock) && !answered(c, round) && !awaitsRoundPod(c, round)
}

func roundAsks(c supervise.Claim, round string, clock roundClock) bool {
	return c.Session != "" && c.State != supervise.StateFailed && c.State != supervise.StateRetired &&
		!c.LeftPodRound(round) && !clock.passesOver(c, round)
}

func noticeClaims(group []supervise.Claim, round string) []supervise.Claim {
	var of []supervise.Claim
	for _, c := range postedClaims(group, round) {
		if c.State != supervise.StateFailed {
			of = append(of, c)
		}
	}
	return of
}

func notWaitedFor(group []supervise.Claim, round string, clock roundClock, earlierWork bool) []supervise.Claim {
	var of []supervise.Claim
	for _, c := range sessionClaims(group) {
		if notWaitedForClaim(c, round, clock, earlierWork) {
			of = append(of, c)
		}
	}
	return of
}

func notWaitedForClaim(c supervise.Claim, round string, clock roundClock, earlierWork bool) bool {
	return !roundAsks(c, round, clock) && !c.LeftPodRound(round) && !answered(c, round) && workOnRoundPod(c, round, earlierWork)
}

func memberOf(c supervise.Claim, round string) bool {
	return c.UpdateRound == round
}

func withoutRound(group []supervise.Claim, round string) []supervise.Claim {
	if round == "" || !recordsRound(group, round) {
		return group
	}
	ended := slices.Clone(group)
	for i := range ended {
		if memberOf(ended[i], round) {
			ended[i].UpdateRound = ""
		}
	}
	return ended
}

func lostClaims(group []supervise.Claim, round string, earlierWork bool) []supervise.Claim {
	var lost []supervise.Claim
	for _, c := range group {
		if lostClaim(c, round, earlierWork) {
			lost = append(lost, c)
		}
	}
	return lost
}

func lostClaim(c supervise.Claim, round string, earlierWork bool) bool {
	return unansweredMember(c, round) && workOnRoundPod(c, round, earlierWork)
}

func unansweredMember(c supervise.Claim, round string) bool {
	return memberOf(c, round) && !answered(c, round)
}

func unansweredMembers(group []supervise.Claim, round string) []supervise.Claim {
	var unanswered []supervise.Claim
	for _, c := range group {
		if unansweredMember(c, round) {
			unanswered = append(unanswered, c)
		}
	}
	return unanswered
}

func workOnRoundPod(c supervise.Claim, round string, earlierWork bool) bool {
	return c.RegisteredPods.Unknown || (earlierWork && (c.Session != "" || len(c.RegisteredPods.Pods) > 0)) ||
		slices.ContainsFunc(c.RegisteredPods.Pods, func(pod string) bool { return supervise.PodRound(pod) == round })
}

func (s *supervision) roundPodHoldsEarlierWork(ctx context.Context, issue, round string) bool {
	pod := strings.TrimPrefix(round, supervise.PodRoundPrefix)
	holds, err := s.supervisor.store.PodHoldsEarlierWork(ctx, issue, pod)
	if err != nil {
		if ctx.Err() == nil {
			s.log.Error("supervise: read whether the disk of this update round's pod holds work from before the pod; the round's end names every member with a session or a pod that had not answered",
				"issue", issue, "round", round, "pod", pod, "error", err)
		}
		return true
	}
	return holds
}

func lostWaitingClaims(group []supervise.Claim, round string, earlierWork bool) []supervise.Claim {
	var waiting []supervise.Claim
	for _, c := range group {
		if lostWaitingClaim(c, round, earlierWork) {
			waiting = append(waiting, c)
		}
	}
	return waiting
}

func lostWaitingClaim(c supervise.Claim, round string, earlierWork bool) bool {
	return lostClaim(c, round, earlierWork) && awaitsRoundPod(c, round)
}

func notAskedToPush(group []supervise.Claim, round string, clock roundClock, earlierWork bool) []supervise.Claim {
	var of []supervise.Claim
	for _, c := range group {
		if (c.Session != "" && notWaitedForClaim(c, round, clock, earlierWork)) || lostWaitingClaim(c, round, earlierWork) {
			of = append(of, c)
		}
	}
	return of
}

func unwaitedOnThePod(group []supervise.Claim, round string, earlierWork bool) []supervise.Claim {
	var unwaited []supervise.Claim
	for _, c := range noticeClaims(group, round) {
		if !answered(c, round) && awaitsRoundPod(c, round) && workOnRoundPod(c, round, earlierWork) {
			unwaited = append(unwaited, c)
		}
	}
	return unwaited
}

func workingClaims(group []supervise.Claim) []string {
	var working []string
	for i := range group {
		c := &group[i]
		if c.State == supervise.StateWorking {
			working = append(working, roundClaimName(c.Role, c.Token))
		}
	}
	return working
}

type backgroundHold struct {
	running    map[string][]string
	unreported []string
}

func (h backgroundHold) holds() bool {
	return len(h.running) > 0 || len(h.unreported) > 0
}

func (h backgroundHold) attributes() []any {
	var attributes []any
	if len(h.running) > 0 {
		attributes = append(attributes, "background", h.running)
	}
	if len(h.unreported) > 0 {
		attributes = append(attributes, "unreported", h.unreported)
	}
	return attributes
}

func (h backgroundHold) refusal() string {
	named := make([]string, 0, len(h.running)+len(h.unreported))
	for _, label := range slices.Sorted(maps.Keys(h.running)) {
		named = append(named, fmt.Sprintf("%s reports background work (%s)", label, strings.Join(h.running[label], ", ")))
	}
	for _, label := range h.unreported {
		named = append(named, label+" has sent no report since its last turn")
	}
	return strings.Join(named, "; ")
}

func backgroundClaims(group []supervise.Claim, round string) backgroundHold {
	var hold backgroundHold
	for _, c := range group {
		if !inRoundPod(c, round) || reportWaivedByProcessEnd(c) {
			continue
		}
		hold.weigh(c)
	}
	return hold
}

func reportWaivedByProcessEnd(c supervise.Claim) bool {
	ended := c.ProcessEndedAt()
	return !c.Gone() && !ended.IsZero() && !c.LastTurnStart.After(ended) &&
		claim.ReadSessionWork(c.ActivityAt, c.LastTurnStart, c.ActivityBackground) == claim.WorkUnreported
}

func (h *backgroundHold) weigh(c supervise.Claim) {
	if c.Gone() {
		return
	}
	switch claim.ReadSessionWork(c.ActivityAt, c.LastTurnStart, c.ActivityBackground) {
	case claim.WorkRunning:
		if h.running == nil {
			h.running = map[string][]string{}
		}
		h.running[roundClaimName(c.Role, c.Token)] = c.ActivityKinds
	case claim.WorkUnreported:
		h.unreported = append(h.unreported, roundClaimName(c.Role, c.Token))
	case claim.WorkSettled:
	}
}

func podProcess(group []supervise.Claim, round string) (supervise.Claim, bool) {
	for _, c := range group {
		if inRoundPod(c, round) {
			return c, true
		}
	}
	for _, c := range group {
		if awaitsRoundPod(c, round) {
			return c, true
		}
	}
	return supervise.Claim{}, false
}

func podKnown(c supervise.Claim) runtime.Known {
	return runtime.Known{Claim: c.Token, Locator: podLocator(c)}
}

func holdsUnansweredAsk(c supervise.Claim, round string) bool {
	return c.UpdateRound == round && c.UpdateTaskedAt != nil && !answered(c, round) && !c.LeftPodRound(round)
}

func waitingOf(round string, claims []supervise.Claim) []record.UpdateWaiting {
	waiting := make([]record.UpdateWaiting, len(claims))
	for i, c := range claims {
		waiting[i] = record.UpdateWaiting{
			Claim: string(c.Token), Role: c.Role, State: string(c.State),
			Answered: answered(c, round),
		}
	}
	return waiting
}

func namesOf(claims []supervise.Claim) []string {
	names := make([]string, len(claims))
	for i := range claims {
		c := &claims[i]
		names[i] = roundClaimName(c.Role, c.Token)
	}
	return names
}

func roundClaimName(role claim.Role, token claim.Token) string {
	return string(role) + " " + string(token)
}

func roleStates(claims []supervise.Claim) string {
	named := make([]string, len(claims))
	for i := range claims {
		c := &claims[i]
		named[i] = roundClaimName(c.Role, c.Token) + " (" + string(c.State) + ")"
	}
	return strings.Join(named, ", ")
}

func roundOpenedFor(reasons string) string {
	if reasons == "" {
		return "The daemon did not record why."
	}
	return "The reasons were: " + reasons + "."
}

func podWentMessage(issue, round, reasons string, lost []supervise.Claim, kept bool, moved repositoryMove) string {
	disk := "The pod's disk went with the pod. Work that these roles did not push is lost."
	if kept {
		disk = "The pod's disk is a kept volume, and the volume is still there. " +
			keptDiskMessage(issue, "Work that these roles did not push", moved)
	}
	return fmt.Sprintf(`The pod that ran this issue's roles is gone. The daemon opened an update round over that pod (%s). %s The pod went before the round was over.

These roles did not answer the update round before the pod went: %s. %s

The daemon starts each role again, in the same session, on a new pod. %s`,
		round, roundOpenedFor(reasons), roleStates(lost), disk, pushedWorkMessage(moved))
}

func pushedWorkMessage(moved repositoryMove) string {
	switch {
	case moved == (repositoryMove{}):
		return "Each role must read its issue branch at origin to see the work that it pushed."
	case moved.unread():
		return fmt.Sprintf("Work that each role pushed before the pod went "+
			"is on the issue branch of the repository `%[1]s`. "+
			"The daemon could not read the repository that this issue's record holds now. "+
			"It does not know which repository is origin in the new pod. "+
			"To see that work, each role must read the issue branch of the repository `%[1]s`.",
			moved.from)
	}
	return fmt.Sprintf("Work that each role pushed before the pod went "+
		"is on the issue branch of the repository `%[1]s`. "+
		"In the new pod, origin is the repository `%[2]s`. "+
		"To see that work, each role must read the issue branch of the repository `%[1]s`.",
		moved.from, moved.to)
}

func podOrigin(moved repositoryMove) string {
	if moved == (repositoryMove{}) {
		return "at origin"
	}
	return fmt.Sprintf("of the repository `%s`", moved.from)
}

func keptDiskMessage(issue, unpushed string, moved repositoryMove) string {
	if moved != (repositoryMove{}) {
		if old, err := sandbox.WorkspaceDir(moved.from, issue); err == nil {
			if moved.unread() {
				return fmt.Sprintf("%[3]s is on that volume, "+
					"in the workspace of `%[1]s` at `%[2]s`. "+
					"The next pod of this issue mounts the volume. "+
					"If that pod makes a workspace of a different repository, "+
					"read that work at `%[2]s` in that pod. "+
					"Put that work on the issue branch in the new workspace. "+
					"Then push the issue branch.",
					moved.from, old, unpushed)
			}
			return fmt.Sprintf("This issue moved from the repository `%[1]s` "+
				"to the repository `%[2]s`. "+
				"%[4]s is on that volume, "+
				"in the workspace of `%[1]s` at `%[3]s`. "+
				"The next pod of this issue mounts the volume. "+
				"That pod makes a new workspace of `%[2]s`. "+
				"Every role works in that new workspace. "+
				"No role works in the workspace of `%[1]s` again. "+
				"To keep that work, read it at `%[3]s` in the next pod. "+
				"Put that work on the issue branch in the new workspace. "+
				"Then push the issue branch.",
				moved.from, moved.to, old, unpushed)
		}
	}
	return unpushed + " is on that volume. The next pod of this issue mounts the volume."
}
