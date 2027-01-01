package api

import (
	"maps"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/api/legion"
)

type mergesQuery struct {
	Kind     string `query:"kind" required:"true" enum:"groups,journal,shadow,staging,decisions,labels,design_gate_changes,workflow_changes"`
	Day      string `query:"day" required:"true" format:"date" description:"The UTC day, as YYYY-MM-DD."`
	Repo     string `query:"repo" description:"The repository, as owner/name. Every kind but design_gate_changes and workflow_changes needs it."`
	By       string `query:"by" enum:"started,ended" description:"For staging: list the runs that started on the day, which is the default, or that ended on it."`
	DrainIDs bool   `query:"drain_ids" description:"For journal: name the drain of each entry."`
}

type mergesAnswer struct {
	delivery.MergeRecords
	Changes []legion.IssueChange `json:"changes,omitempty" description:"For design_gate_changes and workflow_changes."`
}

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	cases := delivery.MergeReads(s)
	maps.Copy(cases, legion.MergeReads(s))
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/merges", Versions: core.OnlyInternal,
		Internal: core.InternalAddress{Programs: []core.Program{core.MergeBotCheck}},
		Description: "Read one kind of the records of a day that explain how pull requests merge. " +
			"groups, journal, shadow and staging are the merge bot's: the groups that it tested, its entries, its groups beside what GitHub's merge queue did, and its test runs. " +
			"decisions and labels are the merge window's: the events that it decided on, and the labels that it wrote. " +
			"design_gate_changes and workflow_changes are the writes that changed what a merge waits for, without the issues that the caller may not see. " +
			"The merge bot's kinds answer 404 FEATURE_OFF where no merge bot is configured.",
		Resource: "merges", Kind: core.KindReportForAPI,
		Query: mergesQuery{},
		Shape: core.RouteShape{Status: http.StatusOK, Response: mergesAnswer{},
			Also: []core.RouteAnswer{{Status: http.StatusNotFound}, {Status: http.StatusBadGateway}, {Status: http.StatusServiceUnavailable}}},
		By:          core.CaseChoice{Value: "kind"},
		Cases:       cases,
		RefusalForm: core.RefusalProblem,
	}
})
