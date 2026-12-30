package legion

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

type planCancellationRecord struct {
	PlanID     string `json:"plan_id" format:"uuid"`
	Source     string `json:"source" enum:"default,owner"`
	Generation int64  `json:"generation"`
	Version    int64  `json:"version"`
	core.PlanTaskCancellation
}

type planCancellationHistory struct {
	Cancellations []planCancellationRecord `json:"cancellations" nullable:"false"`
}

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/workflow/cancellations", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI, Read: core.ReadNoHistory, NoSession: true,
		Description: "Read the task cancellations recorded for one issue's plan writes, including reasons for tasks a later plan restored. " +
			"Each row names the plan, source, generation, version and cancelled task. The version is zero for a default plan. " +
			"Rows are ordered by generation, source, version, plan ID and task.",
		Handler: (&Server{Server: s}).listPlanCancellationHistory, Resource: "plan-cancellations", Kind: core.KindSingletonForAPI,
		Shape:     core.RouteShape{Status: http.StatusOK, Response: planCancellationHistory{}},
		NoCommand: "program-only:task-workflow",
	}
})

func (s *Server) listPlanCancellationHistory(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	if !s.RequireIssueV2(w, r, key) {
		return
	}
	rows, err := s.Deps.Store.Pool.Query(r.Context(), `
		select saved.plan_id, saved.answer->>'source' as source,
		       (saved.answer->>'generation')::bigint as generation, saved.plan_version,
		       cancellation.task, cancellation.reason
		from workflow_plan_cancellation_answers saved
		join workflow_nodes plan on (plan.kind, plan.id) = (saved.plan_kind, saved.plan_id)
		cross join lateral jsonb_to_recordset(saved.request_body->'cancellations') as cancellation(task text, reason text)
		where plan.attributes->>'issue' = $1
		order by generation, source, saved.plan_version, saved.plan_id, cancellation.task`, key)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer rows.Close()
	answer := planCancellationHistory{Cancellations: []planCancellationRecord{}}
	for rows.Next() {
		var record planCancellationRecord
		if err := rows.Scan(&record.PlanID, &record.Source, &record.Generation, &record.Version, &record.Task, &record.Reason); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		answer.Cancellations = append(answer.Cancellations, record)
	}
	if err := rows.Err(); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, answer)
}
