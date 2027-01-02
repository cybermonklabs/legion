package core

import (
	"context"
	"maps"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// SessionHidden tells which of ids the caller of ctx does not see. A caller sees itself, and one whose request
// holds no viewer sees each.
func (s *Server) SessionHidden(ctx context.Context, q Queryer, ids []string) (func(id string) bool, error) {
	viewer, held := ViewerFrom(ctx)
	if !held {
		return func(string) bool { return false }, nil
	}
	seen, err := s.ProjectVisibleSessions(ctx, q, ids, viewer)
	if err != nil {
		return nil, err
	}
	return func(id string) bool { return !seen[id] && (id == "" || id != viewer.Session) }, nil
}

func (s *Server) SeenSessionTitles(ctx context.Context, q Queryer, ids []string) (map[string]string, error) {
	hidden, err := s.SessionHidden(ctx, q, ids)
	if err != nil {
		return nil, err
	}
	return JudgedSessionTitles(ctx, q, slices.DeleteFunc(slices.Clone(ids), hidden))
}

// JudgedSessionTitles reads the titles of agents that the server has already found the reader to see. It reads as the tables'
// owner, because the policy of session_titles would look for every agent that is hidden from the reader once more.
func JudgedSessionTitles(ctx context.Context, q store.Queryer, seen []string) (titles map[string]string, err error) {
	err = store.AsOwnerIn(ctx, q, store.OwnerReadsAccess, func(q store.Queryer) error {
		titles, err = delivery.ResolveSessionTitles(ctx, q, seen)
		return err
	})
	return titles, err
}

// QueueSeenSessionTitles reads in b, which its caller sends on tx, what SeenSessionTitles answers. The map is filled when b runs.
func (s *Server) QueueSeenSessionTitles(ctx context.Context, tx pgx.Tx, b *pgx.Batch, ids []string) (titles map[string]string, err error) {
	viewer, held := ViewerFrom(ctx)
	err = store.QueueReadAsOwner(ctx, tx, b, store.OwnerReadsAccess, func(b *pgx.Batch) {
		titles = delivery.QueueSessionTitles(b, ids)
		if held && !access.SeesEveryRow(viewer) && len(ids) != 0 {
			access.QueueSeenSessions(b, ids, viewer, func(seen map[string]bool) {
				maps.DeleteFunc(titles, func(id, _ string) bool { return !seen[id] && id != viewer.Session })
			})
		}
	})
	return titles, err
}

// HiddenAgents tells which of agents viewer does not see: each that names a project hidden from
// viewer, and by one question for all the others each that viewer does not see (ProjectVisibleSessions),
// since an agent can work in more projects than the one it names. Where the question fails, it hides all that it
// asked for and answers the failure too.
func (s *Server) HiddenAgents(ctx context.Context, viewer model.Viewer, agents []contracts.DispatchWorkflowActor) (func(contracts.DispatchWorkflowActor) bool, error) {
	seen, err := s.ProjectVisibleSessions(ctx, s.Database(), AgentsToAskFor(viewer, agents), viewer)
	return AgentsHiddenFrom(viewer, seen), err
}

func (s *Server) WarnOriginsUnread(ctx context.Context, err error) {
	s.Log().WarnContext(ctx, "dispatch: the origins of agents are left out, since it could not be read which of them the reader sees",
		append([]any{"operation", RouteName(ctx)}, apirefusal.LogFields(err)...)...)
}
