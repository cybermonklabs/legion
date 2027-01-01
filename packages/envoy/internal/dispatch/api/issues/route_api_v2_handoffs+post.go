package issues

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	entry := issueHandoffWriteRow(s)
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/handoffs", Versions: routing.OnlyV2,
		Description: "Record a handoff of the issue that the member issue names, by the rules of that issue's own " +
			"address, POST /api/v2/issues/{key}/handoffs. One Idempotency-Key names one write at both addresses, so a " +
			"repeat at either gets the kept answer. " + entry.Description,
		Resource: "handoffs", Kind: routing.KindCollection, Key: "{id}",
		Body:        routing.RequestBody{Kind: routing.BodyJSON, Type: CreateHandoffOnIssueInput{}},
		Shape:       entry.Shape,
		BodyLimit:   entry.BodyLimit,
		Refusals:    entry.Refusals,
		RefusalForm: routing.RefusalProblem,
		Cases:       core.Cases{"issue": {Entry: entry, Path: map[string]string{"key": "issue"}}},
	}
})
