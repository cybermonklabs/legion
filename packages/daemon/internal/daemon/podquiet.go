package daemon

// podquiet.go replaces an issue's pod on an older image at a quiet moment (INFRA-3570 design row
// 28). A new image reaches the daemon only with the daemon's own start, so at its start the daemon
// marks each issue pod whose drift holds the image (runtime.DriftImage) and opens no round
// (markOldImagePods). The end of a turn and a session's report that its own work stopped are each a
// write of a claim, which the store hands the daemon once it commits (store.Store.TrackClaimEvents,
// claimEvent). At each such event of a claim of a marked issue the daemon replaces the pod where it
// is quiet (replaceMarkedPods, replaceQuietPod), by a round's own call (replaceForRound): the read of
// the workspace before it, the record written before the call, the last word under the pod's launch
// turn and the finish after it. Each role pushes its own work at the end of each turn, so the
// replacement saves nothing: a read that finds work origin does not hold, or that fails, keeps the
// pod (roundKeeps), and a later event reads again. It asks no role anything, records no round on any
// claim and takes no part in the minute walk (reconcilePodUpdates). Every other kind of drift that
// drains waits for the pod to be next made.

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// quietMarks is the pods the daemon's start marked, by issue (markOldImagePods), the marked issues
// an event of one of their claims named since the last pass (claimEvent), and the moments of the
// replacements of the last minute, which `pod_update_rounds_per_minute` bounds.
type quietMarks struct {
	mu      sync.Mutex
	marked  map[string]quietMark
	pending map[string]bool
	made    []time.Time
	wake    chan struct{}
}

// quietMark is one marked pod and the reasons its drift gave at the start.
type quietMark struct {
	pod, reasons string
}

func newQuietMarks() *quietMarks {
	return &quietMarks{marked: map[string]quietMark{}, pending: map[string]bool{}, wake: make(chan struct{}, 1)}
}

// mark marks issue's pod and names the issue for the next pass.
func (q *quietMarks) mark(issue string, m quietMark) {
	q.mu.Lock()
	q.marked[issue], q.pending[issue] = m, true
	q.mu.Unlock()
	q.poke()
}

// event names issue for the next pass where its pod is marked, and answers whether it is.
func (q *quietMarks) event(issue string) bool {
	q.mu.Lock()
	_, marked := q.marked[issue]
	if marked {
		q.pending[issue] = true
	}
	q.mu.Unlock()
	if marked {
		q.poke()
	}
	return marked
}

func (q *quietMarks) poke() {
	select {
	case q.wake <- struct{}{}:
	default:
	}
}

// quietMarkedLine is the line of each pod the daemon's start marks.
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
const quietKeptLine = "supervise: the read of this issue's pod on an older image found work origin does not hold, or failed; the pod and its roles keep working on the old image, and the next read waits for a role of the issue to start or run a turn, or an hour"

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
		"The daemon reads the workspace again after a role of this issue starts or runs a turn, or one hour after this read, and replaces the pod then.",
		"You are told this once."), " ")
}

// quietKeptMessage is the issue's architect's workspace-kept notice for a quiet replacement whose
// read kept the pod (recordPodKept): the pod is kept, why, the claims' states, when the daemon reads
// again, and what lets the replacement go on. The architect reads it in its session and people read
// it in its history, so it follows ASD-STE100.
func quietKeptMessage(issue, pod string, claims store.ClaimStates, failed error) string {
	states := "The claims of " + issue + " are: " + claims.String() + "."
	if len(claims) == 0 {
		states = "The daemon holds no claim of " + issue + "."
	}
	found := "The read found work that no branch or tag on origin holds."
	if failed != nil {
		found = "The read failed. The error of the read, in quotes, is: " + readError(failed) + "."
	}
	return strings.Join([]string{
		"The daemon did not replace the pod of " + issue + " (pod " + pod + "), which runs on an older image.",
		"Before the daemon replaces such a pod, it reads the workspace.",
		found,
		states,
		"The pod and its roles keep working on the old image.",
		"The daemon reads again after a role of " + issue + " starts or runs a turn, or one hour after this read, and replaces the pod when the read finds nothing that origin does not hold.",
		"To let the replacement go on, push the work of each working copy to its branch.",
	}, " ")
}

// markOldImagePods marks, at the daemon's start, each issue pod a live claim records whose drift
// holds a new image and opens no round (runtime.DriftReasons.OpensRound false: drift that breaks
// the pod, or that a start waits on, is the update round's), and names each for the first pass, so
// a pod already quiet at the start is replaced then. A pod whose drift cannot be read is not marked
// and is logged.
func (s *supervision) markOldImagePods(ctx context.Context) {
	if s.quiet == nil {
		return
	}
	claims, err := s.sweepClaims(ctx)
	if err != nil {
		if ctx.Err() == nil {
			s.log.Error("supervise: read the claims to mark the pods on an older image; no pod is marked", "error", err)
		}
		return
	}
	issues := map[string]bool{}
	for _, c := range claims {
		if c.Issue != "" {
			issues[c.Issue] = true
		}
	}
	for _, issue := range slices.Sorted(maps.Keys(issues)) {
		_, live, _ := s.liveGroupDeciding(claimsOf(claims, issue))
		pod, split := groupPod(live)
		if pod == "" || split {
			continue
		}
		through, reached := podProcess(live, supervise.PodRound(pod))
		if !reached {
			continue
		}
		reasons, err := s.runtime.PodDrift(ctx, podKnown(through))
		if err != nil {
			if ctx.Err() == nil {
				s.log.Warn("supervise: read the drift of this issue's pod at the start; it is not marked for a quiet replacement", "issue", issue, "pod", pod, "error", err)
			}
			continue
		}
		if !slices.Contains(reasons.Kinds(), runtime.DriftImage) || reasons.OpensRound() {
			continue
		}
		s.quiet.mark(issue, quietMark{pod: pod, reasons: reasons.String()})
		s.log.Info(quietMarkedLine, "issue", issue, "pod", pod, "kinds", reasons.Kinds())
	}
}

// claimEvent is store.Store.TrackClaimEvents' callback: a write of a claim of issue committed, a
// turn's end or a session's report among them. It names a marked issue for the next pass of the
// quiet replacements (replaceMarkedPods) and wakes the silence deadlines. It runs on the writer's
// goroutine, so it only queues.
func (s *supervision) claimEvent(issue string) {
	if s.quiet != nil {
		s.quiet.event(issue)
	}
	s.wakeSilences()
}

// runQuietReplacements marks the pods on an older image once, at the daemon's start, and then
// makes each pass the events ask for, until ctx ends (replaceMarkedPods).
func (s *supervision) runQuietReplacements(ctx context.Context) {
	if s.quiet == nil {
		return
	}
	s.markOldImagePods(ctx)
	for {
		wait := s.replaceMarkedPods(ctx)
		var timer *time.Timer
		var after <-chan time.Time
		if wait > 0 {
			timer = time.NewTimer(wait)
			after = timer.C
		}
		select {
		case <-ctx.Done():
		case <-s.quiet.wake:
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

// replaceMarkedPods tries each marked issue an event named since the last pass, in key order
// (replaceQuietPod). Each replacement it begins takes one of the minute's replacements
// (`pod_update_rounds_per_minute`, no bound where the key is unset); an issue the bound holds back
// stays named, and the answer is how long until the bound lets one more begin, zero where no
// issue waits on it.
func (s *supervision) replaceMarkedPods(ctx context.Context) time.Duration {
	q := s.quiet
	q.mu.Lock()
	named := slices.Sorted(maps.Keys(q.pending))
	q.mu.Unlock()
	for _, issue := range named {
		if ctx.Err() != nil {
			return 0
		}
		now := s.plan.clock.Now()
		q.mu.Lock()
		q.made = slices.DeleteFunc(q.made, func(at time.Time) bool { return now.Sub(at) >= time.Minute })
		if limit := s.cfg.PodUpdateRoundsPerMinute; limit != nil && len(q.made) >= *limit {
			wait := time.Minute - now.Sub(q.made[0])
			q.mu.Unlock()
			return max(wait, time.Millisecond)
		}
		m, marked := q.marked[issue]
		delete(q.pending, issue)
		q.mu.Unlock()
		if !marked {
			continue
		}
		if s.replaceQuietPod(ctx, issue, m) {
			q.mu.Lock()
			q.made = append(q.made, now)
			q.mu.Unlock()
		}
	}
	return 0
}

// replaceQuietPod replaces issue's marked pod, m, where it is quiet now, and answers whether it
// began the replacement. It reads the issue's claims and passes the pod over where the claims no
// longer record it (the mark goes: the pod moved), a project's pause holds, the pod is not quiet
// (quietReading), a replacement record of the issue stands (finishReplacements finishes it first),
// or a keep of the pod stands (podKeepStands: a read that kept the pod holds the next one until a
// claim of the issue starts or runs a turn, an hour after a read that failed, or until the pod
// moves). Otherwise it reads the workspace and replaces the pod through a role's process
// (ReplacePod), by the round's call (replaceForRound), whose last word reads the quiet again under
// the pod's launch turn (quietReplacementDue).
func (s *supervision) replaceQuietPod(ctx context.Context, issue string, m quietMark) bool {
	round := supervise.PodRound(m.pod)
	at := s.plan.clock.Now()
	claims, err := s.supervisor.IssueClaims(ctx, issue)
	if err != nil {
		if ctx.Err() == nil {
			s.log.Error("supervise: read this issue's claims before the quiet replacement of its pod; nothing was replaced", "issue", issue, "pod", m.pod, "error", err)
		}
		return false
	}
	group := claimsOf(claims, issue)
	told, live, deciding := s.liveGroupDeciding(group)
	if pod, split := groupPod(live); split || pod != m.pod {
		s.quiet.mu.Lock()
		delete(s.quiet.marked, issue)
		s.quiet.mu.Unlock()
		return false
	}
	clock := s.roundClockNow()
	if clock.held() {
		return false
	}
	through, held := quietReading(live, deciding, round)
	if held != "" {
		return false
	}
	standing, err := s.supervisor.store.PodReplacements(ctx, s.plan.project)
	if err != nil || slices.ContainsFunc(standing, func(r store.PodReplacement) bool { return r.Issue == issue }) {
		if err != nil && ctx.Err() == nil {
			s.log.Error("supervise: read the standing replacement records before the quiet replacement of this issue's pod; nothing was replaced", "issue", issue, "pod", m.pod, "error", err)
		}
		return false
	}
	if _, stands, err := s.podKeepStands(ctx, issue, m.pod, group, time.Time{}, clock.now); err != nil || stands {
		if err != nil && ctx.Err() == nil {
			s.log.Error("supervise: read whether a keep of this issue's pod stands; the pod is not replaced now", "issue", issue, "pod", m.pod, "error", err)
		}
		return false
	}
	s.log.Info(quietReplacementLine, "issue", issue, "round", round, "pod", m.pod, "reasons", m.reasons)
	s.replaceForRound(ctx, podReplacement{issue: issue, round: round, pod: m.pod, reasons: m.reasons, quiet: true}, at, told, live, nil, clock, roundCall{
		process: podKnown(through),
		name:    "quiet replacement",
		notDue:  "supervise: the quiet replacement of this issue's pod was no longer due when its pod's launch turn came; nothing was replaced",
		failed:  "supervise: replace this issue's quiet pod on an older image; the next sweep finishes the replacement from its record where its suspension landed",
		due:     s.quietReplacementDue,
		call: func(ctx context.Context, due func(context.Context) error) error {
			return s.runtime.ReplacePod(ctx, podKnown(through), due)
		},
	})
	return true
}

// quietReading is the claim whose process in round's pod a quiet replacement replaces the pod
// through, and "" where the pod is quiet, otherwise what holds it. A pod is quiet where no machine
// of the issue is deciding (deciding), every claim with a process in the pod is between turns
// (ready or idle), no claim of the issue runs a turn (workingClaims), every claim with a process in
// the pod reports nothing of its own running since its last turn began (backgroundClaims: a
// subagent, a background job, or no report at all), the claims record one pod (groupPod), and a
// role process runs in the pod (podProcess).
func quietReading(live, deciding []supervise.Claim, round string) (supervise.Claim, string) {
	if len(deciding) > 0 {
		return supervise.Claim{}, "the machine of " + strings.Join(namesOf(deciding), ", ") + " is deciding something"
	}
	for _, c := range live {
		if inRoundPod(c, round) && c.State != supervise.StateReady && c.State != supervise.StateIdle {
			return supervise.Claim{}, fmt.Sprintf("the %s is %s", c.Role, c.State)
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
// of the workspace began (turnsSince, read.at), or where the pod is no longer quiet (quietReading).
// A quiet replacement has no bound: nothing steps over a turn or a writer. Once every reading lets
// it through, it holds each claim whose process runs in the pod (holdRoundMembers), as a round's
// last word does. ended stays the zero roundEnd: no bound made this replacement.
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
