package api

import (
	"context"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/model"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (s *server) readQuestionMap(ctx context.Context, q store.Queryer, viewer model.Viewer, who model.Actor, kind, id string) (core.ReferenceQuestions, error) {
	scope, mapMeta, err := s.sourceQuestionMapIn(ctx, q, viewer, who, kind, id)
	if err != nil {
		return core.ReferenceQuestions{}, err
	}
	return core.AnswerQuestionMap(kind, id, scope, mapMeta)
}

func (s *server) sourceQuestionMapIn(ctx context.Context, q store.Queryer, viewer model.Viewer, who model.Actor, kind, id string) (refs.ScopeMeta, refs.QuestionMapMeta, error) {
	hooks := s.QuestionMapHooks
	var scope refs.ScopeMeta
	if kind == "artifact" {
		parsed, err := uuid.Parse(id)
		if err != nil {
			return refs.ScopeMeta{}, refs.QuestionMapMeta{}, nil
		}
		scope.Document = parsed.String()
	} else {
		var err error
		if scope, err = refs.ScopeOf(ctx, q, who, kind, id); err != nil || scope.Document == "" {
			return scope, refs.QuestionMapMeta{}, err
		}
		if hooks != nil && hooks.AfterScope != nil {
			hooks.AfterScope()
		}
	}
	mapMeta, err := refs.QuestionMap(ctx, q, who, scope.Document, s.QuestionBlocksCache)
	if err != nil {
		return refs.ScopeMeta{}, refs.QuestionMapMeta{}, err
	}
	if mapMeta.HasPendingCopies() {
		if hooks != nil && hooks.BeforeCopy != nil {
			hooks.BeforeCopy()
		}
		if mapMeta, err = refs.QuestionMapCopies(ctx, q, who, mapMeta); err != nil {
			return refs.ScopeMeta{}, refs.QuestionMapMeta{}, err
		}
	}
	scope, mapMeta = core.HoldQuestionMapTo(viewer, kind, scope, mapMeta)
	return scope, mapMeta, nil
}
