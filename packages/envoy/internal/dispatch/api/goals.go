package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

type goalAnswer struct {
	Goal *model.Goal `json:"goal"`
}

type goalStartInput struct {
	SessionID *string `json:"session_id,omitempty"`
}

type goalStopQuery struct {
	GoalID string `query:"goal_id" required:"true"`
}

type goalLocalEndInput struct {
	SessionID  string `json:"session_id"`
	Kind       string `json:"kind" enum:"complete,drop"`
	HostGoalID string `json:"host_goal_id"`
}

func (s *server) getIssueGoal(w http.ResponseWriter, r *http.Request) {
	issue := r.PathValue("key")
	if !s.readsProjectOf(w, r, s.projectOfIssue, errorf(apicode.IssueNotFound, "no issue %s", issue)) {
		return
	}
	goal, err := readActiveGoal(r.Context(), s.deps.Store.Pool, issue)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, goalAnswer{Goal: goal})
}

func (s *server) putIssueGoal(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	input := v2Body[goalStartInput](r)
	s.writeGoalAnswer(w, r, func(ctx context.Context, tx pgx.Tx) (*model.Goal, []model.Event, error) {
		return s.startOrMoveGoal(ctx, tx, r.PathValue("key"), input.SessionID, actor)
	})
}

func (s *server) deleteIssueGoal(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	goalID, err := uuid.Parse(v2Query[goalStopQuery](r).GoalID)
	if err != nil {
		writeError(w, r, apicode.GoalInput, "goal_id must identify the goal this stop is for")
		return
	}
	s.writeGoalAnswer(w, r, func(ctx context.Context, tx pgx.Tx) (*model.Goal, []model.Event, error) {
		return s.stopIssueGoal(ctx, tx, r.PathValue("key"), goalID.String(), actor)
	})
}

func (s *server) writeGoalAnswer(w http.ResponseWriter, r *http.Request, write func(context.Context, pgx.Tx) (*model.Goal, []model.Event, error)) {
	ctx, issue := r.Context(), r.PathValue("key")
	if !s.readsProjectOf(w, r, s.projectOfIssue, errorf(apicode.IssueNotFound, "no issue %s", issue)) {
		return
	}
	tx, err := s.begin(ctx)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	if _, err := s.lockIssue(ctx, tx, issue); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	goal, events, err := write(ctx, tx)
	if err == nil {
		err = tx.Commit(ctx)
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.publish(ctx, events...)
	WriteJSON(w, http.StatusOK, goalAnswer{Goal: goal})
}

func (s *server) startOrMoveGoal(ctx context.Context, tx pgx.Tx, issue string, session *string, actor model.Actor) (*model.Goal, []model.Event, error) {
	managed, err := store.IsLegionManaged(ctx, tx, issue)
	if err != nil {
		return nil, nil, err
	}
	kind := goalSessionHolder
	if managed {
		kind = goalArchitectHolder
		architect, err := goalArchitect(ctx, tx, issue)
		if err != nil {
			return nil, nil, err
		}
		if architect == nil {
			return nil, nil, errorf(apicode.GoalNoArchitect, "the issue has no architect role holder")
		}
		if session != nil && *session != *architect {
			return nil, nil, errorf(apicode.GoalHolderForbidden, "the goal on this issue belongs to its architect")
		}
		session = nil
	} else if session == nil || !validGoalSession(*session) {
		return nil, nil, errorf(apicode.GoalInput, "start a goal by naming one session_id")
	}
	var status string
	if err := tx.QueryRow(ctx, `select status from issues where key = $1`, issue).Scan(&status); err != nil {
		return nil, nil, err
	}
	if status == "done" {
		return nil, nil, errorf(apicode.IssueClosed, "the issue is closed")
	}
	active, err := readActiveGoal(ctx, tx, issue)
	if err != nil {
		return nil, nil, err
	}
	at := goalTime(s)
	if active == nil {
		active, err = createGoalRow(ctx, tx, issue, kind, session, actor, at)
		if err != nil {
			return nil, nil, err
		}
		ev, err := s.appendEvent(ctx, tx, startedGoalEvent(active, at))
		if err != nil {
			return nil, nil, err
		}
		written := []model.Event{ev}
		if !managed {
			items, err := goalItems(ctx, tx, issue)
			if err != nil {
				return nil, nil, err
			}
			ended, err := s.endGoalIfItemsClosed(ctx, tx, active, items)
			if err != nil {
				return nil, nil, err
			}
			if ended != nil {
				written = append(written, *ended)
			}
		}
		return active, written, nil
	}
	from := active.Holder
	if kind == goalArchitectHolder {
		if from.Kind == kind {
			return active, nil, nil
		}
		if _, err := tx.Exec(ctx, `update dispatch_goals set holder_kind = 'architect_role', holder_session = null where goal_id = $1`, active.ID); err != nil {
			return nil, nil, err
		}
		active, err = readActiveGoal(ctx, tx, issue)
	} else {
		if from.Kind == kind && from.SessionID != nil && *from.SessionID == *session {
			return active, nil, nil
		}
		err = moveGoalRow(ctx, tx, active, *session)
	}
	if err != nil {
		return nil, nil, err
	}
	ev := issueOwner(issue).event("goal.moved", actor, model.GoalMoved{
		GoalEvent: model.GoalEvent{ID: active.ID, Issue: issue, At: at}, From: from, To: active.Holder,
	})
	if managed {
		// Binding the running issue to its architect is a grant, not a wake.
		ev = startedGoalEvent(active, at)
		ev.Actor = actor
	}
	appended, err := s.appendEvent(ctx, tx, ev)
	return active, []model.Event{appended}, err
}

func (s *server) stopIssueGoal(ctx context.Context, tx pgx.Tx, issue, id string, actor model.Actor) (*model.Goal, []model.Event, error) {
	goal, err := readLatestGoal(ctx, tx, issue)
	if err != nil {
		return nil, nil, err
	}
	if goal == nil || goal.ID != id {
		return nil, nil, errorf(apicode.GoalChanged, "the issue no longer holds the goal named by this stop")
	}
	if goal.EndedAt != nil {
		return goal, nil, nil
	}
	items, err := goalItems(ctx, tx, issue)
	if err != nil {
		return nil, nil, err
	}
	at, open := goalTime(s), openGoalItemIDs(items)
	if err := endGoalRow(ctx, tx, goal, goalPersonStopped, at, open); err != nil {
		return nil, nil, err
	}
	ev, err := s.appendEvent(ctx, tx, stoppedGoalEvent(goal, at, actor, open))
	return goal, []model.Event{ev}, err
}

func validGoalSession(session string) bool {
	return session != "" && len(session) <= maxRoleHolderSessionBytes && text.IsSessionID(session)
}

func goalTime(s *server) time.Time { return s.clock().Now().UTC().Truncate(time.Microsecond) }

func startedGoalEvent(g *model.Goal, at time.Time) model.Event {
	return issueOwner(g.Issue).event("goal.started", g.StartedBy, model.GoalStarted{
		GoalEvent: model.GoalEvent{ID: g.ID, Issue: g.Issue, At: at}, Holder: g.Holder, Objective: g.Objective,
	})
}

func stoppedGoalEvent(g *model.Goal, at time.Time, by model.Actor, open []string) model.Event {
	return issueOwner(g.Issue).event("goal.stopped", by, model.GoalStopped{
		GoalEvent: model.GoalEvent{ID: g.ID, Issue: g.Issue, At: at}, StoppedBy: by.Recorded(), OpenItemIDs: open,
	})
}

func endedGoalEvent(g *model.Goal, at time.Time, reason string, open []string) model.Event {
	return issueOwner(g.Issue).event("goal.ended", model.Actor{Kind: "system", ID: "dispatch"}, model.GoalEnded{
		GoalEvent: model.GoalEvent{ID: g.ID, Issue: g.Issue, At: at}, EndReason: reason, OpenItemIDs: open,
	})
}

func (s *server) recordGoalLocalEnd(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireActor(w, r, nil); !ok {
		return
	}
	input := v2Body[goalLocalEndInput](r)
	id, err := uuid.Parse(r.PathValue("goal_id"))
	if err != nil || !validGoalSession(input.SessionID) || strings.TrimSpace(input.HostGoalID) == "" || len(input.HostGoalID) > maxRoleHolderSessionBytes || (input.Kind != "drop" && input.Kind != "complete") {
		writeError(w, r, apicode.GoalInput, "a local end needs a goal ID, session, host goal ID, and kind complete or drop")
		return
	}
	session, proved := s.callerSession(r)
	if !proved || session != input.SessionID {
		writeError(w, r, apicode.GoalHolderForbidden, "only the goal holder can report its local goal ended")
		return
	}
	if !s.readsProjectOf(w, r, s.projectOfGoal, errorf(apicode.GoalNotFound, "the goal does not exist")) {
		return
	}
	ctx := r.Context()
	tx, err := s.begin(ctx)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	end, err := s.writeLocalEnd(ctx, tx, id.String(), input)
	if err == nil {
		err = tx.Commit(ctx)
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, end)
}

func (s *server) writeLocalEnd(ctx context.Context, tx pgx.Tx, goalID string, input goalLocalEndInput) (model.GoalLocalEnd, error) {
	end := model.GoalLocalEnd{GoalID: goalID, SessionID: input.SessionID, Kind: input.Kind, HostGoalID: input.HostGoalID}
	var issue string
	if err := tx.QueryRow(ctx, `select issue_key from dispatch_goals where goal_id = $1`, goalID).Scan(&issue); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return end, errorf(apicode.GoalNotFound, "the goal does not exist")
		}
		return end, err
	}
	if _, err := s.lockIssue(ctx, tx, issue); err != nil {
		return end, err
	}
	err := tx.QueryRow(ctx, `select recorded_at from dispatch_goal_local_ends
		where goal_id = $1 and session_id = $2 and host_goal_id = $3 and kind = $4`, goalID, input.SessionID, input.HostGoalID, input.Kind).Scan(&end.RecordedAt)
	if err == nil {
		return end, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return end, fmt.Errorf("read the local end: %w", err)
	}
	goal, err := readActiveGoal(ctx, tx, issue)
	if err != nil {
		return end, err
	}
	if goal == nil || goal.ID != goalID || goal.Holder.SessionID == nil || *goal.Holder.SessionID != input.SessionID {
		return end, errorf(apicode.GoalHolderForbidden, "only the goal holder can report its local goal ended")
	}
	end.RecordedAt = goalTime(s)
	_, err = tx.Exec(ctx, `insert into dispatch_goal_local_ends (goal_id, session_id, host_goal_id, kind, recorded_at)
		values ($1, $2, $3, $4, $5)`, goalID, input.SessionID, input.HostGoalID, input.Kind, end.RecordedAt)
	return end, err
}
