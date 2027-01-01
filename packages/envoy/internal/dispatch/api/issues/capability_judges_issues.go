package issues

import (
	"context"
	apicontext "context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	apiMoveContext "context"
	"errors"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	apiaccess "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/checkkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/legionkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/requestkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues/issuekit"
	askrows "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks/rows"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"time"
)

var (
	_ = core.DeclareCapabilityJudge("POST /api/v2/issues", func(s *core.Server, ctx apicontext.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
		return Of(s).judgeIssueCreate(ctx, q, caller, step)
	}, apiaccess.JudgeReadsTargets)
	_ = core.DeclareCapabilityJudge("POST /api/v2/issues/{key}/close", func(s *core.Server, ctx apicontext.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
		return Of(s).judgeIssueClose(ctx, q, caller, step)
	})
)

func issueCloseWriterOf(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (core.IssueWriter, error) {
	if !core.ClosesAsItsPerson(caller.Human, caller.Actor) {
		return issuekit.IssueWriterOf(ctx, q, caller, nil)
	}
	person, err := core.ActingPersonOf(ctx, q, caller.Actor, step.Decoded.SessionSent())
	if err != nil {
		return core.IssueWriter{}, err
	}
	return caller.Writing(person.Recorded()), nil
}

func (s *Server) judgeIssueClose(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
	key := step.Path.PathValue("key")
	writer, err := issueCloseWriterOf(ctx, q, caller, step)
	if err != nil {
		return nil, err
	}
	request, err := core.AdmitIssueClose(ctx, q, key, step.Decoded.Body.(core.IssueCloseInput), writer)
	if err != nil {
		return nil, err
	}
	if request.Record != nil {
		return core.RuleAtCallOf(apicode.CloseRequestReused, "a repeated request_id answers the record of its first close, which the call returns"), nil
	}
	before, err := issuekit.Of(s.Server).LoadIssue(ctx, q, key)
	if err != nil {
		return nil, err
	}
	if request.AlreadyClosed(before) {
		return nil, nil
	}
	if request.Expected != int64(before.LastSeq) {
		return nil, core.Errorf(apicode.CloseRevisionStale, "%s", core.CloseRevisionStaleReason(before, request.Expected))
	}
	children, err := issuekit.OpenChildren(ctx, q, key)
	if err != nil {
		return nil, err
	}
	if len(children) > 0 {
		reason, _ := core.CloseChildReason(key, children, request.Sees)
		return nil, core.Errorf(apicode.CloseChildOpen, "%s", reason)
	}
	if request.Reason != "" {
		return core.RuleAtCallOf(apicode.ParentStatusConflict, "a close with a reason cancels what verification finds unfinished, and writes the issue's "+
			"status through the shared status write, which checks the parent-status rule under the issue's lock"), nil
	}
	return core.RuleAtCallOf(apicode.CloseCheckPending, "the close reads the issue's pull requests, delivery, checks, defects and asks under its lock, "+
		"on GitHub-derived state that only the call reads"), nil
}

func originalIssueReferencesReadable(ctx context.Context, q core.Queryer, caller core.RuleCaller, parent string, waits core.IssueWaitsInput) error {
	if parent != "" {
		if err := issuekit.OriginalReferenceReadable(ctx, q, caller, core.ProjectPathIssueForAPI, core.StepPath{"key": parent}); err != nil {
			return err
		}
	}
	for _, key := range waits.Targets {
		if err := issuekit.OriginalReferenceReadable(ctx, q, caller, core.ProjectPathIssueForAPI, core.StepPath{"key": key}); err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) JudgeIssueWrite(ctx context.Context, q core.Queryer, caller core.RuleCaller, call core.IssueWriteCall, afterSteps bool) (*core.RuleAtCall, error) {
	input, key, callerProject := call.Fields, call.Key, call.Writer.CallerProject
	if move := input.Rank; move != nil {
		issuekit.TrimRankNeighbours(move)
		if move.After != nil || move.Before != nil {
			call.RankVisibility = access.VisibilityArgument(caller.Viewer)
		}
	}
	read, err := issuekit.ReadIssueWrite(ctx, q, call)
	if err != nil {
		return nil, err
	}
	if err := originalIssueReferencesReadable(ctx, q, caller, read.ParentKey, read.Targets); err != nil {
		return nil, err
	}
	var closeEdit *core.CloseBasisEdit
	if read.OrdinaryClose() {
		if err := issuekit.ProbeEqualMove(ctx, q, call); err != nil {
			return nil, err
		}
		moveAtCall := closeMoveAtCall(call)
		if err := issuekit.RefuseP0BeforeSettlement(ctx, q, call.Writer, key, read.P0()); err != nil {
			return nil, err
		}
		if !core.PersonOrStatusRepair(call.Writer) {
			if err := issuekit.Of(s.Server).UnauthorizedCloseRefusal(ctx, q, call, read); err != nil {
				return nil, err
			}
		}
		if closeEdit, err = issuekit.NewCloseBasisEdit(input.ExternalLinks, read.Repo, read.RepoProvided, read.Parent, read.ParentProvided); err != nil {
			return nil, err
		}
		if moveAtCall != nil {
			return moveAtCall, nil
		}
	}
	if _, err := issuekit.PlanBoardMove(ctx, q, call); err != nil {
		return nil, err
	}
	if read.WritesGraph(input) {
		if err := issuekit.RefuseUnseenDependencies(ctx, q, callerProject, read.Targets, read.ParentKey); err != nil {
			return nil, err
		}
	}
	var move issuekit.PriorityMove
	if read.PriorityProvided || read.ParentProvided {
		if move, err = issuekit.ReadPriorityMove(ctx, q, key, read.P0()); err != nil {
			return nil, err
		}
	}
	step := call.Step
	if step != nil && step.Fence != nil {
		if err := step.Fence.RefuseForeignEvents(ctx, q, step.Named); err != nil {
			return nil, err
		}
	}
	before, err := issuekit.Of(s.Server).LoadIssue(ctx, q, key)
	if err != nil {
		return nil, err
	}
	if read.Fold != nil && before.Status == "done" {
		return nil, read.Fold.VerifyRetry(ctx, q, key, call.Writer)
	}
	decision, err := issuekit.DecidePatchP0(ctx, q, call.Writer, before.Project, key, read.P0(), before.Priority, move)
	if err != nil {
		return nil, err
	}
	if read.OrdinaryClose() && input.ExpectedSeq != nil && *input.ExpectedSeq >= int64(before.LastSeq) {
		if settles, err := s.closeSettlesAtCall(ctx, q, key, closeEdit); err != nil || settles != nil {
			return settles, err
		}
	}
	if err := issuekit.IssueSequenceRefusal(input.ExpectedSeq, before, step != nil); err != nil {
		return nil, err
	}
	if err := legionkit.CheckIssueAdmission(ctx, q, call, before); err != nil {
		return nil, err
	}
	if step != nil && step.Leaves != nil {
		leaves, err := step.Leaves(ctx, q, before)
		if err != nil || leaves {
			return nil, err
		}
	}
	if read.ParentProvided && read.Parent != nil {
		if err := issuekit.ValidateIssueParent(ctx, q, key, callerProject, *read.Parent); err != nil {
			return nil, err
		}
	}
	closing := read.Closes && before.ClosedAt == nil
	reopening := input.Status != nil && !read.Closes && before.ClosedAt != nil
	fields, err := issuekit.ClosedIssueWriteRefusal(call, read, before)
	if err != nil {
		return nil, err
	}
	var reopen core.PatchReopenDecision
	var above []string
	if reopening {
		if s.Deps.ParentStatusRule.On() {
			if above, err = refs.IssueAncestors(ctx, q, key); err != nil {
				return nil, err
			}
		}
		if reopen, err = s.Deps.ParentStatusRule.DecidePatchReopen(ctx, q, call, before, above, fields); err != nil {
			return nil, err
		}
		if reopen == core.ReopenUndoKept {
			return nil, nil
		}
	}
	if closing && read.OrdinaryClose() {
		if checks, err := s.CloseChecksAtCall(ctx, q, key, closeEdit); err != nil || checks != nil {
			return checks, err
		}
	}
	plan := issuekit.IssueWritePlanOfPatch(call, read, before)
	rule := s.Deps.ParentStatusRule
	if afterSteps && rule.On() {
		if closes, moves := plan.Steps[0].Reaches(rule.Holds); closes || moves {
			return laterStepConflictAtCall(), nil
		}
	}
	needsChange, err := issuekit.BlockerChangeOf(ctx, q, callerProject, before, read)
	if err != nil {
		return nil, err
	}
	labels, labelsAfter, mergeRefusal, err := issuekit.PatchLabelsOf(call, read, before)
	if err != nil {
		return nil, err
	}
	provenSessions, err := core.ReadProvenSessions(ctx, q, before.Project)
	if err != nil {
		return nil, err
	}
	authority, labelController, err := issuekit.Of(s.Server).PatchStatusRights(ctx, q, call, before, plan, provenSessions, labels, labelsAfter, reopen, read)
	if err != nil {
		return nil, err
	}
	if rule.On() {
		conflict, err := issuekit.ParentStatusConflictOf(ctx, q, plan, rule.Holds, callerProject)
		if err != nil {
			return nil, err
		}
		if conflict != nil {
			return nil, conflict
		}
	}
	if input.RefuseOpenForeignChildren {
		if err := issuekit.RefuseOpenForeignChildren(ctx, q, key, before.Project, callerProject, read.Status); err != nil {
			return nil, err
		}
	}
	var heldAdvances []string
	if input.Advances != nil {
		heldAdvances = issuekit.OwnAdvances(before.Advances)
		if err := issuekit.RefuseAdvancesRevision(heldAdvances, before.AdvancesRevision, input.AdvancesRevision, read.Advances); err != nil {
			return nil, err
		}
	}
	if mergeRefusal != nil {
		return nil, mergeRefusal
	}
	var documents *core.RuleAtCall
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
	atCall := func(found *core.RuleAtCall) *core.RuleAtCall {
		if documents != nil {
			return documents
		}
		return found
	}
	if input.ExternalLinks != nil {
		if err := issuekit.RefuseTakenExternalLinks(ctx, q, key, before.ExternalLinks, *input.ExternalLinks); err != nil {
			return nil, err
		}
	}
	if _, err := issuekit.RecheckPatchP0(ctx, q, readProjectP0ControllerMatch, decision, before.Project, key, call.Writer.Actor.ID, read.P0(), move); err != nil {
		return nil, err
	}
	if _, err := issuekit.RecheckStatusController(ctx, q, core.ProjectStatusControllerMatches, call.Writer, before, reopen, authority, labelController); err != nil {
		return nil, err
	}
	if read.ComponentsProvided {
		if err := issuekit.ComponentsInputRefusal(ctx, q, before.Project, *read.Components); err != nil {
			return nil, err
		}
	}
	var blockers []string
	switch {
	case read.Waits.Provided:
		if err := issuekit.RefuseBlockedByTargets(ctx, q, key, before.Project, callerProject, read.Waits); err != nil {
			return nil, err
		}
		blockers = read.Waits.Targets
	case read.ChangesBlockers:
		if err := issuekit.RefuseBlockedByTargets(ctx, q, key, before.Project, callerProject, issuekit.NeedsAddWaits(read.BlockerAdds)); err != nil {
			return nil, err
		}
		blockers = needsChange.Added
	}
	if len(blockers) > 0 {
		if read.ParentNamed {
			return atCall(parentWaitPathAtCall()), nil
		}
		if err := issuekit.AssertBlockersLeaveNoWaitPath(ctx, q, nil, key, blockers); err != nil {
			return nil, err
		}
	}
	if authority.ManagingResume {
		if err := issuekit.RequireRunnableChild(ctx, q, key); err != nil {
			return nil, err
		}
	}
	if input.Advances != nil {
		if err := issuekit.RequireIssueForAdvances(ctx, q, key); err != nil {
			return nil, err
		}
		for _, id := range read.Advances {
			if !slices.Contains(heldAdvances, id) {
				if err := issuekit.RequireLivePriority(ctx, q, id); err != nil {
					return nil, err
				}
			}
		}
	}
	if read.ParentProvided && read.Parent != nil {
		return atCall(parentWaitPathAtCall()), nil
	}
	return documents, nil
}

func parentWaitPathAtCall() *core.RuleAtCall {
	return core.RuleAtCallOf(apicode.DependencyCycle,
		"the write checks the wait path of the parent link it writes, which only the write itself reads")
}

func laterStepConflictAtCall() *core.RuleAtCall {
	return core.RuleAtCallOf(apicode.ParentStatusConflict,
		"each step of a status change checks the parent-status rule on what the steps before it wrote, which only the call itself writes")
}

func closeMoveAtCall(call core.IssueWriteCall) *core.RuleAtCall {
	if call.Fields.Rank == nil {
		return nil
	}
	return core.RuleAtCallOf(apicode.RankInput, "a close plans its move on the board only after statements the check cannot read, "+
		"so only the call decides whether the plan refuses the move")
}

func (s *Server) closeSettlesAtCall(ctx context.Context, q core.Queryer, key string, edit *core.CloseBasisEdit) (*core.RuleAtCall, error) {
	read, err := issuekit.Of(s.Server).StartCloseCheckRead(ctx, q, key, edit)
	if err != nil || read == nil || read.Refusal != nil {
		return nil, err
	}
	return core.RuleAtCallOf(apicode.IssueChanged, "the close saves the issue's pending document edits before it checks expected_sequence, and a saved edit "+
		"moves the sequence; failing close checks stop that save, and the call then answers ISSUE_CHECKS_NOT_PASSING"), nil
}

func (s *Server) CloseChecksAtCall(ctx context.Context, q core.Queryer, key string, edit *core.CloseBasisEdit) (*core.RuleAtCall, error) {
	read, err := issuekit.Of(s.Server).StartCloseCheckRead(ctx, q, key, edit)
	if err != nil || read == nil {
		return nil, err
	}
	if read.Refusal != nil {
		return nil, read.Refusal
	}
	if read.Inputs.Artifact == "" {
		return nil, nil
	}
	const outside = "the close's check results read GitHub-derived state (deploys, default branches, " +
		"commit attribution and CI discovery) on the call's own pool, which only the call reads"
	if version := read.Inputs.ApprovedVersion; version != 0 {
		checks, err := checkkit.ApprovedCheckBlocks(ctx, q, read.Inputs.Artifact, version, "", nil)
		if err != nil {
			return nil, err
		}
		if _, err := checkkit.LoadCheckResults(ctx, q, read.Inputs.Artifact); err != nil {
			return nil, err
		}
		if len(checks) == 0 {
			return nil, nil
		}
		return core.RuleAtCallOf(apicode.IssueChecksNotPassing, outside), nil
	}
	return core.RuleAtCallOf(apicode.IssueChecksNotPassing,
		"the close reads its live Verification document through the documents service before stored results; "+outside), nil
}

func issueAskStatesAtCall(ctx context.Context, q core.Queryer, key string, closing bool) (*core.RuleAtCall, error) {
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
	return core.RuleAtCallOf(apicode.DocumentUnloadable, "a close or a reopen writes the state of the issue's asks, among them any that a close's pending "+
		"document edits open, into its documents, which only the write loads"), nil
}

func reopenReadsNewerContentAtCall(ctx context.Context, q core.Queryer, key string) (*core.RuleAtCall, error) {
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
	return core.RuleAtCallOf(apicode.DocNewerContent, "a reopen reads each document of the issue that an approval of an earlier version or a restored request concerns, "+
		"and one holds what a newer build of Dispatch wrote"), nil
}

func reopenAboveAskStatesAtCall(ctx context.Context, q core.Queryer, rule core.ParentStatusRule, above []string) (*core.RuleAtCall, error) {
	if len(above) == 0 {
		return nil, nil
	}
	rows, err := issuekit.ReadIssueWriteRows(ctx, q, above)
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

func (s *Server) judgeIssueCreate(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
	input := step.Decoded.Body.(issuekit.CreateIssueInput)
	writer, err := issuekit.IssueWriterOf(ctx, q, caller, input.Actor)
	if err != nil {
		return nil, err
	}
	input.Project = strings.TrimSpace(input.Project)
	if err := core.RefuseIssueCreateWithoutScope(s.Deps.IssueCreateScope, writer, input.Project, true, false, false); err != nil {
		return nil, err
	}
	project, err := apiaccess.ReadBodyProject(ctx, q, caller, step)
	if err != nil {
		return nil, err
	}
	if project != apiaccess.TargetsRead {
		return nil, core.ErrStepTargetUnreadable
	}
	create, err := issuekit.Of(s.Server).ReadIssueCreate(ctx, q, writer, input, false, nil)
	if err != nil {
		return nil, err
	}
	if create.Existing != "" {
		return nil, issuekit.ExternalProjectRefusal(ctx, q, input.External, create.Existing, input.Project)
	}
	if input.External == "" && !input.Force {
		return core.RuleAtCallOf(apicode.PossibleDuplicate,
			"the near-copy gate searches the project in a read of its own, which the call alone makes"), nil
	}
	return s.judgeIssueCreateWrite(ctx, q, writer, input, create)
}

func (s *Server) judgeIssueCreateWrite(ctx context.Context, q core.Queryer, writer core.IssueWriter, input issuekit.CreateIssueInput, create issuekit.IssueCreate) (*core.RuleAtCall, error) {
	parentKey, waits, callerProject := create.ParentKey, create.Waits, writer.CallerProject
	if len(waits.Targets) > 0 || parentKey != "" {
		if err := issuekit.RefuseUnseenDependencies(ctx, q, callerProject, waits, parentKey); err != nil {
			return nil, err
		}
	}
	if parentKey != "" {
		if _, _, err := issuekit.ReadCreateParent(ctx, q, callerProject, parentKey); err != nil {
			return nil, err
		}
		if err := issuekit.CreateParentStatusConflict(ctx, q, s.Deps.ParentStatusRule, parentKey); err != nil {
			return nil, err
		}
	}
	var number int
	if err := q.QueryRow(ctx, `select next_number from projects where key = $1`, input.Project).Scan(&number); err != nil {
		return nil, err
	}
	if _, err := issuekit.RefuseP0WithoutScope(ctx, q, writer, input.Project, create.Priority, nil); err != nil {
		return nil, err
	}
	if parentKey != "" {
		if create.Priority == nil {
			if _, err := issuekit.RefuseNewChildP0WithoutScope(ctx, q, writer, input.Project, parentKey); err != nil {
				return nil, err
			}
		}
		if err := issuekit.RefuseParentTooDeep(ctx, q, "", parentKey); err != nil {
			return nil, err
		}
	}
	if input.SeededSpec() != "" {
		return core.RuleAtCallOf(apicode.InvalidMarkdown,
			"the spec is seeded into the issue's document by the document service, which only the call itself writes"), nil
	}
	key := fmt.Sprintf("%s-%d", input.Project, number)
	if err := issuekit.RefuseBlockedByTargets(ctx, q, key, input.Project, callerProject, waits); err != nil {
		return nil, err
	}
	if len(waits.Targets) > 0 {
		if parentKey != "" {
			return core.RuleAtCallOf(apicode.DependencyCycle,
				"the write checks the wait path of its blockers through the parent link it writes, which only the write itself reads"), nil
		}
		if err := issuekit.AssertBlockersLeaveNoWaitPath(ctx, q, nil, key, waits.Targets); err != nil {
			return nil, err
		}
	}
	for _, id := range create.Advances {
		if err := issuekit.RequireLivePriority(ctx, q, id); err != nil {
			return nil, err
		}
	}
	if create.ComponentsProvided {
		if err := issuekit.ComponentsInputRefusal(ctx, q, input.Project, *create.Components); err != nil {
			return nil, err
		}
	}
	return nil, nil
}

var (
	_ = core.DeclareCapabilityJudge("PATCH /api/v2/issues/{key}", func(apiMoveServer *core.Server, arg0 apiMoveContext.Context, arg1 core.Queryer, arg2 core.RuleCaller, arg3 core.RuleStep) (*core.RuleAtCall, error) {
		return (&Server{Server: apiMoveServer}).judgeIssuePatch(arg0, arg1, arg2, arg3)
	})

	_ = core.DeclareCapabilityJudge("PUT /api/v2/issues/{key}/claim", func(apiMoveServer *core.Server, arg0 apiMoveContext.Context, arg1 core.Queryer, arg2 core.RuleCaller, arg3 core.RuleStep) (*core.RuleAtCall, error) {
		return (&Server{Server: apiMoveServer}).judgeIssueClaim(arg0, arg1, arg2, arg3)
	})
	_ = core.DeclareCapabilityJudge("DELETE /api/v2/issues/{key}/claim", func(apiMoveServer *core.Server, arg0 apiMoveContext.Context, arg1 core.Queryer, arg2 core.RuleCaller, arg3 core.RuleStep) (*core.RuleAtCall, error) {
		return (&Server{Server: apiMoveServer}).judgeIssueRelease(arg0, arg1, arg2, arg3)
	})
)

func (s *Server) judgeIssuePatch(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
	body := step.Decoded.Body.(PatchIssueV2Input)
	key := step.Path.PathValue("key")
	if body.ExternalLinks != nil && len(*body.ExternalLinks) > 0 {
		if tooLarge, err := requestkit.Of(s.Server).LinksPastTheBound(ctx, q, key, step); err != nil || tooLarge != nil {
			return tooLarge, err
		}
	}
	if body.IsStatusChange() {
		input, err := body.StatusChangeInput()
		if err != nil {
			return nil, err
		}
		return s.judgeIssueStatusChange(ctx, q, caller, key, input)
	}
	gates, err := body.CheckedDesignGates(nil)
	if err != nil {
		return nil, err
	}
	open, err := body.CheckedGatesOpen()
	if err != nil {
		return nil, err
	}
	writer, err := issuekit.IssueWriterOf(ctx, q, caller, body.Actor)
	if err != nil {
		return nil, err
	}
	return Of(s.Server).JudgeIssueWrite(ctx, q, caller, core.IssueWriteCall{Writer: writer, Key: key, Fields: body.UpdateIssueInput, Gates: gates, GatesOpen: open}, false)
}

func (s *Server) judgeIssueStatusChange(ctx context.Context, q core.Queryer, caller core.RuleCaller, key string, input issuekit.StatusChangeInput) (*core.RuleAtCall, error) {
	writer, err := issuekit.IssueWriterOf(ctx, q, caller, input.Actor)
	if err != nil {
		return nil, err
	}
	change, err := issuekit.ParseStatusChange(input)
	if err != nil {
		return nil, err
	}
	read, err := issuekit.ReadStatusChange(ctx, q, key, change)
	if err != nil {
		return nil, err
	}
	plan, _, err := (&Server{Server: s.Server}).PlanStatusChangeOn(ctx, q, key, change, writer, IssueWriteLocks(read.Steps(change)), nil, &caller.Viewer)
	if err != nil {
		return nil, err
	}
	for closing, edit := range change.ClosingSteps(key, plan.Steps) {
		if checks, err := Of(s.Server).CloseChecksAtCall(ctx, q, closing, edit); err != nil || checks != nil {
			return checks, err
		}
	}
	if plan.Conflict != nil {
		return nil, plan.Conflict
	}
	if change.DryRun {
		return nil, nil
	}
	if change.Status == "done" && change.ExpectedSeq != nil {
		return requestkit.StatusChangeSettlesAtCall(), nil
	}
	run := &StatusChangeRun{Server: s.Server, Key: key, Change: change, Writer: writer, CallerName: StatusChangeCallerName(writer.Actor)}
	var fence *core.IssueWriteFence
	if change.ExpectedSeq != nil {
		fence = run.Resumed.Fence(*change.ExpectedSeq)
	}
	for index, step := range plan.Steps {
		if found, err := Of(s.Server).JudgeIssueWrite(ctx, q, caller, run.Call(step, fence, nil), index > 0); err != nil || found != nil {
			return found, err
		}
	}
	return nil, nil
}

func (s *Server) judgeIssueClaim(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
	input := step.Decoded.Body.(ClaimIssueInput)
	writer, err := issuekit.IssueWriterOf(ctx, q, caller, input.Actor)
	if err != nil {
		return nil, err
	}
	if input.Force {
		if err := FieldScopeRefusal(caller.Credential, model.ScopePerson); err != nil {
			return nil, err
		}
	}
	before, err := issuekit.Of(s.Server).LoadIssue(ctx, q, step.Path.PathValue("key"))
	if err != nil {
		return nil, err
	}
	return claimAtCall(ClaimTakeRefusal(before, writer.Actor, TakeRule(input.Force), issuekit.Judgement{Holder: before.Claim}, time.Now()))
}

func (s *Server) judgeIssueRelease(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
	writer, err := issuekit.IssueWriterOf(ctx, q, caller, step.Decoded.Body.(core.ActorInput).Actor)
	if err != nil {
		return nil, err
	}
	before, err := issuekit.Of(s.Server).LoadIssue(ctx, q, step.Path.PathValue("key"))
	if err != nil || before.Claim == nil {
		return nil, err
	}
	rule := ReleaseRule(caller.Credential.Holds(model.ScopePerson))
	return claimAtCall(issuekit.ClaimBlockedBy(before.Claim, writer.Actor, rule, issuekit.Judgement{Holder: before.Claim}, time.Now()))
}

func claimAtCall(err error) (*core.RuleAtCall, error) {
	if errors.Is(err, issuekit.ErrHolderUnjudged) {
		return core.RuleAtCallOf(apicode.IssueClaimed,
			"a session holds the claim, and only its liveness, which the Envoy listener answers, decides whether it keeps it"), nil
	}
	return nil, err
}
