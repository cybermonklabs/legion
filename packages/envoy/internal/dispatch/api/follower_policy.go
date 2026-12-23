package api

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/legionclaim"
)

func (s *server) followerSessionReachAtWrite(ctx context.Context, viewer model.Viewer, own owner, sessionID string) (bool, error) {
	judgeRole, err := s.followerRoleJudge(ctx, viewer, own.IssueKey, own.ArtifactID)
	if err != nil || judgeRole == nil {
		return err == nil, err
	}
	// A write must not miss a live claim made after the roster was read.
	entry, reachErr := s.deps.Envoy.Session(ctx, sessionID)
	reached, err := checkFollowerLiveRoles(judgeRole, entry.Roles, reachErr)
	if errors.Is(err, envoy.ErrUnavailable) || errors.Is(err, envoy.ErrRefilling) {
		return false, nil
	}
	if err != nil || !reached {
		return false, err
	}
	token, err := s.followerRegistryRole(ctx, sessionID)
	if errors.Is(err, envoy.ErrUnavailable) || errors.Is(err, envoy.ErrRefilling) {
		// An unreadable registry must not reveal or remove a follow.
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return judgeRole(token)
}

func (s *server) writerJudge(ctx context.Context, actor model.Actor, issueKey, artifactID *string) func(model.Route) (bool, error) {
	roleJudge := sync.OnceValues(func() (func(string) (bool, error), error) {
		return s.followerRoleJudgeForWriter(ctx, actor, issueKey, artifactID)
	})
	return s.writerRouteJudge(ctx, actor, roleJudge)
}

// A delivery cannot trust a cached roster alone: a session may have taken a protected role in
// the meantime. Also consult its own short-lived record and the persistent Legion registry.
func (s *server) writerRouteJudge(
	ctx context.Context, actor model.Actor, roleJudge func() (func(string) (bool, error), error),
) func(model.Route) (bool, error) {
	rosterOf := sync.OnceValues(func() (routeRoster, error) {
		return s.readRouteRoster(ctx)
	})
	return func(route model.Route) (bool, error) {
		switch route.Kind {
		case "session":
			if s.deps.Envoy == nil || provedFollowerSelf(actor, route.ID) {
				return true, nil
			}
		case "role":
		default:
			return true, nil
		}
		judgeRole, err := roleJudge()
		if err != nil || judgeRole == nil {
			return err == nil, err
		}
		if route.Kind == "role" {
			return judgeRole(route.ID)
		}
		roster, err := rosterOf()
		if err != nil {
			return false, err
		}
		if !roster.answered {
			return false, roster.err
		}
		reached, err := s.followerSessionReached(ctx, judgeRole, route.ID, followerRosterRoles(roster, route.ID))
		if err != nil || !reached {
			return reached, err
		}
		roles, err := s.deps.Envoy.SessionRolesForReach(ctx, route.ID)
		return checkFollowerLiveRoles(judgeRole, roles, err)
	}
}

func checkFollowerLiveRoles(judgeRole func(string) (bool, error), roles []string, err error) (bool, error) {
	if errors.Is(err, envoy.ErrNotFound) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	return followerRolesReached(judgeRole, roles)
}

func (s *server) hiddenSessionsOf(ctx context.Context, sessions []string, view func(context.Context) (model.Viewer, error)) (map[string]bool, error) {
	if len(sessions) == 0 || s.deps.Envoy == nil {
		return nil, nil
	}
	// Historical follower rows do not confer historical access to a session.
	ctx = asof.WithoutCut(ctx)
	viewer, err := view(ctx)
	if err != nil {
		return nil, err
	}
	judgeRole, err := s.followerRoleJudge(ctx, viewer, nil, nil)
	if err != nil || judgeRole == nil {
		return nil, err
	}
	roster, err := s.readRouteRoster(ctx)
	if err != nil || !roster.answered {
		hidden := make(map[string]bool, len(sessions))
		for _, id := range sessions {
			if id != viewer.Session {
				hidden[id] = true
			}
		}
		return hidden, nil
	}

	hidden := make(map[string]bool, len(sessions))
	var pending []string
	for _, id := range sessions {
		if id == viewer.Session || hidden[id] {
			continue
		}
		hidden[id] = true
		reached, err := followerRolesReached(judgeRole, followerRosterRoles(roster, id))
		if err != nil {
			return nil, err
		}
		if reached {
			pending = append(pending, id)
		}
	}
	// A follower may be stopped or may now hold a different role from the one it registered as.
	// Use one budget for the whole list, so the number of followers does not multiply the wait.
	lookupCtx, cancel := s.clock().WithTimeout(ctx, broadcastResolveTimeout)
	defer cancel()
	results := make([]struct {
		token    string
		answered bool
	}, len(pending))
	var group errgroup.Group
	group.SetLimit(broadcastResolveConcurrency)
	for i, id := range pending {
		if lookupCtx.Err() != nil {
			break
		}
		group.Go(func() error {
			token, err := s.followerRegistryRole(lookupCtx, id)
			results[i].token, results[i].answered = token, err == nil
			return nil
		})
	}
	_ = group.Wait()
	for i, result := range results {
		if !result.answered {
			continue
		}
		reached, err := judgeRole(result.token)
		if err != nil {
			return nil, err
		}
		if reached {
			delete(hidden, pending[i])
		}
	}
	return hidden, nil
}

func (s *server) followerRoleJudgeForWriter(ctx context.Context, actor model.Actor, issueKey, artifactID *string) (func(string) (bool, error), error) {
	viewer, err := access.RecordedViewer(ctx, s.deps.Store.Pool, actor)
	if err != nil {
		return nil, err
	}
	return s.followerRoleJudge(ctx, viewer, issueKey, artifactID)
}

type controllerRoleCache struct {
	mu    sync.Mutex
	roles map[string][]string
	until time.Time
}

func (s *server) readFollowerControllerRoles(ctx context.Context) (map[string][]string, error) {
	cache := &s.controllerRoles
	now := s.clock().Now()
	cache.mu.Lock()
	defer cache.mu.Unlock()
	if now.Before(cache.until) {
		return cache.roles, nil
	}
	roles, err := legion.ReadControllerRoles(ctx, s.deps.Store.Pool)
	if err != nil {
		return nil, err
	}
	cache.roles, cache.until = roles, now.Add(routeRosterTTL)
	return roles, nil
}

func (s *server) followerRoleJudge(ctx context.Context, viewer model.Viewer, issueKey, artifactID *string) (func(string) (bool, error), error) {
	if viewer.All || (viewer.Open && !viewer.AnyPrivate) {
		return nil, nil
	}
	rows, err := s.deps.Store.Pool.Query(ctx, `select key from public.projects where not `+access.ProjectClause("key", "$1"), access.VisibilityArgument(viewer))
	if err != nil {
		return nil, fmt.Errorf("read projects outside follower reach: %w", err)
	}
	hidden, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read projects outside follower reach: %w", err)
	}
	if len(hidden) == 0 {
		return nil, nil
	}
	postProject := sync.OnceValues(func() (string, error) {
		switch {
		case issueKey != nil:
			project, _ := contracts.IssueProject(*issueKey)
			return project, nil
		case artifactID != nil:
			project, _, err := artifactProject(ctx, s.deps.Store.Pool, *artifactID)
			return project, err
		default:
			return "", nil
		}
	})
	controllers := sync.OnceValues(func() (map[string][]string, error) {
		return s.readFollowerControllerRoles(ctx)
	})
	checkProject := func(project string) (bool, error) {
		if !slices.Contains(hidden, project) {
			return true, nil
		}
		// The post's own project already authorized the write.
		posted, err := postProject()
		return err == nil && posted == project, err
	}
	return func(token string) (bool, error) {
		if token == "" {
			return true, nil
		}
		claim, err := contracts.RoleClaimOf(token)
		if err != nil {
			return false, nil
		}
		for _, project := range [...]string{claim.Project, claim.IssueProject} {
			if allowed, err := checkProject(project); err != nil || !allowed {
				return false, err
			}
		}
		projects, err := controllers()
		if err != nil {
			return false, err
		}
		for _, project := range projects[claim.Role] {
			if allowed, err := checkProject(project); err != nil || !allowed {
				return false, err
			}
		}
		return true, nil
	}, nil
}

func followerRosterRoles(roster routeRoster, sessionID string) []string {
	if index, ok := roster.entries[sessionID]; ok {
		return roster.sessions[index].Roles
	}
	return nil
}

func followerRolesReached(judgeRole func(string) (bool, error), roles []string) (bool, error) {
	for _, role := range roles {
		if reached, err := judgeRole(role); err != nil || !reached {
			return false, err
		}
	}
	return true, nil
}

func (s *server) followerSessionReached(ctx context.Context, judgeRole func(string) (bool, error), sessionID string, roles []string) (bool, error) {
	if reached, err := followerRolesReached(judgeRole, roles); err != nil || !reached {
		return false, err
	}
	token, err := s.followerRegistryRole(ctx, sessionID)
	if err != nil {
		return false, err
	}
	return judgeRole(token)
}

func (s *server) followerRegistryRole(ctx context.Context, sessionID string) (string, error) {
	token, err := s.deps.Envoy.LegionAgentRole(ctx, sessionID)
	if errors.Is(err, envoy.ErrNotFound) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if _, _, _, ok := legionclaim.CutClaimToken(token); !ok {
		return "", fmt.Errorf("%w: the Legion agent registry returned an invalid role token", envoy.ErrUnavailable)
	}
	return token, nil
}
