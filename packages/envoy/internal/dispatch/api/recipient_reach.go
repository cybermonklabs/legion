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
}

func (s *server) readReachFacts(ctx context.Context, sessionID string) (recipientReach, error) {
	if s.deps.Envoy == nil {
		return recipientReach{}, envoy.ErrUnavailable
	}
	registration, err := s.deps.Envoy.SessionReach(ctx, sessionID)
	return recipientReach{registration: registration}, err
}

func followerReachUnproved(err error) bool {
	return errors.Is(err, envoy.ErrNotFound) || errors.Is(err, envoy.ErrUnavailable) || errors.Is(err, envoy.ErrRefilling)
}

func (s *server) checkRecipientReach(ctx context.Context, q queryer, viewer model.Viewer, recipient recipientReach, targetRole string) (bool, error) {
	var controllers map[string][]string
	if len(recipient.registration.Roles) != 0 || targetRole != "" {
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
	if !roleReachedBy(viewer, targetRole, controllers) {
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
	facts, err := s.readSessionReachFacts(ctx, sessions)
	if err != nil {
		return nil, err
	}
	return hiddenSessionsFromReachFacts(ctx, q, facts, viewer)
}

type sessionReachFact struct {
	sessionID string
	recipientReach
}

func (s *server) readSessionReachFacts(ctx context.Context, sessions []string) ([]sessionReachFact, error) {
	ids := slices.Compact(slices.Sorted(slices.Values(sessions)))
	facts := make([]sessionReachFact, len(ids))
	var group errgroup.Group
	group.SetLimit(broadcastResolveConcurrency)
	for i, id := range ids {
		group.Go(func() error {
			facts[i].sessionID = id
			recipient, err := s.readReachFacts(ctx, id)
			if followerReachUnproved(err) {
				return nil
			}
			facts[i].recipientReach = recipient
			return err
		})
	}
	if err := group.Wait(); err != nil {
		return nil, err
	}
	return facts, nil
}

func hiddenSessionsFromReachFacts(ctx context.Context, q queryer, facts []sessionReachFact, viewer model.Viewer) (map[string]bool, error) {
	var controllers map[string][]string
	for _, fact := range facts {
		if len(fact.registration.Roles) != 0 {
			var err error
			controllers, err = legion.ReadControllerRoles(ctx, q)
			if err != nil {
				return nil, err
			}
			break
		}
	}
	hidden := make(map[string]bool)
	for _, fact := range facts {
		if !fact.reachedBy(viewer, "", controllers) {
			hidden[fact.sessionID] = true
		}
	}
	return hidden, nil
}
