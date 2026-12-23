package daemon

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const requestedPodUpdateReasons = "the project's controller asked for the replacement of this pod"

func (s *supervision) requestPodUpdate(ctx context.Context, issue string) (api.PodUpdateResponse, error) {
	answer, asked, err := s.postRequestedPodUpdate(ctx, issue)
	if err != nil || len(asked) == 0 {
		return answer, err
	}
	if err := s.awaitPodRoundRecorded(ctx, issue, answer.Round, asked); err != nil {
		return api.PodUpdateResponse{}, err
	}
	return answer, nil
}

func (s *supervision) postRequestedPodUpdate(ctx context.Context, issue string) (api.PodUpdateResponse, []claim.Token, error) {
	turn := s.podUpdateWalkTurn()
	bound := s.roundRecordBound()
	waiting, stopWaiting := context.WithTimeout(ctx, bound)
	defer stopWaiting()
	busy := "a sweep of this daemon's update rounds held its walk over the project's issues until %[1]s: the request for %[2]s waits for that walk while it lives and at most %[3]s. Nothing was read and nothing was opened; ask again in %[4]s, once that sweep has moved on"
	for {
		select {
		case turn <- struct{}{}:
		case <-waiting.Done():
			return s.refuseBusyPodUpdate(ctx, issue, bound, busy)
		}
		answer, asked, err := func() (api.PodUpdateResponse, []claim.Token, error) {
			defer func() { <-turn }()
			return s.decideRequestedPodUpdate(ctx, waiting, issue)
		}()
		if err != nil && waiting.Err() != nil && ctx.Err() == nil && errors.Is(err, context.DeadlineExceeded) {
			return s.refuseBusyPodUpdate(ctx, issue, bound,
				"a read the decision of the request for %[2]s makes under the walk's turn, of the pod's repository or of a project's pause's holds, did not answer until %[1]s: the request holds the turn while it lives and at most %[3]s, all told, and gave it back. Nothing was opened; ask again in %[4]s")
		}
		var inFlight podOperationInFlight
		if !errors.As(err, &inFlight) {
			return answer, asked, err
		}
		s.log.Info("supervise: the project's controller asked for the replacement of this issue's pod while an operation on it is in flight; the request waits for that operation's end",
			"issue", issue, "bound", bound)
		select {
		case <-inFlight.end:
		case <-waiting.Done():
			return s.refuseBusyPodUpdate(ctx, issue, bound,
				"a replacement of the pod of %[2]s, or the finish of a record one left standing, was in flight until %[1]s: the request waits for it while it lives and at most %[3]s, and opens no round beside it. Nothing was opened; ask again in %[4]s, once it has ended")
		}
		busy = "a sweep of this daemon's update rounds held its walk over the project's issues until %[1]s: the request for %[2]s waited for an operation on its pod to end, and then waits for that walk while it lives and at most %[3]s, all told. Nothing was opened; ask again in %[4]s, once that sweep has moved on"
	}
}

// podOperationInFlight is decideRequestedPodUpdate's decision on an issue with no round open over
// its pod whose replacement, or finish of standing records, is in flight (podOperationEnd): no
// answer yet, and the end to wait for before the request decides again (postRequestedPodUpdate).
type podOperationInFlight struct{ end <-chan struct{} }

func (podOperationInFlight) Error() string { return "an operation on the issue's pod is in flight" }

// refuseBusyPodUpdate refuses the controller's request as busy (api.PodUpdateBusy) where its wait,
// for the walk's turn or for an operation in flight, ended before it could decide. message takes,
// in this order, what ended the wait, the issue, the bound and the wait it asks for.
func (s *supervision) refuseBusyPodUpdate(ctx context.Context, issue string, bound time.Duration, message string) (api.PodUpdateResponse, []claim.Token, error) {
	ended := "the request's wait for it passed its bound"
	if err := ctx.Err(); err != nil {
		ended = fmt.Sprintf("the request ended (%v)", err)
	}
	// One sweep interval (plan.orphanSweep, a minute in a deployment) is the wait the answer asks
	// for. Only the sweep's walk holds the turn this long, one walk at a time and one a sweep
	// interval, so a walk that outlived the request's whole wait is one running long. Asked again
	// sooner, the request queues behind that same walk; asked a sweep interval later, it comes
	// after the time the sweep itself gives that walk before it walks again. An operation in
	// flight ends on its own goroutine, and a request asked again waits for it again.
	retry := s.plan.orphanSweep
	return api.PodUpdateResponse{}, nil, &api.PodUpdateRefused{Refusal: api.PodUpdateBusy, RetryAfter: retry, Message: fmt.Sprintf(message, ended, issue, bound, retry)}
}

// decideRequestedPodUpdate is postRequestedPodUpdate's decision on issue, made holding the walk's
// turn: an answer of requestPodUpdate's list, or podOperationInFlight where the request waits. Its
// reads of a project's pause's holds and of the pod's repository run under waits, the request's
// bound, so the request gives the turn back when either outlasts it. Once it decides to open, the
// open, its posts and its writes run under no cancel of ctx, so a bound or a request that ends
// there leaves no round half applied: a round is posted and charged, or nothing is.
func (s *supervision) decideRequestedPodUpdate(ctx, waits context.Context, issue string) (api.PodUpdateResponse, []claim.Token, error) {
	// The route refuses the request while the project release holds the project, but the release
	// can set its mark after that read: while this request waited for the turn, or for an
	// operation's end. Read under the turn, the mark either refuses it here, or the release waits
	// for this turn before it records anything (awaitPodUpdates).
	if s.plan.release.held() {
		return refusePodUpdate(api.PodUpdateReleased, "the pod update of %s refused: %s", issue, api.ProjectReleaseHeldSentence)
	}
	claims, err := s.supervisor.LiveClaims(ctx)
	if err != nil {
		return api.PodUpdateResponse{}, nil, fmt.Errorf("read the claims of %s: %w", issue, err)
	}
	_, byIssue := s.supervisor.podUpdateGroups(claims)
	group := byIssue[issue]
	if len(group) == 0 {
		return refusePodUpdate(api.PodUpdateNoClaim,
			"this daemon supervises no claim of %s that has not retired, so it runs no pod of that issue", issue)
	}
	now := s.plan.clock.Now()
	sweep := s.readPodUpdateSweep(now, byIssue)
	if ended := sweep.ended[issue]; ended != "" {
		group = sweep.asEnded(issue, group)
		if openPodRound(group) == "" {
			return refusePodUpdate(api.PodUpdatePodChanging,
				"the update round %s of %s has ended, and a claim of the issue records it until that claim's machine takes the end; a sweep then reads the issue afresh. Nothing was opened; ask again then", ended, issue)
		}
	}
	pod, split := groupPod(group)
	open := openPodRound(group)
	if open != "" && (split || pod == "" || open == supervise.PodRound(pod)) {
		return api.PodUpdateResponse{Round: open, Reasons: s.roundTerms(group, open)}, nil, nil
	}
	holds, err := s.podPauseHolds(waits, issue, group, now)
	if err != nil {
		return api.PodUpdateResponse{}, nil, fmt.Errorf("read whether a project's pause holds the pod of %s: %w", issue, err)
	}
	if pod == "" && open == "" && holds[issue].holds.unused() {
		if reader, ok := s.runtime.(runtime.IssuePodReader); ok {
			if current, read := reader.IssuePod(issue); read {
				pod = current
			}
		}
	}
	switch {
	case split:
		return refusePodUpdate(api.PodUpdatePodChanging,
			"the claims of %s record two pods: a replacement of the issue's pod is in flight, and a sweep reads it settled once that replacement ends. Nothing was opened; ask again then", issue)
	case open != "":
		return refusePodUpdate(api.PodUpdatePodChanging,
			"the update round %s of %s is over a pod its claims no longer record, and a sweep ends it once it reads the pod gone. Nothing was opened; ask again then", open, issue)
	}
	if end, active := s.podOperationEnd(issue); active {
		return api.PodUpdateResponse{}, nil, podOperationInFlight{end: end}
	}
	if pod == "" {
		return refusePodUpdate(api.PodUpdateNoPod,
			"no claim of %s records a process in a pod: each one is suspended or between launches, or runs in no pod at all. Nothing was opened; ask again once a claim of the issue runs in its pod", issue)
	}
	told := s.noticeGroup(group)
	round := supervise.PodRound(pod)
	asked := noticeClaims(told, round)
	if len(asked) == 0 {
		return refusePodUpdate(api.PodUpdateNoPod,
			"no claim of %s runs a worker in its pod %s that an update round could ask: none has a session or waits on that pod for its launch, or each one that does has failed. Nothing was opened; retry an agent that failed, or ask again once an agent of the issue has registered", issue, pod)
	}
	tokens := make([]claim.Token, len(asked))
	for i, c := range asked {
		tokens[i] = c.Token
	}
	built, err := s.podBuiltFrom(waits, issue, group)
	if err != nil {
		return api.PodUpdateResponse{}, nil, fmt.Errorf("read the repository the pod of %s was built from: %w", issue, err)
	}
	clock := s.roundClockAt(now, holds[issue])
	step := s.openPodUpdateUnderLimits(context.WithoutCancel(ctx), &sweep, issue, told, pod, requestedPodUpdateReasons, built, clock)
	if step.pauseHeld {
		return refusePodUpdate(api.PodUpdatePauseHeld,
			"a project's pause holds pod %s of %s, which a claim of the issue records, and the hold is still needed: a pause began after the request read the project as running, or more than a launch that waits for this pod's round still needs the pod, such as a claim with a process in it. Nothing was opened. Ask again at a later wake: the hold ends once a role of the pod is ready, and a round over a held pod that nothing needs, or only such launches, replaces it only after the launcher reads every visible jj commit and every Git ref outside jj's own on its disk and finds nothing that origin lacks", pod, issue)
	}
	if step.held != "" {
		return refusePodUpdate(api.PodUpdateLimited, "%s", podUpdateLimitHolds(issue, step.held, step.heldSet))
	}
	if step.opened {
		s.log.Info("supervise: the project's controller asked for the replacement of this issue's pod; its update round is posted",
			"issue", issue, "round", round, "pod", pod, "roles", namesOf(asked))
	}
	return api.PodUpdateResponse{Round: round, Reasons: step.reasons, Opened: step.opened}, tokens, nil
}

func (s *supervision) podBuiltFrom(ctx context.Context, issue string, group []supervise.Claim) (ghrepo.Repository, error) {
	pod, err := podRepository(ctx, s.runtime, slices.Values(group))
	if err != nil {
		return ghrepo.Repository{}, err
	}
	return s.parsePodRepository(issue, pod), nil
}

const defaultPodRoundRecordBound = 30 * time.Second

func (s *supervision) roundRecordBound() time.Duration {
	if s.podRoundRecordBound > 0 {
		return s.podRoundRecordBound
	}
	return defaultPodRoundRecordBound
}

func (s *supervision) awaitPodRoundRecorded(ctx context.Context, issue, round string, asked []claim.Token) error {
	bound := s.roundRecordBound()
	waiting, cancel := context.WithTimeout(ctx, bound)
	defer cancel()
	handled := make(chan struct{}, len(asked))
	for _, token := range asked {
		done := make(chan struct{})
		s.supervisor.drained(token, done)
		go func() {
			select {
			case <-done:
				handled <- struct{}{}
			case <-waiting.Done():
			}
		}()
	}
	for range asked {
		select {
		case <-handled:
		case <-waiting.Done():
			return s.podRoundUnrecorded(ctx, issue, round, bound)
		}
		recorded, err := s.podRoundRecorded(ctx, issue, round)
		if err != nil {
			return err
		}
		if recorded {
			return nil
		}
	}
	return s.podRoundUnrecorded(ctx, issue, round, bound)
}

func (s *supervision) podRoundUnrecorded(ctx context.Context, issue, round string, bound time.Duration) error {
	if recorded, err := s.podRoundRecorded(ctx, issue, round); err != nil || recorded {
		return err
	}
	return &api.PodUpdateRefused{Refusal: api.PodUpdateNotRecorded, Message: fmt.Sprintf(
		"the daemon posted the update round %s to the claims of %s, and no claim recorded it within %s: a claim's machine is busy, as in a relaunch, or the claim's agent stopped. The round is not one the sweeps carry yet. Read updateRound on the claims of %s, and ask again: a later request answers the round once a claim records it",
		round, issue, bound, issue)}
}

func (s *supervision) podRoundRecorded(ctx context.Context, issue, round string) (bool, error) {
	claims, err := s.supervisor.IssueClaims(ctx, issue)
	if err != nil {
		return false, fmt.Errorf("read the claims of %s for the record of round %s: %w", issue, round, err)
	}
	return slices.ContainsFunc(claims, func(c supervise.Claim) bool {
		return c.Issue == issue && c.State != supervise.StateRetired && memberOf(c, round)
	}), nil
}

func podUpdateLimitHolds(issue string, limit podUpdateLimit, number int) string {
	why := "this daemon opened an update round less than a minute ago. Nothing was opened; ask again in a minute"
	if limit == limitPodUpdateOpenRounds {
		why = "that many issues hold an open update round now. Nothing was opened; ask again once one of those rounds ends"
	}
	return fmt.Sprintf("the project's %s (%d) holds back the update round of %s: %s", limit, number, issue, why)
}

func refusePodUpdate(refusal api.PodUpdateRefusal, format string, args ...any) (api.PodUpdateResponse, []claim.Token, error) {
	return api.PodUpdateResponse{}, nil, &api.PodUpdateRefused{Refusal: refusal, Message: fmt.Sprintf(format, args...)}
}
