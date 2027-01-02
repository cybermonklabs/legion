package core

import (
	"bytes"
	"context"
	"io"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

func (s *Server) gateIssuePlan(route ApiRoute, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		caller, human, ok := s.AdmittedCaller(w, r)
		if !ok {
			return
		}
		var input PlanRecordInput
		if route.Decoded() {
			input = V2Body[PlanRecordInput](r)
		} else {
			if refusal := JsonContentTypeRefusal(r); refusal != nil {
				s.WriteHandlerError(w, r, refusal)
				return
			}
			data, err := ReadBounded(r, route.BodyLimit)
			if err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(data))
			body, err := ReadJSONBody(r, &input, route.BodyLimit.Bytes, BodyLimitRefusal(route.BodyLimit))
			if err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
			LogUndeclaredMembers(r, &input, body)
			r.Body = io.NopCloser(bytes.NewReader(data))
			r = r.WithContext(context.WithValue(r.Context(), AdmittedPlanBodyKey{}, input))
		}
		key := r.PathValue("key")
		if textEdit, taskForm := input.PlanForm(input.StoreTasks()); textEdit || taskForm {
			if err := s.admitTaskPlanWriter(r, key, input); err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
		} else {
			actor, _, err := s.ResolveRecordedActor(r, caller, human, input.Actor)
			if err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
			if !s.isIssueDaemon(r, actor, key) {
				s.RefuseCaller(w, r, route.Caller)
				return
			}
		}
		next(w, r)
	}
}

func (s *Server) admitTaskPlanWriter(r *http.Request, key string, input PlanRecordInput) error {
	writer, _, err := s.ResolveRequestWriter(r, input.Actor)
	if err != nil {
		return err
	}
	project := LegionProjectOf(key)
	if writer.ProvesProjectDaemon(project) {
		return nil
	}
	held, err := ReadTaskPlanHolder(r.Context(), s.Deps.Store.Pool, key)
	if err != nil {
		return err
	}
	if !held.Recorded {
		if allowed, err := architectSelectsUntakenPlan(r.Context(), s.Deps.Store.Pool, writer, key, project); allowed || err != nil {
			return err
		}
		return Errorf(apicode.StepWriter, "the issue's proven daemon, or its nearest current architect, selects its task plan")
	}
	return RequireTaskPlanSelection(r.Context(), s.Deps.Store.Pool, writer, key, project, input.PlanAttempt, input.ArchitectSession)
}
