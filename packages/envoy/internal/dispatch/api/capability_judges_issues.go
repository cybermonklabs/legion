package api

// capability_judges_issues.go holds the judges of the issue routes a capability check judges, each
// running its route's handler rules in the handler's order on the check's read-only transaction,
// with the predicates the handler calls.

import (
	"context"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareCapabilityJudge("PATCH /api/v2/issues/{key}", (*server).judgeIssuePatch)

// judgeIssuePatch judges a step of PATCH /api/v2/issues/{key} as patchIssueV2 answers it: a body
// that sets a status-change option is the status change changeIssueStatusFrom makes
// (judgeIssueStatusChange), and every other body the write writeIssueAttempt decides, its design
// gates checked first (judgeIssueWrite).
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

// issueWriterOf is the writer requestWriter resolves for caller and supplied, the actor its body
// names: a person at a browser writes as themselves, and every other caller as the session
// sessionActorOf resolves, or its refusal.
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

// judgeIssueWrite judges call as writeIssueAttempt decides it, in its order, reading on q with no
// lock what the write reads under its locks. A close or a reopen whose document work can refuse is
// at-call (issueAskStatesAtCall), named once every later rule the stored rows alone decide has run,
// so a refusal of one of those is the step's denial. A rule over what the write itself wrote is
// at-call where the call's inputs make it apply: the wait-path check of a parent link the write
// writes (assertParentLeavesNoDependencyCycle), and of blockers beside it.
func (s *server) judgeIssueWrite(ctx context.Context, q queryer, caller ruleCaller, call issueWriteCall) (*ruleAtCall, error) {
	input, key, callerProject := call.fields, call.key, call.writer.callerProject
	if move := input.Rank; move != nil {
		trimRankNeighbours(move)
		if move.After != nil || move.Before != nil {
			call.rankVisibility = access.VisibilityArgument(caller.viewer)
		}
	}
	read, err := readIssueWrite(ctx, q, call)
	if err != nil {
		return nil, err
	}
	if read.closes {
		if err := probeEqualMove(ctx, q, call); err != nil {
			return nil, err
		}
		if err := refuseP0BeforeSettlement(ctx, q, call.writer, key, read.p0); err != nil {
			return nil, err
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
	if err := closedIssueWriteRefusal(input, read, before, call.gates != nil); err != nil {
		return nil, err
	}
	var needsChange issueNeedsChange
	if read.changesBlockers {
		if needsChange, err = mergeNeeds(before.BlockedBy, read.blockerAdds, read.blockerRemoves); err != nil {
			return nil, err
		}
	}
	own := ownRepoLabel(before.Labels, before.ExternalLinks)
	var labelsMerged error
	if input.LabelsAdd != nil {
		_, labelsMerged = mergeIssueLabels(before.Labels, read.labelsAdd, own)
	}
	if input.Labels != nil {
		if _, err := normalizeLabels(*input.Labels, replacementLabelLimit(own)); err != nil {
			return nil, err
		}
	}
	if s.deps.ParentStatusRule.On() {
		var statusAfter *string
		if input.Status != nil {
			statusAfter = &read.status
		}
		conflict, err := parentStatusConflictOf(ctx, q, issueWritePlanOfPatch(before, statusAfter, read.parentProvided, read.parent), callerProject)
		if err != nil {
			return nil, err
		}
		if conflict != nil {
			return nil, conflict
		}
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
	if labelsMerged != nil {
		return nil, labelsMerged
	}
	var documents *ruleAtCall
	if closing || reopening {
		if documents, err = issueAskStatesAtCall(ctx, q, key, closing); err != nil {
			return nil, err
		}
	}
	// The first at-call in the write's order ends the step: a pending one of the document work
	// comes before any found further on.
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
	if _, err := recheckPatchP0(ctx, q, controllerP0Select, decision, before.Project, key, call.writer.actor.ID, read.p0, move); err != nil {
		return nil, err
	}
	if closing && s.deps.ParentStatusRule.On() {
		conflict, err := openChildrenOfAClose(ctx, q, key, callerProject)
		if err != nil {
			return nil, err
		}
		if conflict != nil {
			return nil, conflict
		}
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

// parentWaitPathAtCall is the wait-path check of a write that writes the issue's parent: the write
// reads the parent link it wrote (assertParentLeavesNoDependencyCycle), and its blockers' check
// reads it too, so only the write decides 409 DEPENDENCY_CYCLE.
func parentWaitPathAtCall() *ruleAtCall {
	return ruleAtCallOf(apicode.DependencyCycle,
		"the write checks the wait path of the parent link it writes, which only the write itself reads", assertNoWaitPath)
}

// issueAskStatesAtCall is the document work of a close (closing) or a reopen of the issue key,
// which writes the state of the issue's asks into its documents (docs.Service.WriteIssueAskStates):
// at-call where it writes one, a close of an issue that holds an open ask or a reopen of one that
// holds a withdrawn ask other than an approval request, since only the write loads the documents,
// and nothing where it writes none.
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
		"a close or a reopen writes the state of the issue's asks into its documents, which only the write loads", (*docs.Service).WriteIssueAskStates), nil
}

// judgeIssueStatusChange judges the status change of the issue key input asks for as
// changeIssueStatusFrom makes it: its writer, its body, then its plan, checked as the write checks
// it (planStatusChangeOn), on q's one snapshot. With the parent-status rule on, the plan's conflict
// refuses it, and each step but the first is at-call, since that step's own check of the rule
// reads what the steps before it wrote (parentStatusConflictOf); the first step's is judged.
// A step that closes or reopens an issue whose document work can refuse is at-call
// (issueAskStatesAtCall). A dry run writes nothing, so once its plan is judged it is allowed.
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
	ruled := s.deps.ParentStatusRule.On()
	if plan.conflict != nil && (change.dryRun || ruled) {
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
		if ruled && (step.changesStatus() || step.changesParent()) {
			if index > 0 {
				return ruleAtCallOf(apicode.ParentStatusConflict,
					"each step of a status change checks the parent-status rule on what the steps before it wrote, which only the call itself writes", parentStatusConflictOf), nil
			}
			conflict, err := parentStatusConflictOf(ctx, q, issueWritePlan{steps: []issueWriteStep{step.issueWriteStep}}, writer.callerProject)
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
		if closing && ruled && index == 0 {
			conflict, err := openChildrenOfAClose(ctx, q, step.key, writer.callerProject)
			if err != nil {
				return nil, err
			}
			if conflict != nil {
				return nil, conflict
			}
		}
		if documents != nil {
			return documents, nil
		}
	}
	return nil, nil
}
