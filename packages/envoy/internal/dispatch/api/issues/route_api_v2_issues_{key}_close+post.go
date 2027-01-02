package issues

import (
	"errors"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const closeVerificationDescription = "Dispatch uses the live Verification checks for an issue with no parent in its project when the project gates no step. " +
	"Other issues use the standing approved Verification version, including after a newer draft. If approval is required and no version is approved, no checks count. "

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/issues/{key}/close", Caller: routing.Caller{Kind: routing.CallerIssueCloser}, Versions: routing.OnlyV2,
		Sight: routing.SightPath, Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathIssue,
		OwnerRules: []ownerrule.Rule{store.OwnerFindsMovedRankOrders, store.OwnerJudgesChecks},
		Description: "Close the issue with {request_id, expected_revision, reason?, comment?}. The request_id is a UUID and expected_revision " +
			"is the issue's last_seq. A close without a reason asks for a verified close. It takes a person, the issue's proven project daemon, or " +
			"the current proven architect session of the issue or of an issue above it in its Legion tree. " +
			"A verified close may carry a comment: Dispatch posts it as the closer's comment in the transaction that closes the issue. " +
			"A refused close, an already closed issue and a repeat post nothing. " +
			"A reason asks to cancel unfinished work. It takes a person, or the proven architect session of the current managing parent or, when the issue " +
			"has no other proven architect, of the nearest issue above it in its Legion tree that has one. The tree of the issue, and of each ancestor, " +
			"is the one the Legion daemon reports for it or, where it reports none, for its nearest ancestor that reports one. The walk stops at the " +
			"Legion-labelled root, at an issue that reports itself as its tree's root, at an ancestor whose key is the issue's tree, and before an " +
			"ancestor whose tree differs from the issue's. " +
			"An ancestor whose key is the issue's tree counts as reporting that tree. While the issue's tree is known, an ancestor whose tree is " +
			"unknown, as neither it nor any issue above it reports one, counts as another tree: it stops the walk, and as the parent it bars the " +
			"parent's architect. While the issue's own tree is unknown, no tree stops the walk. " +
			"The parent's architect may not cancel an issue that reports itself as a tree root, an issue whose key is its own tree, or one whose " +
			"tree differs from the parent's. " +
			"An unauthorized caller gets 403 CLOSE_CALLER_FORBIDDEN. An invalid UUID, a missing or negative revision, a reason or comment " +
			"with no visible character (a letter, digit, punctuation mark or symbol), or a comment beside a reason gives 400 CLOSE_INPUT. " +
			"A comment longer than an event body gives 400 CAP_EXCEEDED, and one that holds an ask block gives 400 DECISION_BLOCK_IN_BODY. " +
			"Dispatch stores request IDs in lowercase. A repeat returns the first close record, and its reason names only what its caller sees. " +
			"Dispatch rechecks a CLOSE_DELIVERY_MISSING, CLOSE_CHECK_FAILED or CLOSE_CHECK_PENDING refusal when the issue is still open at the expected revision. " +
			"When every blocker clears, the close record replaces the refusal. When a blocker remains or Dispatch cannot judge the repeat again, " +
			"it returns the stored record. When other writes end each of its three attempts, it answers 503 WRITE_CONFLICT and keeps the stored record. " +
			"Changing the actor, revision, or reason of an existing request gives 409 CLOSE_REQUEST_REUSED. Dispatch does not compare the comment of a repeat. " +
			closeVerificationDescription +
			"Dispatch computes the standing check verdicts before taking the issue's lock and compares their inputs under the lock, and again under the project's lock before it writes. Repeated changes give 503 ISSUE_CHECKS_CHANGED. " +
			"Under the lock, Dispatch answers already_closed for a done issue, then checks the rules in order. " +
			"A changed revision gives CLOSE_REVISION_STALE. An open child gives CLOSE_CHILD_OPEN. An open attributed pull request " +
			"gives CLOSE_PULL_REQUEST_OPEN. A non-cancelled task that merges separately gives CLOSE_DELIVERY_MISSING until it " +
			"delivers, and the refusal names the undelivered task IDs. A task merges separately when merges is true. If merges " +
			"is omitted, a task that produces work merges separately when no other task that produces work lists it in needs. " +
			"A task with merges set to false does not merge separately. Delivery requires a merge commit into the repository's " +
			"recorded default branch. A merge that the close needs and that came more than an hour after Dispatch's last read of that branch " +
			"waits for a read, where Dispatch's refresh of default branches reads that repository. The close needs, each in its own repository, " +
			"the merge of each task that merges separately, the merge that delivers each task of a positional plan, and the merge of each task " +
			"that fixes a defect, whether that task merges separately or not. A needed merge does not wait where a delivered merge of the same " +
			"commit into the same repository does not wait, and where the close needs none, one delivered merge that does not wait is enough. " +
			"Where no rule but the wait refuses a close without a reason before it reads its checks, the close reads the branch from GitHub itself first, " +
			"no sooner than an hour after the repository's last read and an hour after the retry time of its last failed read, so it judges them once. " +
			"Where a merge comes to wait after that read and nothing else refuses the close, it reads the branch in the same way and judges again. Where GitHub refused the repository's last read (404 or 403), or no read succeeded within 2 hours of the merge, " +
			"Dispatch counts the merge on its stored record of the branch, and the closed record's reason says that it could not confirm the branch. " +
			"Otherwise the close gives 503 CLOSE_DEFAULT_BRANCH_UNREAD, which names the failed or pending read and when to ask again, and Dispatch " +
			"stores no answer to the request_id. A repeat that Dispatch rechecks reads the branch in the same way, and returns its stored record " +
			"where that read fails or waits. A close with a reason, or one that another rule refuses, counts a merge that still waits as " +
			"undelivered: CLOSE_DELIVERY_MISSING names it. A failed or pending check is named before a merge that only waits. " +
			"Without a qualifying merge, document-only work needs at least one eligible check. " +
			"A check with a standing failure gives CLOSE_CHECK_FAILED. A check with no standing pass gives " +
			"CLOSE_CHECK_PENDING. For verified close of an issue with a task plan, each after_merge or default_branch check needs a pass for each applicable delivered merge. " +
			"The tested build must contain that merge in the same repository. " +
			"A defect gives CLOSE_DEFECT_OPEN until at least one task names it and every such task is delivered " +
			"or cancelled with a recorded reason. An ask that is still open gives CLOSE_ASK_OPEN. " +
			"A permitted reason cancels the close when verification finds unfinished work and no direct child is open. " +
			"Dispatch records the reason on the close request and appends issue.closed with close {disposition: cancelled, request_id, actor, reason}, " +
			"and keeps the issue's check results. A cancelled close never records a pass. " +
			"A verified close instead records disposition verified. The event and record commit in one transaction. " +
			"The close record gives 200 for closed or already_closed, and 409 with error for a close refusal. " +
			"The refusal names only what the caller may read, and says without a number that something of another project is open. A refusal from the shared PATCH status " +
			"write is returned without a close record.",
		Handler: (&Server{Server: s}).closeIssue, Resource: "close", Kind: routing.KindSingleton, Key: "{key}",
		Body: routing.RequestBody{Kind: routing.BodyJSON, Type: core.IssueCloseInput{}},
		Shape: core.RouteShape{
			Status: http.StatusOK, Response: core.IssueCloseRecord{},
			Refusals: []routing.StatusBody{
				{Status: http.StatusConflict, Body: issueCloseRefusalBody{}},
				{Status: http.StatusConflict, Body: core.ParentStatusConflictBody{}},
			},
		},
		NoRequestKey: true,
		Refusals: core.DocumentRefusals(core.SelectedPlanRefusals(
			core.UndeclaredKeyRefusal, core.OwnerBusyRefusal, core.ActingSessionMismatchRefusal, documentkit.IssueMissingRefusal, closeInputRefusal, closeCallerRefusal, closeRequestRefusal,
			core.ValuePastBoundRefusal, conversationkit.BodyDecisionBlockRefusal,
			closeRevisionRefusal, closeChildRefusal, closePullRequestRefusal, closeDeliveryRefusal, closeCheckFailedRefusal,
			closeCheckPendingRefusal, closeDefectRefusal, closeAskRefusal, closeBranchRefusal, ParentStatusConflictRefusal, GraphMovedRefusal,
			apicode.Refusal{Condition: apicode.StatusWriterNotPermitted, Code: apicode.StatusWriteNotPermitted},
			apicode.Refusal{Condition: apicode.ParentLockContended, Code: apicode.ParentContended},
			apicode.Refusal{Condition: apicode.IssueCloseChecksChanged, Code: apicode.IssueChecksChanged})...),
	}
})

func (s *Server) closeIssue(w http.ResponseWriter, r *http.Request) {
	admission := r.Context().Value(core.AdmittedIssueCloseKey{}).(core.AdmittedIssueClose)
	ctx, key := r.Context(), r.PathValue("key")
	request := &admission.Request
	if !admission.Prepared {
		request = s.PrepareIssueClose(w, r, key, core.V2Body[core.IssueCloseInput](r), admission.Writer)
		if request == nil {
			return
		}
	}
	if request.Record != nil {
		s.writeCloseRecord(w, r, *request.Record)
		return
	}
	failed := func(err error) {
		if core.AnswersConflict(r, err) {
			s.WriteHandlerError(w, r, err)
			return
		}
		if pool, poolErr := s.ReadyPool(); poolErr == nil {
			if stored, found := request.StoredAnswer(ctx, pool, key); found {
				s.writeCloseRecord(w, r, stored)
				return
			}
		}
		s.WriteHandlerError(w, r, err)
	}
	inclusions, err := s.readCloseMergeInclusions(ctx, key, request.Expected)
	if err != nil {
		failed(err)
		return
	}
	request.Inclusions = inclusions
	done := "done"
	call := core.IssueWriteCall{
		Writer: admission.Writer, Key: key, Fields: core.UpdateIssueInput{Status: &done},
		Outliving: core.OutlivingTheClient(r), AdviceRoute: core.RouteName(ctx), Close: request,
	}
	if request.Comment != "" {
		call.Comment = &core.IssueComment{Author: admission.Writer.Actor, Words: func(model.Issue) string { return request.Comment }}
	}
	if _, err := issuekit.Of(s.Server).WriteIssue(ctx, call); err != nil {
		failed(err)
		return
	}
	if request.Record == nil {
		s.WriteHandlerError(w, r, errors.New("the close wrote no record of its request"))
		return
	}
	s.writeCloseRecord(w, r, *request.Record)
}
