package issues

import (
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"

	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

var (
	handoffInputRefusal = apicode.Refusal{Condition: apicode.HandoffInputInvalid, Code: apicode.HandoffInput}
)

var v2HandoffList = routing.ListBounds{}

type issueHandoffsV2Query struct {
	core.PageQuery `dispatch:"private"`
	Phase          string            `query:"phase"`
	Include        []string          `query:"include,comma" enum:"body" renders:"body"`
	Sort           routing.QuerySort `query:"sort" enum:"created_at,version" default:"-created_at"`
}

type handoffV2 struct {
	model.HandoffSummary
	Body       *string                             `json:"body,omitempty"`
	FieldTrees map[string]displaymodel.DisplayTree `json:"field_trees,omitempty"`
}

type CreateHandoffV2Input struct {
	Actor       *model.Actor `json:"actor"`
	Phase       string       `json:"phase" required:"true"`
	Body        *string      `json:"body" required:"true"`
	StepSession *string      `json:"step_session"`
}

type CreateHandoffOnIssueInput struct {
	Issue string `json:"issue" required:"true"`
	CreateHandoffV2Input
}

func handoffListOrder(sort routing.QuerySort) string {
	switch {
	case sort.Field == "version" && sort.Descending:
		return "version desc, created_at desc, phase"
	case sort.Field == "version":
		return "version, created_at, phase"
	case sort.Descending:
		return "created_at desc, phase, version desc"
	}
	return "created_at, phase, version"
}

func (s *Server) listIssueHandoffsV2(w http.ResponseWriter, r *http.Request) {
	query := core.V2Query[issueHandoffsV2Query](r)
	key := r.PathValue("key")
	if !s.RequireIssueV2(w, r, key) {
		return
	}
	kept, err := handoffsOf(key, query.Phase, apicode.HandoffInput)
	if err != nil {
		writeHandoffPhaseError(w, r, query.Phase)
		return
	}
	kept.Order, kept.Limit, kept.Offset, kept.Body = handoffListOrder(query.Sort), query.Limit, query.Offset, slices.Contains(query.Include, "body")
	handoffs, total, err := s.readHandoffs(r.Context(), kept)
	if err != nil {
		s.WriteHandlerError(w, r, core.IssueNotFoundOf(err, key))
		return
	}
	if kept.Body && texttrees.Wanted(r) {
		texttrees.ShapeBuilt(true, func(reader *texttrees.Reader) {
			for index := range handoffs {
				documentkit.ShapeHandoffBody(reader, *handoffs[index].Body, &handoffs[index].FieldTrees)
			}
		})
	}
	routing.WriteJSON(w, http.StatusOK, core.NewPage(handoffs, total, query.PageQuery))
}

func (s *Server) createIssueHandoffV2(w http.ResponseWriter, r *http.Request) {
	actor, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	if !s.RequireIssueV2(w, r, r.PathValue("key")) {
		return
	}
	input := core.V2Body[CreateHandoffV2Input](r)
	if err := HandoffPhaseRefusal(input.Phase, apicode.HandoffInput); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.recordHandoffInput(w, r, actor, input.Phase, createHandoffInput{Actor: input.Actor, Body: input.Body, StepSession: input.StepSession})
}
