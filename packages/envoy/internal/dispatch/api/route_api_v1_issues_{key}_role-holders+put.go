package api

import (
	"fmt"
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodPut,
	Pattern: "/api/v1/issues/{key}/role-holders",
	Auth:    authAny,
	Description: fmt.Sprintf("Publish the session that holds each role of this issue {holders}: each entry {role, session}, role one of architect, planner, implementer, tester, reviewer and merger or a role the deployment defines (a name of the role grammar, ^[a-z][a-z0-9-]{0,31}$, other than controller) and session a session id of at most %d bytes, or [] for an issue where no session holds a role. legion-daemon:<project> is the session the Legion daemon of the issue's project writes as, <project> the key up to its first -. With DISPATCH_LEGION_STATUS_SCOPE on, only a Legion daemon's own broker token publishes: a credential that holds legion-status and proves session legion-daemon:<project>, or one that holds legion-status, proves session legion-daemon:<P> of another project's daemon and names that project P. Every other credential is 403 ROLE_HOLDER_FORBIDDEN, the shared token whose actor names that session included. With it off, the actor must be session legion-daemon:<project>, or session legion-daemon:<P> of another project's daemon whose broker token holds legion-status, names P and proves that session, and any other actor is 403 ROLE_HOLDER_FORBIDDEN; a bearer caller names its own session, so a caller whose credential proves no session and acts for no person, such as the shared token, can name the session of the issue's project's daemon, and a credential that acts for a person, a sign-in, a personal agent token or a broker token that holds person, is 403 ROLE_HOLDER_FORBIDDEN whatever session it names, as is a broker token that proves the session of the issue's project's daemon and holds no legion-status. While the project's proven_sessions is on (PUT /api/v1/projects/{key}/proven-sessions), the route takes a write only on a credential that proves that session, a broker token of it, and any other is 403 ROLE_HOLDER_NOT_PROVEN, after the 400 and 404 refusals below. Each stored pair records whether a daemon's own token wrote it, the issue's own daemon's or another project's daemon's, a pair the write keeps unchanged included. The body is the issue's whole set and replaces the stored set under the issue's owner lock, so a session that it does not name holds no role of the issue, two writes at once store the set of the one that finishes last, and a pair that did not change keeps its recorded_at. A write that changes the fold appends one issue event, issue.role_holders_changed, whose payload is {key, holders, previous_holders}: the fold it stored and the fold it replaced, each in the order the answer names them, each pair {role, session, recorded_at}, as the write's actor and at the write's time; GET /api/v1/issues/{key}/events serves it, so the log says which session held each role at a past time, from the release that writes the event on. A write that keeps the fold appends nothing. The event is quiet and notifies nobody, and the write takes a closed issue. Each write the route takes marks the issue's project, and from then on a write of the spec or the Verification document of an issue of the project that Legion runs needs a person or an architect of the issue or of an issue above it (403 DOCUMENT_WRITER_NOT_ARCHITECT). Answers 200 {issue, holders} with the set this write stored, Legion's six roles in workflow order and then each other role by name, each {role, session, recorded_at}. A body without holders, a role that is none of those, a session that is not a session id or is over %d bytes, a role or a session named twice and an empty session are each 400 INVALID_ROLE_HOLDER, and nothing is stored; an issue Dispatch does not know is 404 ISSUE_NOT_FOUND. The session of an ended claim keeps its role until the daemon's next publication lands, and its process can still run in that window."+
		"\n\n"+
		"With DISPATCH_LEGION_STATUS_SCOPE on, only a Legion daemon's own broker token can publish. With it "+
		"off, the actor must still be an accepted daemon session.\n\n"+
		"With DISPATCH_LEGION_STATUS_SCOPE on, only a marked pair can identify an architect for the "+
		"exception that permits a status write on a Legion issue. The pair must name the architect's "+
		"proved session on an ancestor in the same project.\n\n"+
		"The request is {holders: [{role, session}], actor}. Every holder must name its role and session.\n\n"+
		"A session ID is at most %[1]d bytes. It cannot contain whitespace, a control character, a backtick or "+
		"any of /?#<>\"'[]|.\n\n"+
		"The response does not include the daemon_proven mark.\n\n"+
		"An accepted publication marks the project in project_role_holder_marks in the same transaction as "+
		"the set, even for an empty set. A refusal does not mark the project.\n\n"+
		"The role-holder change event and the replacement set commit in the same transaction.\n\n"+
		"A new pair's recorded_at is the clock the write reads once it holds the issue's lock, not its "+
		"transaction's start, so two writes of one issue record their pairs in the order they stored "+
		"their sets.\n\n"+
		"The event's actor is the writing daemon session. Its created_at is the time of the write.\n\n"+
		"issue.role_holders_changed is a quiet event. It wakes no one and the daemon's intake takes no action "+
		"on it.\n\n"+
		"The daemon queues one role_holders_publish row per issue. The issue's outbox lane sends its writes "+
		"in sequence.\n\n"+
		"If the claim changes during publication, the outbox marks its leased row for another run. After "+
		"normal completion, the row can run immediately with the live set. A failed write retries with "+
		"backoff.\n\n"+
		"The daemon queues publication at boot, when a claim becomes ready, and when a claim write changes "+
		"the session holding a role. This includes registration, replacement or removal of a session, "+
		"retirement, failure and suspension other than idle release. A claim whose idle pod was released or "+
		"whose project was paused keeps its session, phase, task and role. The wake and launch that resume it "+
		"do not change the set. A claim resuming the same session after another kind of suspension appears "+
		"again as soon as its first queued or launching write commits. This can precede registration. The "+
		"claim update and the queued publication commit in one transaction.\n\n"+
		"If a claim end fails with a retryable store error, the daemon retries the claim write at the next "+
		"decision. Publication can follow only once that write commits. Until then the store still holds the "+
		"live claim.\n\n"+
		"An ended claim's session remains a holder until the next publication succeeds. If the process did "+
		"not stop, it can still use its Dispatch bearer in that interval.\n\n"+
		"If the store permanently refuses an end, it does not take effect. This includes suspension, stop, "+
		"failure and retirement of the round's ask on stop. The daemon reloads the claim from the store and "+
		"rebuilds its in-memory state from that row. The session stays listed while that claim remains live. "+
		"The daemon logs supervise: a claim write the store refused at Error and waits one probe interval "+
		"before writing the claim again. It tells the issue's architect and project controller once per "+
		"refusal.\n\n"+
		"At boot the daemon queues publication for each issue with a role-holding claim or a claim updated "+
		"within the past seven days. This also repairs recent changes left unpublished by older releases.\n\n"+
		"A coded 400 refusal ends the publication and the daemon logs the issue and code at Error. A later "+
		"ready, end or holder change can queue a new complete set. A holder with an invalid session ID can "+
		"keep causing these refusals until it leaves the set.",
		maxRoleHolderSessionBytes, maxRoleHolderSessionBytes,
	),
	Handler:    (*server).putIssueRoleHolders,
	Successor:  successorIs(http.MethodPut, "/issues/{key}/role-holder-set"),
	WriteClass: scopeProject,

	// Only a Legion daemon publishes an issue's role holders, 403 ROLE_HOLDER_FORBIDDEN for every
	// other caller.
	DaemonWrites: &daemonWrite{Check: daemonRoleHolderPublisher},
	Shape: routeShape{
		Status: http.StatusOK, Response: issueRoleHolders{}, Request: issueRoleHoldersInput{},
	},
})
