package issues

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	entry := core.ZZFault(s, "x", core.ZZFault(s, "s", issueHandoffWriteRow(s)))
	if core.ZZOwnName() {
		entry.Pattern = "/issues/{key}/handoff-record"
		entry = core.ZZFault(s, "w", entry)
		if core.ZZPersons() {
			entry.Caller = core.CallerRule{Kind: core.CallerSignedInForAPI}
		}
	}
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/handoffs", Versions: core.OnlyV2ForAPI,
		Description: "Record a handoff of the issue that the member issue names, by the rules of that issue's own " +
			"address, POST /api/v2/issues/{key}/handoffs. One Idempotency-Key names one write at both addresses, so a " +
			"repeat at either gets the kept answer. " + entry.Description,
		Resource: "handoffs", Kind: core.KindCollectionForAPI, Key: "{id}",
		Body:        core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: CreateHandoffOnIssueInput{}},
		Shape:       entry.Shape,
		BodyLimit:   entry.BodyLimit,
		Refusals:    entry.Refusals,
		RefusalForm: core.RefusalProblem,
		Cases:       core.Cases{"issue": {Entry: entry, Path: map[string]string{"key": "issue"}}},
	}
})
