package api

// capability_judges_issues.go holds the judges of the issue routes a capability check judges, each
// running its route's handler rules in the handler's order on the check's read-only transaction,
// with the predicates the handler calls.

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
// so a refusal of one of those is the step's denial; a reopen's document work includes that of
// each closed issue above it that the parent-status rule reopens with it (reopenAboveAskStatesAtCall).
// A rule over what the write itself wrote is at-call where the call's inputs make it apply: the
// wait-path check of a parent link the write writes (assertParentLeavesNoDependencyCycle), and of
// blockers beside it. So is the plan of a close that moves the issue (closeMoveAtCall), which the
// write makes after statements the census cannot read.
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
		// Made right after the probe, which leaves its plan's error to the plan, and answered where
		// the write plans, after the close's own refusals.
		moveAtCall := closeMoveAtCall(call)
		if err := refuseP0BeforeSettlement(ctx, q, call.writer, key, read.p0); err != nil {
			return nil, err
		}
		if closeChecksRights(s.deps.ParentStatusRule, call) {
			if err := s.unauthorizedCloseRefusal(ctx, q, call, read); err != nil {
				return nil, err
			}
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
	// Made right after patchLabelsOf, which leaves the cap to it, and answered where the write
	// sets the row's labels, after the refusals below.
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
	if _, err := recheckPatchP0(ctx, q, controllerP0SessionSelect, decision, before.Project, key, call.writer.actor.ID, read.p0, move); err != nil {
		return nil, err
	}
	if _, err := recheckStatusController(ctx, q, controllerStatusSessionSelect, call.writer, before, reopen, authority, labelController); err != nil {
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

// parentWaitPathAtCall is the wait-path check of a write that writes the issue's parent: the write
// reads the parent link it wrote (assertParentLeavesNoDependencyCycle), and its blockers' check
// reads it too, so only the write decides 409 DEPENDENCY_CYCLE.
func parentWaitPathAtCall() *ruleAtCall {
	return ruleAtCallOf(apicode.DependencyCycle,
		"the write checks the wait path of the parent link it writes, which only the write itself reads")
}

// closeMoveAtCall is the plan of a close that moves the issue (planBoardMove): before that plan
// the write runs statements the census cannot read, so nothing shows the plan reads the rows the
// check would read, and only the write plans the move. A close that moves nothing plans nothing.
func closeMoveAtCall(call issueWriteCall) *ruleAtCall {
	if call.fields.Rank == nil {
		return nil
	}
	return ruleAtCallOf(apicode.RankInput, "a close runs statements before its rank plan that the check cannot read "+
		"(writeIssueAttempt's set_config at internal/dispatch/api/issue_patch.go:568, and the statement "+
		"store.argumentReleaser.TraceRelease sends as a connection goes back to the pool, at "+
		"internal/dispatch/store/large_arguments.go:135), so only the call decides the move")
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
		"a close or a reopen writes the state of the issue's asks into its documents, which only the write loads"), nil
}

// reopenAboveAskStatesAtCall is issueAskStatesAtCall for the reopen of each closed issue of above,
// the issues above a reopened one, parent first, that rule reopens with it (reopenAbove): the
// first of them whose document work writes the state of an ask.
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

// judgeIssueStatusChange judges the status change of the issue key input asks for as
// changeIssueStatusFrom makes it: its writer, its body, then its plan, checked as the write checks
// it (planStatusChangeOn), on q's one snapshot. The plan's conflict refuses it. A step whose own
// check of the parent-status rule reads anything (ParentStatusRule.reach) is at-call but where it
// is the first, since that check reads what the steps before it wrote (parentStatusConflictOf);
// the first step's is judged. A step that closes or reopens an issue whose document work can
// refuse is at-call (issueAskStatesAtCall), a reopen's with that of each closed issue the rule
// reopens above it (reopenAboveAskStatesAtCall). A dry run writes nothing, so once its plan is
// judged it is allowed.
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

// judgeIssueCreate judges a step of POST /api/v2/issues as createIssueFrom answers it: its writer
// and the issue-create scope, which the write checks before it reads the body's project, then
// that project (stepTargetsReadable), then every rule it reads before its near-copy gate
// (readIssueCreate). An import Dispatch already holds is answered with that issue and writes
// nothing. The near-copy gate of an unforced create that imports nothing is at-call: its search
// runs in a transaction of its own under its own statement_timeout, lets the create in when that
// bound ends, and refuses only once a row it writes lands, so no read on the check's transaction
// judges it. Past the gate, the rules the write runs in its transaction (judgeIssueCreateWrite).
func (s *server) judgeIssueCreate(ctx context.Context, q queryer, caller ruleCaller, step ruleStep) (*ruleAtCall, error) {
	input := step.decoded.body.(createIssueInput)
	writer, err := issueWriterOf(caller, input.Actor)
	if err != nil {
		return nil, err
	}
	input.Project = strings.TrimSpace(input.Project)
	if err := refuseIssueCreateWithoutScope(s.deps.IssueCreateScope, writer, input.Project); err != nil {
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

// judgeIssueCreateWrite judges the rules createIssueFrom runs in its transaction, in its order,
// read on q with no lock: the lock step's check of the parent and the targets
// (lockIssueDependencyWrite), the parent's read and the parent-status rule over it, the p0 checks
// and the depth cap. The spec's document work is at-call where the body holds a spec, since only
// the write seeds it through the document service. Then the blocked_by targets with the number
// the new issue takes, the advanced priorities and the components. The wait-path check of a
// create with blockers and a parent reads the parent link the write writes, so it is at-call.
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
	if input.Spec != nil && strings.TrimSpace(*input.Spec) != "" {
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

// judgeIssueClaim judges a step of PUT /api/v2/issues/{key}/claim as claimIssueAs answers it: its
// writer, the person scope a forced claim needs (fieldScopeRefusal), then the closed-issue check
// and the taking rule on the issue as it stands (claimTakeRefusal).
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
	return claimAtCall(claimTakeRefusal(before, writer.actor, personRule{override: input.Force, forcible: true}, judgement{holder: before.Claim}, time.Now()))
}

// judgeIssueRelease judges a step of DELETE /api/v2/issues/{key}/claim as releaseIssueClaimAs
// answers it: its writer, then, on an issue someone holds, the taking rule, which a credential
// holding the person scope passes.
func (s *server) judgeIssueRelease(ctx context.Context, q queryer, caller ruleCaller, step ruleStep) (*ruleAtCall, error) {
	writer, err := issueWriterOf(caller, step.decoded.body.(actorInput).Actor)
	if err != nil {
		return nil, err
	}
	before, err := s.loadIssue(ctx, q, step.path.PathValue("key"))
	if err != nil || before.Claim == nil {
		return nil, err
	}
	rule := personRule{override: caller.credential.Holds(model.ScopePerson)}
	return claimAtCall(claimBlockedBy(before.Claim, writer.actor, rule, judgement{holder: before.Claim}, time.Now()))
}

// claimAtCall is a claim step's verdict of the taking rule's answer err, judged with no liveness
// fetched: a claim a person holds is refused by the stored claim alone, as the call refuses it,
// and one a session holds is decided by that session's liveness, which only the Envoy listener
// answers and no transaction may wrap, so it is at-call.
func claimAtCall(err error) (*ruleAtCall, error) {
	if errors.Is(err, errHolderUnjudged) {
		return ruleAtCallOf(apicode.IssueClaimed,
			"a session holds the claim, and only its liveness, which the Envoy listener answers, decides whether it keeps it"), nil
	}
	return nil, err
}
