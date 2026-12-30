package core

import (
	"context"
	"log/slog"
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

const legionFenceRaiseMessage = "dispatch: a raise of a Legion fence"

const raiseOutcomeRefused = "refused"

// JudgedRaise counts and logs one raise of project's Legion fence by its outcome.
func (s *Server) JudgedRaise(project, outcome string, attrs ...any) {
	s.LegionFenceRaises.Inc([2]string{"outcome", outcome})
	slog.Info(legionFenceRaiseMessage, append([]any{"project", project, "outcome", outcome}, attrs...)...)
}

// DaemonSessionProject is the project whose Legion daemon actor's credential proves the session
// of, and whether it proves one.
func DaemonSessionProject(actor model.Actor) (string, bool) {
	if !CredentialProvesSession(actor) {
		return "", false
	}
	return strings.CutPrefix(actor.ID, LegionDaemonSessionPrefix)
}

type fencedWriteKey struct{}

type fencedWrite struct {
	project string
	epoch   int64
}

// WithFencedWrite marks ctx as a write that the fence of project let through at epoch.
func WithFencedWrite(ctx context.Context, project string, epoch int64) context.Context {
	return context.WithValue(ctx, fencedWriteKey{}, fencedWrite{project: project, epoch: epoch})
}

func staleAtOwnEpoch(r *http.Request, stale *legion.StaleEpochError) bool {
	if r == nil {
		return false
	}
	own, ok := r.Context().Value(fencedWriteKey{}).(fencedWrite)
	return ok && own.project == stale.Project && own.epoch == stale.Epoch
}

func refusesFenceRaiser(_ *Server, r *http.Request, actor model.Actor, _ bool) bool {
	project, daemon := DaemonSessionProject(actor)
	return !daemon || project != r.PathValue(CallerKindFactsOf(routing.CallerFenceRaiser).Path) ||
		!actor.Credential.Holds(model.ScopeLegionStatus) || actor.Credential.Holds(model.ScopePerson)
}

func (s *Server) refuseFenceRaiser(w http.ResponseWriter, r *http.Request, rule routing.Caller) {
	actor, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	project := r.PathValue(CallerKindFactsOf(rule.Kind).Path)
	s.JudgedRaise(project, raiseOutcomeRefused, "caller", actor.ID, "code", CallerRuleRefusalCode(rule).Name())
	WriteError(w, r, CallerRuleRefusalCode(rule), "only the Legion daemon of "+project+" raises its fence: a credential that proves the session "+
		LegionDaemonSessionPrefix+project+", holds the "+model.ScopeLegionStatus+" scope and does not hold "+model.ScopePerson+
		"; the fence stays as it stood")
}
