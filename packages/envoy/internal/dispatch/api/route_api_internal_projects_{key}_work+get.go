package api

import (
	"cmp"
	"net/http"
	"slices"

	wire "github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/api/legion"
	legionstate "github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type projectWorkQuery struct {
	Include string `query:"include" enum:"held_tasks,admission_block" description:"Answer this part beside the order, to the part's own readers."`
}

type projectWorkAnswer struct {
	wire.ProjectWork
	HeldTasks      []report.OutsideTaskGrant   `json:"held_tasks,omitzero" nullable:"false" description:"With include=held_tasks: the tasks of other projects' issues that a team of this project holds."`
	AdmissionBlock *legionstate.AdmissionBlock `json:"admission_block,omitempty" description:"With include=admission_block: the newest admission block of the project's daemon. admission and observed_at are null where Dispatch stored none."`
}

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/projects/{key}/work", Versions: routing.OnlyInternal,
		Internal: core.InternalAddress{Programs: []core.Program{core.LegionDaemon, core.RankReaders}},
		Description: "Read the order in which the issues of the project start, from one snapshot. " + issues.DeliveryRankRule +
			" Where a cycle or too many dependencies leave no order that Dispatch can read, unread says why, and ranks holds each issue that is not done. " +
			"order lists them as they start, each with its rank: 1 is the highest. Of two at one rank, the one that has started comes first. " +
			"ranks.unread names the issues whose rank can not be read either. A caller that may not ask for ranks gets no ranks. " +
			"include=held_tasks adds the tasks of other projects' issues that the project's teams hold, and only the project's proven daemon may ask for it. " +
			"include=admission_block adds the newest admission block of the project's daemon, and only a caller that no project limits may ask for it.",
		Resource: "work", Kind: routing.KindReport,
		Query: projectWorkQuery{},
		Shape: core.RouteShape{Status: http.StatusOK, Response: projectWorkAnswer{}},
		By: core.CaseChoice{
			Fields: []string{"include"}, Names: []string{"order", "held_tasks", "admission_block"},
			Pick: func(_ *http.Request, sent *core.CaseFields, _ func() (model.Viewer, error)) (string, error) {
				return cmp.Or(sent.Text("include"), "order"), nil
			},
		},
		Cases: core.Cases{
			"order":           {Entry: issues.ProjectWorkRow(s)},
			"held_tasks":      {Entry: projectHeldTasksRow(s), Takes: []string{"include"}},
			"admission_block": {Entry: projectAdmissionBlockRow(s), Takes: []string{"include"}},
		},
	}
})

func projectHeldTasksRow(s *core.Server) core.RouteRow {
	held := &legion.Server{Server: s}
	return besideTheOrder(s, legion.OutsideTaskGrantsRow(s), "held-tasks", func(w http.ResponseWriter, r *http.Request, answer *projectWorkAnswer) (ok bool) {
		answer.HeldTasks, ok = held.ReadOutsideTaskGrants(w, r)
		return ok
	})
}

func projectAdmissionBlockRow(s *core.Server) core.RouteRow {
	blocks := &legion.Server{Server: s}
	return besideTheOrder(s, legion.ProjectAdmissionBlockRow(s), "admission-block", func(w http.ResponseWriter, r *http.Request, answer *projectWorkAnswer) (ok bool) {
		answer.AdmissionBlock, ok = blocks.ReadProjectAdmissionBlock(w, r)
		return ok
	})
}

func besideTheOrder(s *core.Server, part core.RouteRow, name string, read func(http.ResponseWriter, *http.Request, *projectWorkAnswer) bool) core.RouteRow {
	order, work := issues.ProjectWorkRow(s), &issues.Server{Server: s}
	part.Pattern, part.Resource, part.Kind = "/projects/{key}/work/"+name, name, routing.KindSingleton
	part.Shape = core.RouteShape{Status: http.StatusOK, Response: projectWorkAnswer{}}
	part.OwnerRules = append(slices.Clone(part.OwnerRules), order.OwnerRules...)
	part.FullMembersOnly = part.FullMembersOnly || order.FullMembersOnly
	for _, refusal := range order.Refusals {
		if !slices.Contains(part.Refusals, refusal) {
			part.Refusals = append(slices.Clone(part.Refusals), refusal)
		}
	}
	part.Handler = func(w http.ResponseWriter, r *http.Request) {
		var answer projectWorkAnswer
		if !read(w, r, &answer) {
			return
		}
		var ok bool
		if answer.ProjectWork, ok = work.ReadProjectWork(w, r); ok {
			routing.WriteJSON(w, http.StatusOK, answer)
		}
	}
	return part
}
