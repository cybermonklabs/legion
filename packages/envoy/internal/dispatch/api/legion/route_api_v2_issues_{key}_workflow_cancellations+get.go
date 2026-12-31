package legion

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

// planCancellationRecord is one task that one plan write cancelled. Reason is the reason the write
// gave for the task, and null where it gave none.
type planCancellationRecord struct {
	PlanID     string  `json:"plan_id" format:"uuid"`
	Source     string  `json:"source" enum:"default,owner"`
	Generation int64   `json:"generation"`
	Version    int64   `json:"version"`
	Task       string  `json:"task"`
	Reason     *string `json:"reason"`
}

type planCancellationHistory struct {
	Cancellations []planCancellationRecord `json:"cancellations" nullable:"false"`
}

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/workflow/cancellations", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI, Read: core.ReadNoHistory, NoSession: true,
		Description: "Read the task cancellations of one issue's plan writes: each task that the selection of a plan version removed, " +
			"also where a later plan restored the task. A plan write that replaces the slots of an earlier plan's tasks, as an owner's " +
			"first plan replaces the tasks of the default plan, records each slot it replaces. " +
			"Each row names the plan, source, generation, version and cancelled task, " +
			"and the reason the write gave for the task, null where it gave none. The version is zero for a default plan. " +
			"For a plan write made before Dispatch kept every cancellation (migration 20261231065703), only the tasks that the write " +
			"named in its cancellations are listed, each with its reason. " +
			"Rows are ordered by generation, source, version, plan ID and task.",
		Handler: (&Server{Server: s}).listPlanCancellationHistory, Resource: "plan-cancellations", Kind: core.KindSingletonForAPI,
		Shape:     core.RouteShape{Status: http.StatusOK, Response: planCancellationHistory{}},
		NoCommand: "program-only:task-workflow",
	}
})

// listPlanCancellationHistory reads each cancellation from workflow_task_cancellations, where the
// statement that cancels a slot keeps it (workflowstore.SyncTaskPlan), and no restore clears it.
// A cancellation that a write named in its cancellations, and that has no row there, is read from
// the write's saved answer: a write made before that table, or one that the release before made
// during a roll.
func (s *Server) listPlanCancellationHistory(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	if !s.RequireIssueV2(w, r, key) {
		return
	}
	rows, err := s.Deps.Store.Pool.Query(r.Context(), `
		select kept.plan_id::text as plan_id, kept.source, kept.generation, kept.plan_version, kept.task, kept.reason
		from workflow_task_cancellations kept
		where kept.issue_key = $1
		union all
		select saved.plan_id, saved.answer->>'source', (saved.answer->>'generation')::bigint, saved.plan_version,
		       cancellation.task, cancellation.reason
		from workflow_plan_cancellation_answers saved
		join workflow_nodes plan on (plan.kind, plan.id) = (saved.plan_kind, saved.plan_id)
		cross join lateral jsonb_to_recordset(saved.request_body->'cancellations') as cancellation(task text, reason text)
		where plan.attributes->>'issue' = $1
			and not exists (select from workflow_task_cancellations named
				where named.issue_key = $1 and named.plan_id::text = saved.plan_id and named.plan_version = saved.plan_version
					and named.task = cancellation.task)
		order by generation, source, plan_version, plan_id, task`, key)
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
