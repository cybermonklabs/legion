package issues

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = func() core.RouteRef {
	if core.ZZGone() {
		return core.RouteRef{}
	}
	return core.DeclareRow(func(s *core.Server) core.RouteRow { return core.ZZFault(s, "q", issueHandoffWriteRow(s)) })
}()

func issueHandoffWriteRow(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/issues/{key}/handoffs", Caller: routing.Caller{Kind: routing.CallerBearer, Refusal: apicode.HandoffForbidden}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Description: fmt.Sprintf("Record a session's handoff for one phase of an issue, under a "+
			"bearer credential (a cookie caller is 403 HANDOFF_FORBIDDEN): the session names itself in actor where its "+
			"credential proves none (400 ACTOR_KIND otherwise), and a credential that proves a session may leave actor "+
			"out, an actor naming another writer then being 403 ACTOR_SESSION_MISMATCH; step_session names the "+
			"session of the step the handoff reports, which only the Legion daemon of the issue's own project "+
			"writes, on its own broker token holding legion-status, writing the handoff as itself (403 "+
			"HANDOFF_FORBIDDEN for any other caller, 400 HANDOFF_INPUT for blank text), and which a read answers "+
			"where the record holds one; phase is a lowercase slug (%s), "+
			"and body is one JSON object as a string of at most "+
			"%d bytes (413 REQUEST_TOO_LARGE), stored as sent with each CR LF and lone CR of its whitespace written as "+
			"a line feed; a phase string that is not such a slug, a body "+
			"string that is not one JSON object, or no body, is 400 HANDOFF_INPUT, and a phase or a body that is "+
			"neither a JSON string nor null 400 INVALID_JSON. The record is the phase's next version, from 1; a "+
			"closed issue is 409 ISSUE_CLOSED. No phase waits for the check states its issue's results changed, as "+
			"POST /api/v1/issues/{key}/handoffs/{phase} does not, and this build never answers 503 "+
			"CHECK_STATES_UNSETTLED, the refusal of a release whose test handoff waits for them. No handoff stores "+
			"or answers check_states_serial. Answers 201 "+
			"and appends handoff.recorded, "+
			"which never carries the body, only the body's waits_for where that is a non-empty list of texts. "+
			"404 ISSUE_NOT_FOUND.", contracts.HandoffPhasePattern, contracts.DispatchHandoffBodyMax),
		Handler:  (&Server{Server: s}).createIssueHandoffV2,
		Resource: "handoffs", Kind: routing.KindCollection, Key: "{id}",
		Body:  routing.RequestBody{Kind: routing.BodyJSON, Type: CreateHandoffV2Input{}},
		Shape: core.RouteShape{Status: http.StatusCreated, Response: model.HandoffSummary{}},
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathIssue,
		BodyLimit: handoffBodyLimit,
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.OwnerBusyRefusal, documentkit.IssueMissingRefusal, core.IssueClosedRefusal, handoffInputRefusal,
			{Condition: apicode.HandoffFromCookie, Code: apicode.HandoffForbidden},
			{Condition: apicode.ValuePastBound, Code: apicode.CapExceededTooLarge},
		},
		RefusalForm: routing.RefusalProblem,
	}
}
