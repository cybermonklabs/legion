// Package issues declares the operations of Dispatch's issues.
package issues

import (
	"fmt"
	"net/http"
	"slices"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Operations is the module's set.
var Operations = routing.NewSet("issues", routing.Policy{})

// Change is the one write of an issue: its fields, its status, its state, its close, its check-in and its
// milestones.
var Change = routing.Declare(Operations, routing.Operation[ChangeInput, ChangeAnswer]{
	Huma: huma.Operation{
		Method: http.MethodPatch,
		Path:   "/issues/{key}",
		Description: fmt.Sprintf("Change an issue, a bearer naming its session in actor: title (over %d "+
			"characters is 400 CAP_EXCEEDED), status, priority, labels (or labels_add, which adds to the labels the "+
			"issue holds when the write commits rather than replacing them; not with labels), route, parent, "+
			"needs, blocked_by, advances (with advances_revision, the revision the read gave, for a whole-set write), rank, "+
			"assignee (the email of a person who has signed in, or null), external_links, repo, "+
			"due_date (YYYY-MM-DD, 0001-01-01 to 9999-12-31, or null to clear; a day in the past is taken; any other "+
			"value is 400 DUE_DATE_INPUT; refused 409 ISSUE_CLOSED on a closed issue and 400 STATUS_CHANGE_INPUT beside "+
			"status-change options) or "+
			"components; design_gates, the whole set of documents its "+
			"design-gate steps record, step one of decisions, criteria and spec, "+
			"artifact_id the document that step's gate recorded and holds whether the deployment's gate holds the "+
			"issue's tree on that step (left out or null, stored as null, which the superseded_approval advice answers "+
			"by the project's gated_steps), or [] for none; a design_gates write of any set appends no event and "+
			"notifies nobody, except one workflow.task.changed event of the issue for each task slot whose readiness "+
			"it moved, which the answer's last_seq then names: a change of the documents the issue's task approval "+
			"rests on moves the readiness of each task that produces work and of the generated merger and retro "+
			"checks of those that merge separately, and the daemon reads an issue again only on an event "+
			"of it; design_gates_open, beside design_gates alone, whether the gate those documents hold is "+
			"open, or null where the daemon does not know, which Dispatch's merge bot reads, and which keeps its "+
			"stored value where it is left out. Both are taken from the Legion daemon of the issue's own project "+
			"alone, on its own broker token that names the project and holds legion-status: a patch of any other "+
			"caller that names design_gates is refused with 403, STEP_WRITER where no other rule refuses it first, and "+
			"writes none of its fields; and "+
			"refuse_open_foreign_children, true beside a status of "+
			"retro or done, which the Legion daemon's acceptance writes send: while a child of another project is open "+
			"(any status but done, or, for retro, any status but done and icebox), the write changes nothing and is 409 FOREIGN_CHILD_OPEN, naming in "+
			"issues, in key order, each such child but one of a private project that the "+
			"request's credential, naming one project, does not name, so issues can be empty. A design_gates step "+
			"named twice, "+
			"or an empty artifact_id, design_gates_open without design_gates or of another type, and "+
			"refuse_open_foreign_children beside any other status, are "+
			"400 INVALID_ISSUE. "+
			LimitedAssigneeDescription+
			LimitedPrioritiesDescription+
			LimitedRouteDescription+
			IssueFoldText+
			"needs_add and needs_remove are each a list of issue keys (at most %d) whose blocked-by links "+
			"the write adds or removes when it commits, keeping every other link the issue holds. Neither goes with a "+
			"non-null needs or blocked_by, and a key in both, or an added key that would leave the issue more than %d links "+
			"that its writer may see, is 400 BLOCKED_BY_INPUT. Only an added key is checked: a key no issue holds or that the request's credential "+
			"does not see, and the issue itself, are 400 BLOCKED_BY_INPUT, and a key that would make the issue wait "+
			"on itself is 409 ISSUE_CYCLE; a removed key is not checked. A closed issue refuses both (409 "+
			"ISSUE_CLOSED), and so do status-change options (400 STATUS_CHANGE_INPUT). A write of either alone that "+
			"changes no link appends no event. The answer to a write that carries either holds needs_change "+
			"{added, removed}: the keys the write added and the keys it removed, each sorted, [] when none, also when "+
			"the write changed nothing. The answer to any other write has no needs_change. "+
			"Closing the issue (status done) withdraws the open asks it holds, each recorded resolved with resolution "+
			"kind withdrawn naming the closer, and releases its claim; reopening it opens those asks again. "+
			"expected_sequence makes the write conditional: 409 ISSUE_CHANGED when the issue's last event is no longer "+
			"that sequence. parent null keeps a parent that the caller does not see and is answered as for an issue with no parent; the other fields are judged with the parent that stays. A parent that would make the issue its own ancestor, and a parent or dependency in needs or blocked_by that would "+
			"make it wait on itself, or whose check would read the issues under more than 1,024 top issues, are 409 ISSUE_CYCLE. In a project that DISPATCH_PARENT_STATUS_RULE_PROJECTS lists, "+
			"a close while an issue below is open, and a move of an open issue under a closed issue "+
			"that is, or has above it, a closed issue of such a project, are 409 PARENT_STATUS_CONFLICT; a reopen "+
			"moves each closed issue above it of such a project to in_progress in the same write. "+
			DependencyConflictText+
			ChildReopenRuleText+
			AcceptanceUndoRuleText+ChildStatusRightsText+LegionLabelRightsText+
			"Without status-change options, answers the issue with advice; a patch that "+
			"changes nothing appends no event. needs or blocked_by replaces the dependencies that its writer may see, and [] "+
			"clears them; a dependency on an issue that its writer may not see stays. "+
			"A non-null needs takes precedence unless both names carry identical JSON bytes, which are read "+
			"and refused as blocked_by. Equal decoded lists with different whitespace or escape bytes select "+
			"needs. Invalid selected needs is 400 NEEDS_INPUT. A null under either name is taken as absent: "+
			"a null needs leaves blocked_by to decide, and with both null or absent the list stays as it is. "+
			"With include_children, unlink_children, include_parent or dry_run true, "+
			"send status and optionally expected_sequence and actor; an option sent as "+
			"false asks for nothing and is taken as absent. Legacy include_parent true keeps the "+
			"resuming status-change form across server builds but does not add an ancestor move. The server checks "+
			"the plan, then changes each affected issue in a separate transaction, keeping the sequence fence and "+
			"the progress of a keyed attempt. A dry run returns the plan without writing."+CloseBasisPreviewText+" "+
			"A refusal of the status change carries the changes that committed before it, but one "+
			"answered before the options are read carries no changed. Dispatch checks permission for each "+
			"planned status change before writing anything and checks again under each step's locks. "+
			"When the request's credential names one project, "+
			"the status-change form leaves out each issue of a private project that the credential does not name, "+
			"and each issue that it reaches only through such an issue (a descendant below it): it does not "+
			"move or unlink those issues, and neither its answer nor its dry run names them, and "+
			"the issues of a 409 PARENT_STATUS_CONFLICT leave out such an issue, so they can be empty. A priority of "+
			"0 needs the p0 scope or the project's registered controller on its own broker credential when the write "+
			"makes the issue's own priority 0. Without either, the write is 403 OAUTH_SCOPE_REQUIRED naming p0, under a "+
			"WWW-Authenticate challenge for p0, before the refusals that read the issue (409 ISSUE_CHANGED and 409 "+
			"ISSUE_CLOSED among them), and writes no field of the issue and no event of it. An issue with no "+
			"priority of its own takes the priority of the nearest issue above it that has one (resolved_priority). "+
			"A move under a parent that changes the issue from non-P0 to inherited P0 needs the p0 scope unless "+
			"the written project's registered controller uses its own broker credential. A clear of the issue's "+
			"own priority (priority null) needs the p0 scope when the issue goes from non-P0 to inherited P0, unless "+
			"the written project's registered controller uses its own broker credential. Non-P0 means a resolved "+
			"priority of 1 to 3 or none. Each descendant that takes its priority through the issue also becomes "+
			"P0. The controller's credential must prove the registered session, and Dispatch binds a controller for P0 "+
			"only when its project's daemon, running under dispatch_token_broker with controller_p0 on, publishes it. Without either authority, Dispatch "+
			"refuses such a move or clear at the same step as setting priority 0. It returns 403 OAUTH_SCOPE_REQUIRED "+
			"with a WWW-Authenticate challenge for p0 and writes no issue field or event. The check reads the whole "+
			"chain above the issue as the write leaves it, its issues of projects the credential cannot see included. "+
			"A move that leaves each resolved priority as it was needs no scope, as "+
			"a move of an issue that keeps a priority of its own does, and a move that sets no parent (parent null) "+
			"needs no p0 either, since a detach only turns a priority that the issue took from above into none; nor "+
			"does unlink_children, since a child it makes a root keeps its own priority and a child with none then "+
			"takes none. For a close that names priority 0, clears the issue's own priority or names a parent, from "+
			"a credential without p0, the write checks the issue's priorities and controller authority before it "+
			"settles the issue's documents. If the priority or controller changes after that read, a close can settle "+
			"the documents and then be refused. A write that keeps "+
			"priority 0 on an issue that holds it, lowers it or sets 1 to 3 needs no scope; a priority that an issue "+
			"above the issue has is none of its own. "+IssueRankText+" "+
			"404 ISSUE_NOT_FOUND."+IssueCloseChecksText+checkInPatchText+milestonePatchText+stateText+rightsText, contracts.IssueTitleMax, contracts.MaxIssueBlockers, contracts.MaxIssueBlockers),
	},
	Policy: routing.Policy{
		Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2, Sight: routing.SightPath,
		OwnerRules: []ownerrule.Rule{
			ownerrule.AttributesPullRequests, ownerrule.DerivesIssueEvents, ownerrule.FiltersIssueKeys,
			ownerrule.FindsMovedRankOrders, ownerrule.JudgesChecks, ownerrule.JudgesSpecForm,
			ownerrule.PlacesIssueRanks, ownerrule.RecordsIssueWrites, ownerrule.RefreshesLinkedPullRequests,
			ownerrule.RepairsIssueTree, ownerrule.StatesDerivedGraph, ownerrule.StoresPullRequestHeads,
			ownerrule.WalksIssueTree, ownerrule.WritesTextReferences,
		},
		Resource: "issues", Kind: routing.KindItem, Key: "{key}",
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathIssue,
		Refusals: apicode.FinalDocumentRefusals(append(FieldRefusals(
			apicode.IssueMissingRefusal,
			apicode.Refusal{Condition: apicode.ParentLoop, Code: apicode.ParentCycle},
			apicode.Refusal{Condition: apicode.DependencyLoop, Code: apicode.DependencyCycle},
			apicode.Refusal{Condition: apicode.DependencyTreesPastBound, Code: apicode.DependencyCycle},
			apicode.Refusal{Condition: apicode.DependencyGraphMoved, Code: apicode.WriteConflict},
			apicode.IssueClosedRefusal,
			apicode.Refusal{Condition: apicode.TransactionPastBound, Code: apicode.TransactionTimeout},
			apicode.Refusal{Condition: apicode.IssueChecksUnpassed, Code: apicode.IssueChecksNotPassing},
			apicode.Refusal{Condition: apicode.IssueChecksUnread, Code: apicode.IssueChecksUnreadable},
			apicode.Refusal{Condition: apicode.VersionMissing, Code: apicode.VersionNotFound},
			apicode.Refusal{Condition: apicode.IssueCloseChecksChanged, Code: apicode.IssueChecksChanged},
			apicode.Refusal{Condition: apicode.IssueCloseBasisMoves, Code: apicode.IssueCloseBasisChanged},
			apicode.Refusal{Condition: apicode.OpenForeignChild, Code: apicode.ForeignChildOpen},
			apicode.Refusal{Condition: apicode.AdvancesRevisionMoved, Code: apicode.AdvancesRevision},
			apicode.Refusal{Condition: apicode.ExternalLinkHeld, Code: apicode.ExternalLinkTaken},
			apicode.IssueStatusInvalidRefusal,
			apicode.Refusal{Condition: apicode.ParentStatusRuleBroken, Code: apicode.ParentStatusConflict},
			apicode.Refusal{Condition: apicode.StatusWriterNotPermitted, Code: apicode.StatusWriteNotPermitted},
			apicode.Refusal{Condition: apicode.DesignGateWriterNotTheDaemon, Code: apicode.StepWriter},
			apicode.Refusal{Condition: apicode.LegionLabelRemovalNotPermitted, Code: apicode.LegionLabelNotPermitted},
			apicode.Refusal{Condition: apicode.StatusChangeOptionsInvalid, Code: apicode.StatusChangeInput},
			apicode.Refusal{Condition: apicode.ExternalURLInvalid, Code: apicode.InvalidURL},
			apicode.Refusal{Condition: apicode.IssueSequenceMoved, Code: apicode.IssueChanged},
			apicode.ProjectNotCoveredRefusal,
			apicode.Refusal{Condition: apicode.ParentLockContended, Code: apicode.ParentContended},
			apicode.Refusal{Condition: apicode.RankInvalid, Code: apicode.RankInput},
			apicode.Refusal{Condition: apicode.RankPlacementContended, Code: apicode.RankContended},
			apicode.Refusal{Condition: apicode.IssueRouteInvalid, Code: apicode.RouteInvalid},
			apicode.Refusal{Condition: apicode.AdmissionCheckUnfenced, Code: apicode.StatusWriteInput},
		), slices.Concat(partRefusals(), stateRefusals())...)...),
	},
	Answers: routing.AnswerForm{
		Advice: displaymodel.WriteAdvice{},
		Also: []routing.StatusBody{
			{Status: http.StatusOK, Body: StatusChangeAnswer{}},
			{Status: http.StatusOK, Body: IssueCheckInAnswer{}},
			{Status: http.StatusOK, Body: IssueMilestoneAnswer{}},
		},
		Refusals: []routing.StatusBody{
			{Status: http.StatusConflict, Body: IssueCloseRefusalBody{}},
			{Status: http.StatusConflict, Body: model.ForeignChildOpenError{}},
			{Status: http.StatusConflict, Body: model.ParentStatusConflictBody{}},
			{Status: http.StatusConflict, Body: model.StatusChangeConflict{}},
			{Status: http.StatusConflict, Body: model.StatusChangeRefusal{}},
			{Status: http.StatusOK, Body: model.StatusChangeRefusal{}},
			{Status: http.StatusBadRequest, Body: model.StatusChangeRefusal{}},
			{Status: http.StatusUnauthorized, Body: model.StatusChangeRefusal{}},
			{Status: http.StatusForbidden, Body: model.StatusChangeRefusal{}},
			{Status: http.StatusNotFound, Body: model.StatusChangeRefusal{}},
			{Status: http.StatusUnprocessableEntity, Body: model.StatusChangeRefusal{}},
			{Status: http.StatusTooManyRequests, Body: model.StatusChangeRefusal{}},
			{Status: http.StatusInternalServerError, Body: model.StatusChangeRefusal{}},
			{Status: http.StatusServiceUnavailable, Body: model.StatusChangeRefusal{}},
		},
	},
})

func partRefusals() []apicode.Refusal {
	return []apicode.Refusal{
		{Condition: apicode.IssuePartNotAlone, Code: apicode.InvalidBody},
		apicode.ValueInvalidRefusal, apicode.ValuePastBoundRefusal, apicode.JSONBodyInvalidRefusal,
		{Condition: apicode.CheckInOfAnotherPerson, Code: apicode.CheckInNotOwner},
		{Condition: apicode.MilestoneMissing, Code: apicode.MilestoneNotFound},
		{Condition: apicode.MilestoneInputInvalid, Code: apicode.MilestoneInput},
		{Condition: apicode.MilestoneTaskAlreadyHeld, Code: apicode.MilestoneTaskConflict},
		{Condition: apicode.MilestoneIssueAlreadyHeld, Code: apicode.MilestoneIssueConflict},
		apicode.AskMissingRefusal,
		{Condition: apicode.RunReportCallerWrong, Code: apicode.RunReportForbidden},
		{Condition: apicode.RunReportDoesNotStand, Code: apicode.RunReportConflict},
	}
}

func stateRefusals() []apicode.Refusal {
	return append([]apicode.Refusal{
		{Condition: apicode.IssueStateUnknown, Code: apicode.StateInvalid},
		{Condition: apicode.MessageInvalid, Code: apicode.InvalidMessage},
		{Condition: apicode.MessageInputRefused, Code: apicode.MessageInput},
		{Condition: apicode.BodyHoldsDecisionBlock, Code: apicode.DecisionBlockInBody},
		{Condition: apicode.StatusWriteInputInvalid, Code: apicode.StatusWriteInput},
		{Condition: apicode.WriteIDCarried, Code: apicode.WriteIDTaken},
		{Condition: apicode.WriteIDNotTaken, Code: apicode.RestrictedMember},
		apicode.ActingSessionMismatchRefusal,
	}, CloseRefusals()...)
}

// CloseRefusals are the refusals of a close, at each address that closes an issue.
func CloseRefusals() []apicode.Refusal {
	return []apicode.Refusal{
		{Condition: apicode.CloseInputInvalid, Code: apicode.CloseInput},
		{Condition: apicode.CloseCallerNotPermitted, Code: apicode.CloseCallerForbidden},
		{Condition: apicode.CloseRequestChanged, Code: apicode.CloseRequestReused},
		{Condition: apicode.CloseRevisionMoved, Code: apicode.CloseRevisionStale},
		{Condition: apicode.CloseChildNotDone, Code: apicode.CloseChildOpen},
		{Condition: apicode.ClosePullRequestStillOpen, Code: apicode.ClosePullRequestOpen},
		{Condition: apicode.CloseDeliveryAbsent, Code: apicode.CloseDeliveryMissing},
		{Condition: apicode.CloseCheckStandsFailed, Code: apicode.CloseCheckFailed},
		{Condition: apicode.CloseCheckNotPassed, Code: apicode.CloseCheckPending},
		{Condition: apicode.CloseDefectRecorded, Code: apicode.CloseDefectOpen},
		{Condition: apicode.CloseAskNotSettled, Code: apicode.CloseAskOpen},
	}
}

const stateText = " state sets the state, with reason (stored as a comment of the issue in the same write), " +
	"expected_sequence, actor and include_children, unlink_children, include_parent or dry_run at most. state done with " +
	"request_id (a UUID) and expected_revision (the last_seq that the close was decided at) closes the issue once for " +
	"that request_id: Dispatch verifies the close as POST /api/v2/issues/{key}/close does, or cancels the unfinished " +
	"work where cancel_reason says why. reason beside a verified close is what its closer says of it: Dispatch posts it as the " +
	"closer's comment on the issue in the transaction that closes it, and a refused close, a close of a closed issue and a " +
	"repeat of the request_id post nothing. A reason beside cancel_reason, or with no visible character, is 400 CLOSE_INPUT, " +
	"one longer than an event body is 400 CAP_EXCEEDED, and one that holds an ask block is 400 DECISION_BLOCK_IN_BODY. " +
	"That close takes no other member and no Idempotency-Key, and a refused one is 409 " +
	"with its CLOSE_ code and the record of the request. write_id (a UUID) marks a write of status and expected_sequence: " +
	"the event of the issue's own change carries it, and a second write of it is 409 WRITE_ID_TAKEN. It goes with actor at " +
	"most. A member that does not go with the others is 400 INVALID_INPUT, which names it, and the request writes nothing. " +
	"changed lists the other issues that a change of status or state moved, without one that the caller may not see. " +
	"A change to done whose checks rest on a document that Dispatch cannot read is 409 DOC_SCHEMA, 409 DOC_NEWER_CONTENT or " +
	"404 VERSION_NOT_FOUND. It writes nothing and its Idempotency-Key stays free, but a change of status with include_children, " +
	"unlink_children or include_parent keeps the steps before it, which changed lists, and that refusal under its key. " +
	"close stands in the answer to each body that asks for done: it is what GET /api/v2/issues/{key}/close answers when " +
	"the answer is made, on a repeat under an Idempotency-Key too, and it is left out where that read failed after the write. "

const rightsText = "Some members have a writer of their own. design_gates and design_gates_open take the Legion daemon " +
	"of the issue's project, else 403 STEP_WRITER. A close takes a person, that daemon, or the current proven " +
	"architect of the issue or of an issue above it in its Legion tree, and with cancel_reason a person or the " +
	"proven architect of the issue that manages it, else 403 CLOSE_CALLER_FORBIDDEN. write_id takes no restricted member " +
	"(403 RESTRICTED_MEMBER). priority 0 takes a credential with the p0 scope or the project's controller, and check_in a " +
	"person's. status and state follow the rules for a Legion child's status."

const checkInPatchText = " check_in writes a part of the issue and goes alone in the body, with actor " +
	"at most: any other member beside it is 400 INVALID_BODY, which names that member. It answers 200 " +
	"the issue as this route answers it, without advice, and " + CheckInMemberText + ". A caller who may not read " +
	"the issue is 404 ISSUE_NOT_FOUND whatever the body holds, and a credential bound to other projects 403 PROJECT_SCOPE. " +
	"check_in, with a person's credential (else 403 OAUTH_SCOPE_REQUIRED naming person), turns on, changes, moves, " +
	"pauses or resumes the issue's check-in: the named agent session is due the prompt every interval_hours in one " +
	"comment thread of the issue, and an issue has one check-in that is not removed. thread_id names a comment of " +
	"the issue, and the check-in takes the thread that holds it. With no check-in, check_in names thread_id and " +
	"session_id and the write turns one on: the caller becomes its owner and takes part in the thread, where a post " +
	"that was unread stays unread, and a check-in with no prompt or interval_hours takes the default prompt and comes " +
	"every 2 hours. With a check-in, only its owner writes; anyone else is 403 CHECK_IN_NOT_OWNER, also a person " +
	"whose turn-on another person's turn-on at the same moment beat. Dispatch checks check_in before the owner, so " +
	"a check_in that is 400 INVALID_INPUT or CAP_EXCEEDED for the owner is so for anyone else too, and checks " +
	"thread_id after the owner, so a thread_id that is 400 INVALID_INPUT for the owner is 403 " +
	"CHECK_IN_NOT_OWNER for anyone else. A thread_id of another thread moves the check-in: the check-in of the old " +
	"thread is removed and keeps its reminders there, and a new one, with a new id, starts in the new thread with " +
	"the session, prompt, interval_hours and state that check_in gives, else the old ones, its next due time one " +
	"interval after the move, and no former reminder counted toward its silence. Any other check_in changes " +
	"session_id, prompt, interval_hours or state: a resume starts a new interval from now, and a change of the " +
	"session, prompt or interval keeps the start of the interval, so the next due time moves with the interval. " +
	"session_id names a session Dispatch knows from its roster or history, or one the Envoy listener lists now, else " +
	"400 INVALID_INPUT; a session the caller may not see answers as one nobody knows, and so does one " +
	"that a limited member names and whose logins never named the issue's project. check_in null removes the " +
	"check-in, its owner alone: the check-in keeps its row as removed, so its reminders stay in its thread, and a " +
	"person may turn on a new one; where the issue has none, the write changes nothing and answers check_in null. " +
	"Each change appends one check_in.changed (created, moved, agent, settings, paused, resumed or removed), and a " +
	"check_in that changes nothing writes nothing. 400 INVALID_INPUT where thread_id names no comment of " +
	"the issue, a comment of an ask's thread, of a thread with no first comment, or of a thread whose first comment " +
	"is deleted, where no answer can be posted. A delete of the first comment of the check-in's thread removes the " +
	"check-in. An Idempotency-Key's kept answer is given again only to a caller who may still read the issue."

const milestonePatchText = " milestones writes a part of the issue and goes alone in the body with actor at most. " +
	"It is an object keyed by milestone id, with the changed fields or null to remove a milestone. " +
	"All items are written together, or none is. A new milestone needs a name of at most 200 characters. " +
	"Order defaults to zero and tasks, issues and waits default to empty lists. Done true records the server time and done false clears it. " +
	"While Legion holds the plan, only its architect may write name, order, tasks, issues, waits_for, expected_at, status or done, or remove a milestone. " +
	"Each task must be in the plan. Member issue keys are ordered, can name visible issues in any tree, and cannot name the milestone's issue. " +
	"A task or member issue belongs to at most one milestone of this issue. An unseen or missing issue gets the same refusal. " +
	"Replacing a member or wait list keeps entries the caller cannot read. waits_for replaces the milestone and visible issue waits, and the visible ask waits when an asks list is supplied. " +
	"Milestone waits cannot form a circle or name a missing milestone. Removing a milestone also removes waits on it. A milestone cannot wait for its own issue. " +
	"An ask can belong to any issue the caller can read. A missing or unreadable ask gets the same refusal. An answered or withdrawn ask fulfills its wait and stays in the list. " +
	"expected_at gives the writer's expected delivery time in RFC 3339 form. The server records who set it, when they set it, and the first expected delivery time. Null clears the estimate. " +
	"The expected_at year in UTC must be between 0001 and 9999. " +
	"status can be not_started, under_way or blocked on an open milestone. Blocked requires a nonblank status_note of at most 200 characters. " +
	"To set a status on a completed milestone, give done false to reopen it in the same write. Done true with a non-null status is refused. " +
	"Null clears the explicit status and reason so readers can derive status from tasks and member issues. Marking a milestone done also clears them. " +
	"Whoever may set the issue's due date can set a milestone's due_date (YYYY-MM-DD) or clear it with null. A due date alone cannot create a milestone. " +
	"The answer holds the issue, the milestone list, and milestones_change, keyed by the ids sent. " +
	"Each change gives the record as written or removed, created for a write, and any tasks or visible member issues it dropped. " +
	"The write appends a milestone.recorded event for each changed milestone and leaves the issue's unread marks and update time as they were."
