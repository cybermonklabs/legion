package issues

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:     http.MethodGet,
	Pattern:    "/api/v1/issues/{key}/legion",
	Caller:     routing.Caller{Kind: routing.CallerSignedIn},
	Sight:      routing.SightPath,
	OwnerRules: []ownerrule.Rule{store.OwnerCountsIssueRuns},
	Description: "One issue's Legion state, from what the Legion intake recorded of the daemon of the issue's project: {issue, project, configured, state, read, runs_revision}. project is the project of the issue. configured is true when that project names a Legion daemon. state is null when the daemon does not record the issue. Otherwise state is {phase, phase_since, phase_start_seen, roles, slot, waiting_line, blocked_by, needs, waiting_on}. phase_since is when Dispatch stored the phase. phase_start_seen is false when that phase is the first value that Dispatch stored for the issue. roles is [{role, state}], one entry for each role with a claim, or [] when no role has one. slot is the index of the slot that the issue holds, or null. waiting_line is {place, length}, or null when the daemon's waiting line does not name the issue. place counts from 1, and length is the number of issues in that line. blocked_by lists the issues that block the issue, in the order the daemon stored them, or [] when no issue blocks it, and needs is the same list. waiting_on is what the issue waits on from a person, {kind, ask, artifact_id, gate_version, since, answered_at, answered_by}: the daemon's waitingOn under these names, each member but kind absent where the daemon wrote none, and no member of another name. It is null when the issue waits on nothing, when the daemon's stored object does not decode or names no kind, and when the caller does not see the question or the document that the issue waits on. read is the newest read of the daemon, {at, ok, error}, or null when no read was recorded. A caller who does not see every project gets the newest read that is about projects they see, and one fixed sentence for its error. runs_revision counts the tuples of the issue's runs. It is 0 for an issue with no run. Each write of a run that stores something new makes it larger, and a write sent again leaves it. A project that names no daemon is not refused. Its issue answers configured false, state null and read null, whatever rows an earlier daemon left, and its runs_revision. The one refusal is 404 NOT_FOUND, for a key that names no issue." +
		" The legion_issue view on /ws/live sends the same body and pushes changes. blocked_by lists blockers " +
		"in the daemon's order, or [] if there are none. For a parent in awaiting_children, the daemon's open " +
		"child issues are the blockers, not blocker links. waiting_on is null when there is no wait. It is " +
		"also null when the stored object does not decode or has no kind. In those cases of invalid input, " +
		"Dispatch logs the issue key. The successor is GET /api/v2/issues/{key}?include=legion. Its legion " +
		"member is this body, with the same runs_revision as the legion_issue view. The successor returns 404 " +
		"ISSUE_NOT_FOUND for an unknown issue.",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).getLegionIssue(arg0, arg1)
	},
	Successor: core.DeletedFor(http.MethodGet, "/issues/{key}?include=legion"),
	Read:      routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
	Shape:     core.RouteShape{Status: http.StatusOK, Response: core.LegionIssueResponse{}},
})
