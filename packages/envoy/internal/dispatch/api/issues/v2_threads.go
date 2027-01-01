package issues

import (
	"context"
	"fmt"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/documentkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/legionkit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/texttrees"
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
	if query.Phase != "" && !handoffPhasePattern.MatchString(query.Phase) {
		writeHandoffPhaseError(w, r, query.Phase)
		return
	}
	withBody := slices.Contains(query.Include, "body")
	handoffs, total, err := s.readHandoffPage(r.Context(), key, query, withBody)
	if err != nil {
		s.WriteHandlerError(w, r, core.IssueNotFoundOf(err, key))
		return
	}
	if withBody && texttrees.Wanted(r) {
		texttrees.ShapeBuilt(true, func(reader *texttrees.Reader) {
			for index := range handoffs {
				documentkit.ShapeHandoffBody(reader, *handoffs[index].Body, &handoffs[index].FieldTrees)
			}
		})
	}
	routing.WriteJSON(w, http.StatusOK, core.NewPage(handoffs, total, query.PageQuery))
}

func (s *Server) readHandoffPage(ctx context.Context, key string, query issueHandoffsV2Query, withBody bool) ([]handoffV2, int, error) {
	var total int
	var handoffs []handoffV2
	columns := legionkit.HandoffColumns
	if withBody {
		columns += ", body"
	}
	err := legionkit.Of(s.Server).InReadSnapshot(ctx, func(tx pgx.Tx) error {
		ctx, _, err := core.SnapshotViewerOf(ctx, tx)
		if err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `
			select count(*) from handoffs where issue_key = $1 and ($2 = '' or phase = $2)
		`, key, query.Phase).Scan(&total); err != nil {
			return fmt.Errorf("count the issue's handoffs: %w", err)
		}
		rows, err := tx.Query(ctx, `
			select `+columns+`
			from handoffs
			where issue_key = $1 and ($2 = '' or phase = $2)
			order by `+handoffListOrder(query.Sort)+`
			limit $3 offset $4
		`, key, query.Phase, query.Limit, query.Offset)
		if err != nil {
			return err
		}
		handoffs, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (handoffV2, error) {
			if !withBody {
				summary, err := legionkit.ScanHandoff(row)
				return handoffV2{HandoffSummary: summary}, err
			}
			var body string
			summary, err := legionkit.ScanHandoff(row, &body)
			return handoffV2{HandoffSummary: summary, Body: &body}, err
		})
		if err != nil {
			return err
		}
		summaries := make([]*model.HandoffSummary, len(handoffs))
		for i := range handoffs {
			summaries[i] = &handoffs[i].HandoffSummary
		}
		return core.ProjectHandoffIdentities(ctx, tx, key, summaries)
	})
	return handoffs, total, err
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
	if err := HandoffPhaseRefusal(input.Phase); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.recordHandoffInput(w, r, actor, input.Phase, createHandoffInput{Actor: input.Actor, Body: input.Body, StepSession: input.StepSession})
}
