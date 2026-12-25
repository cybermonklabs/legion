package api

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

var (
	_ = declareCapabilityJudge("PATCH /api/v2/issues/{key}", (*server).judgeIssuePatch)
	_ = declareCapabilityJudge("POST /api/v2/issues", (*server).judgeIssueCreate, judgeReadsTargets)
	_ = declareCapabilityJudge("PUT /api/v2/issues/{key}/claim", (*server).judgeIssueClaim)
	_ = declareCapabilityJudge("DELETE /api/v2/issues/{key}/claim", (*server).judgeIssueRelease)
)

func (s *server) judgeIssuePatch(ctx context.Context, q queryer, caller ruleCaller, step ruleStep) (*ruleAtCall, error) {
	body := step.decoded.body.(patchIssueV2Input)
	key := step.path.PathValue("key")
	if body.isStatusChange() {
		input, err := body.statusChangeInput()
		if err != nil {
			return nil, err
		}
		return s.judgeIssueStatusChange(ctx, q, caller, key, input)
	}
	var gates []issueDesignGate
	if body.DesignGates != nil {
		valid, err := designGatesOf(*body.DesignGates)
		if err != nil {
			return nil, err
		}
		gates = valid
	}
	writer, err := issueWriterOf(caller, body.Actor)
	if err != nil {
		return nil, err
	}
	return s.judgeIssueWrite(ctx, q, caller, issueWriteCall{writer: writer, key: key, fields: body.updateIssueInput, gates: gates})
}

func issueWriterOf(caller ruleCaller, supplied *model.Actor) (issueWriter, error) {
	actor := caller.actor
	if !caller.human {
		var err error
		if actor, err = sessionActorOf(caller.actor, supplied); err != nil {
			return issueWriter{}, err
		}
	}
	return issueWriter{actor: actor.Recorded(), credential: caller.credential, callerProject: caller.project}, nil
}

func (s *server) judgeIssueWrite(ctx context.Context, q queryer, caller ruleCaller, call issueWriteCall) (*ruleAtCall, error) {
	input, key, callerProject := call.fields, call.key, call.writer.callerProject
	if move := input.Rank; move != nil && rankMoveNamesNeighbour(move) {
		call.rankVisibility = access.VisibilityArgument(caller.viewer)
	}
	read, err := readIssueWrite(ctx, q, call)
	if err != nil {
		return nil, err
	}
	var closeEdit *closeBasisEdit
	if read.closes {
		if err := probeEqualMove(ctx, q, call); err != nil {
			return nil, err
		}
		moveAtCall := closeMoveAtCall(call)
		if err := refuseP0BeforeSettlement(ctx, q, call.writer, key, read.p0); err != nil {
			return nil, err
		}
		if closeChecksRights(s.deps.ParentStatusRule, call) {
			if err := s.unauthorizedCloseRefusal(ctx, q, call, read); err != nil {
				return nil, err
			}
		}
		if closeEdit, err = newCloseBasisEdit(input.ExternalLinks, read.repo, read.repoProvided, read.parent, read.parentProvided); err != nil {
			return nil, err
		}
		if moveAtCall != nil {
			return moveAtCall, nil
		}
	}
	if _, err := planBoardMove(ctx, q, call); err != nil {
		return nil, err
	}
	if read.waits.provided || read.changesBlockers || read.parentProvided || read.priorityProvided || input.RefuseOpenForeignChildren {
		project, _, err := issueProject(ctx, q, key)
		if err != nil {
			return nil, err
		}
		if _, err := foreignDependencyTargets(ctx, q, project, callerProject, read.targets, read.parentKey); err != nil {
			return nil, err
		}
	}
	var move priorityMove
	if read.priorityProvided || read.parentProvided {
		if move, err = readPriorityMove(ctx, q, key, read.p0); err != nil {
			return nil, err
		}
	}
	before, err := s.loadIssue(ctx, q, key)
	if err != nil {
		return nil, err
	}
	decision, err := decidePatchP0(ctx, q, call.writer, before.Project, key, read.p0, before.Priority, move)
	if err != nil {
		return nil, err
	}
	if err := issueSequenceRefusal(input.ExpectedSeq, before, false); err != nil {
		return nil, err
	}
	if read.parentProvided && read.parent != nil {
		if err := validateIssueParent(ctx, q, key, callerProject, *read.parent); err != nil {
			return nil, err
		}
	}
	closing := read.closes && before.ClosedAt == nil
	reopening := input.Status != nil && !read.closes && before.ClosedAt != nil
	fields, err := closedIssueWriteRefusal(call, read, before)
	if err != nil {
		return nil, err
	}
	var reopen patchReopenDecision
	var above []string
	if reopening {
		if s.deps.ParentStatusRule.On() {
			if above, err = refs.IssueAncestors(ctx, q, key); err != nil {
				return nil, err
			}
		}
		if reopen, err = s.deps.ParentStatusRule.decidePatchReopen(ctx, q, call, before, above, fields); err != nil {
			return nil, err
		}
		if reopen == reopenUndoKept {
			return nil, nil
		}
	}
	if closing {
		if checks, err := s.closeChecksAtCall(ctx, q, key, closeEdit); err != nil || checks != nil {
			return checks, err
		}
	}
	var needsChange issueNeedsChange
	if read.changesBlockers {
		if needsChange, err = mergeNeeds(before.BlockedBy, read.blockerAdds, read.blockerRemoves); err != nil {
			return nil, err
		}
	}
	labels, labelsAfter, err := patchLabelsOf(call, read, before)
	if err != nil {
		return nil, err
	}
	mergeRefusal := patchLabelsMergeRefusal(call, read, before)
	plan := issueWritePlanOfPatch(call, read, before)
	authority, labelController, err := s.patchStatusRights(ctx, q, call, before, plan, labels, labelsAfter, reopen)
	if err != nil {
		return nil, err
	}
	conflict, err := parentStatusConflictOf(ctx, q, plan, s.deps.ParentStatusRule, callerProject)
	if err != nil {
		return nil, err
	}
	if conflict != nil {
		return nil, conflict
	}
	if input.RefuseOpenForeignChildren {
		if err := refuseOpenForeignChildren(ctx, q, key, before.Project, callerProject); err != nil {
			return nil, err
		}
	}
	var heldAdvances []string
	if input.Advances != nil {
		heldAdvances = ownAdvances(before.Advances)
		if err := refuseAdvancesRevision(heldAdvances, before.AdvancesRevision, input.AdvancesRevision, read.advances); err != nil {
			return nil, err
		}
	}
	if mergeRefusal != nil {
		return nil, mergeRefusal
	}
	var documents *ruleAtCall
	if closing || reopening {
		if documents, err = issueAskStatesAtCall(ctx, q, key, closing); err != nil {
			return nil, err
		}
	}
	if documents == nil && reopening {
		if documents, err = reopenAboveAskStatesAtCall(ctx, q, s.deps.ParentStatusRule, above); err != nil {
			return nil, err
		}
	}
	atCall := func(found *ruleAtCall) *ruleAtCall {
		if documents != nil {
			return documents
		}
		return found
	}
	if input.ExternalLinks != nil {
		if err := refuseTakenExternalLinks(ctx, q, key, *input.ExternalLinks); err != nil {
			return nil, err
		}
	}
	if _, err := recheckPatchP0(ctx, q, readProjectP0ControllerMatch, decision, before.Project, key, call.writer.actor.ID, read.p0, move); err != nil {
		return nil, err
	}
	if _, err := recheckStatusController(ctx, q, projectStatusControllerMatches, call.writer, before, reopen, authority, labelController); err != nil {
		return nil, err
	}
	if read.componentsProvided {
		if err := componentsInputRefusal(ctx, q, before.Project, *read.components); err != nil {
			return nil, err
		}
	}
	var blockers []string
	switch {
	case read.waits.provided:
		if err := refuseBlockedByTargets(ctx, q, key, before.Project, callerProject, read.waits); err != nil {
			return nil, err
		}
		blockers = read.waits.targets
	case read.changesBlockers:
		if err := refuseBlockedByTargets(ctx, q, key, before.Project, callerProject, needsAddWaits(read.blockerAdds)); err != nil {
			return nil, err
		}
		blockers = needsChange.Added
	}
	if len(blockers) > 0 {
		if read.parentProvided {
			return atCall(parentWaitPathAtCall()), nil
		}
		if err := assertBlockersLeaveNoWaitPath(ctx, q, key, blockers); err != nil {
			return nil, err
		}
	}
	if input.Advances != nil {
		if err := requireIssueForAdvances(ctx, q, key); err != nil {
			return nil, err
		}
		for _, id := range read.advances {
			if !slices.Contains(heldAdvances, id) {
				if err := requireLivePriority(ctx, q, id); err != nil {
					return nil, err
				}
			}
		}
	}
	if read.parentProvided && read.parent != nil {
		return atCall(parentWaitPathAtCall()), nil
	}
	return documents, nil
}

func parentWaitPathAtCall() *ruleAtCall {
	return ruleAtCallOf(apicode.DependencyCycle,
		"the write checks the wait path of the parent link it writes, which only the write itself reads")
}

func closeMoveAtCall(call issueWriteCall) *ruleAtCall {
	if call.fields.Rank == nil {
		return nil
	}
	return ruleAtCallOf(apicode.RankInput, "a close plans its move on the board only after statements the check cannot read, "+
		"so only the call decides whether the plan refuses the move")
}

func (s *server) closeChecksAtCall(ctx context.Context, q queryer, key string, edit *closeBasisEdit) (*ruleAtCall, error) {
	if _, open, err := issueStatus(ctx, key, pooledOwnerRead(q)); err != nil || !open {
		return nil, err
	}
	inputs, err := s.readCloseCheckInputs(ctx, q, key)
	if err != nil {
		return nil, err
	}
	moves, _, err := s.proposedCloseBasis(ctx, q, key, inputs, edit)
	if err != nil || !moves && inputs.artifact == "" {
		return nil, err
	}
	return ruleAtCallOf(apicode.IssueChecksNotPassing, "the close's check results read GitHub-derived state (deploys, default branches, "+
		"commit attribution and CI discovery) on the call's own pool, which only the call reads"), nil
}

func issueAskStatesAtCall(ctx context.Context, q queryer, key string, closing bool) (*ruleAtCall, error) {
	asks := `a.issue_key = $1 and a.state = 'open'`
	if !closing {
		asks = `a.issue_key = $1 and ` + restorableAsk + ` and (a.kind <> 'approval' or a.approval is null)`
	}
	var writes bool
	if err := q.QueryRow(ctx, `select exists (select 1 from asks a where `+asks+`)`, key).Scan(&writes); err != nil {
		return nil, err
	}
	if !writes {
		return nil, nil
	}
	return ruleAtCallOf(apicode.DocumentUnloadable,
		"a close or a reopen writes the state of the issue's asks into its documents, which only the write loads"), nil
}

func reopenAboveAskStatesAtCall(ctx context.Context, q queryer, rule ParentStatusRule, above []string) (*ruleAtCall, error) {
	if len(above) == 0 {
		return nil, nil
	}
	rows, err := readIssueWriteRows(ctx, q, above)
	if err != nil {
		return nil, err
	}
	for row := range rule.ancestorsToReopen(above, rows) {
		if documents, err := issueAskStatesAtCall(ctx, q, row.key, false); err != nil || documents != nil {
			return documents, err
		}
	}
	return nil, nil
}

func (s *server) judgeIssueStatusChange(ctx context.Context, q queryer, caller ruleCaller, key string, input statusChangeInput) (*ruleAtCall, error) {
	writer, err := issueWriterOf(caller, input.Actor)
	if err != nil {
		return nil, err
	}
	change, err := parseStatusChange(input)
	if err != nil {
		return nil, err
	}
	read, err := readStatusChange(ctx, q, key, change)
	if err != nil {
		return nil, err
	}
	plan, _, err := s.planStatusChangeOn(ctx, q, key, change, writer, issueWriteLocks(read.steps(change)), nil)
	if err != nil {
		return nil, err
	}
	if change.status == "done" {
		for _, step := range plan.steps {
			if !step.changesStatus() || *step.statusAfter != "done" {
				continue
			}
			var edit *closeBasisEdit
			if step.key == key {
				edit = change.closeEdit
			}
			if checks, err := s.closeChecksAtCall(ctx, q, step.key, edit); err != nil || checks != nil {
				return checks, err
			}
		}
	}
	if plan.conflict != nil {
		return nil, plan.conflict
	}
	if change.dryRun {
		return nil, nil
	}
	if change.expectedSeq != nil {
		fence := &issueWriteFence{sequence: *change.expectedSeq, own: map[int64]bool{}}
		if err := fence.refuseForeignEvents(ctx, q, key); err != nil {
			return nil, err
		}
	}
	for index, step := range plan.steps {
		if closes, moves := s.deps.ParentStatusRule.reach(step.issueWriteStep); closes || moves {
			if index > 0 {
				return ruleAtCallOf(apicode.ParentStatusConflict,
					"each step of a status change checks the parent-status rule on what the steps before it wrote, which only the call itself writes"), nil
			}
			conflict, err := parentStatusConflictOf(ctx, q, issueWritePlan{steps: []issueWriteStep{step.issueWriteStep}}, s.deps.ParentStatusRule,
				writer.callerProject)
			if err != nil {
				return nil, err
			}
			if conflict != nil {
				return nil, conflict
			}
		}
		if step.statusAfter == nil || (*step.statusAfter == "done") == (step.statusBefore == "done") {
			continue
		}
		closing := *step.statusAfter == "done"
		documents, err := issueAskStatesAtCall(ctx, q, step.key, closing)
		if err != nil {
			return nil, err
		}
		if documents == nil && !closing && s.deps.ParentStatusRule.On() {
			above, err := refs.IssueAncestors(ctx, q, step.key)
			if err != nil {
				return nil, err
			}
			if documents, err = reopenAboveAskStatesAtCall(ctx, q, s.deps.ParentStatusRule, above); err != nil {
				return nil, err
			}
		}
		if documents != nil {
			return documents, nil
		}
	}
	return nil, nil
}

func (s *server) judgeIssueCreate(ctx context.Context, q queryer, caller ruleCaller, step ruleStep) (*ruleAtCall, error) {
	input := step.decoded.body.(createIssueInput)
	writer, err := issueWriterOf(caller, input.Actor)
	if err != nil {
		return nil, err
	}
	input.Project = strings.TrimSpace(input.Project)
	if err := refuseIssueCreateWithoutScope(s.deps.IssueCreateScope, writer, input.Project, false, false); err != nil {
		return nil, err
	}
	if err := s.stepTargetsReadable(ctx, q, caller, step); err != nil {
		return nil, err
	}
	create, err := s.readIssueCreate(ctx, q, writer, input, false)
	if err != nil || create.existing != "" {
		return nil, err
	}
	if input.External == "" && !input.Force {
		return ruleAtCallOf(apicode.PossibleDuplicate,
			"the near-copy gate searches the project in a read of its own, which the call alone makes"), nil
	}
	return s.judgeIssueCreateWrite(ctx, q, writer, input, create)
}

func (s *server) judgeIssueCreateWrite(ctx context.Context, q queryer, writer issueWriter, input createIssueInput, create issueCreate) (*ruleAtCall, error) {
	parentKey, waits, callerProject := create.parentKey, create.waits, writer.callerProject
	if len(waits.targets) > 0 || parentKey != "" {
		if _, err := foreignDependencyTargets(ctx, q, input.Project, callerProject, waits, parentKey); err != nil {
			return nil, err
		}
	}
	if parentKey != "" {
		if _, _, err := readCreateParent(ctx, q, callerProject, parentKey); err != nil {
			return nil, err
		}
		if err := createParentStatusConflict(ctx, q, s.deps.ParentStatusRule, parentKey); err != nil {
			return nil, err
		}
	}
	var number int
	if err := q.QueryRow(ctx, `select next_number from projects where key = $1`, input.Project).Scan(&number); err != nil {
		return nil, err
	}
	if _, err := refuseP0WithoutScope(ctx, q, writer, input.Project, create.priority, nil); err != nil {
		return nil, err
	}
	if parentKey != "" {
		if create.priority == nil {
			if _, err := refuseNewChildP0WithoutScope(ctx, q, writer, input.Project, parentKey); err != nil {
				return nil, err
			}
		}
		if err := refuseParentTooDeep(ctx, q, "", parentKey); err != nil {
			return nil, err
		}
	}
	if input.seededSpec() != "" {
		return ruleAtCallOf(apicode.InvalidMarkdown,
			"the spec is seeded into the issue's document by the document service, which only the call itself writes"), nil
	}
	key := fmt.Sprintf("%s-%d", input.Project, number)
	if err := refuseBlockedByTargets(ctx, q, key, input.Project, callerProject, waits); err != nil {
		return nil, err
	}
	if len(waits.targets) > 0 {
		if parentKey != "" {
			return ruleAtCallOf(apicode.DependencyCycle,
				"the write checks the wait path of its blockers through the parent link it writes, which only the write itself reads"), nil
		}
		if err := assertBlockersLeaveNoWaitPath(ctx, q, key, waits.targets); err != nil {
			return nil, err
		}
	}
	for _, id := range create.advances {
		if err := requireLivePriority(ctx, q, id); err != nil {
			return nil, err
		}
	}
	if create.componentsProvided {
		if err := componentsInputRefusal(ctx, q, input.Project, *create.components); err != nil {
			return nil, err
		}
	}
	return nil, nil
}

func (s *server) judgeIssueClaim(ctx context.Context, q queryer, caller ruleCaller, step ruleStep) (*ruleAtCall, error) {
	input := step.decoded.body.(claimIssueInput)
	writer, err := issueWriterOf(caller, input.Actor)
	if err != nil {
		return nil, err
	}
	if input.Force {
		if err := fieldScopeRefusal(caller.credential, model.ScopePerson); err != nil {
			return nil, err
		}
	}
	before, err := s.loadIssue(ctx, q, step.path.PathValue("key"))
	if err != nil {
		return nil, err
	}
	return claimAtCall(claimTakeRefusal(before, writer.actor, takeRule(input.Force), judgement{holder: before.Claim}, time.Now()))
}

func (s *server) judgeIssueRelease(ctx context.Context, q queryer, caller ruleCaller, step ruleStep) (*ruleAtCall, error) {
	writer, err := issueWriterOf(caller, step.decoded.body.(actorInput).Actor)
	if err != nil {
		return nil, err
	}
	before, err := s.loadIssue(ctx, q, step.path.PathValue("key"))
	if err != nil || before.Claim == nil {
		return nil, err
	}
	rule := releaseRule(caller.credential.Holds(model.ScopePerson))
	return claimAtCall(claimBlockedBy(before.Claim, writer.actor, rule, judgement{holder: before.Claim}, time.Now()))
}

func claimAtCall(err error) (*ruleAtCall, error) {
	if errors.Is(err, errHolderUnjudged) {
		return ruleAtCallOf(apicode.IssueClaimed,
			"a session holds the claim, and only its liveness, which the Envoy listener answers, decides whether it keeps it"), nil
	}
	return nil, err
}
