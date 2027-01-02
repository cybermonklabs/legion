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
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/rolestart"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func (s *supervision) reconcilePodUpdates(ctx context.Context, claims []supervise.Claim) {
	for _, replace := range s.walkPodUpdates(ctx, claims) {
		if ctx.Err() != nil {
			return
		}
		if replace.by == viaIssue {
			s.replaceIssuePodForRound(ctx, replace)
		} else {
			s.replacePodForRound(ctx, replace)
		}
	}
}

func (s *supervision) walkPodUpdates(ctx context.Context, claims []supervise.Claim) []podReplacement {
	issues, byIssue := s.supervisor.podUpdateGroups(claims)
	turn := s.podUpdateWalkTurn()
	turn <- struct{}{}
	defer func() { <-turn }()
	now := s.plan.clock.Now()
	unfinished, err := s.finishReplacements(ctx, claims)
	if err != nil {
		if ctx.Err() == nil {
			s.log.Error("supervise: read the records of the replacements of issue pods; no update round is decided this sweep",
				"error", err)
		}
		return nil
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
	sweep.roomWaits, sweep.roomErr = s.clusterRoomWaits()
	sweep.roomRequests, err = s.podRoomRequests(ctx)
	if err != nil {
		s.log.Warn("supervise: cannot read the update rounds withdrawn for cluster room", "error", err)
		return nil
	}
	for issue, requests := range sweep.roomRequests {
		if len(byIssue[issue]) == 0 {
			s.requestedRoomPod(ctx, issue, requests)
		}
	}
	s.forgetLaunchRounds(byIssue)
	s.reviewRolePods.keepOnly(byIssue)
	s.forgetBootRounds(byIssue)
	var replacements []podReplacement
	for _, issue := range issues {
		if ctx.Err() != nil {
			return nil
		}
		if unfinished[issue] {
			s.log.Info("supervise: the record of a replacement of this issue's pod stands unfinished; no update round of the issue is decided this sweep",
				"issue", issue)
			continue
		}
		raw := byIssue[issue]
		if round := openPodRound(raw); round != "" {
			if withdrawn, err := s.recoverRoomWithdrawal(ctx, issue, round, raw); withdrawn || err != nil {
				if err != nil {
					s.log.Warn("supervise: cannot read whether the update round was withdrawn", "issue", issue, "round", round, "error", err)
				}
				continue
			}
		}
		group := sweep.asEnded(issue, raw)
		round := openPodRound(group)
		if _, err := s.plan.codexIssues.admitted(ctx, issue); err != nil {
			var mismatch *codexAdmissionMismatch
			if round != "" && errors.As(err, &mismatch) {
				s.settleBlockedPodRound(ctx, issue, group, round, podDeparture{mismatch: mismatch})
			} else {
				s.log.Warn("supervise: the issue's scoped Codex admission holds its pod update", "issue", issue, "error", err)
			}
			continue
		}
		if round != "" {
			pod := supervise.PodOfRound(round)
			if reason := s.sweptRoundVolumeBlock(issue, pod, group, round, now); reason != "" {
				s.settleBlockedPodRound(ctx, issue, group, round, podDeparture{diskBlocked: reason})
				continue
			}
		}
		if replace := s.reconcileIssuePodUpdate(ctx, issue, byIssue[issue], waiting[issue], &sweep, s.roundClockAt(now)); replace != nil {
			replacements = append(replacements, *replace)
		}
	}
	if len(sweep.waiting) > 0 {
		s.log.Info("supervise: these drifted issues wait for an update round under this project's limits",
			"waiting", sweep.held())
	}
	s.recordPodUpdateSweep(issues, byIssue, sweep)
	return replacements
}

func (s *supervision) podUpdateWalkTurn() chan struct{} {
	s.podUpdateWalkOnce.Do(func() { s.podUpdateWalk = make(chan struct{}, 1) })
	return s.podUpdateWalk
}

func (s *supervisor) podUpdateGroups(claims []supervise.Claim) ([]string, map[string][]supervise.Claim) {
	byIssue := map[string][]supervise.Claim{}
	var issues []string
	for _, c := range claims {
		if c.Issue == "" {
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
		forgetLeftPods(group)
	}
	slices.Sort(issues)
	return issues, byIssue
}

func (s *supervision) reconcileIssuePodUpdate(ctx context.Context, issue string, group []supervise.Claim, waiting []record.WaitingStart, sweep *podUpdateSweep, clock roundClock) *podReplacement {
	if len(sweep.ended[issue]) != 0 {
		group = sweep.asEnded(issue, group)
		if openPodRound(group) == "" {
			return nil
		}
	}
	open := openPodRound(group)
	if open != "" && roundReasons(group, open) == startupPodUpdateReasons {
		if rt, ok := s.runtime.(startupPodRuntime); ok {
			_, err := rt.StartupPodFailed(ctx, issue, supervise.PodOfRound(open))
			if errors.Is(err, runtime.ErrStartupPodRecovered) {
				s.endPodUpdateKeepingPod(ctx, issue, open, group)
				return nil
			}
		}
	}
	if open != "" && sweep.roomWaits == 0 {
		pod := supervise.PodOfRound(open)
		if err := s.requireRoundStops(ctx, issue, pod); err != nil {
			s.log.Info("supervise: the pod of this update round is held until its stops are confirmed",
				"issue", issue, "round", open, "pod", pod, "unconfirmedStop", err)
			return nil
		}
	}
	requests := sweep.roomRequests[issue]
	requestedPod, read := s.requestedRoomPod(ctx, issue, requests)
	ownership, pod := walkOwnsPod(group)
	if open == "" && ownership != walkOwnsSplitPods {
		request := requestedPod
		if request == "" && !read && slices.Contains(requests, pod) {
			request = pod
		}
		if request != "" && s.reopenWithdrawnStartup(ctx, sweep, issue, group, request, read, clock) {
			return nil
		}
	}
	switch ownership {
	case walkOwnsNoPod:
		if requestedPod == "" {
			return nil
		}
		told := s.noticeGroup(group)
		if len(noticeClaims(told, supervise.PodRound(requestedPod))) == 0 &&
			slices.ContainsFunc(told, func(c supervise.Claim) bool { return supervise.IsGone(c.State) }) {
			if err := s.reportPodUpdateRequestWaitingForWorker(ctx, issue, requestedPod, clock.now); err != nil {
				s.log.Warn("supervise: cannot queue the controller's notice of an update request that waits for a worker",
					"issue", issue, "pod", requestedPod, "error", err)
			}
			return nil
		}
		step := s.openPodUpdateUnderLimits(ctx, sweep, issue, told, requestedPod, requestedPodUpdateReasons, ghrepo.Repository{}, clock)
		if step.roomErr != nil {
			s.log.Warn("supervise: cannot read whether the cluster has room for a requested pod update", "issue", issue, "pod", requestedPod, "error", step.roomErr)
		}
		return nil
	case walkOwnsSplitPods:
		s.log.Info("supervise: the claims of this issue run in two pods; their update round waits for the replacement in flight",
			"issue", issue)
		s.endWaitsOnLeftPod(ctx, issue, group)
		return nil
	case walkOwnsPodlessRound:
		return s.podlessRound(ctx, issue, group, open, waiting, clock)
	case walkOwnsRecordedPod:
	default:
		s.log.Error("supervise: walkOwnsPod answered a way of owning a pod the walk has no case for; the walk decides nothing for this issue",
			"issue", issue, "ownership", int(ownership))
		return nil
	}
	round := supervise.PodRound(pod)
	if open != "" && supervise.PodOfRound(open) != pod {
		s.endRoundWhosePodWent(ctx, issue, group, open, pod, podWentOverLine, podDeparture{})
		return nil
	}
	if open != "" && roundReasons(group, open) == startupPodUpdateReasons {
		s.endPodUpdateKeepingPod(ctx, issue, open, group)
		return nil
	}
	drift := s.groupDrift(ctx, issue, group, pod, waiting)
	if drift.reading == podGone {
		s.endRoundOverAGonePod(ctx, issue, group, open, pod)
		return nil
	}
	if drift.reading == podRead && (drift.recordUnread || drift.plans.err() != nil) && !drift.reasons.OpensRound() && open != "" && s.bootRoundUnread(group, open) {
		drift.reading = podUnread
	}
	if drift.reading != podRead {
		return nil
	}
	requested := requestedPod == pod || !read && slices.Contains(requests, pod)
	if open != "" && s.bootRoundUnread(group, open) {
		if !drift.reasons.OpensRound() {
			s.endRoundOverDrainingDrift(ctx, issue, group, open, pod, drift.reasons)
			return nil
		}
		s.restateRoundReasons(issue, group, open, drift.reasons)
		s.takeBootRound(wireRoundOf(group, open))
	}
	if open == "" && !requested && !drift.reasons.OpensRound() {
		return nil
	}
	holds := s.reviewRolePods.held(issue, pod)
	began := waitBegan(s.runtime, issue, pod, group, waiting, drift.plans, holds)
	awaited := !began.IsZero() || len(roundPodWaiters(group, round)) > 0
	if open == "" && !requested && !awaited && !slices.Contains(drift.reasons.Kinds(), runtime.DriftRepository) {
		return nil
	}
	if open == "" && !requested && !drift.reasons.Breaks() && drift.plans.err() != nil {
		return nil
	}
	terms := drift.reasons.String()
	if requested {
		terms = requestedPodUpdateReasons
	}
	told := s.noticeGroup(group)
	if open != "" {
		terms, repository := s.roundTerms(group, open), roundRepository(group, open)
		if replace, decided := s.completePodUpdate(ctx, issue, group, told, open, pod, terms, clock); decided {
			return replace
		}
		s.openPodUpdate(told, open, wireRoundOf(group, open), terms, repository)
		return nil
	}
	switch step := s.openPodUpdateUnderLimits(ctx, sweep, issue, told, pod, terms, drift.repository, clock); {
	case step.pauseHeld:
		s.log.Info("supervise: the project is paused; no update round opens over this drifted issue's pod until the resume",
			"issue", issue, "pod", pod, "kinds", drift.reasons.Kinds(), "reasons", terms)
	case step.roomErr != nil:
		s.log.Warn("supervise: cannot read whether the cluster has room; no update round opens", "issue", issue, "pod", pod, "error", step.roomErr)
	case step.diskBlocked != "":
		s.log.Info("supervise: kept the pod and volume. Its update round cannot open until the disk configuration is compatible",
			"issue", issue, "pod", pod, "reason", step.diskBlocked)
	case step.repositoryUnread != nil:
		s.log.Info("supervise: no update round opens while the replacement's repository is unread",
			"issue", issue, "round", round, "pod", pod, "error", step.repositoryUnread)
	case step.cacheWait != nil:
		s.log.Info("supervise: the pod update round waits for the replacement repository cache before opening",
			"issue", issue, "round", round, "pod", pod, "reason", step.cacheWait)
	case step.held != "":
		s.logLimitHeldWait(issue, pod, group, waiting, drift.plans, holds, step.held, step.heldSet, clock.now)
	case step.opened:
		s.log.Info(roundOpensLine, "issue", issue, "round", step.round, "pod", pod, "kinds", drift.reasons.Kinds(), "reasons", terms)
	}
	return nil
}

const roundOpensLine = "supervise: an update round opens over this issue's pod, which a role waits for or whose repository the issue has left"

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
			s.podUpdateBootRounds[c.UpdateWireRound()] = true
		}
	}
}

func (s *supervision) bootRoundUnread(group []supervise.Claim, round string) bool {
	if keepsItsTermsAtBoot(roundReasons(group, round)) {
		return false
	}
	s.podUpdateBootMu.Lock()
	defer s.podUpdateBootMu.Unlock()
	return !s.podUpdateBootSwept || s.podUpdateBootRounds[wireRoundOf(group, round)]
}

func keepsItsTermsAtBoot(reasons string) bool {
	return controllerAskedRound(reasons) || runtime.Breaks(reasons)
}

func controllerAskedRound(reasons string) bool {
	return reasons == requestedPodUpdateReasons || reasons == startupPodUpdateReasons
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
			if recordsWireRound(group, round) {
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

func (s *supervision) endRoundOverDrainingDrift(ctx context.Context, issue string, group []supervise.Claim, round, pod string, reasons runtime.DriftReasons) {
	if !s.endPodUpdateKeepingPod(ctx, issue, round, group) {
		return
	}
	s.log.Info(roundEndsOverDrainingDriftLine, "issue", issue, "round", round, "pod", pod,
		"kinds", reasons.Kinds(), "reasons", reasons.String(), "terms", roundReasons(group, round))
	s.takeBootRound(wireRoundOf(group, round))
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
	s.podUpdateRestated[wireRoundOf(group, round)] = terms
	s.podUpdateBootMu.Unlock()
	for _, c := range group {
		if !memberOf(c, round) {
			continue
		}
		s.supervisor.post(c.Token, supervise.PodUpdateOpen{Claim: c.Token, Round: c.UpdateWireRound(), Reasons: terms, Restate: true})
	}
	return terms
}

func (s *supervision) roundTerms(group []supervise.Claim, round string) string {
	s.podUpdateBootMu.Lock()
	terms := s.podUpdateRestated[wireRoundOf(group, round)]
	s.podUpdateBootMu.Unlock()
	return cmp.Or(terms, roundReasons(group, round))
}

func (s *supervision) completePodUpdate(ctx context.Context, issue string, snapshot, group []supervise.Claim, round, pod, reasons string, clock roundClock) (*podReplacement, bool) {
	reading := s.readReplacement(ctx, group, round, clock)
	switch reading.wait {
	case waitsForPause:
		s.log.Info("supervise: a project's pause holds the pod of this update round; the replacement waits for the hold to end",
			"issue", issue, "round", round, "pod", pod)
		return nil, false
	case waitsForProcessInItsPod:
		return s.roundWithNoProcessInItsPod(ctx, issue, snapshot, group, round, pod, reasons, clock)
	case waitsForHolds:
		s.log.Info("supervise: the pod of this update round is held; the replacement waits until nothing holds it",
			append([]any{"issue", issue, "round", round, "pod", pod}, reading.holds.attributes()...)...)
		return nil, false
	case waitsForPodInFlight:
		s.log.Info("supervise: the claims of this issue run in two pods now; this round's replacement waits for the one in flight",
			"issue", issue, "round", round, "pod", pod)
		return nil, true
	case replacementReady:
		return &podReplacement{issue: issue, round: round, wireRound: wireRoundOf(group, round), pod: pod, reasons: reasons}, true
	default:
		s.log.Error("supervise: this update round's replacement was held back by a reading this sweep cannot name; nothing is replaced and the round stays open for the next sweep",
			"issue", issue, "round", round, "pod", pod, "reading", int(reading.wait))
		return nil, true
	}
}

type replacementWait int

const (
	waitsForProcessInItsPod replacementWait = iota
	waitsForHolds
	waitsForPodInFlight
	waitsForPause
	replacementReady
)

type replacementReading struct {
	wait    replacementWait
	through supervise.Claim
	holds   roundHolds
}

// roundHolds are what keep the pod of an update round, each with no time limit. A started agent keeps
// it while its task is unfinished, between turns and in a declared wait too (unfinishedTask), whether
// the role uses the plugin or the launcher runs it. A turn, a machine's decision and the background work
// a role that uses the plugin reports keep it as well. An agent that the launcher runs keeps it in a
// turn and until the end of its last turn has come, which the launcher sends only after Dispatch
// answered each report that the turn saved; a launcher says in its state whether it still holds such
// an end, so a daemon that restarted keeps the pod for it too. Until its launcher has said its state to
// this daemon, as after a restart, such an agent keeps it as a turn would.
type roundHolds struct {
	tasks      []string
	deciding   []string
	working    []string
	unread     []string
	reports    []string
	background backgroundHold
}

func (h roundHolds) hold() bool {
	return len(h.tasks) > 0 || len(h.deciding) > 0 || len(h.working) > 0 || len(h.unread) > 0 ||
		len(h.reports) > 0 || h.background.holds()
}

func (h roundHolds) attributes() []any {
	var attributes []any
	for _, named := range []struct {
		key    string
		claims []string
	}{{"unfinishedTask", h.tasks}, {"deciding", h.deciding}, {"working", h.working}, {"turnUnread", h.unread}, {"reportOwed", h.reports}} {
		if len(named.claims) > 0 {
			attributes = append(attributes, named.key, named.claims)
		}
	}
	return append(attributes, h.background.attributes()...)
}

func (h roundHolds) refusal() string {
	var named []string
	if len(h.tasks) > 0 {
		named = append(named, strings.Join(h.tasks, ", ")+" holds an unfinished task")
	}
	if len(h.deciding) > 0 {
		named = append(named, "the machine of "+strings.Join(h.deciding, ", ")+" is in a decision")
	}
	if len(h.working) > 0 {
		named = append(named, "the turn of "+strings.Join(h.working, ", ")+" runs now")
	}
	if len(h.unread) > 0 {
		named = append(named, "the launcher of "+strings.Join(h.unread, ", ")+" has not said to this daemon whether a turn runs")
	}
	if len(h.reports) > 0 {
		named = append(named, "the launcher of "+strings.Join(h.reports, ", ")+" holds the end of a turn that this daemon has not saved, "+
			"which waits for Dispatch's answer to a report that the turn saved")
	}
	if h.background.holds() {
		named = append(named, h.background.refusal())
	}
	return strings.Join(named, "; ")
}

func (s *supervision) readRoundHolds(ctx context.Context, group []supervise.Claim, round string, clock roundClock) roundHolds {
	holds := roundHolds{working: workingClaims(group)}
	for _, c := range group {
		name := roundClaimName(c.Role, c.Token)
		if m, ok := s.supervisor.Machine(c.Token); ok && m.Deciding() != nil {
			holds.deciding = append(holds.deciding, name)
		}
		if !inRoundPod(c, round) {
			continue
		}
		if unfinishedTask(c, clock.runs, clock.tasks) {
			holds.tasks = append(holds.tasks, name)
		} else if !clock.runs.ordered(c.Token, c.Generation) {
			legacy, err := s.legacyTaskHoldsPod(ctx, c, clock.tasks)
			switch {
			case err != nil:
				s.log.Warn("supervise: the update round keeps its pod until its legacy task can be read",
					"issue", c.Issue, "claim", c.Token, "round", round, "error", err)
				holds.unread = append(holds.unread, name)
			case legacy:
				holds.tasks = append(holds.tasks, name)
			}
		}
		if clock.runs.ordered(c.Token, c.Generation) {
			switch {
			case !clock.runs.stateTold(c.Token, c.Generation) && runsInItsPod(c):
				holds.unread = append(holds.unread, name)
			case clock.runs.owesTurnEnd(c.Token, c.Generation):
				holds.reports = append(holds.reports, name)
			}
			continue
		}
		if clock.runs.endAtExit(c.Token, podOf(c.Locator)) {
			holds.reports = append(holds.reports, name)
		}
		holds.background.weigh(c)
	}
	return holds
}

// runsInItsPod says that the process of a claim lives in the pod its claim records.
func runsInItsPod(c supervise.Claim) bool {
	return c.Locator != nil && !c.RunsNothing() && c.ProcessEndedAt().IsZero()
}

// unfinishedTask says that the started agent of a claim, alive in the pod its claim records, has begun a
// task that has not ended. It holds the pod of an update round, and no time bound ends that hold: the
// pod is free when the task ends (Dispatch took its report, another attempt replaced it, or it left the
// plan), when the agent's process exits, or when a stop ends the claim. An agent idle between turns or
// in a declared wait keeps its task; an agent whose report Dispatch took holds nothing, though its
// process stays.
//
// The agent of a role that uses the plugin has begun the task its pending delivery carries: that delivery
// stays from turn to turn until Dispatch takes the report (supervise's settle keeps a task launch's
// delivery). A task the agent has not begun holds no pod: an open round keeps it for the new pod
// (supervise's podRoundHoldsNextTask). The agent the launcher runs holds no such delivery, since its
// task comes by command; taskwayRuns.unfinishedTask says what it has begun. For both, whether the task
// ended is what the task reconcile last read of Dispatch's attempt (taskEnds).
func unfinishedTask(c supervise.Claim, runs *taskwayRuns, ends *taskEnds) bool {
	if !runsInItsPod(c) {
		return false
	}
	if runs.ordered(c.Token, c.Generation) {
		return runs.unfinishedTask(c, ends)
	}
	p := c.Pending
	return p != nil && p.TaskLaunch != nil && p.Begun() && !ends.ended(*p.TaskLaunch)
}

func (s *supervision) legacyTaskHoldsPod(ctx context.Context, c supervise.Claim, ends *taskEnds) (bool, error) {
	if c.Session == "" || c.ProcessGone || !runsInItsPod(c) || s.supervisor.store == nil || c.ServingGeneration == 0 {
		return false, nil
	}
	generation := c.ServingGeneration
	entries := make(map[claim.Role]int64, len(c.RoleEntries)+1)
	if c.ServedEntry > 0 {
		entries[c.Role] = c.ServedEntry
	}
	for role, entry := range c.RoleEntries {
		if role != c.Role && entry.Served > 0 {
			entries[role] = entry.Served
		}
	}
	if len(entries) == 0 {
		return false, nil
	}
	records := ProjectRecords(s.supervisor.dispatchProject)
	return store.ReadOnly(ctx, s.supervisor.store.Pool(), "read the retained task of "+c.Issue, func(ctx context.Context, tx pgx.Tx) (bool, error) {
		imported, err := records.ImportedTaskWorkflows(ctx, tx, []string{c.Issue})
		if err != nil {
			return false, err
		}
		if !imported[c.Issue] {
			if c.Pending != nil && c.Pending.TaskLaunch != nil {
				return false, nil
			}
			issue, err := records.Issue(ctx, tx, c.Issue)
			if err != nil || issue == nil || issue.Generation != generation {
				return false, err
			}
		}
		var plan *record.StoredPlan
		for role, entry := range entries {
			run, found, err := records.RunOfEntry(ctx, tx, c.Issue, generation, c.Token, role, entry)
			if err != nil {
				return false, err
			}
			if !found {
				continue
			}
			if imported[c.Issue] {
				place := run.Ref.Place()
				legacy := store.LegacyTaskRun{Generation: int64(generation), Task: place.Task, Kind: place.Kind, Place: place.Place, Starts: run.Ref.Starts()}
				legacy.Record.ID = run.Kept.ID
				if ends.importedAttemptOpen(c, legacy.ID(c.Issue)) {
					return true, nil
				}
				continue
			}
			if run.Mark != record.RunOpen || run.StartedAt.IsZero() ||
				run.Kept.Session != nil && *run.Kept.Session != "" && *run.Kept.Session != c.Session {
				continue
			}
			if plan == nil {
				plan, err = records.Plan(ctx, tx, c.Issue, generation)
				if err != nil || plan == nil {
					return false, err
				}
			}
			if legacyRunStillCurrent(plan, run.Ref) {
				return true, nil
			}
		}
		return false, nil
	})
}

func legacyRunStillCurrent(plan *record.StoredPlan, run record.StepRef) bool {
	place := run.Place()
	task, ok := plan.TaskOf(place.Task)
	if !ok || task.ID != run.Task() || !task.State.RunningOrHeld() ||
		place.Kind == record.PlaceStep && slices.Contains(task.JoinReported, place.Place) {
		return false
	}
	if task.Place.StepPlace(task.Task) == place {
		return true
	}
	if task.Place.Kind != record.PlaceStep || place.Kind != record.PlaceStep ||
		task.Place.Position < 1 || place.Place <= task.Place.Position {
		return false
	}
	steps := plan.Steps[task.Task]
	last := stepplan.JoinEnd(len(steps), task.Place.Position, func(pos int) bool {
		return steps[pos-1].Position == pos && steps[pos-1].Together
	})
	return place.Place <= last
}

type roundClock struct {
	now    time.Time
	paused bool
	runs   *taskwayRuns
	tasks  *taskEnds
}

func (s *supervision) roundClockAt(now time.Time) roundClock {
	paused := false
	if s.supervisor.deps.Paused != nil {
		_, paused = s.supervisor.deps.Paused()
	}
	return roundClock{now: now, paused: paused, runs: s.plan.agentRuns, tasks: s.plan.taskEnds}
}

func (c roundClock) held() bool {
	return c.paused
}

func (s *supervision) readReplacement(ctx context.Context, group []supervise.Claim, round string, clock roundClock) replacementReading {
	through, reached := podProcess(group, round)
	switch {
	case !reached:
		return replacementReading{wait: waitsForProcessInItsPod}
	case clock.held():
		return replacementReading{wait: waitsForPause}
	}
	if holds := s.readRoundHolds(ctx, group, round, clock); holds.hold() {
		return replacementReading{wait: waitsForHolds, holds: holds}
	}
	if _, split := groupPod(group); split {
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
	issue      string
	round      string
	wireRound  string
	pod        string
	reasons    string
	by         roundReplacer
	openedAt   *time.Time
	repository ghrepo.Repository
}

func (s *supervision) replacePodForRound(ctx context.Context, replace podReplacement) {
	issue, round, pod := replace.issue, replace.round, replace.pod
	at := s.plan.clock.Now()
	claims, err := s.supervisor.IssueClaims(ctx, issue)
	if err != nil {
		if ctx.Err() == nil {
			s.log.Error("supervise: read this issue's claims again before its update round's replacement; nothing was replaced and the round stays open",
				"issue", issue, "round", round, "pod", pod, "error", err)
		}
		return
	}
	group := s.noticeGroup(claimsOf(claims, issue))
	reading := s.readReplacement(ctx, group, round, s.roundClockNow())
	switch reading.wait {
	case waitsForPause:
		s.log.Info("supervise: a project's pause holds this update round's pod now the sweep has reached its replacement; nothing was replaced and the round stays open",
			"issue", issue, "round", round, "pod", pod)
		return
	case waitsForProcessInItsPod:
		s.log.Info("supervise: no claim of this issue records a process in this update round's pod now the sweep has reached its replacement; nothing was replaced and the round stays open",
			"issue", issue, "round", round, "pod", pod)
		return
	case waitsForHolds:
		s.log.Info("supervise: the pod of this update round is held now the sweep has reached its replacement; nothing was replaced and the round stays open",
			append([]any{"issue", issue, "round", round, "pod", pod}, reading.holds.attributes()...)...)
		return
	case waitsForPodInFlight:
		s.log.Info("supervise: the claims of this issue run in two pods now the sweep has reached this update round's replacement; nothing was replaced and the round stays open",
			"issue", issue, "round", round, "pod", pod)
		return
	case replacementReady:
	default:
		s.log.Error("supervise: this update round's replacement was held back by a reading this sweep cannot name; nothing was replaced and the round stays open",
			"issue", issue, "round", round, "pod", pod, "reading", int(reading.wait))
		return
	}
	s.replaceForRound(ctx, replace, at, group, roundCall{
		name:   "replacement through a process",
		notDue: "supervise: this update round's replacement was no longer due when its pod's launch turn came; nothing was replaced and the round stays open",
		failed: "supervise: replace the pod of a finished update round; retrying at the next sweep, which finishes the replacement from its record where its suspension landed",
		due:    s.replacementDue,
		call: func(ctx context.Context, due func(context.Context) error) error {
			return s.runtime.ReplacePod(ctx, podKnown(reading.through), due)
		},
	})
}

type roundCall struct {
	name, notDue, failed string
	due                  func(issue, round, wire, operation string, at time.Time) func(context.Context) error
	call                 func(ctx context.Context, due func(context.Context) error) error
}

func (s *supervision) replaceForRound(ctx context.Context, replace podReplacement, at time.Time, group []supervise.Claim, rc roundCall) {
	issue, round, pod := replace.issue, replace.round, replace.pod
	wire := cmp.Or(replace.wireRound, round)
	if wireRoundOf(group, round) != wire || s.roundOver(issue, group, wire) {
		s.log.Info(rc.notDue, "issue", issue, "round", wire, "pod", pod, "reason", "the round's packet epoch ended")
		return
	}
	origin := roundRepository(group, round)
	err, unread := s.podUpdateCacheWait(ctx, issue, origin, false)
	if unread != nil {
		s.log.Info("supervise: the update round keeps its pod while the replacement's repository is unread",
			"issue", issue, "round", round, "pod", pod, "error", unread)
		return
	}
	if err != nil {
		s.log.Info("supervise: the pod update round waits for the replacement repository cache",
			"issue", issue, "round", round, "pod", pod, "reason", err)
		return
	}
	call := rc.call
	var destination ghrepo.Repository
	var branch string
	if replacer, ok := s.runtime.(runtime.RepositoryPodReplacer); ok && replace.reasons != startupPodUpdateReasons && s.plan.repository != nil {
		var err error
		destination, branch, err = s.plan.repository(ctx, issue)
		if err != nil || !destination.IsZero() && branch == "" {
			s.log.Info("supervise: the update round keeps its pod while the replacement checkout is unread",
				"issue", issue, "round", wire, "pod", pod, "error", err)
			return
		}
		if !destination.IsZero() {
			call = func(ctx context.Context, due func(context.Context) error) error {
				return replacer.ReplaceIssuePodInRepository(ctx, issue, pod, destination, branch, due)
			}
		}
	}
	replace.openedAt, replace.repository = roundOpenedAt(group, round), origin
	recorded, ok := s.recordRoundReplacement(ctx, replace)
	if !ok {
		return
	}
	limited, done := context.WithTimeout(ctx, s.plan.orphanSweep)
	defer done()
	asked := false
	var scopeErr error
	due := rc.due(issue, round, wire, recorded.Operation, at)
	check := func(ctx context.Context) error {
		var cacheErr, unread error
		if destination.IsZero() {
			cacheErr, unread = s.podUpdateCacheWait(ctx, issue, origin, true)
		} else if caches, ok := s.runtime.(runtime.RepositoryCacheGate); ok {
			cacheErr = caches.CheckIssueRepositoryCache(ctx, issue, destination)
		}
		if unread != nil {
			return fmt.Errorf("%w: %w", errReplacementNotDue, unread)
		}
		if cacheErr != nil {
			return fmt.Errorf("%w: %w", errReplacementNotDue, cacheErr)
		}
		if unsent := s.unsentReports(issue, pod); unsent != "" {
			return fmt.Errorf("%w: %s", errReplacementNotDue, unsent)
		}
		// due reads the pause before the writes that follow it: the members' holds that replacementDue
		// writes, and the ends of the outside task scopes below. A pause that lands during them holds the
		// pod, so the pause is read again after the holds, before any scope is ended, and again after the
		// last scope end; only the runtime's act on the pod follows that last read.
		pauseHolds := func() error {
			if !s.roundClockNow().held() {
				return nil
			}
			return errors.Join(pauseHoldsPod(issue), s.releaseRoundMembers(ctx, issue, recorded.Operation))
		}
		if err := due(ctx); err != nil {
			return err
		}
		if err := pauseHolds(); err != nil {
			return err
		}
		group := s.machinesGroup(issue)
		if err := s.roundRoomLastWord(ctx, issue, wire, group); err != nil {
			if releaseErr := s.releaseRoundMembers(ctx, issue, recorded.Operation); releaseErr != nil {
				s.log.Warn("supervise: cannot release a refused pod replacement's claims", "issue", issue, "round", round, "error", releaseErr)
			}
			return err
		}
		if err := pauseHolds(); err != nil {
			return err
		}
		if scopeErr = s.endOutsideTaskScopesBeforeReplacement(ctx, pod, group); scopeErr != nil {
			return fmt.Errorf("%w: %w", errReplacementNotDue, errors.Join(scopeErr, s.releaseRoundMembers(ctx, issue, recorded.Operation)))
		}
		if replace.reasons == startupPodUpdateReasons {
			if err := s.startupPodStillDue(ctx, issue, round, pod); err != nil {
				return err
			}
		}
		if !destination.IsZero() {
			current, currentBranch, err := s.plan.repository(ctx, issue)
			if err == nil && (current != destination || currentBranch != branch) {
				err = fmt.Errorf("the repository or default branch of %s changed before replacement", issue)
			}
			if caches, ok := s.runtime.(runtime.RepositoryCacheGate); err == nil && ok {
				err = caches.CheckIssueRepositoryCache(ctx, issue, destination)
			}
			if err != nil {
				return errors.Join(fmt.Errorf("%w: read the replacement checkout: %w", errReplacementNotDue, err),
					s.releaseRoundMembers(ctx, issue, recorded.Operation))
			}
		}
		if err := s.roundStopLastWord(ctx, issue, pod); err != nil {
			return errors.Join(err, s.releaseRoundMembers(ctx, issue, recorded.Operation))
		}
		return pauseHolds()
	}
	if err := call(limited, s.recordedDue(recorded, &asked, check)); err != nil {
		switch {
		case errors.Is(err, errPodUpdateWithdrawn):
		case errors.Is(err, runtime.ErrStartupPodRecovered):
			s.forgetReplacement(ctx, recorded)
			s.endPodUpdateKeepingPod(ctx, issue, round, group)
		case errors.Is(err, errReplacementNotDue) && scopeErr != nil:
			if ctx.Err() == nil {
				s.log.Warn("supervise: the update round keeps its pod until each outside task scope in it is ended against it; nothing was replaced and the round stays open",
					"issue", issue, "round", round, "pod", pod, "error", err)
			}
		case errors.Is(err, errReplacementNotDue):
			s.log.Info(rc.notDue, "issue", issue, "round", round, "pod", pod, "reason", err)
		case errors.Is(err, runtime.ErrEvictionRefused):
			s.log.Info("supervise: Kubernetes refused the eviction of this update round's pod, which stays; the next sweep asks again for the same pod",
				"issue", issue, "round", round, "pod", pod, "reason", err)
		case errors.Is(err, runtime.ErrProjectReleased):
			s.forgetReplacement(ctx, recorded)
			s.log.Info("supervise: the project release holds this update round's pod; the round's replacement took nothing and the round stays open",
				"issue", issue, "round", round, "pod", pod, "reason", err)
		case !asked && errors.Is(err, runtime.ErrScopedVolumeIncompatible):
			s.forgetReplacement(ctx, recorded)
			s.settleBlockedPodRound(ctx, issue, group, round, podDeparture{diskBlocked: err.Error()})
		case ctx.Err() == nil:
			s.log.Error(rc.failed, "issue", issue, "round", round, "pod", pod, "error", err)
		}
		return
	}
	if s.overtakenByLaunch(ctx, recorded, wire, asked, rc.name) {
		return
	}
	s.roundReplaced(ctx, replace, group, recorded, !asked)
}

func (s *supervision) endOutsideTaskScopesBeforeReplacement(ctx context.Context, pod string, group []supervise.Claim) error {
	stopper, canStop := s.runtime.(runtime.TaskScopeStopper)
	for _, c := range group {
		if c.Generation == 0 {
			continue
		}
		launches, err := s.supervisor.store.TaskProcessLaunches(ctx, c.Token, c.Generation)
		if err != nil {
			return err
		}
		for _, launch := range launches {
			loc := launch.ProcessLocator
			if !isOutsideTaskLaunch(launch) || launch.ScopeEnd != nil || loc == nil || loc.Sandbox == nil || loc.Sandbox.PodUID != pod {
				continue
			}
			if !canStop {
				return fmt.Errorf("the runtime cannot end the scope of %s task %s in pod %s before the round replaces it", launch.Issue, launch.Task, pod)
			}
			if err := s.supervisor.store.RequestExecutionScopeStop(ctx, runtime.ExecutionScope{
				Claim: c.Token, Generation: launch.ProcessGeneration, Project: c.Project, Issue: c.Issue, Tree: c.Tree, Locator: loc,
			}); err != nil {
				return err
			}
			if err := stopper.StopTaskScope(ctx, *loc, launch.ProcessGeneration); err != nil {
				return fmt.Errorf("end the scope of %s task %s in pod %s before the round replaces it: %w", launch.Issue, launch.Task, pod, err)
			}
			s.supervisor.post(c.Token, supervise.RuntimeObservation{Observation: runtime.Observation{
				Locator: *loc, Kind: runtime.Gone, At: s.supervisor.deps.Clock.Now(), Displaced: true,
				Detail: "the update round ended the scope of an outside task in the process before it replaces the pod",
			}})
			err := s.supervisor.store.RecordTaskScopeEnd(ctx, launch, runtime.Observation{Locator: *loc, Kind: runtime.Gone, At: s.supervisor.deps.Clock.Now()})
			if errors.Is(err, store.ErrTaskCustodyChanged) {
				err = s.scopeEndRecordedSince(ctx, launch, pod)
			}
			if err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *supervision) scopeEndRecordedSince(ctx context.Context, launch store.SavedTaskLaunch, pod string) error {
	now, err := s.supervisor.store.ReadTaskLaunch(ctx, launch.TaskLaunch, launch.TeamRun)
	if errors.Is(err, store.ErrTaskCustodyChanged) {
		return nil
	}
	if err != nil {
		return err
	}
	if loc := now.ProcessLocator; now.ScopeEnd == nil && loc != nil && loc.Sandbox != nil && loc.Sandbox.PodUID == pod {
		return fmt.Errorf("the scope end of %s task %s in pod %s was not recorded, and its launch still names that pod", launch.Issue, launch.Task, pod)
	}
	return nil
}

func (s *supervision) unsentReports(issue, pod string) string {
	reader, ok := s.runtime.(runtime.UnsentReportReader)
	if !ok {
		return ""
	}
	return reader.UnsentReports(issue, pod).Keeps(pod)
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

func (s *supervision) roundReplaced(ctx context.Context, replace podReplacement, members []supervise.Claim, recorded store.PodReplacement, yield bool) (store.PodReplacementFinish, bool) {
	issue, round, pod := replace.issue, replace.round, replace.pod
	wire := cmp.Or(replace.wireRound, round)
	line := []any{"issue", issue, "round", round, "pod", pod, "reasons", replace.reasons}
	if replace.by != viaProcess {
		line = append(line, replace.by.String(), true)
	}
	opened := replace.openedAt
	if opened == nil {
		opened = roundOpenedAt(members, round)
	}
	if opened == nil || opened.IsZero() {
		line = append(line, "diskRecovery", "unknown")
	} else {
		recovery := s.issueVolumeRecovery(issue, *opened)
		moved := repositoryMove{}
		if !replace.repository.IsZero() {
			moved = s.roundMove(ctx, issue, replace.repository)
		}
		switch {
		case recovery.BlockedBy != "":
			if moved == (repositoryMove{}) {
				moved = repositoryMove{from: replace.repository, to: replace.repository}
			}
			line = append(line, "keptVolume", true, "diskRecovery", "blocked", "recoveryBlocked", recovery.BlockedBy,
				"recoveryGuidance", keptDiskLocation(issue, "Any unpushed work from the former workspace", moved)+" "+pushedWorkLocation(moved))
		case recovery.Kept:
			line = append(line, "keptVolume", true, "diskRecovery", "kept")
			if !replace.repository.IsZero() {
				line = append(line, "recoveryGuidance", keptDiskMessage(issue, "Any unpushed work from the former workspace", moved)+" "+pushedWorkMessage(moved))
			}
		default:
			line = append(line, "diskRecovery", "gone")
			if !replace.repository.IsZero() {
				line = append(line, "recoveryGuidance", pushedWorkMessage(moved))
			}
		}
	}
	if !replace.repository.IsZero() {
		line = append(line, "repository", replace.repository.String())
	}
	finish, err := s.finishReplacement(ctx, recorded, yield)
	switch {
	case err != nil || !finish.Found:
		return finish, false
	case finish.Yielded:
		s.log.Info("supervise: a launch took the round's pod with its Sandbox before the round's replacement call",
			"issue", issue, "round", round, "pod", pod)
	case s.roundOver(issue, members, wire):
		s.log.Info("supervise: the record of this update round's replacement is finished, and the round was over already", line...)
		s.forgetPodRoom(ctx, issue, pod)
		return finish, true
	default:
		s.log.Info(podUpdateReplacedLine, line...)
	}
	s.endPodUpdates(issue, wire)
	s.forgetPodRoom(ctx, issue, pod)
	return finish, true
}

func (s *supervision) roundWithNoProcessInItsPod(ctx context.Context, issue string, snapshot, group []supervise.Claim, round, pod, reasons string,
	clock roundClock) (*podReplacement, bool) {
	recorded, _ := podProcess(snapshot, round)
	switch _, err := s.runtime.PodDrift(ctx, podKnown(recorded)); {
	case errors.Is(err, runtime.ErrPodGone):
		s.endRoundOverAGonePod(ctx, issue, snapshot, round, pod)
		return nil, true
	case err != nil:
		if ctx.Err() == nil {
			s.log.Error("supervise: read whether the pod of an update round is still there; the round stays open and the next sweep reads it again",
				"issue", issue, "round", round, "pod", pod, "error", err)
		}
	case clock.held():
		s.log.Info("supervise: no claim of this update round records a process in its pod, and the project is paused; the round waits for the resume",
			"issue", issue, "round", round, "pod", pod)
	default:
		if replace := s.replacementByIssue(issue, round, wireRoundOf(group, round), pod, reasons, clock); replace != nil {
			return replace, true
		}
		s.log.Info("supervise: no claim of this update round records a process in its pod now; the pod is there, and the round waits for a claim to record it again",
			"issue", issue, "round", round, "pod", pod)
	}
	return nil, !clock.held()
}

var errReplacementNotDue = errors.New("the pod replacement is no longer due")

// pauseHoldsPod refuses a replacement whose last word reads that a project's pause holds the pod.
func pauseHoldsPod(issue string) error {
	return fmt.Errorf("%w: a project's pause holds the pod of %s", errReplacementNotDue, issue)
}

func (s *supervision) replacementDue(issue, round, wire, operation string, at time.Time) func(context.Context) error {
	return func(ctx context.Context) error {
		members, err := s.readReplacementEligibility(ctx, issue, round, at)
		if err != nil {
			return err
		}
		if err := s.roundRoomLastWord(ctx, issue, wire, members); err != nil {
			return err
		}
		return s.holdRoundMembers(ctx, round, operation, members)
	}
}

func (s *supervision) readReplacementEligibility(ctx context.Context, issue, round string, at time.Time) ([]supervise.Claim, error) {
	claims, err := s.supervisor.IssueClaims(ctx, issue)
	if err != nil {
		return nil, fmt.Errorf("%w: the claims of %s cannot be read: %w", errReplacementNotDue, issue, err)
	}
	group := s.noticeGroup(claimsOf(claims, issue))
	clock := s.roundClockNow()
	if clock.held() {
		return nil, pauseHoldsPod(issue)
	}
	if turned := turnsSince(group, at); len(turned) > 0 {
		return nil, fmt.Errorf("%w: %s started a turn after the replacement decision began", errReplacementNotDue, strings.Join(turned, ", "))
	}
	if holds := s.readRoundHolds(ctx, group, round, clock); holds.hold() {
		return nil, fmt.Errorf("%w: %s", errReplacementNotDue, holds.refusal())
	}
	return group, nil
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

func (s *supervision) roundClockNow() roundClock {
	return s.roundClockAt(s.plan.clock.Now())
}

func (s *supervision) replacementByIssue(issue, round, wire, pod, reasons string, clock roundClock) *podReplacement {
	if _, ok := s.runtime.(runtime.IssuePodReplacer); !ok || clock.held() {
		return nil
	}
	return &podReplacement{issue: issue, round: round, wireRound: wire, pod: pod, reasons: reasons, by: viaIssue}
}

func (s *supervision) issuePodKept(group []supervise.Claim, round string, clock roundClock) error {
	for _, c := range group {
		if m, ok := s.supervisor.Machine(c.Token); ok && m.Deciding() != nil {
			return fmt.Errorf("%w: the machine of the %s is in a decision", errReplacementNotDue, roundClaimName(c.Role, c.Token))
		}
	}
	if through, reached := podProcess(group, round); reached {
		return fmt.Errorf("%w: the claim %s records a process in the pod or its launch waits on it", errReplacementNotDue, roundClaimName(through.Role, through.Token))
	}
	if clock.held() {
		return fmt.Errorf("%w: a project's pause holds the pod", errReplacementNotDue)
	}
	return nil
}

func (s *supervision) replaceIssuePodForRound(ctx context.Context, replace podReplacement) {
	issue, round, pod := replace.issue, replace.round, replace.pod
	replacer, ok := s.runtime.(runtime.IssuePodReplacer)
	if !ok {
		s.log.Error("supervise: this runtime cannot replace a pod by issue; nothing was replaced and the round stays open",
			"issue", issue, "round", round, "pod", pod)
		return
	}
	at := s.plan.clock.Now()
	claims, err := s.supervisor.IssueClaims(ctx, issue)
	if err != nil {
		if ctx.Err() == nil {
			s.log.Error("supervise: read this issue's claims again before its update round's replacement by issue; nothing was replaced and the round stays open",
				"issue", issue, "round", round, "pod", pod, "error", err)
		}
		return
	}
	group := s.noticeGroup(claimsOf(claims, issue))
	if err := s.issuePodKept(group, round, s.roundClockNow()); err != nil {
		s.log.Info("supervise: the pod of this update round is kept now the sweep has reached its replacement by issue; nothing was replaced and the round stays open",
			"issue", issue, "round", round, "pod", pod, "reason", err)
		return
	}
	s.replaceForRound(ctx, replace, at, group, roundCall{
		name:   "replacement by issue",
		notDue: "supervise: this update round's replacement by issue was no longer due when its pod's launch turn came; nothing was replaced and the round stays open",
		failed: "supervise: replace by issue the pod of an update round with no process in it; retrying at the next sweep",
		due:    s.issueReplacementDue,
		call: func(ctx context.Context, due func(context.Context) error) error {
			if replace.reasons == startupPodUpdateReasons {
				return s.replaceStartupPod(ctx, issue, pod, due)
			}
			return replacer.ReplaceIssuePod(ctx, issue, pod, due)
		},
	})
}

func (s *supervision) issueReplacementDue(issue, round, wire, _ string, at time.Time) func(context.Context) error {
	return func(ctx context.Context) error {
		claims, err := s.supervisor.IssueClaims(ctx, issue)
		if err != nil {
			return fmt.Errorf("%w: the claims of %s cannot be read: %w", errReplacementNotDue, issue, err)
		}
		group := s.noticeGroup(claimsOf(claims, issue))
		if err := s.issuePodKept(group, round, s.roundClockNow()); err != nil {
			return err
		}
		if turned := turnsSince(group, at); len(turned) > 0 {
			return fmt.Errorf("%w: %s started a turn after the replacement decision began", errReplacementNotDue, strings.Join(turned, ", "))
		}
		return s.roundRoomLastWord(ctx, issue, wire, group)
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
	if !s.viewsRecordPodRound(issue, podUID) {
		return false, nil
	}
	claims, err := s.supervisor.IssueClaims(ctx, issue)
	if err != nil {
		return false, fmt.Errorf("read the claims of the update round over pod %s: %w", podUID, err)
	}
	group := s.noticeGroup(claimsOf(claims, issue))
	round := openPodRound(group)
	if round == "" || supervise.PodOfRound(round) != podUID {
		return false, nil
	}
	wire := wireRoundOf(group, round)
	if roundReasons(group, round) == startupPodUpdateReasons {
		return s.keepAtLaunch(issue, wire, token, "only the sweep can replace the recorded failed startup")
	}
	if s.bootRoundUnread(group, round) {
		if keep, why := s.bootReadingAtLaunch(ctx, issue, group, round, podUID); keep {
			return s.keepAtLaunch(issue, wire, token, why)
		}
	}
	if s.sweepEnded(issue, wire) {
		return s.keepAtLaunch(issue, wire, token, "the sweep has ended the round, and its end has not reached every member yet")
	}
	var launching []supervise.Claim
	for _, c := range group {
		m, held := s.supervisor.Machine(c.Token)
		switch {
		case c.Token == token:
			launching = append(launching, c)
		case inRoundPod(c, round):
			return s.keepAtLaunch(issue, wire, token, fmt.Sprintf("the claim %s records a process in the pod", roundClaimName(c.Role, c.Token)))
		case held && m.Deciding() != nil && s.launchKept(issue, wire, c.Token):
			return s.keepAtLaunch(issue, wire, token, fmt.Sprintf("the launch of the %s into the pod is in a decision", roundClaimName(c.Role, c.Token)))
		}
	}
	clock := s.roundClockNow()
	if clock.held() {
		return s.keepAtLaunch(issue, wire, token, "a project's pause holds the pod")
	}
	// Each other claim that records a process in the pod keeps it above. What the launching claim's own
	// run left there keeps it as at a sweep, as the end of a turn that its launcher still holds for a
	// report with no final answer; its decision is this launch and holds nothing.
	held := s.readRoundHolds(ctx, launching, round, clock)
	held.deciding = nil
	if held.hold() {
		return s.keepAtLaunch(issue, wire, token, held.refusal())
	}
	if unsent := s.unsentReports(issue, podUID); unsent != "" {
		return s.keepAtLaunch(issue, wire, token, unsent)
	}
	reasons := s.roundTerms(group, round)
	caches, _ := s.runtime.(runtime.RepositoryCacheGate)
	if caches != nil && runtime.Breaks(reasons) {
		if err := caches.IssueRepositoryCacheWait(issue, repo); err != nil {
			return s.keepAtLaunch(issue, wire, token, err.Error())
		}
	}
	if caches != nil {
		if err := caches.CheckIssueRepositoryCache(ctx, issue, repo); err != nil {
			return s.keepAtLaunch(issue, wire, token, err.Error())
		}
	}
	if err := s.roundRoomLastWord(ctx, issue, wire, group); err != nil {
		return s.keepAtLaunch(issue, wire, token, err.Error())
	}
	if err := s.roundStopLastWord(ctx, issue, podUID); err != nil {
		return s.keepAtLaunch(issue, wire, token, err.Error())
	}
	replace := podReplacement{issue: issue, round: round, wireRound: wire, pod: podUID, reasons: reasons, by: viaLaunch,
		openedAt: roundOpenedAt(group, round), repository: roundRepository(group, round)}
	recorded, ok := s.recordRoundReplacement(ctx, replace)
	if !ok {
		return s.keepAtLaunch(issue, wire, token, "the record of the replacement cannot be written")
	}
	if s.plan.release.held() {
		s.forgetReplacement(ctx, recorded)
		return false, fmt.Errorf("launch into the pod of round %s: %w", wire, runtime.ErrProjectReleased)
	}
	s.replacedAtLaunch(issue, wire, replacedLaunch{replace: replace, record: recorded})
	s.log.Info("supervise: no role process runs in the pod of this update round, and nothing holds the pod; the launch replaces the pod and starts its role in a new pod",
		"issue", issue, "round", round, "pod", podUID, "claim", token)
	return true, nil
}

func (s *supervision) roundPodLastWordAtLaunch(ctx context.Context, token claim.Token, pod string) error {
	m, found := s.supervisor.Machine(token)
	if !found {
		return fmt.Errorf("%w: no claim records the launch for the update round over %s", supervise.ErrLaunchWaits, pod)
	}
	issue := m.Published().Issue
	s.podUpdateLaunchMu.Lock()
	var launch replacedLaunch
	if at := s.podUpdateLaunchReplaced[issue]; at != nil && at.replaced != nil {
		launch = *at.replaced
	}
	s.podUpdateLaunchMu.Unlock()
	if launch.replace.pod != pod {
		return fmt.Errorf("%w: no recorded update round replaces pod %s", supervise.ErrLaunchWaits, pod)
	}
	var err error
	if s.roundClockNow().held() {
		err = pauseHoldsPod(issue)
	} else {
		err = s.roundRoomLastWord(ctx, issue, launch.replace.wireRound, s.machinesGroup(issue))
		if err == nil {
			err = s.roundStopLastWord(ctx, issue, pod)
		}
	}
	if err == nil {
		return nil
	}
	s.forgetReplacement(ctx, launch.record)
	s.forgetLaunchRound(issue, launch.replace.wireRound)
	return errors.Join(supervise.ErrLaunchWaits, err)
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
	s.takeBootRound(wireRoundOf(group, round))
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
	return s.podUpdateEnded[issue][round]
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
	replace podReplacement
	record  store.PodReplacement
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

func (s *supervision) endRoundALaunchReplaced(ctx context.Context, issue string, group []supervise.Claim, round string, launch replacedLaunch) {
	s.roundReplaced(ctx, launch.replace, s.noticeGroup(group), launch.record, false)
}

func (s *supervision) viewsRecordPodRound(issue, pod string) bool {
	for _, m := range s.supervisor.supervised() {
		c := m.Published()
		if c.Issue == issue && supervise.PodOfRound(c.UpdateRound) == pod {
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
		if busy {
			deciding = append(deciding, len(read))
		}
		read = append(read, viewed)
	}
	forgetLeftPods(read)
	return read, deciding
}

func (s *supervision) podlessRound(ctx context.Context, issue string, group []supervise.Claim, round string, waiting []record.WaitingStart, clock roundClock) *podReplacement {
	if pods, ok := s.runtime.(runtime.IssuePodReader); ok {
		sandboxPod, read := pods.IssuePod(issue)
		if read && sandboxPod != supervise.PodOfRound(round) {
			s.log.Info("supervise: no claim of this issue records a pod, and the issue's Sandbox no longer holds the pod its update round was opened over",
				"issue", issue, "round", round, "sandboxPod", sandboxPod)
			s.endRoundOverAGonePod(ctx, issue, group, round, supervise.PodOfRound(round))
			return nil
		}
		if read {
			terms, decided := s.podlessBootReading(ctx, issue, group, round, sandboxPod, waiting, clock)
			if decided {
				return nil
			}
			if replace := s.replacementByIssue(issue, round, wireRoundOf(group, round), sandboxPod, cmp.Or(terms, s.roundTerms(group, round)), clock); replace != nil {
				return replace
			}
		}
	}
	if clock.held() {
		s.log.Info("supervise: no claim of this issue records a pod, and a project's pause holds it; its update round waits for the hold to end",
			"issue", issue, "round", round)
		return nil
	}
	s.log.Info("supervise: no claim of this issue records a pod; its update round waits for one to run again",
		"issue", issue, "round", round)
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
		s.takeBootRound(wireRoundOf(group, round))
		return "", true
	case err != nil:
		if ctx.Err() != nil {
			return "", true
		}
		s.log.Error("supervise: read by the issue whether the pod of this update round, open at the daemon's boot, has drifted; nothing is decided of the round until a sweep reads it",
			"issue", issue, "round", round, "error", err)
		return "", true
	}
	if reasons.OpensRound() {
		terms := s.restateRoundReasons(issue, group, round, reasons)
		s.takeBootRound(wireRoundOf(group, round))
		return terms, false
	}
	s.endRoundOverDrainingDrift(ctx, issue, group, round, pod, reasons)
	return "", true
}

type podDeparture struct {
	mismatch           *codexAdmissionMismatch
	diskBlocked        string
	presentUnavailable bool
}

func (s *supervision) settleBlockedPodRound(ctx context.Context, issue string, group []supervise.Claim, round string, departure podDeparture) {
	standing, err := s.supervisor.store.PodReplacementStands(ctx, s.plan.project, issue)
	if err != nil {
		s.log.Warn("supervise: the blocked update round stays open because its replacement record could not be read",
			"issue", issue, "round", round, "error", err)
		return
	}
	if standing {
		s.log.Info("supervise: the blocked update round stays open until its recorded replacement settles",
			"issue", issue, "round", round)
		return
	}
	pod := supervise.PodOfRound(round)
	switch state := readAdmissionRoundPod(s.runtime, issue, pod); state {
	case runtime.IssuePodProcessAbsent, runtime.IssuePodProcessUnavailable:
		departure.presentUnavailable = state == runtime.IssuePodProcessUnavailable
		s.endRoundWhosePodWent(ctx, issue, s.noticeGroup(group), round, pod, podNotThereOverLine, departure)
	case runtime.IssuePodProcessAvailable:
		if !s.endPodUpdateKeepingPod(ctx, issue, round, group) {
			return
		}
		s.log.Info("supervise: ended the blocked update round and kept the pod",
			"issue", issue, "round", round, "pod", pod, "admission", departure.mismatch, "disk", departure.diskBlocked)
	case runtime.IssuePodProcessUnread:
		s.log.Warn("supervise: the blocked update round stays open until its pod can be read",
			"issue", issue, "round", round, "pod", pod, "admission", departure.mismatch, "disk", departure.diskBlocked)
	}
}

func (s *supervision) tellPodWent(ctx context.Context, issue string, group []supervise.Claim, round, pod string, lost []supervise.Claim, departure podDeparture) bool {
	reasons := s.roundTerms(group, round)
	recovery := s.roundVolumeRecovery(issue, group, round)
	switch {
	case departure.presentUnavailable:
		s.log.Warn("supervise: the pod of an open update round is still present but unavailable",
			"issue", issue, "round", round, "pod", pod, "inPod", namesOf(lost), "keptVolume", recovery.Kept)
	case recovery.BlockedBy != "":
		s.log.Warn("supervise: the pod of an open update round is gone; recovery is blocked and the issue keeps its volume",
			"issue", issue, "round", round, "pod", pod, "inPod", namesOf(lost), "reason", recovery.BlockedBy)
	case recovery.Kept:
		s.log.Warn(podWentKeptOnVolumeLine,
			"issue", issue, "round", round, "pod", pod, "lost", namesOf(lost))
	default:
		s.log.Warn(podWentLostLine,
			"issue", issue, "round", round, "pod", pod, "lost", namesOf(lost))
	}
	built := roundRepository(group, round)
	moved := s.roundMove(ctx, issue, built)
	if (recovery.BlockedBy != "" || departure.diskBlocked != "" || departure.mismatch != nil) && moved == (repositoryMove{}) {
		moved = repositoryMove{from: built, to: built}
	}
	written, err := s.plan.writeOnIssue(ctx, issue, record.MessagePost{Body: podWentMessage(issue, wireRoundOf(group, round), reasons, lost, recovery, moved, departure)})
	switch {
	case err != nil:
		s.log.Error("supervise: write on the issue that its pod went without its update round",
			"issue", issue, "round", round, "error", err)
		return false
	case !written:
		s.log.Info("supervise: nothing is written on the issue that its pod went without its update round: its issue is another project's, whose rows this daemon writes none of",
			"issue", issue, "round", round)
	}
	return true
}

func (s *supervision) endRoundWhosePodWent(ctx context.Context, issue string, group []supervise.Claim, round, observedPod, over string, departure podDeparture) {
	if launch, replaced := s.launchReplaced(issue, wireRoundOf(group, round)); replaced {
		s.endRoundALaunchReplaced(ctx, issue, group, round, launch)
		return
	}
	pod := supervise.PodOfRound(round)
	inPod := roundWorkers(group, round)
	if len(inPod) > 0 && !s.tellPodWent(ctx, issue, group, round, pod, inPod, departure) {
		return
	}
	attrs := []any{"issue", issue, "round", round, "pod", pod, "reasons", s.roundTerms(group, round), "inPod", namesOf(inPod)}
	if observedPod != pod {
		attrs = append(attrs, "observedPod", observedPod)
	}
	if recovery := s.roundVolumeRecovery(issue, group, round); recovery.Kept {
		attrs = append(attrs, "keptVolume", true)
	}
	if departure.presentUnavailable {
		over = "supervise: the pod of the update round is still present but unavailable; its round is over"
	}
	s.log.Info(over, attrs...)
	if departure.presentUnavailable {
		s.endPodUpdateKeepingPod(ctx, issue, round, group)
	} else {
		s.endPodUpdates(issue, wireRoundOf(group, round))
		s.forgetPodRoom(ctx, issue, pod)
	}
}

const (
	podWentOverLine         = "supervise: the pod this issue's update round was opened over is gone; the round is over"
	podNotThereOverLine     = "supervise: the pod of this issue's update round is not there; the round is over"
	podWentLostLine         = "supervise: the pod of an open update round is gone; the roles in it lost what they had not pushed"
	podWentKeptOnVolumeLine = "supervise: the pod of an open update round is gone; its disk is a kept volume, so what the roles in it did not push is still on it"
	podUpdateReplacedLine   = "supervise: the pod of this update round is replaced and the round is over"
)

func (s *supervision) roundVolumeRecovery(issue string, group []supervise.Claim, round string) runtime.IssueVolumeRecovery {
	opened := roundOpenedAt(group, round)
	if opened == nil {
		return runtime.IssueVolumeRecovery{}
	}
	return s.issueVolumeRecovery(issue, *opened)
}

func (s *supervision) issueVolumeRecovery(issue string, opened time.Time) runtime.IssueVolumeRecovery {
	if volumes, ok := s.runtime.(runtime.IssueVolumeRecoveryReader); ok {
		return volumes.IssueVolumeRecovery(issue, opened)
	}
	if volumes, ok := s.runtime.(runtime.IssueVolumeReader); ok {
		return runtime.IssueVolumeRecovery{Kept: volumes.IssueKeepsVolume(issue, opened)}
	}
	return runtime.IssueVolumeRecovery{}
}

func (s *supervision) livePodVolumeBlock(issue, pod string, at time.Time) string {
	volumes, ok := s.runtime.(runtime.IssueVolumeRecoveryReader)
	if !ok || readIssuePod(s.runtime, issue, pod) != podRead {
		return ""
	}
	return volumes.IssueVolumeRecovery(issue, at).BlockedBy
}

func (s *supervision) podUpdateVolumeBlock(issue, pod string, group []supervise.Claim, round string, now time.Time) string {
	if opened := roundOpenedAt(group, round); opened != nil && !opened.IsZero() {
		now = *opened
	}
	return s.livePodVolumeBlock(issue, pod, now)
}

func (s *supervision) sweptRoundVolumeBlock(issue, pod string, group []supervise.Claim, round string, now time.Time) string {
	volumes, ok := s.runtime.(runtime.IssueVolumeRecoveryReader)
	if !ok || readIssuePod(s.runtime, issue, pod) == podGone {
		return ""
	}
	if opened := roundOpenedAt(group, round); opened != nil && !opened.IsZero() {
		now = *opened
	}
	return volumes.IssueVolumeRecovery(issue, now).BlockedBy
}

func readIssuePod(rt runtime.Runtime, issue, pod string) podReading {
	pods, ok := rt.(runtime.IssuePodReader)
	if !ok || pod == "" {
		return podUnread
	}
	live, read := pods.IssuePod(issue)
	switch {
	case !read:
		return podUnread
	case live != pod:
		return podGone
	default:
		return podRead
	}
}

type issuePodProcessReader interface {
	IssuePodProcess(issue, podUID string) runtime.IssuePodProcessState
}

func readAdmissionRoundPod(rt runtime.Runtime, issue, pod string) runtime.IssuePodProcessState {
	if pods, ok := rt.(issuePodProcessReader); ok {
		return pods.IssuePodProcess(issue, pod)
	}
	switch readIssuePod(rt, issue, pod) {
	case podRead:
		return runtime.IssuePodProcessAvailable
	case podGone:
		return runtime.IssuePodProcessAbsent
	default:
		return runtime.IssuePodProcessUnread
	}
}

func (s *supervision) endRoundOverAGonePod(ctx context.Context, issue string, group []supervise.Claim, round, pod string) {
	if round == "" {
		s.forgetPodRoom(ctx, issue, pod)
		s.log.Info("supervise: the pod this issue's claims record is not there, and no update round is open over it; nothing is decided of this issue",
			"issue", issue, "pod", pod)
		s.endWaitsOnLeftPod(ctx, issue, group)
		return
	}
	s.endRoundWhosePodWent(ctx, issue, s.noticeGroup(group), round, pod, podNotThereOverLine, podDeparture{})
}

type podOpeningStep struct {
	pauseHeld        bool
	roomHeld         bool
	roomErr          error
	round            string
	diskBlocked      string
	cacheWait        error
	repositoryUnread error
	reasons          string
	opened           bool
	held             podUpdateLimit
	heldSet          int
	heldNext         string
}

func (s *supervision) openPodUpdateUnderLimits(ctx context.Context, sweep *podUpdateSweep, issue string,
	told []supervise.Claim, pod, reasons string, repository ghrepo.Repository, clock roundClock) podOpeningStep {
	if clock.held() {
		return podOpeningStep{pauseHeld: true}
	}
	if reason := s.livePodVolumeBlock(issue, pod, clock.now); reason != "" {
		if opening := sweep.inFlight[issue]; supervise.PodOfRound(opening.round) == pod {
			s.forgetPodUpdateOpening(issue, opening.round)
		}
		return podOpeningStep{diskBlocked: reason}
	}
	room, err := s.podRoom(ctx, issue, pod, clock.now, sweep.roomWaits, sweep.roomErr)
	if err != nil {
		return podOpeningStep{roomErr: err}
	}
	if sweep.roomErr != nil && room.ActiveFor < podUpdateRoomBound {
		s.log.Info("supervise: cluster room is unread and no update round opens",
			"issue", issue, "pod", pod, "since", room.Since,
			"limit_at_if_unpaused", clock.now.Add(podUpdateRoomBound-room.ActiveFor).UTC(), "error", sweep.roomErr)
		return podOpeningStep{roomErr: sweep.roomErr}
	}
	round, wire := supervise.PodRound(pod), supervise.PodRoundAfter(pod, room.Withdrawals)
	if sweep.roomWaits > 0 && room.ActiveFor < podUpdateRoomBound {
		s.log.Info("supervise: no update round opens because "+podUpdateRoomReason,
			"issue", issue, "pod", pod, "since", room.Since, "limit_at_if_unpaused", clock.now.Add(podUpdateRoomBound-room.ActiveFor).UTC(),
			"waits", sweep.roomWaits, "reasons", reasons)
		return podOpeningStep{roomHeld: true}
	}
	if inFlight, again := sweep.reposts(issue, wire); again {
		s.openPodUpdate(told, round, wire, inFlight.reasons, repository)
		return podOpeningStep{round: wire, reasons: inFlight.reasons}
	}
	if limit, reached, held := sweep.holds(issue); held {
		return podOpeningStep{held: limit, heldSet: reached.set, heldNext: reached.next}
	}
	if !controllerAskedRound(reasons) {
		wait, unread := s.podUpdateCacheWait(ctx, issue, repository, false)
		if wait != nil || unread != nil {
			return podOpeningStep{cacheWait: wait, repositoryUnread: unread}
		}
	}
	opened := s.openPodUpdate(told, round, wire, reasons, repository)
	if opened {
		s.forgetEndedRound(issue, wire)
		s.recordPodUpdateOpening(sweep, issue, wire, reasons, clock.now)
	}
	return podOpeningStep{round: wire, reasons: reasons, opened: opened}
}

func readError(failed error) string {
	return farSideQuoted(failed.Error())
}

func (s *supervision) podUpdateCacheWait(ctx context.Context, issue string, repo ghrepo.Repository, confirm bool) (wait, unread error) {
	caches, ok := s.runtime.(runtime.RepositoryCacheGate)
	if !ok {
		return nil, nil
	}
	if s.plan.recordedRepository != nil {
		recorded, err := s.plan.recordedRepository(ctx, issue)
		if err != nil {
			return nil, fmt.Errorf("read the replacement pod's repository: %w", err)
		}
		if recorded != "" {
			repo, err = ghrepo.Parse("the replacement pod's repository", recorded)
			if err != nil {
				return nil, err
			}
		}
	}
	if confirm {
		return caches.CheckIssueRepositoryCache(ctx, issue, repo), nil
	}
	return caches.IssueRepositoryCacheWait(issue, repo), nil
}

func (s *supervision) openPodUpdate(group []supervise.Claim, round, wire, reasons string, repository ghrepo.Repository) bool {
	posted := postedClaims(group, round)
	reached := len(noticeClaims(group, round)) > 0
	if reasons == startupPodUpdateReasons {
		posted, reached = group, len(group) > 0
	}
	for _, c := range posted {
		s.supervisor.post(c.Token, supervise.PodUpdateOpen{Claim: c.Token, Round: wire, Reasons: reasons, Repository: repository})
	}
	return reached
}

func roundWithdrawalsOf(group []supervise.Claim, round string) int {
	var withdrawals int
	for _, c := range group {
		if memberOf(c, round) {
			withdrawals = max(withdrawals, c.UpdateRoundWithdrawals)
		}
	}
	return withdrawals
}

func wireRoundOf(group []supervise.Claim, round string) string {
	if withdrawals := roundWithdrawalsOf(group, round); withdrawals > 0 {
		return supervise.PodRoundAfter(supervise.PodOfRound(round), withdrawals)
	}
	return round
}

func (s *supervision) forgetEndedRound(issue, round string) {
	s.podUpdateEndedMu.Lock()
	defer s.podUpdateEndedMu.Unlock()
	delete(s.podUpdateEnded[issue], round)
}

func (s *supervision) endPodUpdates(issue, wire string) {
	s.keepEndedRound(issue, wire)
	s.forgetPodUpdateOpening(issue, wire)
	s.forgetLaunchRound(issue, wire)
	round := supervise.PodRound(supervise.PodOfRound(wire))
	for _, m := range s.supervisor.supervised() {
		if c := m.View().Claim; c.Issue == issue && (memberOf(c, round) || !supervise.IsGone(c.State)) {
			s.supervisor.post(c.Token, supervise.PodUpdateEnded{Claim: c.Token, Round: wire})
		}
	}
}

func (s *supervision) endWaitsOnLeftPod(ctx context.Context, issue string, group []supervise.Claim) {
	if !slices.ContainsFunc(group, func(c supervise.Claim) bool { return c.Locator == nil && podOf(c.AwaitsPod) != "" }) {
		return
	}
	pods, ok := s.runtime.(runtime.IssuePodReader)
	if !ok {
		return
	}
	live, read := pods.IssuePod(issue)
	if !read || live == "" {
		return
	}
	waits := slices.DeleteFunc(slices.Clone(group), func(c supervise.Claim) bool {
		left := podOf(c.AwaitsPod)
		return c.Locator != nil || left == "" || left == live || supervise.IsGone(c.State)
	})
	over := map[string]bool{}
	for _, c := range waits {
		round := supervise.PodRound(podOf(c.AwaitsPod))
		if memberOf(c, round) && !over[round] {
			over[round] = true
			s.endRoundWhosePodWent(ctx, issue, group, round, live, podWentOverLine, podDeparture{})
		}
	}
	for _, c := range waits {
		left := podOf(c.AwaitsPod)
		round := supervise.PodRound(left)
		if _, held := s.supervisor.Machine(c.Token); held && !over[round] {
			s.log.Info(leftPodWaitEndsLine, "issue", issue, "claim", c.Token, "pod", left, "live", live)
			s.supervisor.post(c.Token, supervise.PodUpdateEnded{Claim: c.Token, Round: round})
		}
	}
}

const leftPodWaitEndsLine = "supervise: a start of this issue waits for a pod the issue's Sandbox no longer holds; that wait ends as a round's end would end it"

func (s *supervision) keepEndedRound(issue, round string) {
	s.podUpdateEndedMu.Lock()
	defer s.podUpdateEndedMu.Unlock()
	if s.podUpdateEnded == nil {
		s.podUpdateEnded = map[string]map[string]bool{}
	}
	if s.podUpdateEnded[issue] == nil {
		s.podUpdateEnded[issue] = map[string]bool{}
	}
	s.podUpdateEnded[issue][round] = true
}

func (s *supervision) endedRounds(byIssue map[string][]supervise.Claim, prune bool) map[string]map[string]bool {
	s.podUpdateEndedMu.Lock()
	defer s.podUpdateEndedMu.Unlock()
	ended := make(map[string]map[string]bool, len(s.podUpdateEnded))
	for issue, rounds := range s.podUpdateEnded {
		for wire := range rounds {
			if recordsWireRound(byIssue[issue], wire) {
				if ended[issue] == nil {
					ended[issue] = map[string]bool{}
				}
				ended[issue][wire] = true
			} else if prune {
				delete(rounds, wire)
			}
		}
		if prune && len(rounds) == 0 {
			delete(s.podUpdateEnded, issue)
		}
	}
	return ended
}

func (s *supervision) roundOver(issue string, group []supervise.Claim, wire string) bool {
	return !recordsWireRound(group, wire) || s.sweepEnded(issue, wire)
}

type podReading int

const (
	podUnread podReading = iota
	podRead
	podGone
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
	for _, c := range group {
		loc := podLocator(c)
		if loc == nil {
			continue
		}
		drift, err := s.runtime.PodDrift(ctx, runtime.Known{Claim: c.Token, Locator: loc})
		if errors.Is(err, runtime.ErrPodGone) {
			return podDrift{reading: podGone}
		}
		if err != nil {
			if ctx.Err() == nil {
				s.log.Error("supervise: read whether this issue's pod has drifted", "issue", issue, "claim", c.Token, "error", err)
			}
			return podDrift{reading: podUnread}
		}
		reasons = reasons.Union(drift...)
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

func sha256ReviewHeadLack(rt runtime.Runtime, issue, pod string, c supervise.Claim) (runtime.DriftReason, bool) {
	heads, ok := rt.(runtime.IssuePodSHA256ReviewHeads)
	if !ok || pod == "" || c.Locator != nil || podOf(c.AwaitsPod) != pod || commitid.FormatName(c.ReviewLaunchHead) != commitid.SHA256 {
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

func forgetLeftPods(group []supervise.Claim) {
	used := map[string]bool{}
	for _, c := range group {
		if c.Locator == nil || !c.RunsNothing() {
			used[podOf(podLocator(c))] = true
		}
	}
	delete(used, "")
	if len(used) == 0 {
		return
	}
	for i, c := range group {
		if c.Locator != nil && c.RunsNothing() && !inRoundPod(c, c.UpdateRound) && !used[podOf(c.Locator)] {
			group[i].Locator = nil
		}
	}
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
	pod := supervise.PodOfRound(round)
	return pod != "" && c.Locator == nil && c.AwaitsPod != nil && podOf(c.AwaitsPod) == pod
}

func inRoundPod(c supervise.Claim, round string) bool {
	pod := supervise.PodOfRound(round)
	return pod != "" && podOf(c.Locator) == pod
}

func openPodRound(group []supervise.Claim) string {
	passedOver := ""
	for _, c := range group {
		switch {
		case !c.InPodRound():
		case !c.PassedOverByRound():
			return c.UpdateRound
		case passedOver == "":
			passedOver = c.UpdateRound
		}
	}
	if passedOver == "" || slices.ContainsFunc(group, func(c supervise.Claim) bool { return c.Locator != nil && !inRoundPod(c, passedOver) }) {
		return ""
	}
	return passedOver
}

type podOwnership int

const (
	walkOwnsNoPod podOwnership = iota
	walkOwnsSplitPods
	walkOwnsRecordedPod
	walkOwnsPodlessRound
)

func walkOwnsPod(group []supervise.Claim) (podOwnership, string) {
	pod, split := groupPod(group)
	switch {
	case split:
		return walkOwnsSplitPods, ""
	case pod != "":
		return walkOwnsRecordedPod, pod
	case openPodRound(group) != "":
		return walkOwnsPodlessRound, ""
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

func postedClaims(group []supervise.Claim, round string) []supervise.Claim {
	var posted []supervise.Claim
	for _, c := range group {
		if c.Session != "" || awaitsRoundPod(c, round) {
			posted = append(posted, c)
		}
	}
	return posted
}

func noticeClaims(group []supervise.Claim, round string) []supervise.Claim {
	var of []supervise.Claim
	for _, c := range postedClaims(group, round) {
		if !supervise.IsGone(c.State) {
			of = append(of, c)
		}
	}
	return of
}

func memberOf(c supervise.Claim, round string) bool {
	return c.UpdateRound == round
}

// roundWorkers are the members of a round whose role the round's pod runs.
func roundWorkers(group []supervise.Claim, round string) []supervise.Claim {
	var in []supervise.Claim
	for _, c := range group {
		if memberOf(c, round) && roundRolePresent(c, round) {
			in = append(in, c)
		}
	}
	return in
}

func roundRolePresent(c supervise.Claim, round string) bool {
	pod := supervise.PodOfRound(round)
	return c.RegisteredPods.Unknown || pod != "" && slices.Contains(c.RegisteredPods.Pods, pod)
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

// backgroundHold is the background work that the last activity report of a role that uses the plugin
// names. A report that has not come holds nothing: only work that a report names holds the pod, so a
// role whose plugin never reports after a turn keeps no pod without limit.
type backgroundHold struct {
	running map[string][]string
}

func (h backgroundHold) holds() bool {
	return len(h.running) > 0
}

func (h backgroundHold) attributes() []any {
	if len(h.running) == 0 {
		return nil
	}
	return []any{"background", h.running}
}

func (h backgroundHold) refusal() string {
	named := make([]string, 0, len(h.running))
	for _, label := range slices.Sorted(maps.Keys(h.running)) {
		named = append(named, fmt.Sprintf("%s reports background work (%s)", label, strings.Join(h.running[label], ", ")))
	}
	return strings.Join(named, "; ")
}

// weigh holds the pod for the background work that the claim's last report names, also where a turn
// started after that report: a turn ends no job that the report named.
func (h *backgroundHold) weigh(c supervise.Claim) {
	if c.RunsNothing() || c.ActivityAt.IsZero() || !c.ActivityBackground {
		return
	}
	if h.running == nil {
		h.running = map[string][]string{}
	}
	h.running[roundClaimName(c.Role, c.Token)] = c.ActivityKinds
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

func (s *supervision) requireRoundStops(ctx context.Context, issue, pod string) error {
	return s.supervisor.requireIssueScopeEnds(ctx, issue, s.runtime, func(scope runtime.ExecutionScope) bool {
		return !scope.StopRequestedAt.IsZero() && (scope.Locator == nil || podOf(scope.Locator) == pod)
	})
}

func podKnown(c supervise.Claim) runtime.Known {
	return runtime.Known{Claim: c.Token, Locator: podLocator(c)}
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

func podWentMessage(issue, round, reasons string, lost []supervise.Claim, recovery runtime.IssueVolumeRecovery, moved repositoryMove, departure podDeparture) string {
	disk := "The pod's disk went with the pod. Work that these roles did not push is lost."
	original := "The pod that ran this issue's roles is gone."
	ended := "The pod went before the round was over."
	inPod := "These roles were in the pod when it went"
	if departure.presentUnavailable {
		original = "The pod that ran this issue's roles is still present but unavailable."
		ended = "The pod became unavailable before the round was over."
		inPod = "These roles were in the pod when it became unavailable"
		disk = "The scratch disk's status is unverified. The daemon cannot confirm what happened to unpushed work."
	}
	kept := "The pod's disk is a kept volume, and the volume is still there. "
	restart := "The daemon starts each role again, in the same session, on a new pod. " + pushedWorkMessage(moved)
	blocked := recovery.BlockedBy
	if blocked == "" {
		blocked = departure.diskBlocked
	}
	switch {
	case (recovery.Kept || recovery.BlockedBy != "") && (blocked != "" || departure.mismatch != nil):
		disk = kept + keptDiskLocation(issue, "Work that these roles did not push", moved)
	case recovery.Kept:
		disk = kept + keptDiskMessage(issue, "Work that these roles did not push", moved)
	}
	if departure.mismatch != nil {
		restart = fmt.Sprintf("The daemon cannot restart these roles until the configured Codex selection matches the issue's admission. %s.", departure.mismatch)
		if blocked != "" {
			restart += " " + blockedVolumeRestart(blocked)
		}
	} else if blocked != "" {
		restart = blockedVolumeRestart(blocked)
	}
	if (blocked != "" || departure.mismatch != nil) && !moved.from.IsZero() {
		disk += " " + pushedWorkLocation(moved)
	}
	return fmt.Sprintf(`%s The daemon opened an update round over that pod (%s). %s %s

%s: %s. %s

%s`, original, round, roundOpenedFor(reasons), ended, inPod, roleStates(lost), disk, restart)
}

func blockedVolumeRestart(reason string) string {
	return fmt.Sprintf("Recovery is blocked because the configured disk cannot reuse the kept volume (%s). Restore a compatible disk configuration to restart the roles.", reason)
}

func keptDiskLocation(issue, unpushed string, moved repositoryMove) string {
	if !moved.from.IsZero() {
		if old, err := rolestart.WorkspaceDir(moved.from, issue); err == nil {
			return fmt.Sprintf("%[3]s is on that volume, in the workspace of `%[1]s` at `%[2]s`. When you can access the retained volume, read that work at `%[2]s`. ", moved.from, old, unpushed) +
				saveOldWork
		}
	}
	return unpushed + " is on that volume."
}

func pushedWorkLocation(moved repositoryMove) string {
	if moved.from.IsZero() {
		return "To find pushed work, fetch each task's assigned branch from its original repository. " + recoveryRefSource
	}
	pushed := fmt.Sprintf("To find pushed work, fetch each task's assigned branch from the repository `%s`. %s", moved.from, recoveryRefSource)
	if moved.unread() {
		return pushed + " The daemon could not read the repository that this issue's record holds now."
	}
	if moved.from == moved.to {
		return pushed
	}
	return pushed + fmt.Sprintf(" The issue now records the repository `%s`.", moved.to)
}

const recoveryRefSource = "Fetch any recovery ref separately from the repository recorded with it on the Dispatch task."

func pushedWorkMessage(moved repositoryMove) string {
	switch {
	case moved == (repositoryMove{}):
		return "To find pushed work, fetch each task's assigned branch at origin. " + recoveryRefSource
	case moved.unread():
		return fmt.Sprintf("The daemon could not read the repository that this issue's record holds now. "+
			"It does not know which repository is origin in the new pod. "+
			"To find pushed work, fetch each task's assigned branch from the repository `%s`. "+recoveryRefSource,
			moved.from)
	}
	return fmt.Sprintf("In the new pod, origin is the repository `%[2]s`. "+
		"To find pushed work, fetch each task's assigned branch from the repository `%[1]s`. "+recoveryRefSource,
		moved.from, moved.to)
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

const saveOldWork = "Have each role resolve only its own unpublished work. Push deliverable work to the assigned branch when safe and permitted. " +
	"To keep work that cannot safely go there, use a separate checkout and a new recovery branch. Record its repository, full ref and exact commit on the Dispatch task. " +
	"Verify that the ref names the recorded commit before removing any original changes. Each role can discard its own unwanted unpublished work. " +
	"Leave mixed, inherited or uncertain work in place and report it to the architect."

func keptDiskMessage(issue, unpushed string, moved repositoryMove) string {
	if moved != (repositoryMove{}) {
		if old, err := rolestart.WorkspaceDir(moved.from, issue); err == nil {
			if moved.unread() {
				return fmt.Sprintf("%[3]s is on that volume, "+
					"in the workspace of `%[1]s` at `%[2]s`. "+
					"The next pod of this issue mounts the volume. "+
					"If that pod makes a workspace of a different repository, "+
					"read that work at `%[2]s` in that pod. "+
					saveOldWork,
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
				saveOldWork,
				moved.from, moved.to, old, unpushed)
		}
	}
	return unpushed + " is on that volume. The next pod of this issue mounts the volume."
}
