package issues

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodPut,
	Pattern: "/api/v1/issues/{key}/role-holders",
	Caller:  core.CallerRule{Kind: core.CallerRoleHolderDaemonForAPI},
	Sight:   core.SightPathForAPI,
	Description: fmt.Sprintf("Publish the session that holds each role of the issue. An authorized Legion daemon must use a broker token with legion-status that proves its session. "+
		"A daemon from another project must use a token that also names its own project. "+
		"Among actors that the route's earlier checks admit, an actor other than the authorized daemon is 403 ROLE_HOLDER_FORBIDDEN, including the shared token when it names another project's daemon. The shared token, which proves no session, is 403 ROLE_HOLDER_NOT_PROVEN when it names the issue's own daemon, even on replay and regardless of proven_sessions. "+
		"The body is {holders, expected_revision?}, the whole set; [] clears all holders. Roles are architect, planner, implementer, tester, reviewer, merger, or roles defined by the issue plan. "+
		"A role matches ^[a-z][a-z0-9-]{0,31}$ and cannot be controller. A session cannot exceed %d bytes. An invalid role or session, duplicate role or session, missing holders or an expected_revision below 0 returns 400 INVALID_ROLE_HOLDER. "+
		"An unknown issue returns 403 PROJECT_SCOPE: the writer's broker token names its project, and the write resolves to none. A closed issue accepts the write. The replacement holds the issue's owner lock, so concurrent writes never mix their sets. "+
		"expected_revision, optional, is the revision of the set the write replaces, as a read answered it: where the stored set is at another revision the write is 409 ROLE_HOLDERS_CHANGED and stores nothing, also where the body names the stored pairs, so of two writes at once that name one revision and each change the pairs, one is stored and the other refused; a write that names none replaces the set whatever its revision. "+
		"An unchanged pair keeps its recorded_at. A write that changes the fold, the one session per role that the answer lists, appends issue.role_holders_changed with {key, holders, previous_holders}. "+
		"A write that leaves the fold as it was appends no event, also when it records the publication's proof or removes another session of a role. "+
		"Returns 200 {issue, holders, revision}, each holder {role, session, recorded_at}, in workflow order for Legion's roles and name order for other roles, and "+issueRoleHolderRevisionText+"."+
		"\n\n"+
		"The request is {holders: [{role, session}], expected_revision?, actor}. Every holder must name its role and session.\n\n"+
		"A session ID is at most %[1]d bytes. It cannot contain whitespace, a control character, a backtick or "+
		"any of /?#<>\"'[]|.\n\n"+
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
		"retirement and failure. The claim update and the queued publication commit in one transaction.\n\n"+
		"If a claim end fails with a retryable store error, the daemon retries the claim write at the next "+
		"decision. Publication can follow only once that write commits. Until then the store still holds the "+
		"live claim.\n\n"+
		"An ended claim's session remains a holder until the next publication succeeds. If the process did "+
		"not stop, it can still use its Dispatch bearer in that interval.\n\n"+
		"If the store permanently refuses an end, it does not take effect. This includes stop, "+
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
		maxRoleHolderSessionBytes,
	),
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: apiMoveServer}).putIssueRoleHolders(arg0, arg1)
	},
	GoingExempt: goingWriteLegionRecord,
	Successor:   core.SuccessorIs(http.MethodPut, "/issues/{key}/role-holder-set"),
	WriteClass:  core.ScopeProjectForAPI,
	Shape: core.RouteShape{
		Status: http.StatusOK, Response: issueRoleHolders{}, Request: issueRoleHoldersInput{},
	},
})
