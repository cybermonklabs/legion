package core

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

var (
	_ = DeclareCapabilityJudge("POST /api/v2/issues", (*Server).judgeIssueCreate, JudgeReadsTargets)
	_ = DeclareCapabilityJudge("POST /api/v2/issues/{key}/close", (*Server).judgeIssueClose)
)

func IssueWriterOf(ctx context.Context, q Queryer, caller RuleCaller, supplied *model.Actor) (IssueWriter, error) {
	actor := caller.Actor
	if !caller.Human {
		var err error
		if actor, err = SessionActorOf(ctx, q, caller.Actor, supplied); err != nil {
			return IssueWriter{}, err
		}
	}
	return caller.Writing(actor.Recorded()), nil
}

func issueCloseWriterOf(ctx context.Context, q Queryer, caller RuleCaller, step RuleStep) (IssueWriter, error) {
	if caller.Human || CredentialProvesSession(caller.Actor) {
		return IssueWriterOf(ctx, q, caller, nil)
	}
	person, err := ActingPersonOf(ctx, q, caller.Actor, step.Decoded.SessionSent())
	if err != nil {
		return IssueWriter{}, err
	}
	return caller.Writing(person.Recorded()), nil
}

func (s *Server) judgeIssueClose(ctx context.Context, q Queryer, caller RuleCaller, step RuleStep) (*RuleAtCall, error) {
	input := step.Decoded.Body.(IssueCloseInput)
	key := step.Path.PathValue("key")
	var project string
	var parent *string
	if err := q.QueryRow(ctx, `select project_key, parent_key from issues where key = $1`, key).Scan(&project, &parent); errors.Is(err, pgx.ErrNoRows) {
		return nil, Errorf(apicode.IssueNotFound, "issue not found")
	} else if err != nil {
		return nil, err
	}
	if err := closeInputProblem(input); err != nil {
		return nil, err
	}
	writer, err := issueCloseWriterOf(ctx, q, caller, step)
	if err != nil {
		return nil, err
	}
	request := newIssueCloseRequest(ctx, input, writer, project)
	held, found, err := request.readHeld(ctx, q, key)
	if err != nil {
		return nil, err
	}
	if err := request.authorize(ctx, q, writer, key, project, parent, held, found); err != nil {
		return nil, err
	}
	if found {
		if err := request.refuseChangedRequest(held); err != nil {
			return nil, err
		}
		return RuleAtCallOf(apicode.CloseRequestReused, "a repeated request_id answers the record of its first close, which the call returns"), nil
	}
	before, err := s.LoadIssue(ctx, q, key)
	if err != nil {
		return nil, err
	}
	if before.Status == "done" && (request.reason == "" || request.Expected == int64(before.LastSeq)) {
		return nil, nil
	}
	if request.Expected != int64(before.LastSeq) {
		return nil, Errorf(apicode.CloseRevisionStale, "%s", closeRevisionStaleReason(before, request.Expected))
	}
	children, err := openChildren(ctx, q, key)
	if err != nil {
		return nil, err
	}
	if len(children) > 0 {
		reason, _ := CloseChildReason(key, children, request.sees)
		return nil, Errorf(apicode.CloseChildOpen, "%s", reason)
	}
	if request.reason != "" {
		return RuleAtCallOf(apicode.ParentStatusConflict, "a close with a reason cancels what verification finds unfinished, and writes the issue's "+
			"status through the shared status write, which checks the parent-status rule under the issue's lock"), nil
	}
	return RuleAtCallOf(apicode.CloseCheckPending, "the close reads the issue's pull requests, delivery, checks, defects and asks under its lock, "+
		"on GitHub-derived state that only the call reads"), nil
}

func originalReferenceReadable(ctx context.Context, q Queryer, caller RuleCaller, of ProjectPathForAPI, path PathValues) error {
	found, sees, err := ReadCallerRow(ctx, q, of, path, caller.Viewer)
	if err != nil {
		return err
	}
	if found && !sees {
		return ErrStepTargetUnreadable
	}
	return nil
}

func originalIssueReferencesReadable(ctx context.Context, q Queryer, caller RuleCaller, parent string, waits IssueWaitsInput) error {
	if parent != "" {
		if err := originalReferenceReadable(ctx, q, caller, ProjectPathIssueForAPI, StepPath{"key": parent}); err != nil {
			return err
		}
	}
	for _, key := range waits.targets {
		if err := originalReferenceReadable(ctx, q, caller, ProjectPathIssueForAPI, StepPath{"key": key}); err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) JudgeIssueWrite(ctx context.Context, q Queryer, caller RuleCaller, call IssueWriteCall, afterSteps bool) (*RuleAtCall, error) {
	input, key, callerProject := call.Fields, call.Key, call.Writer.CallerProject
	if move := input.Rank; move != nil {
		trimRankNeighbours(move)
		if move.After != nil || move.Before != nil {
			call.rankVisibility = access.VisibilityArgument(caller.Viewer)
		}
	}
	read, err := ReadIssueWrite(ctx, q, call)
	if err != nil {
		return nil, err
	}
	if err := originalIssueReferencesReadable(ctx, q, caller, read.parentKey, read.targets); err != nil {
		return nil, err
	}
	var closeEdit *CloseBasisEdit
	if read.ordinaryClose() {
		if err := probeEqualMove(ctx, q, call); err != nil {
			return nil, err
		}
		moveAtCall := closeMoveAtCall(call)
		if err := refuseP0BeforeSettlement(ctx, q, call.Writer, key, read.p0()); err != nil {
			return nil, err
		}
		if !personOrStatusRepair(call.Writer) {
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
	if read.waits.Provided || read.changesBlockers || read.parentProvided || read.priorityProvided || input.RefuseOpenForeignChildren {
		if err := RefuseUnseenDependencies(ctx, q, callerProject, read.targets, read.parentKey); err != nil {
			return nil, err
		}
	}
	var move priorityMove
	if read.priorityProvided || read.parentProvided {
		if move, err = readPriorityMove(ctx, q, key, read.p0()); err != nil {
			return nil, err
		}
	}
	step := call.Step
	if step != nil && step.Fence != nil {
		if err := step.Fence.RefuseForeignEvents(ctx, q, step.Named); err != nil {
			return nil, err
		}
	}
	before, err := s.LoadIssue(ctx, q, key)
	if err != nil {
		return nil, err
	}
	if read.fold != nil && before.Status == "done" {
		return nil, read.fold.verifyRetry(ctx, q, key, call.Writer)
	}
	decision, err := decidePatchP0(ctx, q, call.Writer, before.Project, key, read.p0(), before.Priority, move)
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
	if err := checkIssueAdmission(ctx, q, call, before); err != nil {
		return nil, err
	}
	if step != nil && step.Leaves != nil {
		leaves, err := step.Leaves(ctx, q, before)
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
		if s.Deps.ParentStatusRule.On() {
			if above, err = refs.IssueAncestors(ctx, q, key); err != nil {
				return nil, err
			}
		}
		if reopen, err = s.Deps.ParentStatusRule.decidePatchReopen(ctx, q, call, before, above, fields); err != nil {
			return nil, err
		}
		if reopen == reopenUndoKept {
			return nil, nil
		}
	}
	if closing && read.ordinaryClose() {
		if checks, err := s.CloseChecksAtCall(ctx, q, key, closeEdit); err != nil || checks != nil {
			return checks, err
		}
	}
	plan := issueWritePlanOfPatch(call, read, before)
	rule := s.Deps.ParentStatusRule
	if afterSteps && rule.On() {
		if closes, moves := plan.Steps[0].reaches(rule.Holds); closes || moves {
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
		conflict, err := ParentStatusConflictOf(ctx, q, plan, rule.Holds, callerProject)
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
	var documents *RuleAtCall
	if closing || reopening {
		if documents, err = issueAskStatesAtCall(ctx, q, key, closing); err != nil {
			return nil, err
		}
	}
	if documents == nil && reopening {
		if documents, err = reopenAboveAskStatesAtCall(ctx, q, s.Deps.ParentStatusRule, above); err != nil {
			return nil, err
		}
	}
	atCall := func(found *RuleAtCall) *RuleAtCall {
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
	if _, err := recheckPatchP0(ctx, q, readProjectP0ControllerMatch, decision, before.Project, key, call.Writer.Actor.ID, read.p0(), move); err != nil {
		return nil, err
	}
	if _, err := recheckStatusController(ctx, q, projectStatusControllerMatches, call.Writer, before, reopen, authority, labelController); err != nil {
		return nil, err
	}
	if read.componentsProvided {
		if err := componentsInputRefusal(ctx, q, before.Project, *read.components); err != nil {
			return nil, err
		}
	}
	var blockers []string
	switch {
	case read.waits.Provided:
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
		if err := assertBlockersLeaveNoWaitPath(ctx, q, nil, key, blockers); err != nil {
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

func parentWaitPathAtCall() *RuleAtCall {
	return RuleAtCallOf(apicode.DependencyCycle,
		"the write checks the wait path of the parent link it writes, which only the write itself reads")
}

func laterStepConflictAtCall() *RuleAtCall {
	return RuleAtCallOf(apicode.ParentStatusConflict,
		"each step of a status change checks the parent-status rule on what the steps before it wrote, which only the call itself writes")
}

func closeMoveAtCall(call IssueWriteCall) *RuleAtCall {
	if call.Fields.Rank == nil {
		return nil
	}
	return RuleAtCallOf(apicode.RankInput, "a close plans its move on the board only after statements the check cannot read, "+
		"so only the call decides whether the plan refuses the move")
}

func (s *Server) closeSettlesAtCall(ctx context.Context, q Queryer, key string, edit *CloseBasisEdit) (*RuleAtCall, error) {
	read, err := s.startCloseCheckRead(ctx, q, key, edit)
	if err != nil || read == nil || read.Refusal != nil {
		return nil, err
	}
	return RuleAtCallOf(apicode.IssueChanged, "the close saves the issue's pending document edits before it checks expected_sequence, and a saved edit "+
		"moves the sequence; failing close checks stop that save, and the call then answers ISSUE_CHECKS_NOT_PASSING"), nil
}

func (s *Server) CloseChecksAtCall(ctx context.Context, q Queryer, key string, edit *CloseBasisEdit) (*RuleAtCall, error) {
	read, err := s.startCloseCheckRead(ctx, q, key, edit)
	if err != nil || read == nil {
		return nil, err
	}
	if read.Refusal != nil {
		return nil, read.Refusal
	}
	if read.inputs.artifact == "" {
		return nil, nil
	}
	const outside = "the close's check results read GitHub-derived state (deploys, default branches, " +
		"commit attribution and CI discovery) on the call's own pool, which only the call reads"
	if version := read.inputs.approvedVersion; version != 0 {
		checks, err := ApprovedCheckBlocks(ctx, q, read.inputs.artifact, version, "", nil)
		if err != nil {
			return nil, err
		}
		if _, err := LoadCheckResults(ctx, q, read.inputs.artifact); err != nil {
			return nil, err
		}
		if len(checks) == 0 {
			return nil, nil
		}
		return RuleAtCallOf(apicode.IssueChecksNotPassing, outside), nil
	}
	return RuleAtCallOf(apicode.IssueChecksNotPassing,
		"the close reads its live Verification document through the documents service before stored results; "+outside), nil
}

func issueAskStatesAtCall(ctx context.Context, q Queryer, key string, closing bool) (*RuleAtCall, error) {
	asks := askrows.Judged(askrows.IssueKey, askrows.RowOpen) + ` a where a.issue_key = $1 and a.row_open`
	if !closing {
		asks = askrows.Judged(askrows.IssueKey, askrows.Restorable, askrows.Kind, askrows.Approval) +
			` a where a.issue_key = $1 and a.restorable and (a.kind <> 'approval' or a.approval is null)`
	}
	var writes bool
	if err := q.QueryRow(ctx, `select exists (select 1 from `+asks+`)`, key).Scan(&writes); err != nil {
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
	return RuleAtCallOf(apicode.DocumentUnloadable, "a close or a reopen writes the state of the issue's asks, among them any that a close's pending "+
		"document edits open, into its documents, which only the write loads"), nil
}

func reopenReadsNewerContentAtCall(ctx context.Context, q Queryer, key string) (*RuleAtCall, error) {
	rows, err := q.Query(ctx, `select a.approval from `+askrows.Judged(askrows.IssueKey, askrows.Restorable, askrows.Kind, askrows.Approval)+` a
		where a.issue_key = $1 and a.restorable and a.kind = 'approval' and a.approval is not null`, key)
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
	return RuleAtCallOf(apicode.DocNewerContent, "a reopen reads each document of the issue that an approval of an earlier version or a restored request concerns, "+
		"and one holds what a newer build of Dispatch wrote"), nil
}

func reopenAboveAskStatesAtCall(ctx context.Context, q Queryer, rule ParentStatusRule, above []string) (*RuleAtCall, error) {
	if len(above) == 0 {
		return nil, nil
	}
	rows, err := ReadIssueWriteRows(ctx, q, above)
	if err != nil {
		return nil, err
	}
	for row := range rule.AncestorsToReopen(above, rows) {
		if documents, err := issueAskStatesAtCall(ctx, q, row.Key, false); err != nil || documents != nil {
			return documents, err
		}
	}
	return nil, nil
}

func (s *Server) judgeIssueCreate(ctx context.Context, q Queryer, caller RuleCaller, step RuleStep) (*RuleAtCall, error) {
	input := step.Decoded.Body.(CreateIssueInput)
	writer, err := IssueWriterOf(ctx, q, caller, input.Actor)
	if err != nil {
		return nil, err
	}
	input.Project = strings.TrimSpace(input.Project)
	if err := refuseIssueCreateWithoutScope(s.Deps.IssueCreateScope, writer, input.Project, true, false, false); err != nil {
		return nil, err
	}
	project, err := ReadBodyProject(ctx, q, caller, step)
	if err != nil {
		return nil, err
	}
	if project != TargetsRead {
		return nil, ErrStepTargetUnreadable
	}
	create, err := s.readIssueCreate(ctx, q, writer, input, false, nil)
	if err != nil {
		return nil, err
	}
	if create.existing != "" {
		return nil, externalProjectRefusal(ctx, q, input.External, create.existing, input.Project)
	}
	if input.External == "" && !input.Force {
		return RuleAtCallOf(apicode.PossibleDuplicate,
			"the near-copy gate searches the project in a read of its own, which the call alone makes"), nil
	}
	return s.judgeIssueCreateWrite(ctx, q, writer, input, create)
}

func (s *Server) judgeIssueCreateWrite(ctx context.Context, q Queryer, writer IssueWriter, input CreateIssueInput, create issueCreate) (*RuleAtCall, error) {
	parentKey, waits, callerProject := create.parentKey, create.waits, writer.CallerProject
	if len(waits.targets) > 0 || parentKey != "" {
		if err := RefuseUnseenDependencies(ctx, q, callerProject, waits, parentKey); err != nil {
			return nil, err
		}
	}
	if parentKey != "" {
		if _, _, err := readCreateParent(ctx, q, callerProject, parentKey); err != nil {
			return nil, err
		}
		if err := createParentStatusConflict(ctx, q, s.Deps.ParentStatusRule, parentKey); err != nil {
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
		return RuleAtCallOf(apicode.InvalidMarkdown,
			"the spec is seeded into the issue's document by the document service, which only the call itself writes"), nil
	}
	key := fmt.Sprintf("%s-%d", input.Project, number)
	if err := refuseBlockedByTargets(ctx, q, key, input.Project, callerProject, waits); err != nil {
		return nil, err
	}
	if len(waits.targets) > 0 {
		if parentKey != "" {
			return RuleAtCallOf(apicode.DependencyCycle,
				"the write checks the wait path of its blockers through the parent link it writes, which only the write itself reads"), nil
		}
		if err := assertBlockersLeaveNoWaitPath(ctx, q, nil, key, waits.targets); err != nil {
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
