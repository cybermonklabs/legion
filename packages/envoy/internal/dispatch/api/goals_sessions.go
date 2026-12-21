package api

import (
	"context"
	"net/http"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type sessionGoal struct {
	Goal     model.Goal `json:"goal"`
	Relation string     `json:"relation" enum:"holder,item_holder"`
	ItemIDs  []string   `json:"item_ids" nullable:"false"`
}

type sessionGoalsAnswer struct {
	Goals []sessionGoal `json:"goals" nullable:"false"`
}

func (s *server) getSessionGoals(w http.ResponseWriter, r *http.Request) {
	_, viewer, ok := s.actingViewer(w, r)
	if !ok {
		return
	}
	session := r.PathValue("id")
	if !validGoalSession(session) {
		writeError(w, r, apicode.GoalInput, "the path must name a session ID")
		return
	}
	rows, err := s.deps.Store.Pool.Query(r.Context(), `
		with held_items as (
			select issue_key, array_agg(item_id::text order by block_id) as ids
			from plan_owner_items where holder_session = $1 and holder_session <> '' and archived_at is null
			group by issue_key
		), related as (
			select issue_key from held_items
			union select issue_key from dispatch_goals where holder_kind = 'session' and holder_session = $1 and ended_at is null
			union select issue_key from issue_role_holders where role = 'architect' and session = $1
		)
		select `+goalColumns+`, i.project_key, coalesce(held_items.ids, '{}')
		`+goalFrom+`
		join related on related.issue_key = g.issue_key
		left join held_items on held_items.issue_key = g.issue_key
		where g.ended_at is null order by g.issue_key`, session)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer rows.Close()
	answer := sessionGoalsAnswer{Goals: []sessionGoal{}}
	for rows.Next() {
		var project string
		var itemIDs []string
		goal, err := scanGoal(rows, &project, &itemIDs)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if !viewerReads(viewer, project) {
			continue
		}
		relation := "holder"
		if goal.Holder.SessionID == nil || *goal.Holder.SessionID != session {
			if len(itemIDs) == 0 {
				continue
			}
			relation = "item_holder"
		}
		answer.Goals = append(answer.Goals, sessionGoal{Goal: goal, Relation: relation, ItemIDs: itemIDs})
	}
	if err := rows.Err(); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, answer)
}

func (s *server) projectOfGoal(ctx context.Context, q queryer, r *http.Request) (string, bool, error) {
	id, err := uuid.Parse(r.PathValue("goal_id"))
	if err != nil {
		return "", false, nil
	}
	return scanProjectKey(q.QueryRow(ctx, `select i.project_key, p.visibility = 'private'
		from dispatch_goals g join issues i on i.key = g.issue_key join projects p on p.key = i.project_key
		where g.goal_id = $1`, id.String()))
}
