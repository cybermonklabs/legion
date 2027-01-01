package issues

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/priorities", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightOpenOnly,
		Read:  s.DeclaredRead("GET /api/v1/priorities"),
		Description: fmt.Sprintf("The live priorities, in rank order: id, title, description (markdown of any "+
			"length), owner, rank (its place in the one order), state live, and when and by whom it was made, each "+
			"beside the work that advances it (work): by_status, the open issues in each lifecycle status, claimed, "+
			"open_asks, closed_last_7_days and newest_event_at. The work under a priority is the issues that state the "+
			"relation and every issue below one of them. Beside the envelope it answers the faults: "+
			"work_under_no_priority, the open issues in flight (in_progress, testing, needs_review, "+
			"retro) that advance no live priority, and priority_work_parked, the open issues in "+
			"backlog or icebox whose own row names a live priority no issue above them carries (a child that only "+
			"inherits a priority, or restates one an issue above it carries, is no such fault), by_priority counting "+
			"each under every priority it so names; include=fault_issues adds to each its issues, the newest %d rows, each "+
			"carrying advances as the issue read does. empty is the sentence saying why the list is empty where no "+
			"priority is live. A priority belongs to no project, so any authenticated caller reads this; project=<key>, "+
			"repeatable, narrows the work counted and the faults to those projects and never the priorities "+
			"themselves. limit 0 to 200 (default 50) and offset; {items, total, limit, offset}, total the live "+
			"priorities. limit=0 answers no priority and, without include=fault_issues, the fault counts alone, with "+
			"no by_project and no by_priority: the counts the navigation rail reads through GET "+
			"/api/v1/priorities?summary=true.", priorityFaultRows),
		Going:    goingapi.Declared{Of: "/priorities/{id}", Noun: "priority", Label: "title"},
		Handler:  (&Server{Server: s}).listPrioritiesV2,
		Resource: "priorities", Kind: routing.KindCollection, Key: "{id}",
		CrossProject: true,
		Query:        prioritiesV2Query{},
		Shape:        core.RouteShape{Status: http.StatusOK, Response: prioritiesV2{}},
		List:         routing.ListBounds{Default: routing.DefaultListLimit, Max: routing.MaxListLimit, Counts: true},
		Refusals:     core.ListRefusals(),
		RefusalForm:  routing.RefusalProblem,
	}
})
