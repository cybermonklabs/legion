package issues

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var RoutePostV1IssuesKeyStatusChange = core.DeclareRoute(core.RouteDecl{
<<<<<<< 4ed2100ed8ec8c0fc1821a65c70630d6beea8f14
	OwnerRules: []ownerrule.Rule{store.OwnerAttributesPullRequests, store.OwnerDerivesIssueEvents, store.OwnerFiltersIssueKeys, store.OwnerFindsMovedRankOrders, store.OwnerJudgesChecks, store.OwnerJudgesSpecForm, store.OwnerPlacesIssueRanks, store.OwnerRecordsIssueWrites, store.OwnerRepairsIssueTree, store.OwnerStatesDerivedGraph, store.OwnerStoresPullRequestHeads, store.OwnerWalksIssueTree, store.OwnerWritesTextReferences},
=======
	OwnerRules: []ownerrule.Rule{store.OwnerAttributesPullRequests, store.OwnerDerivesIssueEvents, store.OwnerFiltersIssueKeys, store.OwnerJudgesChecks, store.OwnerJudgesSpecForm, store.OwnerPlacesIssueRanks, store.OwnerRecordsIssueWrites, store.OwnerRepairsIssueTree, store.OwnerStatesDerivedGraph, store.OwnerStoresPullRequestHeads, store.OwnerWalksIssueTree, store.OwnerWritesTextReferences},
>>>>>>> 7d74987e09d8
	Method:     http.MethodPost,
	Pattern:    "/api/v1/issues/{key}/status-change",
	Caller:     routing.Caller{Kind: routing.CallerSignedIn},
	Sight:      routing.SightPath,
	Description: "Write the status of an issue, and with an option what happens to the open issues under it, so that each parent's status stays in line with its children's: a closed issue has no open issue below it, in the projects that DISPATCH_PARENT_STATUS_RULE_PROJECTS lists. The body is {status, include_children?, unlink_children?, dry_run?, expected_sequence?, actor?}, and expected_sequence and actor are read as PATCH /api/v1/issues/{key} reads them. include_children writes the status on each open issue under the issue, at any depth, that is not in the status's group (not started, in work or done). unlink_children removes each open child from the issue, so that each one becomes a root. unlink_children needs no p0, whatever the priorities: a child it makes a root keeps its own priority, and a child with none then takes none, so the unlink makes no issue P0. include_parent, a boolean that clients of earlier releases send, is taken and ignored: the call is the same call without it, so such a client still writes the status it asks for and no issue above it moves through that field. A reopen of a closed issue moves each closed issue above it of a listed project to in_progress in the same write, with a comment from Dispatch that names the issue reopened. When the request's credential names one project, the call leaves out each issue of a private project that the credential does not name, and each issue that it reaches only through such an issue (a descendant below it): the call does not move or unlink those issues, and neither its answer nor its dry run names them. The rule still judges an issue of such a project. Each issue that an option changes gets a comment from Dispatch that names the call. When the options changed at least one issue, the issue the call names gets one comment from Dispatch too, after the last write, that names the call and lists each of those changes. The call writes one issue at a time, each in a transaction of its own, in an order where each write keeps the rule, and it checks its whole plan before the first write. The answer is 200 {issue, changed}: issue is the issue as the PATCH answers it, and changed has one entry {key, status, parent, previous_last_seq, issue} for each issue whose status or parent the call changed, the issue itself included, in the order of the writes. status and parent are what the call left, previous_last_seq is the issue's last_seq as its own write read it under its lock, and issue is that issue as its write answered it. The answer's issue is read at the issue's own write, so later events of the same call can follow it on the stored issue: a child.status for each direct child that include_children moves after it, for a status in work, and the comment.created of the comment on the issue the call names. So the stored last_seq can be past the answer's, and a client that sends the answer's last_seq as expected_sequence can get 409 ISSUE_CHANGED: it reads the issue again before a write that the sequence fences. With dry_run the call writes nothing and answers the same shape: each entry has the status and the parent that the call would leave and the issue's last_seq now, and no issue. 409 ISSUE_CHANGED: expected_sequence is not the issue's last event. This is decided first, also for a dry run, and again at each write, where an event on the issue that the call did not write stops the call. 409 PARENT_STATUS_CONFLICT {code, error, issues: [{key, title, status, relation}], changed}: the call closes an issue of a listed project while an issue below it is open, and for a dry run in any project, whatever the setting. relation is child for an open child, and descendant for the nearest open issue below a closed child. issues and error leave out an issue of a private project that the request's credential does not name, so issues can be empty. 400 INVALID_STATUS: the status is not in the lifecycle. 400 STATUS_CHANGE_INPUT: no status, or include_children with unlink_children. 409 PARENT_CONTENDED: the issues of the call moved at each attempt to lock them, and nothing was applied. 409 ISSUE_CLOSED: done on an issue that is closed. 404 NOT_FOUND: no such issue. Each refusal above carries changed: the entries of the writes that committed before it, [] when none did. A repeat under the same Idempotency-Key while the first call runs is 409 KEY_IN_FLIGHT, whose changed is the entries of the writes the first call has committed so far." +
		" The status groups are not started (triage, icebox, backlog), in work (todo, in_progress, testing, " +
		"needs_review, retro) and done. An option applies even if the rule does not require it. " +
		childReopenRuleText +
		ChildStatusRightsText +
		"Dispatch checks each planned status change before writing anything and checks again under each step's locks. " +
		"unlink_children makes each open direct child a root without changing its status. Issue writes record " +
		"the caller. The system actor {kind: \"system\", id: \"parent-status-rule\"} comments on each affected " +
		"issue and names the caller, the requested issue and the option. After the last write, the requested " +
		"issue gets a summary if an option changed another issue. It lists old and new statuses or each " +
		"unlink. The list fits one block under block_units from GET /api/v1/limits. The last line counts " +
		"omitted changes. Each omitted issue already has its own comment. No option changes, a dry run or a " +
		"refused step leave no summary. Comments from committed steps remain. A keyed request writes its " +
		"summary when it marks the recovery point finished. If a repeat finishes the changes, the summary " +
		"includes changes from the earlier attempts. Before any write, Dispatch reads and checks the plan " +
		"under the owner locks of each issue it will write and each current and proposed parent. The order is " +
		"unlinks first, then the requested issue. For done or not started, " +
		"include_children writes descendants before the requested issue, deepest first. For in-work statuses, " +
		"it writes them after that issue, shallowest first. Each step checks under its own lock whether its " +
		"change is still necessary. If another writer already made it unnecessary, the step writes nothing " +
		"and adds no changed entry. An Idempotency-Key stores progress in a recovery point so an eligible " +
		"repeat can resume it. A refused step stops the call. No later step runs. Router refusals do not " +
		"carry changed. An invalid X-Forwarded-For chain from a trusted proxy returns 400 " +
		"FORWARDED_FOR_INVALID. Development sign-in can return 421 HOST_MISMATCH. An unsafe request with a " +
		"session cookie or IAP assertion and no Authorization returns 403 if it comes from another origin or " +
		"a former address. The options and dry run still apply in a project that " +
		"DISPATCH_PARENT_STATUS_RULE_PROJECTS does not list. A conflicting entry’s status is the value the planned writes " +
		"would leave. The error text names the visible conflicting issues and " +
		"their statuses. While the planner waits for the affected issues, it follows their changes. " +
		"If they change in each of its " + core.CountInWords(issuekit.ParentLockAttempts, "attempt") + " while it does not wait, it applies nothing." + closeBasisPreviewText + issuekit.IssueCloseChecksText,
	Recovery: func(s *core.Server) core.RecoveryRoute {
		return core.RecoverableWrite[core.StatusChangeRecovery]{Write: (&Server{Server: s}).ChangeIssueStatus, Replay: (&Server{Server: s}).ReplayStatusChange, Refuse: (&Server{Server: s}).RefuseStatusChangeKey, Resumes: true}.On(s)
	},
	StatusChangeForm: true,
	Successor:        core.SuccessorIs(http.MethodPatch, "/issues/{key}"),
	WriteClass:       routing.ScopeProject,
	Shape: core.RouteShape{
		Status: http.StatusOK, Response: core.StatusChangeAnswer{}, Request: issuekit.StatusChangeInput{},
		Refusals: []routing.StatusBody{
			{Status: http.StatusConflict, Body: core.StatusChangeConflict{}},
			{Status: http.StatusConflict, Body: core.StatusChangeRefusal{}},
			{Status: http.StatusForbidden, Body: core.StatusChangeRefusal{}},
			{Status: http.StatusServiceUnavailable, Body: core.StatusChangeRefusal{}},
		},
	},
})
