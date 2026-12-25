package api

import (
	"context"
	"errors"
	"net/http"
	"slices"

	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/listenerwire"
)

type recipientReach struct {
	registration listenerwire.SessionReach
	claimRole    string
}

func (s *server) readReachFacts(ctx context.Context, sessionID string) (recipientReach, error) {
	if s.deps.Envoy == nil {
		return recipientReach{}, envoy.ErrUnavailable
	}
	registration, err := s.deps.Envoy.SessionReach(ctx, sessionID)
	if err != nil {
		return recipientReach{}, err
	}
	claim, err := s.followerRegistryRole(ctx, sessionID)
	if err != nil {
		return recipientReach{}, err
	}
	return recipientReach{registration: registration, claimRole: claim}, nil
}

func followerReachUnproved(err error) bool {
	return errors.Is(err, envoy.ErrNotFound) || errors.Is(err, envoy.ErrUnavailable) || errors.Is(err, envoy.ErrRefilling)
}

func (s *server) checkRecipientReach(ctx context.Context, q queryer, viewer model.Viewer, recipient recipientReach, targetRole string) (bool, error) {
	var controllers map[string][]string
	if len(recipient.registration.Roles) != 0 || recipient.claimRole != "" || targetRole != "" {
		var err error
		controllers, err = legion.ReadControllerRoles(ctx, q)
		if err != nil {
			return false, err
		}
	}
	return recipient.reachedBy(viewer, targetRole, controllers), nil
}

func (recipient recipientReach) reachedBy(viewer model.Viewer, targetRole string, controllers map[string][]string) bool {
	if recipient.registration.SessionID == "" || recipient.registration.Revision == "" || recipient.registration.Projects == nil {
		return false
	}
	for _, project := range recipient.registration.Projects {
		if project == "" || !viewerReads(viewer, project) {
			return false
		}
	}
	if !roleReachedBy(viewer, targetRole, controllers) || !roleReachedBy(viewer, recipient.claimRole, controllers) {
		return false
	}
	for _, role := range recipient.registration.Roles {
		if role == "" || !roleReachedBy(viewer, role, controllers) {
			return false
		}
	}
	return true
}

func roleReachedBy(viewer model.Viewer, role string, controllers map[string][]string) bool {
	if role == "" {
		return true
	}
	claim, err := contracts.RoleClaimOf(role)
	if err != nil {
		return false
	}
	for _, project := range [...]string{claim.Project, claim.IssueProject} {
		if project != "" && project != contracts.NoProject && !viewerReads(viewer, project) {
			return false
		}
	}
	for _, project := range controllers[claim.Role] {
		if !viewerReads(viewer, project) {
			return false
		}
	}
	return true
}

func (s *server) followerMutationReach(r *http.Request, sessionID string) (func(queryer) (bool, error), error) {
	ctx := asof.WithoutCut(r.Context())
	actor, _, err := s.optionalActor(r.WithContext(accesslog.Detached(ctx)))
	if err != nil {
		return nil, err
	}
	recipient, err := s.readReachFacts(ctx, sessionID)
	if followerReachUnproved(err) {
		return func(queryer) (bool, error) { return false, nil }, nil
	}
	if err != nil {
		return nil, err
	}
	return func(q queryer) (bool, error) {
		viewer, err := access.Resolve(ctx, q, actor)
		if err != nil {
			return false, err
		}
		return s.checkRecipientReach(ctx, q, viewer, recipient, "")
	}, nil
}

func (s *server) hiddenSessionsOf(ctx context.Context, sessions []string, view func(context.Context) (model.Viewer, error)) (map[string]bool, error) {
	if len(sessions) == 0 {
		return nil, nil
	}
	ctx = asof.WithoutCut(ctx)
	viewer, err := view(ctx)
	if err != nil {
		return nil, err
	}
	return s.hiddenSessionsWithViewer(ctx, s.deps.Store.Pool, sessions, viewer)
}

func (s *server) hiddenSessionsWithViewer(ctx context.Context, q queryer, sessions []string, viewer model.Viewer) (map[string]bool, error) {
	ids := slices.Compact(slices.Sorted(slices.Values(sessions)))
	facts := make([]recipientReach, len(ids))
	var group errgroup.Group
	group.SetLimit(broadcastResolveConcurrency)
	for i, id := range ids {
		group.Go(func() error {
			recipient, err := s.readReachFacts(ctx, id)
			if followerReachUnproved(err) {
				return nil
			}
			facts[i] = recipient
			return err
		})
	}
	if err := group.Wait(); err != nil {
		return nil, err
	}
	var controllers map[string][]string
	for _, fact := range facts {
		if len(fact.registration.Roles) != 0 || fact.claimRole != "" {
			var err error
			controllers, err = legion.ReadControllerRoles(ctx, q)
			if err != nil {
				return nil, err
			}
			break
		}
	}
	hidden := make(map[string]bool)
	for i, id := range ids {
		if !facts[i].reachedBy(viewer, "", controllers) {
			hidden[id] = true
		}
	}
	return hidden, nil
}
