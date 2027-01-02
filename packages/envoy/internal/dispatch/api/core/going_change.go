package core

import (
	"context"
	"runtime/debug"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/goingkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (s *Server) PlansChanges() bool {
	return s.Deps.Decider != nil && (s.Deps.WritesChanges || s.Deps.WritesForTest())
}

func (s *Server) SurviveChange(doing, run string, then func()) {
	if recovered := recover(); recovered != nil {
		s.Log().Error("dispatch: "+doing+" panicked", "run", run, "panic", recovered, "stack", string(debug.Stack()))
		then()
	}
}

// GoingWriteStands takes the check of a write the command bar sends on a transaction of its own (goingkit.GoingWriteStands).
func (s *Server) GoingWriteStands(ctx context.Context) error {
	return goingkit.GoingWriteStands(ctx, s.Begin)
}

func noteRunReader(ctx context.Context, person model.Actor) {
	if person.Credential != nil && person.Credential.TokenID != "" {
		accesslog.NoteToken(ctx, accesslog.KindToken, person.ID, person.Credential.TokenID)
		return
	}
	accesslog.Note(ctx, accesslog.KindUser, person.ID)
}
