package daemon

// podquiet.go is the replacement of a pod whose drift only drains (runtime.DriftKind's Drains: its
// image among others) at a quiet moment (INFRA-3570 design row 28). Nothing else gives such a pod
// a new image: no round opens over drift that drains (reconcileIssuePodUpdate), and no pod is
// released while its issue runs. So the walk hands the pod to the sweep's replacements once it is
// quiet, and the replacement saves the workspace and then replaces the pod through a round's own
// call (replaceForRound): the record written before the call, the last word under the pod's
// launch turn and the finish after it. It asks no role anything and records no round on any claim.

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// errNoSaver is the failed save of a runtime that cannot have a role's shim save the workspace.
var errNoSaver = errors.New("this runtime cannot have a role's shim save the issue workspace")

// quietReplacement is the replacement the walk leaves the sweep for issue's pod, whose drift
// reasons only drains and no start waits on, with no round open over it, where those reasons hold
// a new image (runtime.DriftImage): only a new image has the quiet replacement. Every other kind
// that drains waits for the pod to be next made, and a new plugin contract reaches a role at its
// next start (supervise's stale-plugin relaunch). It answers one where the pod is quiet (quietReading), the project is not
// paused, no keep of the pod stands (podKeepStands: a failed save keeps the pod until a claim of
// the issue starts or runs a turn, an hour after a save that could not be made, or until the pod
// moves), and the sweep's budget of openings (`pod_update_rounds_per_minute`,
// podUpdateSweep.budget) has one left, which it takes; nil where any of those fails. The other
// reasons the pod drifts by go with the image. The replacement reads it all again before it acts
// (replaceQuietPod).
func (s *supervision) quietReplacement(ctx context.Context, issue string, group []supervise.Claim, pod string, reasons runtime.DriftReasons,
	sweep *podUpdateSweep, clock roundClock) *podReplacement {
	if !slices.Contains(reasons.Kinds(), runtime.DriftImage) || clock.held() || sweep.budget.exhausted() {
		return nil
	}
	round := supervise.PodRound(pod)
	_, live, deciding := s.liveGroupDeciding(group)
	if _, held := quietReading(live, deciding, round); held != "" {
		return nil
	}
	if _, stands, err := s.podKeepStands(ctx, issue, pod, group, time.Time{}, clock.now); err != nil || stands {
		if err != nil && ctx.Err() == nil {
			s.log.Error("supervise: read whether a keep of this issue's drifted pod stands; the pod is not replaced this sweep",
				"issue", issue, "pod", pod, "error", err)
		}
		return nil
	}
	sweep.budget.take()
	return &podReplacement{issue: issue, round: round, pod: pod, reasons: reasons.String(), quiet: true}
}

// quietReading is the claim a quiet pod is saved and replaced through, and "" where the pod of
// round is quiet; otherwise what holds it. A pod is quiet where no machine of the issue is deciding
// (deciding), every claim with a process in the pod is between turns (ready or idle), no claim of
// the issue runs a turn (workingClaims), every claim with a process in the pod reports nothing of
// its own running since its last turn began (backgroundClaims: a subagent, a background job, or no
// report at all), the claims record one pod (groupPod), and a role process runs in the pod to save
// its workspace through (podProcess).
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

// replaceQuietPod makes the quiet replacement the walk left the sweep (quietReplacement), after the
// walk (reconcilePodUpdates): it reads the issue's claims and the project's pause again, and where
// the pod is still quiet it saves the workspace (saveQuietPod) and replaces the pod through the
// round's call (replaceForRound), whose last word reads the quiet again under the pod's launch turn
// (quietReplacementDue). A save that fails keeps the pod as a failed read does (roundKeeps,
// keepPodForRound): the keep's record holds the next quiet replacement back (podKeepStands).
func (s *supervision) replaceQuietPod(ctx context.Context, replace podReplacement) {
	issue, round, pod := replace.issue, replace.round, replace.pod
	at := s.plan.clock.Now()
	claims, err := s.supervisor.IssueClaims(ctx, issue)
	if err != nil {
		if ctx.Err() == nil {
			s.log.Error("supervise: read this issue's claims again before the quiet replacement of its drifted pod; nothing was replaced",
				"issue", issue, "pod", pod, "error", err)
		}
		return
	}
	told, live, deciding := s.liveGroupDeciding(claimsOf(claims, issue))
	clock := s.roundClockNow()
	if clock.held() {
		s.log.Info("supervise: a project's pause holds this issue's drifted pod now the sweep has reached its quiet replacement; nothing was replaced",
			"issue", issue, "pod", pod)
		return
	}
	through, held := quietReading(live, deciding, round)
	if held != "" {
		s.log.Info("supervise: this issue's drifted pod is no longer quiet now the sweep has reached its replacement; nothing was saved or replaced",
			"issue", issue, "pod", pod, "reason", held)
		return
	}
	s.replaceForRound(ctx, replace, at, told, live, nil, clock, roundCall{
		process: podKnown(through),
		name:    "quiet replacement",
		notDue:  "supervise: the quiet replacement of this issue's drifted pod was no longer due when its pod's launch turn came; nothing was replaced",
		failed:  "supervise: replace this issue's quiet drifted pod; retrying at the next sweep, which finishes the replacement from its record where its suspension landed",
		due:     s.quietReplacementDue,
		save: func(ctx context.Context, at time.Time) workspaceRead {
			return s.saveQuietPod(ctx, issue, round, live, at)
		},
		call: func(ctx context.Context, due func(context.Context) error) error {
			return s.runtime.ReplacePod(ctx, podKnown(through), due)
		},
	})
}

// quietReplacementDue is the last word of a quiet replacement, which the runtime asks under the
// pod's launch turn one statement before the suspension: the claims are read again from their
// machines' views (liveGroupDeciding, as replacementDue reads them), and the replacement is
// refused where a project's pause holds, where a claim of the issue started a turn after the save
// began (turnsSince, read.at), or where the pod is no longer quiet (quietReading). A quiet
// replacement has no bound: nothing steps over a turn or a writer. Once every reading lets it
// through, it holds each claim whose process runs in the pod (holdRoundMembers), as a round's last
// word does. ended stays the zero roundEnd: no bound made this replacement.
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
			return fmt.Errorf("%w: %s started a turn after the save of the workspace", errReplacementNotDue, strings.Join(turned, ", "))
		}
		if _, held := quietReading(live, deciding, round); held != "" {
			return fmt.Errorf("%w: %s", errReplacementNotDue, held)
		}
		return s.holdRoundMembers(ctx, round, read.operation, told)
	}
}

// saveQuietPod saves the workspace of issue's pod, the pod of round, before its quiet replacement,
// as the read a round's replacement makes before its call (readPodWorkspace), from at: through
// the shim of each claim of live whose process runs in the pod, until one saves
// (runtime.WorkspaceSaver: each working copy's unsaved work pushed to its saved branch on origin,
// leaving out the merged heads the issue's record names). Every role, the reviewer included, is
// told the issue workspace and starts in it (internal/runtime/sandbox's issuePod.agentEnv), and the
// shim saves every working copy of that workspace's clone (workspace.SaveWork), so a save through
// any one shim saves what each role wrote there. The reviewer is asked last, after the other roles
// in token order: a reviewer launched by an earlier deployment can still point its shim at a
// retired clone of its own (internal/runtime/sandbox's Runtime.WorkspaceWork), so another role's
// shim is the better witness of the issue workspace, and the reviewer's saves it only where no other
// role's does. A save that pushed work marks the issue's generation as the one whose next launch
// restores it (store.Store.MarkSavedWork), so the roles started in the pod that replaces this one
// stand on the work they left. The answer is a read for the round's call: one that found nothing
// unsaved where the save succeeded and its mark was written, and one that failed otherwise, which
// keeps the pod (roundKeeps). The save is bounded as the read is: slow_command_timeout_seconds and
// one sweep interval more.
func (s *supervision) saveQuietPod(ctx context.Context, issue, round string, live []supervise.Claim, at time.Time) workspaceRead {
	read := workspaceRead{round: round, by: viaProcess, at: at}
	saver, ok := s.runtime.(runtime.WorkspaceSaver)
	if !ok {
		read.err = errNoSaver
		return read
	}
	limited, done := context.WithTimeout(ctx, s.cfg.SlowCommandTimeout+s.plan.orphanSweep)
	defer done()
	heads, err := s.supervisor.store.MergedHeads(limited, s.plan.project, issue)
	if err != nil {
		read.err = fmt.Errorf("the merged heads the record of %s names could not be read, so its workspace was not saved: %w", issue, err)
		return read
	}
	pod := strings.TrimPrefix(round, supervise.PodRoundPrefix)
	var savers []supervise.Claim
	for _, c := range live {
		if inRoundPod(c, round) {
			savers = append(savers, c)
		}
	}
	slices.SortFunc(savers, func(a, b supervise.Claim) int {
		if ar, br := a.Role == claim.RoleReviewer, b.Role == claim.RoleReviewer; ar != br {
			if ar {
				return 1
			}
			return -1
		}
		return strings.Compare(string(a.Token), string(b.Token))
	})
	var failures []string
	for _, c := range savers {
		saved, err := saver.SaveWorkspaceWork(limited, issue, c.Token, heads)
		if err != nil {
			failures = append(failures, fmt.Sprintf("through the %s: %v", c.Role, err))
			continue
		}
		read.role = c.Role
		if saved.PodUID != "" && saved.PodUID != pod {
			read.err = fmt.Errorf("the save ran in pod %s, not the drifted pod %s", saved.PodUID, pod)
			return read
		}
		read.work = runtime.WorkspaceWork{PodUID: saved.PodUID, MergedHeads: heads}
		if len(saved.Copies) > 0 {
			if err := s.supervisor.store.MarkSavedWork(limited, s.plan.project, issue); err != nil {
				read.err = fmt.Errorf("the save pushed %d working copies to origin, and the mark that has the next pod restore them was not written: %w", len(saved.Copies), err)
			}
		}
		return read
	}
	if len(failures) == 0 {
		read.err = errors.New("no role process of the issue runs in the pod to save its workspace through")
	} else {
		read.err = errors.New("the save of the workspace failed " + strings.Join(failures, "; "))
	}
	return read
}
