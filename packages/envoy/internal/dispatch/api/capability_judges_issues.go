package api

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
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
	if body.ExternalLinks != nil && len(*body.ExternalLinks) > 0 {
		if tooLarge, err := s.linksPastTheBound(ctx, q, key, step); err != nil || tooLarge != nil {
			return tooLarge, err
		}
	}
	if body.isStatusChange() {
		input, err := body.statusChangeInput()
		if err != nil {
			return nil, err
		}
		return s.judgeIssueStatusChange(ctx, q, caller, key, input)
	}
	var gates []issueDesignGate
	if body.DesignGates != nil {
		valid, err := designGatesOf(*body.DesignGates, nil)
		if err != nil {
			return nil, err
		}
		gates = valid
	}
	writer, err := issueWriterOf(ctx, q, caller, body.Actor)
	if err != nil {
		return nil, err
	}
	return s.judgeIssueWrite(ctx, q, caller, issueWriteCall{writer: writer, key: key, fields: body.updateIssueInput, gates: gates}, false)
}

// sentBesideLinks is the room the check keeps for what an edit's call sends and its request leaves
// out: the command's session, and a text the caller has yet to write.
const sentBesideLinks = 64 << 10

const heldLinksBytes = `
	select coalesce(sum(octet_length(to_jsonb(url)::text) + octet_length(to_jsonb(kind)::text) + octet_length('{"url":,"kind":},')), 0)
	from issue_external_links where issue_key = $1`

// The command sends the links it adds beside those the issue holds (sendLinks).
func (s *server) linksPastTheBound(ctx context.Context, q queryer, key string, step ruleStep) (*ruleAtCall, error) {
	var held int64
	if err := q.QueryRow(ctx, heldLinksBytes, key).Scan(&held); err != nil {
		return nil, fmt.Errorf("add up the links of issue %s: %w", key, err)
	}
	limit, tooLarge := s.bodyBoundOf(step.route)
	if int64(len(step.body))+held+sentBesideLinks <= limit {
		return nil, nil
	}
	return ruleAtCallOf(tooLarge.code, fmt.Sprintf("the command sends these links beside the ones the issue holds, and the call's body may pass its bound of %d bytes", limit)), nil
}

func issueWriterOf(ctx context.Context, q queryer, caller ruleCaller, supplied *model.Actor) (issueWriter, error) {
	actor := caller.actor
	if !caller.human {
		var err error
		if actor, err = sessionActorOf(ctx, q, caller.actor, supplied); err != nil {
			return issueWriter{}, err
		}
	}
	return caller.writing(actor.Recorded()), nil
}

func originalReferenceReadable(ctx context.Context, q queryer, caller ruleCaller, of projectPath, path pathValues) error {
	found, sees, err := readCallerRow(ctx, q, of, path, caller.viewer)
	if err != nil {
		return err
	}
	if found && !sees {
		return errStepTargetUnreadable
	}
	return nil
}

func originalIssueReferencesReadable(ctx context.Context, q queryer, caller ruleCaller, parent string, waits issueWaitsInput) error {
	if parent != "" {
		if err := originalReferenceReadable(ctx, q, caller, projectPathIssue, stepPath{"key": parent}); err != nil {
			return err
		}
	}
	for _, key := range waits.targets {
		if err := originalReferenceReadable(ctx, q, caller, projectPathIssue, stepPath{"key": key}); err != nil {
			return err
		}
	}
	return nil
}

func (s *server) judgeIssueWrite(ctx context.Context, q queryer, caller ruleCaller, call issueWriteCall, afterSteps bool) (*ruleAtCall, error) {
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
	if err := originalIssueReferencesReadable(ctx, q, caller, read.parentKey, read.targets); err != nil {
		return nil, err
	}
	var closeEdit *closeBasisEdit
	if read.ordinaryClose() {
		if err := probeEqualMove(ctx, q, call); err != nil {
			return nil, err
		}
		moveAtCall := closeMoveAtCall(call)
		if err := refuseP0BeforeSettlement(ctx, q, call.writer, key, read.p0()); err != nil {
			return nil, err
		}
		if !personOrStatusRepair(call.writer) {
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
		if move, err = readPriorityMove(ctx, q, key, read.p0()); err != nil {
			return nil, err
		}
	}
	step := call.step
	if step != nil && step.fence != nil {
		if err := step.fence.refuseForeignEvents(ctx, q, step.named); err != nil {
			return nil, err
		}
	}
	before, err := s.loadIssue(ctx, q, key)
	if err != nil {
		return nil, err
	}
	if read.fold != nil && before.Status == "done" {
		return nil, read.fold.verifyRetry(ctx, q, key, call.writer)
	}
	decision, err := decidePatchP0(ctx, q, call.writer, before.Project, key, read.p0(), before.Priority, move)
	if err != nil {
		return nil, err
	}
	if read.ordinaryClose() && input.ExpectedSeq != nil && *input.ExpectedSeq >= int64(before.LastSeq) {
		if settles, err := s.closeSettlesAtCall(ctx, q, key, closeEdit); err != nil || settles != nil {
			return settles, err
		}
	}
	if err := issueSequenceRefusal(input.ExpectedSeq, before, step != nil); err != nil {
		return nil, err
	}
	if step != nil && step.leaves != nil {
		leaves, err := step.leaves(ctx, q, before)
		if err != nil || leaves {
			return nil, err
		}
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
	if closing && read.ordinaryClose() {
		if checks, err := s.closeChecksAtCall(ctx, q, key, closeEdit); err != nil || checks != nil {
			return checks, err
		}
	}
	plan := issueWritePlanOfPatch(call, read, before)
	rule := s.deps.ParentStatusRule
	if afterSteps && rule.On() {
		if closes, moves := plan.steps[0].reaches(rule.holds); closes || moves {
			return laterStepConflictAtCall(), nil
		}
	}
	var needsChange issueNeedsChange
	if read.changesBlockers {
		if needsChange, err = mergeNeeds(before.BlockedBy, read.blockerAdds, read.blockerRemoves); err != nil {
			return nil, err
		}
	}
	labels, labelsAfter, mergeRefusal, err := patchLabelsOf(call, read, before)
	if err != nil {
		return nil, err
	}
	provenSessions, err := readProvenSessions(ctx, q, before.Project)
	if err != nil {
		return nil, err
	}
	authority, labelController, err := s.patchStatusRights(ctx, q, call, before, plan, provenSessions, labels, labelsAfter, reopen, read)
	if err != nil {
		return nil, err
	}
	if rule.On() {
		conflict, err := parentStatusConflictOf(ctx, q, plan, rule.holds, callerProject)
		if err != nil {
			return nil, err
		}
		if conflict != nil {
			return nil, conflict
		}
	}
	if input.RefuseOpenForeignChildren {
		if err := refuseOpenForeignChildren(ctx, q, key, before.Project, callerProject, read.status); err != nil {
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
		if err := refuseTakenExternalLinks(ctx, q, key, before.ExternalLinks, *input.ExternalLinks); err != nil {
			return nil, err
		}
	}
	if _, err := recheckPatchP0(ctx, q, readProjectP0ControllerMatch, decision, before.Project, key, call.writer.actor.ID, read.p0(), move); err != nil {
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
	if authority.managingResume {
		if err := requireRunnableChild(ctx, q, key); err != nil {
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

func laterStepConflictAtCall() *ruleAtCall {
	return ruleAtCallOf(apicode.ParentStatusConflict,
		"each step of a status change checks the parent-status rule on what the steps before it wrote, which only the call itself writes")
}

func closeMoveAtCall(call issueWriteCall) *ruleAtCall {
	if call.fields.Rank == nil {
		return nil
	}
	return ruleAtCallOf(apicode.RankInput, "a close plans its move on the board only after statements the check cannot read, "+
		"so only the call decides whether the plan refuses the move")
}

func (s *server) closeSettlesAtCall(ctx context.Context, q queryer, key string, edit *closeBasisEdit) (*ruleAtCall, error) {
	read, err := s.startCloseCheckRead(ctx, q, key, edit)
	if err != nil || read == nil || read.refusal != nil {
		return nil, err
	}
	return ruleAtCallOf(apicode.IssueChanged, "the close saves the issue's pending document edits before it checks expected_sequence, and a saved edit "+
		"moves the sequence; failing close checks stop that save, and the call then answers ISSUE_CHECKS_NOT_PASSING"), nil
}

func statusChangeSettlesAtCall() *ruleAtCall {
	return ruleAtCallOf(apicode.IssueChanged, "a status change to done saves the pending document edits of each issue it closes before its first step "+
		"checks expected_sequence, and a saved edit of the named issue moves its sequence")
}

func (s *server) closeChecksAtCall(ctx context.Context, q queryer, key string, edit *closeBasisEdit) (*ruleAtCall, error) {
	read, err := s.startCloseCheckRead(ctx, q, key, edit)
	if err != nil || read == nil {
		return nil, err
	}
	if read.refusal != nil {
		return nil, read.refusal
	}
	if read.inputs.artifact == "" {
		return nil, nil
	}
	version, err := approvedVerificationVersion(ctx, q, read.inputs.artifact)
	if err != nil {
		return nil, err
	}
	const outside = "the close's check results read GitHub-derived state (deploys, default branches, " +
		"commit attribution and CI discovery) on the call's own pool, which only the call reads"
	if version != 0 {
		checks, err := approvedCheckBlocks(ctx, q, read.inputs.artifact, version, "", nil)
		if err != nil {
			return nil, err
		}
		if _, err := loadCheckResults(ctx, q, read.inputs.artifact); err != nil {
			return nil, err
		}
		if len(checks) == 0 {
			return nil, nil
		}
		return ruleAtCallOf(apicode.IssueChecksNotPassing, outside), nil
	}
	return ruleAtCallOf(apicode.IssueChecksNotPassing,
		"the close reads its live Verification document through the documents service before stored results; "+outside), nil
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
	if closing && !writes {
		owed, err := docs.IssueOwesSettlement(ctx, q, key)
		if err != nil {
			return nil, err
		}
		writes = owed
	}
	if !writes && !closing {
		return reopenReadsNewerContentAtCall(ctx, q, key)
	}
	if !writes {
		return nil, nil
	}
	return ruleAtCallOf(apicode.DocumentUnloadable, "a close or a reopen writes the state of the issue's asks, among them any that a close's pending "+
		"document edits open, into its documents, which only the write loads"), nil
}

func reopenReadsNewerContentAtCall(ctx context.Context, q queryer, key string) (*ruleAtCall, error) {
	rows, err := q.Query(ctx, `select a.approval from asks a where a.issue_key = $1 and `+restorableAsk+` and a.kind = 'approval' and a.approval is not null`, key)
	if err != nil {
		return nil, fmt.Errorf("list the approval requests a reopen of %s restores: %w", key, err)
	}
	requests, err := pgx.CollectRows(rows, pgx.RowTo[model.AskApproval])
	if err != nil {
		return nil, fmt.Errorf("list the approval requests a reopen of %s restores: %w", key, err)
	}
	var requested []model.AskApprovalDocument
	for _, request := range requests {
		requested = append(requested, request.Documents...)
	}
	newer, err := docs.ReopenReadsNewerContent(ctx, q, key, requested)
	if err != nil || !newer {
		return nil, err
	}
	return ruleAtCallOf(apicode.DocNewerContent, "a reopen reads each document of the issue that an approval of an earlier version or a restored request concerns, "+
		"and one holds what a newer build of Dispatch wrote"), nil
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
	writer, err := issueWriterOf(ctx, q, caller, input.Actor)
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
	plan, _, err := s.planStatusChangeOn(ctx, q, key, change, writer, issueWriteLocks(read.steps(change)), nil, &caller.viewer)
	if err != nil {
		return nil, err
	}
	for closing, edit := range change.closingSteps(key, plan.steps) {
		if checks, err := s.closeChecksAtCall(ctx, q, closing, edit); err != nil || checks != nil {
			return checks, err
		}
	}
	if plan.conflict != nil {
		return nil, plan.conflict
	}
	if change.dryRun {
		return nil, nil
	}
	if change.status == "done" && change.expectedSeq != nil {
		return statusChangeSettlesAtCall(), nil
	}
	run := &statusChangeRun{server: s, key: key, change: change, writer: writer, callerName: statusChangeCallerName(writer.actor)}
	var fence *issueWriteFence
	if change.expectedSeq != nil {
		fence = run.resumed.fence(*change.expectedSeq)
	}
	for index, step := range plan.steps {
		if found, err := s.judgeIssueWrite(ctx, q, caller, run.call(step, fence, nil), index > 0); err != nil || found != nil {
			return found, err
		}
	}
	return nil, nil
}

func (s *server) judgeIssueCreate(ctx context.Context, q queryer, caller ruleCaller, step ruleStep) (*ruleAtCall, error) {
	input := step.decoded.body.(createIssueInput)
	writer, err := issueWriterOf(ctx, q, caller, input.Actor)
	if err != nil {
		return nil, err
	}
	input.Project = strings.TrimSpace(input.Project)
	if err := refuseIssueCreateWithoutScope(s.deps.IssueCreateScope, writer, input.Project, true, false, false); err != nil {
		return nil, err
	}
	if err := s.stepTargetsReadable(ctx, q, caller, step); err != nil {
		return nil, err
	}
	create, err := s.readIssueCreate(ctx, q, writer, input, false, nil)
	if err != nil {
		return nil, err
	}
	if create.existing != "" {
		return nil, externalProjectRefusal(ctx, q, input.External, create.existing, input.Project)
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
	writer, err := issueWriterOf(ctx, q, caller, input.Actor)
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
	writer, err := issueWriterOf(ctx, q, caller, step.decoded.body.(actorInput).Actor)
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
