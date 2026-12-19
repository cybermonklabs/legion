package api

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPatch, Pattern: "/issues/{key}", Auth: authAny, Versions: onlyV2,
		Description: fmt.Sprintf("Change an issue, a bearer naming its session in actor: title (over %d "+
			"UTF-16 units after trimming is 400 CAP_EXCEEDED), status, priority, labels (or labels_add, which adds to the labels the "+
			"issue holds when the write commits rather than replacing them; not with labels), route, parent, "+
			"needs, blocked_by, advances (with advances_revision, the revision the read gave, for a whole-set write), rank, "+
			"assignee (the email of a person who has signed in, or null; anyone may reassign), external_links, repo, "+
			"due_date (YYYY-MM-DD, 0001-01-01 to 9999-12-31, or null to clear; a day in the past is taken; any other "+
			"value is 400 DUE_DATE_INPUT; refused 409 ISSUE_CLOSED on a closed issue and 400 STATUS_CHANGE_INPUT beside "+
			"status-change options) or "+
			"components; design_gates, the whole set of documents its "+
			"design-gate steps record, step one of decisions, criteria and spec, "+
			"artifact_id the document that step's gate recorded and holds whether the deployment's gate holds the "+
			"issue's tree on that step (left out or null, stored as null, which the superseded_approval advice answers "+
			"by the project's gated_steps), or [] for none; a design_gates write of any set appends no event and "+
			"notifies nobody; and "+
			"refuse_open_foreign_children, true beside a status of "+
			"retro or done, which the Legion daemon's acceptance writes send: while a child of another project is open "+
			"(any status but done and icebox), the write changes nothing and is 409 FOREIGN_CHILD_OPEN, naming in "+
			"issues, in key order, each such child but one of a private project that the "+
			"request's credential, naming one project, does not name, so issues can be empty. A design_gates step "+
			"named twice, "+
			"or an empty artifact_id, and refuse_open_foreign_children beside any other status, are "+
			"400 INVALID_ISSUE. "+
			"needs_add and needs_remove are each a list of issue keys (at most %d) whose blocked-by links "+
			"the write adds or removes when it commits, keeping every other link the issue holds. Neither goes with a "+
			"non-null needs or blocked_by, and a key in both, or a write that would leave the issue more than %d links, is 400 "+
			"BLOCKED_BY_INPUT. Only an added key is checked: a key no issue holds or that the request's credential "+
			"does not see, and the issue itself, are 400 BLOCKED_BY_INPUT, and a key that would make the issue wait "+
			"on itself is 409 ISSUE_CYCLE; a removed key is not checked. A closed issue refuses both (409 "+
			"ISSUE_CLOSED), and so do status-change options (400 STATUS_CHANGE_INPUT). A write of either alone that "+
			"changes no link appends no event. The answer to a write that carries either holds needs_change "+
			"{added, removed}: the keys the write added and the keys it removed, each sorted, [] when none, also when "+
			"the write changed nothing. The answer to any other write has no needs_change. "+
			"Closing the issue (status done) withdraws the open asks it holds, each recorded resolved with resolution "+
			"kind withdrawn naming the closer, and releases its claim; reopening restores those asks subject to the approval form check below. "+
			"expected_sequence makes the write conditional: 409 ISSUE_CHANGED when the issue's last event is no longer "+
			"that sequence. A parent that would make the issue its own ancestor, and a parent or dependency in needs or blocked_by that would "+
			"make it wait on itself, are 409 ISSUE_CYCLE. With the parent-status rule on, a change that breaks it is "+
			"409 PARENT_STATUS_CONFLICT. Without status-change options, answers the issue with advice; a patch that "+
			"changes nothing appends no event. needs or blocked_by replaces the issue's dependency list; [] clears it. "+
			"A non-null needs takes precedence unless both names carry identical JSON bytes, which are read "+
			"and refused as blocked_by. Equal decoded lists with different whitespace or escape bytes select "+
			"needs. Invalid selected needs is 400 NEEDS_INPUT. A null under either name is taken as absent: "+
			"a null needs leaves blocked_by to decide, and with both null or absent the list stays as it is. "+
			"With include_children, unlink_children, include_parent or dry_run true, "+
			"send status and optionally expected_sequence and actor; an option sent as "+
			"false asks for nothing and is taken as absent. The server checks "+
			"the plan, then changes each affected issue in a separate transaction, keeping the sequence fence and "+
			"the progress of a keyed attempt. A dry run returns the plan without writing. "+
			"A refusal of the status change carries the changes that committed before it, but one "+
			"answered before the options are read carries no changed. A close with include_children is taken "+
			"from every credential that may write the project, and the parent-status rule judges it. "+
			"When the request's credential names one project, "+
			"the status-change form leaves out each issue of a private project that the credential does not name, "+
			"and each issue that it reaches only through such an issue (a descendant below it, or an ancestor above "+
			"it): it does not move or unlink those issues, and neither its answer nor its dry run names them, and "+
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
			"P0. The controller's credential must prove the registered session. Without either authority, Dispatch "+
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
			"above the issue has is none of its own. "+issueRankText+" "+
			"advances replaces the whole own-priority set, with [] clearing it. Inherited entries are not the issue's own relations. "+
			"More than "+countInWords(contracts.MaxIssueAdvances, "priority ID")+" before deduplication, an unknown ID or a gone priority is 400 ADVANCES_INPUT. "+
			"A stale advances_revision is 409 ADVANCES_REVISION, naming the stored revision. Without a revision, only one relation may change. "+
			"A change to two or more is also 409 ADVANCES_REVISION, and a closed issue refuses advances with 409 ISSUE_CLOSED. "+
			"parent may name another project's issue. A missing parent or a hidden private parent is 400 PARENT_INPUT. "+
			"A parent cycle is 409 ISSUE_CYCLE, and a chain beyond %d parent links is 409 PARENT_TOO_DEEP. "+
			"A cross-project parent passes down no repository, components or legion label. repo=null clears the issue's own repository. "+
			"Invalid due_date changes nothing and emits no event. A closed issue refuses it even beside rank, components or external_links. "+
			"A priority or parent PATCH takes the deployment dependency lock before any owner lock. "+
			"Child creation and status-option unlinks take the same dependency lock, keeping priority and parent links stable through commit and descendant issue.updated events. "+
			"The parent-status rule checks changed pairs only. A status change checks the parent and direct children, and a parent change checks the new parent. "+
			"Repeating the current status changes no pair. parent=null is the separate detach form. "+
			"Closing resolves each open ask with kind withdrawn, the closer as actor and reason Withdrawn by the close of <KEY>. "+
			"Each ask.resolved precedes issue.closed. Answered and resolved asks remain unchanged, and closing records no answer or approval. "+
			"The live document reflects resolution. During mixed releases its ask block stores state=resolved. "+
			"Settlement may save a closed document and create a version if rendered text changes. It opens no ask, sends no edit notice and carries no approval. "+
			"It records repair events as the settlement actor. A new ask block on a closed issue records its author without creating an ask. "+
			"Reopening to any status but done restores withdrawn asks, with ask.opened before issue.updated. "+
			"Approval requests pass the form check against the versions the reopened request will cover. "+
			"One failing the form of The Spec remains resolved with kind resolved, the reopener as actor and findings as reason. Reopening still answers 200. "+
			"Its ask.resolved follows the ask.opened events. The repair pass applies the same form check to issues reopened by an older build. "+
			"A later version write or settlement moves an open request without a form check and returns its turn to the agent. "+
			"Only byte-for-byte unchanged settlement keeps the person's existing turn. A named version or upload returns it to the agent even with identical text. "+
			"Approval itself refuses a version failing the form. Reopening schedules settlement to reconcile ask blocks. "+
			"It opens new asks under their recorded authors, retracts restored asks whose blocks disappeared, restores retracted asks whose blocks returned and applies wording changes made while closed. "+
			"When the newest version includes every stored edit, reopening moves its open approval request there and carries any applicable approval. "+
			"Otherwise the next settlement versions those edits, moves the request and carries the approval. "+
			"\n\nThe status-option form requires status and permits only expected_sequence and actor beside its options. "+
			"Other PATCH fields with a true option are 400 STATUS_CHANGE_INPUT, as are a missing status or include_children with unlink_children. "+
			"Status groups are not started (triage, icebox, backlog), in work (todo, in_progress, testing, needs_review, retro) and done. "+
			"include_children writes every open descendant outside the requested status's group. unlink_children makes each open direct child a root without changing status. "+
			"include_parent moves every ancestor not in work to in_progress. Options apply even when the parent-status rule requires no change. "+
			"Before writing, Dispatch checks the plan under owner locks for every affected issue and its current and proposed parents. "+
			"The planner tries at most %s to lock a stable plan. If every attempt finds changed issues, 409 PARENT_CONTENDED applies nothing. "+
			"Ancestors are written highest first, then unlinks, then the requested issue. "+
			"For done or not-started statuses, descendants are written deepest first before the requested issue. "+
			"For in-work statuses, descendants follow it, shallowest first. Each step checks under its lock whether the change remains necessary. "+
			"An unnecessary step writes nothing and adds no changed entry. expected_sequence is checked first, even for a dry run, and again at every step. "+
			"An unrelated intervening event stops the call with 409 ISSUE_CHANGED. A refused step stops all later steps. "+
			"The 200 answer is {issue, changed}. Each committed changed entry carries key, status, parent, previous_last_seq and issue, in write order. "+
			"previous_last_seq is read under that step's lock. The top-level issue is its own write's response, not a later refresh. "+
			"Later child.status or comment.created events can therefore advance its stored last_seq. Read it again before using expected_sequence. "+
			"A dry run writes nothing, enforces the parent-status rule whatever its setting, and returns planned status, parent and current sequence, without each entry's issue. "+
			"The caller is the actor of issue writes. System actor {kind: system, id: parent-status-rule} comments on each option-changed issue. "+
			"Those comments identify the caller, requested issue and option. After successful changes, the requested issue gets one summary after the last write. "+
			"It lists old and new statuses or unlinks within one block_units block from GET /api/v2/limit-set, counting omitted changes on its last line. "+
			"Every omitted issue already has its own comment. With no option changes, a dry run or a refused step, no summary is written. "+
			"Comments from committed steps remain. A keyed request writes its summary when marking the recovery point finished. "+
			"A repeat completing the call includes earlier attempts' changes in that summary. Eligible keyed repeats resume stored progress. "+
			"While the first attempt runs, a repeat is 409 KEY_IN_FLIGHT with the changes already committed. Router refusals carry no changed. "+
			"Options and dry-run checks apply even with DISPATCH_PARENT_STATUS_RULE off. "+
			"A conflict reports the status the planned writes would leave, with relation parent or child and only visible conflicting issues. "+
			"An invalid trusted-proxy X-Forwarded-For chain is 400 FORWARDED_FOR_INVALID. Development sign-in can answer 421 HOST_MISMATCH. "+
			"An unsafe cookie or IAP request without Authorization from another origin or a former address is refused 403. "+
			"404 ISSUE_NOT_FOUND.", contracts.IssueTitleMax, contracts.MaxIssueBlockers, contracts.MaxIssueBlockers,
			parentDepthCap, countInWords(parentLockAttempts, "attempt")),
		Handler:  s.patchIssueV2,
		Resource: "issues", Kind: kindItem, Key: "{key}",
		Body: requestBody{Kind: bodyJSON, Type: patchIssueV2Input{}},
		Shape: routeShape{
			Status: http.StatusOK, Response: issuePatchAnswer{}, Advice: writeAdvice{},
			Also: []routeAnswer{{Status: http.StatusOK, Body: statusChangeAnswer{}}},
			Refusals: []routeAnswer{
				{Status: http.StatusConflict, Body: foreignChildOpenError{}},
				{Status: http.StatusConflict, Body: parentStatusConflictBody{}},
				{Status: http.StatusConflict, Body: statusChangeConflict{}},
				// The status-change form's refusals carry changed at the statuses the keyed layer
				// or the status change itself answers one at (refuseStatusChangeKey,
				// writeStatusChangeRefusal): the keyed layer resolves the caller of a keyed
				// request, so a credential that does not resolve is refused there, and a close's or
				// a reopen's document work refuses at 503. patchIssueV2's
				// own refusals before it reads the options carry none.
				{Status: http.StatusConflict, Body: statusChangeRefusal{}},
				{Status: http.StatusBadRequest, Body: statusChangeRefusal{}},
				{Status: http.StatusUnauthorized, Body: statusChangeRefusal{}},
				{Status: http.StatusForbidden, Body: statusChangeRefusal{}},
				{Status: http.StatusNotFound, Body: statusChangeRefusal{}},
				{Status: http.StatusUnprocessableEntity, Body: statusChangeRefusal{}},
				{Status: http.StatusTooManyRequests, Body: statusChangeRefusal{}},
				{Status: http.StatusInternalServerError, Body: statusChangeRefusal{}},
				{Status: http.StatusServiceUnavailable, Body: statusChangeRefusal{}},
			},
		},
		Scope: scopeProject, ProjectOf: projectPathIssue,
		KeyedFor: s.patchIssueKeyedRoute,
		// A close or a reopen writes the state of its asks into their blocks (docs.WriteIssueAskStates).
		Refusals: documentRefusals(issueFieldRefusals(
			issueMissingRefusal, parentLoopRefusal, dependencyLoopRefusal, issueClosedRefusal,
			apicode.Refusal{Condition: apicode.OpenForeignChild, Code: apicode.ForeignChildOpen},
			apicode.Refusal{Condition: apicode.AdvancesRevisionMoved, Code: apicode.AdvancesRevision},
			apicode.Refusal{Condition: apicode.ExternalLinkHeld, Code: apicode.ExternalLinkTaken},
			issueStatusInvalidRefusal,
			parentStatusConflictRefusal,
			apicode.Refusal{Condition: apicode.StatusChangeOptionsInvalid, Code: apicode.StatusChangeInput},
			apicode.Refusal{Condition: apicode.ExternalURLInvalid, Code: apicode.InvalidURL},
			apicode.Refusal{Condition: apicode.IssueSequenceMoved, Code: apicode.IssueChanged},
			apicode.Refusal{Condition: apicode.ParentLockContended, Code: apicode.ParentContended},
			rankInvalidRefusal,
			apicode.Refusal{Condition: apicode.RankPlacementContended, Code: apicode.RankContended},
			apicode.Refusal{Condition: apicode.IssueRouteInvalid, Code: apicode.RouteInvalid},
		)...),
	}
})
