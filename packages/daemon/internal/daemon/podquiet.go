package daemon

// podquiet.go is the replacement of a pod on an older image at a quiet moment (INFRA-3570 design
// row 28). Nothing else gives such a pod a new image: the image is drift that drains, so no round
// opens over it (reconcileIssuePodUpdate), and no pod is released while its issue runs. So the walk
// hands a pod whose drift holds the image (runtime.DriftImage) and breaks nothing to the sweep's
// replacements once it is quiet, and the replacement saves the workspace and then replaces the pod
// through a round's own call (replaceForRound): the record written before the call, the last word
// under the pod's launch turn and the finish after it. It asks no role anything and records no round
// on any claim. Every other kind of drift that drains waits for the pod to be next made.

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// errNoSaver is the failed save of a runtime that cannot have a role's shim save the workspace.
var errNoSaver = errors.New("this runtime cannot have a role's shim save the issue workspace")

// quietReplacement is the replacement the walk leaves the sweep for issue's pod, whose drift
// reasons only drains and no start waits on, with no round open over it, where those reasons hold
// a new image (runtime.DriftImage): only a new image has the quiet replacement. Every other kind
// that drains waits for the pod to be next made, and a new plugin contract reaches a role at its
// next start (supervise's stale-plugin relaunch). It answers one where the pod is quiet
// (quietReading), the project is not paused, no keep of the pod stands (podKeepStands: a failed
// save keeps the pod until a claim of the issue starts or runs a turn, an hour after a save that
// could not be made, or until the pod moves), a pod with no role process in it can be saved and
// replaced by issue (saveIssueWorkspace, runtime.IssuePodReplacer), and the sweep's budget of
// openings (`pod_update_rounds_per_minute`, podUpdateSweep.budget) has one left, which it takes;
// nil where any of those fails. The other reasons the pod drifts by go with the image. The
// replacement reads it all again before it acts (replaceQuietPod).
func (s *supervision) quietReplacement(ctx context.Context, issue string, group []supervise.Claim, pod string, reasons runtime.DriftReasons,
	sweep *podUpdateSweep, clock roundClock) *podReplacement {
	if !slices.Contains(reasons.Kinds(), runtime.DriftImage) || clock.held() || sweep.budget.exhausted() {
		return nil
	}
	round := supervise.PodRound(pod)
	_, live, deciding := s.liveGroupDeciding(group)
	_, inPod, held := quietReading(live, deciding, round)
	if held != "" || (!inPod && !s.replacesByIssue()) {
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
	s.log.Info(quietReplacementLine, "issue", issue, "round", round, "pod", pod, "kinds", reasons.Kinds(), "reasons", reasons.String(),
		"byIssue", !inPod)
	return &podReplacement{issue: issue, round: round, pod: pod, reasons: reasons.String(), quiet: true}
}

// quietReplacementLine is the line the walk writes where it leaves the sweep a quiet replacement.
const quietReplacementLine = "supervise: this issue's pod is on an older image and quiet; the sweep saves its workspace and replaces it"

// quietReplacedLine is the line of a quiet replacement made (roundReplaced).
const quietReplacedLine = "supervise: this issue's pod on an older image was saved and replaced at a quiet moment"

// quietKeptLine is the line of a quiet replacement whose save failed, which keeps the pod
// (keepPodForRound).
const quietKeptLine = "supervise: the save of this issue's pod on an older image failed; the pod and its roles keep working on the old image, and the next save waits for a role of the issue to start or run a turn, or an hour"

// quietKeptMessage is the issue's architect's workspace-kept notice for a quiet replacement whose
// save failed (recordPodKept): the pod is kept, why, the claims' states, when the daemon saves
// again, and what lets the next save succeed. The architect reads it in its session and people read
// it in its history, so it follows ASD-STE100.
func quietKeptMessage(issue, pod string, claims store.ClaimStates, failed error) string {
	states := "The claims of " + issue + " are: " + claims.String() + "."
	if len(claims) == 0 {
		states = "The daemon holds no claim of " + issue + "."
	}
	return strings.Join([]string{
		"The daemon did not replace the pod of " + issue + " (pod " + pod + "), which runs on an older image.",
		"Before the daemon replaces such a pod, it saves the workspace to the issue's saved branches on origin, and that save failed.",
		"The error of the save, in quotes, is: " + readError(failed) + ".",
		states,
		"The pod and its roles keep working on the old image.",
		"The daemon saves again after a role of " + issue + " starts or runs a turn, or one hour after this failure, and replaces the pod when the save succeeds.",
		"To let the save succeed, push the work of each working copy to its branch, or delete a saved branch whose work no working copy holds.",
	}, " ")
}

// replacesByIssue is whether this daemon can save and replace a pod with no role process in it:
// the backlog's save of the workspace through the pod's launcher (saveIssueWorkspace) and a
// runtime that replaces a pod by issue (runtime.IssuePodReplacer).
func (s *supervision) replacesByIssue() bool {
	_, replaces := s.runtime.(runtime.IssuePodReplacer)
	return replaces && s.saveIssueWorkspace != nil
}

// quietReading is what a quiet replacement reads of the claims of round's pod: the claim whose
// process in the pod the pod is saved and replaced through, whether one is there (inPod), and ""
// where the pod is quiet, otherwise what holds it. A pod is quiet where no machine of the issue is
// deciding (deciding), every claim with a process in the pod that is not gone is between turns
// (ready or idle), no claim of the issue runs a turn (workingClaims), every claim with a process in
// the pod reports nothing of its own running since its last turn began (backgroundClaims: a
// subagent, a background job, or no report at all), and the claims record one pod (groupPod). The
// process is that of a claim that is not gone (supervise.Claim.Gone: failed, retired or suspended,
// which runs nothing). A pod with no such process in it is quiet too, and inPod is false: it is
// saved through its launcher and replaced by issue.
func quietReading(live, deciding []supervise.Claim, round string) (through supervise.Claim, inPod bool, held string) {
	if len(deciding) > 0 {
		return supervise.Claim{}, false, "the machine of " + strings.Join(namesOf(deciding), ", ") + " is deciding something"
	}
	for _, c := range live {
		if inRoundPod(c, round) && !c.Gone() && c.State != supervise.StateReady && c.State != supervise.StateIdle {
			return supervise.Claim{}, false, fmt.Sprintf("the %s is %s", c.Role, c.State)
		}
	}
	if working := workingClaims(live); len(working) > 0 {
		return supervise.Claim{}, false, "the turn of " + strings.Join(working, ", ") + " runs"
	}
	if background := backgroundClaims(live, round); background.holds() {
		return supervise.Claim{}, false, background.refusal()
	}
	if _, split := groupPod(live); split {
		return supervise.Claim{}, false, "the claims of the issue run in two pods"
	}
	for _, c := range live {
		if inRoundPod(c, round) && !c.Gone() {
			return c, true, ""
		}
	}
	return supervise.Claim{}, false, ""
}

// replaceQuietPod makes the quiet replacement the walk left the sweep (quietReplacement), after the
// walk (reconcilePodUpdates): it reads the issue's claims and the project's pause again, and where
// the pod is still quiet it saves the workspace and replaces the pod through the round's call
// (replaceForRound), whose last word reads the quiet again under the pod's launch turn
// (quietReplacementDue). Where a role process runs in the pod, the save goes through the roles'
// shims (saveQuietPod) and the pod is replaced through that process (ReplacePod); where none does,
// the backlog's save reads the workspace through the pod's launcher (saveQuietIssuePod) and the pod
// is replaced by issue (ReplaceIssuePod). A save that fails keeps the pod as a failed read does
// (roundKeeps, keepPodForRound): the keep's record holds the next quiet replacement back
// (podKeepStands). Where the replacement takes nothing after its save pushed work, the branches it
// pushed are deleted (forgetQuietSave).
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
	through, inPod, held := quietReading(live, deciding, round)
	if held != "" {
		s.log.Info("supervise: this issue's drifted pod is no longer quiet now the sweep has reached its replacement; nothing was saved or replaced",
			"issue", issue, "pod", pod, "reason", held)
		return
	}
	rc := roundCall{
		name:    "quiet replacement",
		notDue:  "supervise: the quiet replacement of this issue's drifted pod was no longer due when its pod's launch turn came; nothing was replaced",
		failed:  "supervise: replace this issue's quiet drifted pod; retrying at the next sweep, which finishes the replacement from its record where its suspension landed",
		due:     s.quietReplacementDue,
		untaken: s.forgetQuietSave,
	}
	if inPod {
		rc.process = podKnown(through)
		rc.save = func(ctx context.Context, at time.Time) workspaceRead {
			return s.saveQuietPod(ctx, issue, round, live, at)
		}
		rc.call = func(ctx context.Context, due func(context.Context) error) error {
			return s.runtime.ReplacePod(ctx, podKnown(through), due)
		}
	} else {
		replacer, ok := s.runtime.(runtime.IssuePodReplacer)
		if !ok || s.saveIssueWorkspace == nil {
			s.log.Info("supervise: no role process runs in this issue's drifted pod, and this daemon cannot save and replace it by issue; nothing was replaced",
				"issue", issue, "pod", pod)
			return
		}
		replace.by = viaIssue
		rc.save = func(ctx context.Context, at time.Time) workspaceRead {
			return s.saveQuietIssuePod(ctx, issue, round, at)
		}
		rc.call = func(ctx context.Context, due func(context.Context) error) error {
			return replacer.ReplaceIssuePod(ctx, issue, pod, due)
		}
	}
	s.replaceForRound(ctx, replace, at, told, live, nil, clock, rc)
}

// quietReplacementDue is the last word of a quiet replacement, which the runtime asks under the
// pod's launch turn one statement before the suspension: the claims are read again from their
// machines' views (liveGroupDeciding, as replacementDue reads them), and the replacement is
// refused where a project's pause holds, where a claim of the issue started a turn after the save
// began (turnsSince, read.at), or where the pod is no longer quiet (quietReading). A quiet
// replacement has no bound: nothing steps over a turn or a writer. Once every reading lets it
// through, it holds each claim whose process runs in the pod (holdRoundMembers), as a round's last
// word does, and then, where the save pushed work, writes the mark that has each launch of the
// issue's generation restore it (store.Store.MarkSavedWork): written only here, it names no save
// of a replacement that took nothing. A mark that cannot be written refuses the replacement and
// lets the held claims go. ended stays the zero roundEnd: no bound made this replacement.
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
		if _, _, held := quietReading(live, deciding, round); held != "" {
			return fmt.Errorf("%w: %s", errReplacementNotDue, held)
		}
		if err := s.holdRoundMembers(ctx, round, read.operation, told); err != nil {
			return err
		}
		if len(read.saved) == 0 {
			return nil
		}
		if err := s.supervisor.store.MarkSavedWork(ctx, s.plan.project, issue); err != nil {
			if released := s.releaseRoundMembers(ctx, issue, read.operation); released != nil && ctx.Err() == nil {
				s.log.Error("supervise: let go the claims a refused quiet replacement held", "issue", issue, "round", round, "error", released)
			}
			return fmt.Errorf("%w: the mark that has the next pod restore the saved work was not written: %w", errReplacementNotDue, err)
		}
		return nil
	}
}

// forgetQuietSave deletes the branches a quiet replacement's save pushed (read.saved), where that
// replacement took nothing: its save failed after it pushed, its record could not be written, its
// last word refused it, or its call took nothing (replaceForRound, finishReplacements). Left on
// origin, such a branch would be restored over the work its copy holds by then at the next launch
// the mark names, and a later save would refuse to push over it (workspace.SaveWork). A delete
// that fails is logged with the branches, which a person deletes.
func (s *supervision) forgetQuietSave(ctx context.Context, issue string, read workspaceRead) {
	if len(read.saved) == 0 {
		return
	}
	err := errors.New("this daemon deletes no branch")
	if s.deleteSavedRefs != nil {
		err = s.deleteSavedRefs(ctx, issue, read.saved)
	}
	if err != nil {
		if ctx.Err() == nil {
			s.log.Error("supervise: delete the saved branches of a quiet replacement that took nothing; they stay on origin until a person deletes them",
				"issue", issue, "round", read.round, "branches", read.saved, "error", err)
		}
		return
	}
	s.log.Info("supervise: the quiet replacement of this issue's pod took nothing; the branches its save pushed are deleted",
		"issue", issue, "round", read.round, "branches", read.saved)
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
// role's does. The answer is a read for the round's call, marked as a quiet save, with the branches
// the save pushed: one that found nothing unsaved where the save succeeded in the round's pod, and
// one that failed otherwise, which keeps the pod (roundKeeps). The save is bounded as the read is:
// slow_command_timeout_seconds and one sweep interval more.
func (s *supervision) saveQuietPod(ctx context.Context, issue, round string, live []supervise.Claim, at time.Time) workspaceRead {
	read := workspaceRead{round: round, by: viaProcess, at: at, quiet: true}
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
		if inRoundPod(c, round) && !c.Gone() {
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
		for _, copy := range saved.Copies {
			read.saved = append(read.saved, copy.Ref)
		}
		if saved.PodUID != "" && saved.PodUID != pod {
			read.err = fmt.Errorf("the save ran in pod %s, not the drifted pod %s", saved.PodUID, pod)
			return read
		}
		read.work = runtime.WorkspaceWork{PodUID: saved.PodUID, MergedHeads: heads}
		return read
	}
	if len(failures) == 0 {
		read.err = errors.New("no role process of the issue runs in the pod to save its workspace through")
	} else {
		read.err = errors.New("the save of the workspace failed " + strings.Join(failures, "; "))
	}
	return read
}

// saveQuietIssuePod saves the workspace of issue's pod, the pod of round, where no role process
// runs in it, through the backlog's save (saveIssueWorkspace, the outbox's saveWorkspace), from at:
// with no process to push through, that save has the pod's launcher read the workspace, takes a
// workspace that holds nothing unsaved as saved and fails one that holds work. The answer is a read
// for the round's call, marked as a quiet save, made by issue.
func (s *supervision) saveQuietIssuePod(ctx context.Context, issue, round string, at time.Time) workspaceRead {
	read := workspaceRead{round: round, by: viaIssue, at: at, quiet: true}
	limited, done := context.WithTimeout(ctx, s.cfg.SlowCommandTimeout+s.plan.orphanSweep)
	defer done()
	saved, err := s.saveIssueWorkspace(limited, issue)
	for _, copy := range saved.Copies {
		read.saved = append(read.saved, copy.Ref)
	}
	pod := strings.TrimPrefix(round, supervise.PodRoundPrefix)
	switch {
	case err != nil:
		read.err = fmt.Errorf("the save of the workspace through the pod's launcher failed: %w", err)
	case saved.PodUID != "" && saved.PodUID != pod:
		read.err = fmt.Errorf("the save ran in pod %s, not the drifted pod %s", saved.PodUID, pod)
	default:
		read.work = runtime.WorkspaceWork{PodUID: saved.PodUID}
	}
	return read
}
