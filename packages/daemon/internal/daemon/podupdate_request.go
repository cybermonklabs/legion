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

// requestedPodUpdateReasons is the reasons a round the project's controller asked for records
// (requestPodUpdate). The round's ask states them to each role ("The reasons are: …",
// supervise.UpdateTask), and every later notice of the round names them, as a drift's round
// names what drifted.
const requestedPodUpdateReasons = "the project's controller asked for the replacement of this pod"

// requestPodUpdate opens the update round over issue's pod on the request of the project's
// controller (api.Options.RequestPodUpdate, the route POST /legion/v1/issues/pod-update). The
// round is the one a drift opens, opened through the sweep's own opening step
// (openPodUpdateUnderLimits): posted to every claim of the issue that has run a worker, and to
// every claim whose launch waits on the pod (openPodUpdate, postedClaims), charged to the
// project's limits as the sweep charges an opening (recordPodUpdateOpening), and carried from then
// on by the sweep alone. Its reasons say the controller asked for it (requestedPodUpdateReasons),
// and it records the repository the pod was built from at its open, as a drift's round does
// (podBuiltFrom), so each message of the round on the issue names the work by that repository
// where a correction has moved the issue's record since (roundMove).
// The sweep asks each role of the pod, at the first sweep that reads the round recorded on its
// claim, to push its work and answer ready_for_update (askRound). The round reaches its end once
// every role it asks has answered, no turn runs and no claim with a process in the pod reports
// background work that runs or has sent no report since its last turn started
// (roundEnd.holding), or at the round's bound whatever they said (completePodUpdate). Its reasons
// carry no runtime.BreakingDrift mark, so the round replaces the pod only where the read of the
// workspace before the replacement (readPodWorkspace) finds nothing that no branch or tag on origin
// holds. Where that read finds such work, or fails, the round keeps the pod and ends with no
// replacement (roundKeeps, keepPodForRound), and the open phase's worker or the issue's architect
// is told (recordPodKept). The request opens its round over a pod an earlier round kept as well,
// over which the walk opens none for drift its roles keep working under, and none for a start that
// waits on it where that keep holds the round back (podKeepStands); that round's read keeps the
// pod again where it still finds work. No drift is needed for any of that: a round open over the
// pod its claims record goes on, drift or no drift, until it replaces or keeps its pod, or the pod
// is gone (reconcileIssuePodUpdate).
//
// It reads the issue as the sweep groups it — every claim of the issue that has not retired — and
// answers, in this order:
//
//   - a sweep's walk holding the turn the request waits for (podUpdateWalk) until ctx ends, or
//     for the rest of the bound the request waits for it (roundRecordBound): refused, the sweep
//     is busy (api.PodUpdateBusy), with nothing opened, and nothing read where it is the
//     request's first wait, and the answer names which of the two ended the wait and the bound,
//     and asks the caller to wait one sweep interval before it asks again.
//   - the project release's mark, read under the turn: refused (api.PodUpdateReleased), as the
//     route refuses the request while the release holds (409 PROJECT_RELEASED). The route reads
//     the mark first; this reading catches a release that set it while the request waited for the
//     turn or for an operation's end.
//   - no such claim: refused (api.PodUpdateNoClaim). An issue of another project is one, since
//     this daemon runs no claim of it.
//   - a round this daemon has ended whose end a claim of the issue has not taken yet
//     (podUpdateEnded, read without pruning: see below): the issue is read as that end leaves
//     it, as the sweep reads it (podUpdateSweep.asEnded, reconcileIssuePodUpdate). Where no claim
//     then records another round, refused, the pod is changing (api.PodUpdatePodChanging): what
//     the claims record of the pod can still be the pod the ended round was opened over, and a
//     round opened from it would be the ended round again.
//   - a round open over the issue's pod: that round, opened nothing new. A round over the pod the
//     claims record, a round whose claims record no pod at all (podlessRound carries it) and a
//     round whose claims record two pods (a replacement in flight) are each the one this
//     issue's pod is in.
//   - claims in two pods with no round open, or a round open over a pod the claims no longer
//     record, which the next sweep ends: refused, the pod is changing (api.PodUpdatePodChanging).
//     Opened over the pod in its place, the round would write over the record of the round before
//     it that the sweep reads to say what that pod took with it (podWentWithoutItsRound).
//   - a replacement of the issue's pod, or the finish of its standing replacement records, in
//     flight (podOperationEnd): the request gives the walk's turn back, waits for that
//     operation's end, then takes the turn again and reads the issue afresh, and waits again for
//     an operation that started meanwhile. These waits and the waits for the turn share the
//     request's one bound (roundRecordBound). Past it, or once ctx ends, it is refused, busy
//     (api.PodUpdateBusy), naming the operation in flight, with nothing opened, and asked to wait
//     one sweep interval.
//   - no claim records a pod, and the issue's pause hold is not unused, or the runtime holds no
//     pod of the issue: refused (api.PodUpdateNoPod). A pod whose hold nothing needs any more
//     (podHolds.unused) is one whose roles the pause stopped, so no claim records it; the request
//     reads it from the runtime (runtime.IssuePodReader).
//   - no claim whose machine would record the round (noticeClaims) — none has a session or waits
//     on that pod for its launch, or every one that does has failed: refused (api.PodUpdateNoPod).
//   - a project's pause holds the issue's pod and the hold is still needed (podPauseHolds,
//     podHolds.held): refused (api.PodUpdatePauseHeld). No round opens over such a pod whoever
//     asks for it, so the opening step the sweep and this request share answers that hold first
//     (openPodUpdateUnderLimits), and this request words it. Only a pod a claim records comes
//     this far with such a hold, since the pod the runtime gives is read only for an unused hold.
//     So the hold is a pause that began after the route read the project as running (the route
//     refuses the request with PROJECT_PAUSED while the project is paused, before it asks the
//     daemon), or, after the resume, a hold that more than launches waiting on this pod's round
//     still needs (podHolds.awaited). A hold that nothing needs, or only such launches, refuses
//     nothing: the round's replacement then waits for the launcher's all-heads read of the disk,
//     and a read that finds work origin lacks, or that cannot be made, keeps the pod.
//   - this daemon's own opening of the round still in flight, posted and not yet recorded by any
//     claim (podUpdateOpened, read without pruning: see below): that opening, posted again with
//     its own reasons, opened nothing new.
//   - a limit of the project that holds the opening back, read as the sweep reads it, against a
//     sweep read for this one request (readPodUpdateSweep, podUpdateSweep.holds): refused,
//     naming the limit (api.PodUpdateLimited). The request is not kept: the controller asks again.
//   - otherwise the round is opened, and answered with opened true.
//
// The ended rounds and the openings in flight are read as the sweep reads them, and only the
// sweep's walk prunes either record (beginPodUpdateSweep); this request reads them and drops
// nothing (readPodUpdateSweep). The walk reads its claims before it takes the turn this request
// holds, so this request's claims can be newer than the claims that walk decides from. An entry
// dropped on them would be gone from under that walk: a round whose end a relaunching member's
// machine took in between is still on that member's claim in the walk's read, and the walk would
// end it again and write a second lost-work message on the issue (podWentWithoutItsRound); an
// opening a claim recorded in between is no round in the walk's read, and the walk would charge
// the limits for it again.
//
// A round it posted, opened or in flight, is answered only once a claim of the issue records it
// in the store (awaitPodRoundRecorded). The post is asynchronous and lives in memory alone
// (supervisor.post): a daemon that stops before a machine takes it loses it, and the record of
// the opening this daemon keeps (podUpdateOpened) goes with it. A round a claim records is the
// store's, which a restart restores, and every sweep from then on carries it and posts it again to
// every claim it blocks, drift or no drift, until its end (reconcileIssuePodUpdate): the
// replacement of its pod, or its keep where the read before the replacement finds work or fails
// (roundKeeps). So a 200 always names a round the sweeps carry to its end. A round no claim
// records within the bound is refused (api.PodUpdateNotRecorded): its post may still land, which a
// later request answers as the round open over the pod.
//
// It holds the walk's turn (podUpdateWalk) from its read of the claims to its post, so the claims
// it decides from are no older than the last sweep's walk, the limits it reads are the ones it
// charges, and no sweep's walk opens a round on them in between. It waits for that turn, and for
// an operation in flight on the issue's pod, while ctx lives and at most the bound of its wait for
// the record (roundRecordBound), all its waits together, since a sweep's walk holds the turn
// across the store reads and writes of every issue of the project: the API sets no deadline on the
// request and the controller's client sets no timeout, so ctx alone ends only once the caller has
// gone, when the refusal reaches nobody, and a caller still there would wait out the whole walk.
// The wait for the record is made after, outside that turn: a machine in a relaunch can hold the
// post for minutes, and the sweep's walk must not wait on it.
//
// The walk reads nothing from the API server under that turn: the finish of each standing
// replacement record reads the act from it, two reads of up to 30 seconds each (the sandbox
// runtime's ReadAct, apiTimeout), on a goroutine of its own that the walk registers active under
// the turn (standingReplacements, finishStanding), as each replacement runs on one. The request
// waits for such an operation without the turn, so it holds up no walk, and opens no round
// beside a replacement that is still being made or finished.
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

// postRequestedPodUpdate is requestPodUpdate's decision, made holding the walk's turn
// (podUpdateWalk), and the post of the round it decides on. Where the decision finds an operation
// in flight on the issue's pod (podOperationInFlight), it gives the turn back, waits for that
// operation's end, and decides again under the turn. It waits for the turn, for those ends and for
// the decision's own waits on other components (decideRequestedPodUpdate) while ctx lives and at
// most roundRecordBound, all told, and where those do not let it decide refuses the request as busy
// (api.PodUpdateBusy), naming what it waited for and which ended the wait: so the request holds the
// walk's turn at most for that bound, and a busy answer opened no round. It answers the round and
// the claims whose machines record the round once the post lands (noticeClaims), whose record of it
// the answer then waits for; none where the claims record the round already.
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
	// The request's limit counts open rounds across the project, so it reads the project's live
	// claims (store.LiveClaims): the walk's groups drop every retired claim (podUpdateGroups).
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

// podBuiltFrom is the repository the group's pod was built from, read through the claim the walk
// reads it through (podRepository) and parsed as the walk parses it (parsePodRepository), for the
// round the project's controller asks for (postRequestedPodUpdate). That round records it at its
// open, as a drift's round records the repository groupDrift read (supervise.Claim.UpdateRepository),
// and the zero Repository for a pod that names none. A read that fails is an error, and the request
// opens no round on it: the open fixes the round's terms, so a round opened on it would record no
// repository for its whole life, which is why the walk opens none on such a read either (podUnread).
func (s *supervision) podBuiltFrom(ctx context.Context, issue string, group []supervise.Claim) (ghrepo.Repository, error) {
	pod, err := podRepository(ctx, s.runtime, slices.Values(group))
	if err != nil {
		return ghrepo.Repository{}, err
	}
	return s.parsePodRepository(issue, pod), nil
}

// defaultPodRoundRecordBound is how long the controller's request waits for the walk's turn
// (postRequestedPodUpdate), and then for a claim to record the round it posted
// (awaitPodRoundRecorded), where supervision sets no bound of its own (roundRecordBound).
const defaultPodRoundRecordBound = 30 * time.Second

// roundRecordBound is the bound on each of the controller's request's two waits: for the walk's
// turn (postRequestedPodUpdate) and for a claim's record of the round it posted
// (awaitPodRoundRecorded). It is supervision.podRoundRecordBound, defaultPodRoundRecordBound
// where that is unset, read here alone so the two waits cannot drift apart.
func (s *supervision) roundRecordBound() time.Duration {
	if s.podRoundRecordBound > 0 {
		return s.podRoundRecordBound
	}
	return defaultPodRoundRecordBound
}

// awaitPodRoundRecorded waits until a claim of issue records round in the store, or the bound
// passes (roundRecordBound). Each asked claim's machine is handed a mark behind every event
// posted to it before — the round's post among them — which its feeder closes once it has handled
// them (supervisor.drained), and the store is read once a mark closes, so no poll and no clock
// decides it: a machine that takes the post writes the round to its claim's row before it reaches
// the mark (supervise's openPodUpdate). A machine busy in a long decision, a relaunch, holds its
// mark until that decision ends, and a round no claim has recorded at the bound is refused
// (api.PodUpdateNotRecorded).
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

// podRoundUnrecorded is the refusal of a round no claim recorded, unless the store, read once
// more, says one has.
func (s *supervision) podRoundUnrecorded(ctx context.Context, issue, round string, bound time.Duration) error {
	if recorded, err := s.podRoundRecorded(ctx, issue, round); err != nil || recorded {
		return err
	}
	return &api.PodUpdateRefused{Refusal: api.PodUpdateNotRecorded, Message: fmt.Sprintf(
		"the daemon posted the update round %s to the claims of %s, and no claim recorded it within %s: a claim's machine is busy, as in a relaunch, or the claim's agent stopped. The round is not one the sweeps carry yet. Read updateRound on the claims of %s, and ask again: a later request answers the round once a claim records it",
		round, issue, bound, issue)}
}

// podRoundRecorded is whether a claim of issue that has not retired records round in the store.
func (s *supervision) podRoundRecorded(ctx context.Context, issue, round string) (bool, error) {
	claims, err := s.supervisor.IssueClaims(ctx, issue)
	if err != nil {
		return false, fmt.Errorf("read the claims of %s for the record of round %s: %w", issue, round, err)
	}
	return slices.ContainsFunc(claims, func(c supervise.Claim) bool {
		return c.Issue == issue && c.State != supervise.StateRetired && memberOf(c, round)
	}), nil
}

// podUpdateLimitHolds is the sentence of a refusal a limit of the project made (requestPodUpdate),
// naming the limit as legion.yaml names it and number, the number it is set to
// (podUpdateAllowance.set).
func podUpdateLimitHolds(issue string, limit podUpdateLimit, number int) string {
	why := "this daemon opened an update round less than a minute ago. Nothing was opened; ask again in a minute"
	if limit == limitPodUpdateOpenRounds {
		why = "that many issues hold an open update round now. Nothing was opened; ask again once one of those rounds ends"
	}
	return fmt.Sprintf("the project's %s (%d) holds back the update round of %s: %s", limit, number, issue, why)
}

// refusePodUpdate is postRequestedPodUpdate's refusal, its sentence written as format says.
func refusePodUpdate(refusal api.PodUpdateRefusal, format string, args ...any) (api.PodUpdateResponse, []claim.Token, error) {
	return api.PodUpdateResponse{}, nil, &api.PodUpdateRefused{Refusal: refusal, Message: fmt.Sprintf(format, args...)}
}
