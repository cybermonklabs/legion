package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodPost,
	Pattern: "/api/v1/issues/{key}/status-change",
	Auth:    authAny,
	Description: "Write the status of an issue, and with an option what happens to the issues under it or above it, so that each parent's status stays in line with its children's: a parent is done only when each child is done, and while a child is in work its parent is in work. The body is {status, include_children?, unlink_children?, include_parent?, dry_run?, expected_sequence?, actor?}, and expected_sequence and actor are read as PATCH /api/v1/issues/{key} reads them. include_children writes the status on each open issue under the issue, at any depth, that is not in the status's group (not started, in work or done). unlink_children removes each open child from the issue, so that each one becomes a root. unlink_children needs no p0, whatever the priorities: a child it makes a root keeps its own priority, and a child with none then takes none, so the unlink makes no issue P0. include_parent moves each ancestor that is not in work to in_progress. When the request's credential names one project, the call leaves out each issue of a private project that the credential does not name, and each issue that it reaches only through such an issue (a descendant below it, or an ancestor above it): the call does not move or unlink those issues, and neither its answer nor its dry run names them. The rule still judges an issue of such a project. Each issue that an option changes gets a comment from Dispatch that names the call. When the options changed at least one issue, the issue the call names gets one comment from Dispatch too, after the last write, that names the call and lists each of those changes. The call writes one issue at a time, each in a transaction of its own, in an order where each write keeps the rule, and it checks its whole plan before the first write. The answer is 200 {issue, changed}: issue is the issue as the PATCH answers it, and changed has one entry {key, status, parent, previous_last_seq, issue} for each issue whose status or parent the call changed, the issue itself included, in the order of the writes. status and parent are what the call left, previous_last_seq is the issue's last_seq as its own write read it under its lock, and issue is that issue as its write answered it. The answer's issue is read at the issue's own write, so later events of the same call can follow it on the stored issue: a child.status for each direct child that include_children moves after it, for a status in work, and the comment.created of the comment on the issue the call names. So the stored last_seq can be past the answer's, and a client that sends the answer's last_seq as expected_sequence can get 409 ISSUE_CHANGED: it reads the issue again before a write that the sequence fences. With dry_run the call writes nothing and answers the same shape: each entry has the status and the parent that the call would leave and the issue's last_seq now, and no issue. 409 ISSUE_CHANGED: expected_sequence is not the issue's last event. This is decided first, also for a dry run, and again at each write, where an event on the issue that the call did not write stops the call. 403 LEGION_STATUS_SCOPE_REQUIRED, with an insufficient_scope challenge naming legion-status: with DISPATCH_LEGION_STATUS_SCOPE on, a step of the call writes the status of a Legion issue or moves one out from under every labelled issue, and the request's credential holds neither the person scope nor legion-status. The one exception is the owning architect's status write: a broker-issued token whose session the Legion daemon's own token published as the architect of an issue above each issue whose status the call writes, of that issue's own project, before the call and after it, writes done, backlog, icebox or triage, with neither unlink_children nor include_parent, and not done with include_children. This is decided before the first write, also for a dry run, and before PARENT_STATUS_CONFLICT. Each step's write decides it again, so a step whose issue another caller made a Legion issue after the plan stops the call there, after the steps before it. 409 PARENT_STATUS_CONFLICT {code, error, issues: [{key, title, status, relation}], changed}, relation parent or child: the call breaks the rule, with DISPATCH_PARENT_STATUS_RULE on, and for a dry run whatever the setting. issues and error leave out an issue of a private project that the request's credential does not name, so issues can be empty. 403 BROWSER_SIGN_IN_REQUIRED: include_children with done from a request that presents a token. 403 DOCUMENT_WRITER_NOT_ARCHITECT: a write of the call closes, reopens or takes out of Legion an issue Legion runs, and the session is no person, no architect of that issue or of an issue above it, and not the session of the project's Legion daemon. 400 INVALID_STATUS: the status is not in the lifecycle. 400 STATUS_CHANGE_INPUT: no status, or include_children with unlink_children. 409 PARENT_CONTENDED: the issues of the call moved at each attempt to lock them, and nothing was applied. 409 ISSUE_CLOSED: done on an issue that is closed. 404 NOT_FOUND: no such issue. Each refusal above carries changed: the entries of the writes that committed before it, [] when none did. A repeat under the same Idempotency-Key while the first call runs is 409 KEY_IN_FLIGHT, whose changed is the entries of the writes the first call has committed so far." +
		" The status groups are not started (triage, icebox, backlog), in work (todo, in_progress, testing, " +
		"needs_review, retro) and done. An option applies even if the rule does not require it. " +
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
		"ancestors first, highest first, then unlinks, then the requested issue. For done or not started, " +
		"include_children writes descendants before the requested issue, deepest first. For in-work statuses, " +
		"it writes them after that issue, shallowest first. Each step checks under its own lock whether its " +
		"change is still necessary. If another writer already made it unnecessary, the step writes nothing " +
		"and adds no changed entry. An Idempotency-Key stores progress in a recovery point so an eligible " +
		"repeat can resume it. A refused step stops the call. No later step runs. Router refusals do not " +
		"carry changed. An invalid X-Forwarded-For chain from a trusted proxy returns 400 " +
		"FORWARDED_FOR_INVALID. Development sign-in can return 421 HOST_MISMATCH. An unsafe request with a " +
		"session cookie or IAP assertion and no Authorization returns 403 if it comes from another origin or " +
		"a former address. The options, dry run and authorization refusals still apply when " +
		"DISPATCH_PARENT_STATUS_RULE is off. A conflicting entry’s status is the value the planned writes " +
		"would leave. relation is parent or child. The error text names the visible conflicting issues and " +
		"their statuses. The planner makes at most " + countInWords(parentLockAttempts, "attempt") + " to lock the affected issues. " +
		"If every attempt finds that the issues changed, it applies nothing." +
		" When a write-slot wait, caller's write-request bound, keyed run's limit or shutdown ends the finish " +
		"after every step committed, the answer remains 200 with the stored issue and steps. unwritten names " +
		"only the finish parts still owed: comment, recovery_mark or both, with recovery_mark only for a keyed " +
		"call; an uncut answer omits unwritten. An eligible repeat under the same key writes only the missing " +
		"finish work, not the committed issue steps, and returns the original issue and changed snapshots. " +
		"Later issue events beyond expected_sequence and newly added children under include_children do not " +
		"change that result. Completion records the answer as answered in the recovery point; later eligible " +
		"repeats retain it even after an intervening completion attempt died or returned 5xx. A successful " +
		"answer with a finished point or no point uses the existing replay path. A refused Dispatch-Going-Run " +
		"permits only key-only answers, not handler execution or recovery writes.",
	Handler:    (*server).changeIssueStatus,
	Successor:  successorIs(http.MethodPatch, "/issues/{key}"),
	WriteClass: scopeProject,
	Shape: routeShape{
		Status: http.StatusOK, Response: statusChangeAnswer{}, Request: statusChangeInput{},
		Refusals: []routeAnswer{
			{Status: http.StatusConflict, Body: statusChangeConflict{}},
			{Status: http.StatusConflict, Body: statusChangeRefusal{}},
			{Status: http.StatusForbidden, Body: statusChangeRefusal{}},
		},
	},
})
