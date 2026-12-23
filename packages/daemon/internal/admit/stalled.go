package admit

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func (a *Admission) quietTrees(ctx context.Context, tx pgx.Tx, issues []record.Issue, now time.Time) (map[string]record.TreeQuiet, []record.TreeClaim, error) {
	project, err := claim.ProjectToken(a.project)
	if err != nil {
		return nil, nil, err
	}
	members := make([]string, 0, len(issues))
	for _, issue := range issues {
		if record.TreeMember(issue) {
			members = append(members, issue.Key)
		}
	}
	claims, err := a.store.ProjectClaims(ctx, tx, project, members)
	if err != nil {
		return nil, nil, err
	}
	return record.QuietTrees(issues, claims, now), claims, nil
}

func (a *Admission) tellStalledTrees(ctx context.Context, tx pgx.Tx, issues []record.Issue,
	facts record.LineFacts, slots []record.Slot, line []record.LineEntry, dropped []record.HeldIssue,
	rows map[string]blockers.Row, floor stallFloor, gate passGate,
) error {
	if a.stalledTreeNotice <= 0 {
		return nil
	}
	if !facts.RankCurrent && !facts.RankFallback && facts.RankRanked == 0 && len(line) > 0 {
		unread := facts.RankState.Unread
		if unread == nil || unread.Since.IsZero() || facts.Now.Sub(unread.Since) <= a.stalledTreeNotice {
			return nil
		}
	}
	now := a.now()
	recorded := record.QuietTrees(issues, nil, now)
	running := record.RunningRoots(issues, facts)
	candidates := make([]record.Issue, 0, len(running))
	for _, issue := range issues {
		if _, runs := running[issue.Key]; !runs {
			continue
		}
		if recorded[issue.Key].Quiet > a.stalledTreeNotice {
			candidates = append(candidates, issue)
		}
	}
	if len(candidates) == 0 {
		return nil
	}
	quiet, claims, err := a.quietTrees(ctx, tx, issues, now)
	if err != nil {
		return err
	}
	stalled := make([]record.Issue, 0, len(candidates))
	claimed := false
	for _, root := range candidates {
		measure := quiet[root.Key]
		if from, _ := floor.count(measure.MovedAt); now.Sub(from) <= a.stalledTreeNotice {
			continue
		}
		if told := root.TreeStalledToldAt; told != nil && !measure.MovedAt.After(*told) {
			continue
		}
		claimed = claimed || measure.AtWork
		stalled = append(stalled, root)
	}
	var working map[string]struct{}
	if claimed {
		if working, err = a.workingTrees(ctx, tx, issues, facts, claims, now); err != nil {
			return err
		}
		stalled = slices.DeleteFunc(stalled, func(root record.Issue) bool {
			_, atWork := working[root.Key]
			return atWork
		})
	}
	if len(stalled) == 0 {
		return nil
	}
	session, err := a.store.ControllerSession(ctx, tx, a.project)
	if err != nil || session == "" {
		return err
	}
	telling := make(map[string]struct{}, len(stalled))
	for _, root := range stalled {
		telling[root.Key] = struct{}{}
	}
	members := make(map[string][]record.Issue, len(stalled))
	for _, issue := range issues {
		if _, tells := telling[issue.Tree]; !tells || !record.TreeMember(issue) {
			continue
		}
		members[issue.Tree] = append(members[issue.Tree], issue)
	}
	holds := lineHoldsOf(issues, facts, slots, line, dropped)
	if working == nil {
		if working, err = a.workingTrees(ctx, tx, issues, facts, claims, now); err != nil {
			return err
		}
	}
	canMove := a.lineCanMove(issues, facts, holds, working, rows, gate.asEvent())
	var stopped []record.Issue
	named := 0
	for _, root := range stalled {
		if a.everyIssueWaitsByDesign(members[root.Key], holds, canMove) {
			continue
		}
		stopped = append(stopped, root)
		named += len(members[root.Key])
	}
	if len(stopped) == 0 {
		return nil
	}
	roots := make([]string, 0, len(stopped))
	for _, root := range stopped {
		roots = append(roots, root.Key)
	}
	pending, err := a.store.ControllerNoticesPending(ctx, tx, a.project, record.TreeStalledNotice, roots, "")
	if err != nil {
		return err
	}
	unsent := make([]record.Issue, 0, len(stopped))
	keys := make([]string, 0, named)
	for _, root := range stopped {
		if _, waits := pending[root.Key]; waits {
			continue
		}
		unsent = append(unsent, root)
		for _, member := range members[root.Key] {
			keys = append(keys, member.Key)
		}
	}
	if len(unsent) == 0 {
		return nil
	}
	requests, err := a.store.PullRequestSetsOf(ctx, tx, keys)
	if err != nil {
		return err
	}
	stoppedSteps := map[string]claim.Role{}
	for _, root := range unsent {
		for _, member := range members[root.Key] {
			step, ok, err := a.store.StoppedStep(ctx, tx, member, "")
			if err != nil {
				return err
			}
			if ok {
				stoppedSteps[member.Key] = step.Role
			}
		}
	}
	for _, root := range unsent {
		measure := quiet[root.Key]
		notice := record.ControllerNotice{Kind: record.TreeStalledNotice,
			Reason: stalledTreeReason(root.Key, measure, members[root.Key], requests, stoppedSteps)}
		told, err := a.wakeController(ctx, tx, notice, root.Key, a.now())
		if err != nil {
			return fmt.Errorf("tell the controller that the tree of %s has stopped: %w", root.Key, err)
		}
		if !told {
			continue
		}
		if err := a.store.MarkTreeStalledTold(ctx, tx, root.Key, measure.MovedAt); err != nil {
			return err
		}
		pg.OnCommit(ctx, func() {
			a.log.Warn("admission: told the controller a tree has stopped", "issue", root.Key,
				"quiet", measure.Quiet, "movedAt", measure.MovedAt)
		})
	}
	return nil
}

// Under R6, a tree is not stalled while any claim is at work. Idle, suspended, failed and
// retired claims do not count as work. A ready phase worker that is between turns, holds
// no task and is past its silence bound also does not count (workflow.SilentPhaseWorker).
// Silence does not change the worker's phase or status, free a slot or send a phase task.
// tellStalledTrees and lineCanMove both use this set. The same silence predicate and
// worker_silence_minutes bound are used by the controller tick's silent list.
func (a *Admission) workingTrees(ctx context.Context, tx pgx.Tx, issues []record.Issue, facts record.LineFacts,
	claims []record.TreeClaim, now time.Time,
) (map[string]struct{}, error) {
	byKey := make(map[string]record.Issue, len(issues))
	memberOf := make(map[string]string, len(issues))
	for _, issue := range issues {
		byKey[issue.Key] = issue
		if record.TreeMember(issue) {
			memberOf[issue.Key] = issue.Tree
		}
	}
	working := make(map[string]struct{})
	var ready []record.TreeClaim
	for _, held := range claims {
		tree, member := memberOf[held.Issue]
		if !member || !held.AtWork() {
			continue
		}
		if a.workerSilence > 0 && held.State == supervise.StateReady {
			ready = append(ready, held)
			continue
		}
		working[tree] = struct{}{}
	}
	var judged []record.Issue
	asked := make(map[string]struct{}, len(ready))
	for _, held := range ready {
		if _, atWork := working[memberOf[held.Issue]]; atWork {
			continue
		}
		if _, seen := asked[held.Issue]; seen {
			continue
		}
		asked[held.Issue] = struct{}{}
		judged = append(judged, byKey[held.Issue])
	}
	workers, runs, err := a.phaseWorkers(ctx, tx, judged, byKey, facts)
	if err != nil {
		return nil, err
	}
	silent := make(map[claim.Token]struct{}, len(workers))
	for _, worker := range workers {
		gate := facts.Gates[worker.issue.Tree]
		if workflow.SilentPhaseWorker(worker.issue, worker.root, gate, worker.role, worker.step.Phase, runs[worker.token], a.workerSilence, now) {
			silent[worker.token] = struct{}{}
		}
	}
	for _, held := range ready {
		if _, named := silent[held.Token]; !named {
			working[memberOf[held.Issue]] = struct{}{}
		}
	}
	return working, nil
}

var silencedTree = map[record.HeldReason]bool{
	record.HeldRootMergeRead:       true,
	record.HeldTreeClosed:          false,
	record.HeldTreeParked:          false,
	record.HeldLabelOff:            false,
	record.HeldAncestry:            false,
	record.HeldRootAwaitingPerson:  true,
	record.HeldDesignGate:          true,
	record.HeldDispatchBlocker:     true,
	record.HeldChildrenFirst:       true,
	record.HeldAwaitingChildren:    true,
	record.HeldChildrenBeforeRetro: false,
	record.HeldTaskStopped:         false,
	record.HeldCloseWaits:          true,
	record.HeldAtWork:              false,
	record.HeldUnclassified:        false,
}

func silences(word record.HeldReason) bool { return silencedTree[word] }

type lineHolds struct {
	line         map[string]record.LineEntry
	holders      map[string]struct{}
	words        map[string]record.HeldReason
	gates        map[string]record.TreeGate
	lifecycles   map[string]treelifecycle.Lifecycle
	childWaits   map[string]record.ChildWait
	startedWaits map[string]record.ChildWait
	inWorkflow   map[string]struct{}
}

func lineHoldsOf(issues []record.Issue, facts record.LineFacts, slots []record.Slot, line []record.LineEntry,
	dropped []record.HeldIssue,
) lineHolds {
	holds := lineHolds{line: make(map[string]record.LineEntry, len(line)),
		holders: make(map[string]struct{}, len(slots)),
		words:   make(map[string]record.HeldReason, len(dropped)), gates: facts.Gates, lifecycles: facts.Lifecycles,
		childWaits: facts.ChildWaits, startedWaits: facts.StartedParentWaits, inWorkflow: make(map[string]struct{}, len(issues))}
	for _, issue := range issues {
		if record.InWorkflow(issue) {
			holds.inWorkflow[issue.Key] = struct{}{}
		}
	}
	for _, entry := range line {
		holds.line[entry.Issue.Key] = entry
	}
	for _, slot := range slots {
		holds.holders[slot.Issue] = struct{}{}
	}
	for _, row := range dropped {
		if _, seen := holds.words[row.Issue]; !seen {
			holds.words[row.Issue] = row.Reason
		}
	}
	return holds
}

func (h lineHolds) waitsByDesign(issue record.Issue) bool {
	if issue.AwaitingPerson() {
		return true
	}
	if entry, waits := h.line[issue.Key]; waits {
		return !entry.Holds
	}
	firstPhase := issue.Phase == phase.Admitted && !record.QueuedRoot(issue, h.lifecycles[issue.Key], h.gates[issue.Key])
	if !firstPhase && issue.Phase != phase.AwaitingChildren || !record.InWorkflow(issue) {
		return false
	}
	return silences(h.words[issue.Key])
}

func (h lineHolds) waitsForItsChecks(issue record.Issue) bool {
	if issue.Phase != phase.Verifying {
		return false
	}
	if len(issue.CloseWait) == 0 {
		return true
	}
	var stored record.StoredWait
	if err := json.Unmarshal(issue.CloseWait, &stored); err != nil {
		return false
	}
	for _, child := range stored.OpenChildren {
		if _, released := h.inWorkflow[child.Key]; !released {
			return false
		}
	}
	return true
}

func (h lineHolds) waitsOnWorkOutsideItsTree(issue record.Issue) bool {
	var open []record.OpenChild
	if issue.Phase == phase.AwaitingChildren {
		open = h.startedWaits[issue.Key].Open
		if len(open) == 0 {
			return false
		}
	} else {
		entry, stands := h.line[issue.Key]
		if !stands || entry.Kind != record.LineWaitingOnIssue || len(entry.Waits) == 0 && entry.WaitingOn == "" {
			return false
		}
		open = h.childWaits[issue.Key].Open
	}
	project := claim.ProjectOfKey(issue.Key)
	for _, child := range open {
		if !child.Released && claim.KeyOfProject(project, child.Key) {
			return false
		}
	}
	return true
}

func (a *Admission) lineCanMove(issues []record.Issue, facts record.LineFacts, holds lineHolds,
	working map[string]struct{}, rows map[string]blockers.Row, gate passGate,
) bool {
	if len(working) > 0 {
		return true
	}
	var held record.SlotHolders
	for _, issue := range issues {
		if _, holdsSlot := holds.holders[issue.Key]; !holdsSlot {
			continue
		}
		held.Add(issue)
		if holds.waitsByDesign(issue) {
			continue
		}
		return true
	}
	for _, entry := range holds.line {
		if !facts.RankCurrent && !facts.RankFallback && entry.Band == "" {
			continue
		}
		if len(blockers.LineWaitsOn(rows, entry)) == 0 && entry.WaitingOn == "" && a.capLets(entry, held, facts, gate) {
			return true
		}
	}
	return false
}

func (a *Admission) everyIssueWaitsByDesign(members []record.Issue, holds lineHolds, canMove bool) bool {
	for _, issue := range members {
		if holds.waitsForItsChecks(issue) || holds.waitsOnWorkOutsideItsTree(issue) || canMove && holds.waitsByDesign(issue) {
			continue
		}
		return false
	}
	return true
}

func stalledTreeReason(root string, measure record.TreeQuiet, members []record.Issue, requests map[string][]record.PullRequest,
	stopped map[string]claim.Role,
) string {
	var reason strings.Builder
	fmt.Fprintf(&reason, "%s has stopped. The tree has been quiet for %.1f hours. No agent of the tree is at work.",
		root, measure.Quiet.Hours())
	for _, member := range members {
		fmt.Fprintf(&reason, "\n%s is in %s. ", member.Key, member.Phase)
		var roles []claim.Role
		for _, step := range member.Running {
			if !slices.Contains(roles, step.Role) {
				roles = append(roles, step.Role)
			}
		}
		if role, ok := stopped[member.Key]; ok && !slices.Contains(roles, role) {
			roles = append(roles, role)
		}
		if len(roles) == 0 {
			reason.WriteString("No role works this phase. ")
		}
		for _, role := range roles {
			fmt.Fprintf(&reason, "The %s has the turn. ", role)
		}
		if set := requests[member.Key]; len(set) > 0 {
			for at, pr := range set {
				if at > 0 {
					reason.WriteString(" ")
				}
				fmt.Fprintf(&reason, "Pull request %s#%d is %s.", pr.Repo, pr.Number, pr.State)
			}
		} else {
			reason.WriteString("The record holds no pull request.")
		}
	}
	reason.WriteString("\nRead the tree and decide what it needs. You can ask a role what it waits on." +
		" You can park the tree.")
	return reason.String()
}
