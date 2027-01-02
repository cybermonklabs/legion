package conversationkit

import (
	"context"
	"errors"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func AskSessions(followers []model.AskFollower, author *string, replier model.Actor) []string {
	sessions := make([]string, 0, len(followers)+2)
	if author != nil {
		sessions = append(sessions, *author)
	}
	for _, follower := range followers {
		if author == nil || follower.SessionID != *author {
			sessions = append(sessions, follower.SessionID)
		}
	}
	if replier.Kind == "session" && replier.ID != "" && !slices.Contains(sessions, replier.ID) {
		sessions = append(sessions, replier.ID)
	}
	return sessions
}

type commentRoute struct {
	checked bool
	route   string
}

type CommentResolution struct {
	Mentions      []model.Mention `json:"-" dispatch:"private"`
	route         commentRoute
	addresses     RoleAddresses
	DecidesRoutes bool `json:"-" dispatch:"private"`
}

func (resolved CommentResolution) routeSuppression() (suppressed bool, suppressedRoute string, suppressedSessionID *string) {
	route := resolved.route.route
	if route == "" {
		return false, "", nil
	}
	for _, mention := range resolved.Mentions {
		if mention.Target == resolved.addresses.Of(route) {
			return true, route, mention.SessionID
		}
	}
	return false, "", nil
}

func (s *Server) resolveCommentDeliveries(
	ctx context.Context, owner core.Owner, writer model.Actor, input core.CommentInput, targets []string, delivery string,
) (CommentResolution, error) {
	if len(targets) == 0 {
		return CommentResolution{}, nil
	}
	route, sessionRoutes, err := s.readCommentRoutes(ctx, owner, input.AskID)
	if err != nil {
		return CommentResolution{}, err
	}
	pool, err := s.ReadyPool()
	if err != nil {
		return CommentResolution{}, err
	}
	addresses, err := s.ReadRoleAddresses(ctx, pool, writer, owner.IssueKey, append(slices.Clone(targets), route.route))
	if err != nil {
		return CommentResolution{}, err
	}
	decidesRoutes := route.route != "" || sessionRoutes || input.ReplyTo != nil || input.Anchor != nil || owner.ArtifactID != nil
	resolved := CommentResolution{
		Mentions:      make([]model.Mention, 0, len(targets)),
		route:         route,
		addresses:     addresses,
		DecidesRoutes: decidesRoutes,
	}
	named := make(map[string]struct{}, len(targets))
	for _, target := range targets {
		address := addresses.Of(target)
		if _, repeated := named[address]; repeated {
			continue
		}
		named[address] = struct{}{}
		resolved.Mentions = append(resolved.Mentions, MentionForTarget(address, delivery))
	}
	return resolved, nil
}

func (s *Server) readCommentRoutes(ctx context.Context, owner core.Owner, askID *string) (commentRoute, bool, error) {
	if owner.IssueKey == nil {
		return commentRoute{}, false, nil
	}
	pool, err := s.ReadyPool()
	if err != nil {
		return commentRoute{}, false, err
	}
	var ask *string
	if askID != nil {
		if id, valid := asks.IDOf(*askID); valid {
			ask = &id
		}
	}
	var stored *string
	var sessionRoutes bool
	err = pool.QueryRow(ctx, `
		select i.route,
		       coalesce(i.claimed_by ->> 'kind' = 'session' and coalesce(i.claimed_by ->> 'id', '') <> '', false)
		       or exists (select 1 from `+askrows.FollowersUnchecked+` f where f.ask_id = $2::uuid)
		       or exists (
		           select 1
		           from artifacts a
		           where a.issue_key = i.key and a.is_primary and a.kind = 'doc'
		             and (a.created_by ->> 'kind' = 'session' and coalesce(a.created_by ->> 'id', '') <> ''
		                  or exists (
		                      select 1
		                      from artifact_versions v
		                      cross join lateral jsonb_array_elements(nullif(v.authors, 'null'::jsonb)) as credit(author)
		                      where v.artifact_id = a.id
		                        and credit.author ->> 'kind' = 'session' and coalesce(credit.author ->> 'id', '') <> ''
		                  ))
		       )
		from issues i
		where i.key = $1
	`, *owner.IssueKey, ask).Scan(&stored, &sessionRoutes)
	if errors.Is(err, pgx.ErrNoRows) {
		return commentRoute{}, false, nil
	}
	if err != nil {
		return commentRoute{}, false, err
	}
	route := commentRoute{checked: true}
	if stored != nil {
		route.route = *stored
	}
	return route, sessionRoutes, nil
}

func (s *Server) lockCommentOwner(ctx context.Context, tx pgx.Tx, owner core.Owner, route commentRoute, write core.ClosedWrite) (store.OwnerLock, *string, error) {
	lock, status, err := core.HoldOwnerForWrite(ctx, tx, owner, write)
	if err != nil {
		return store.OwnerLock{}, nil, err
	}
	if !route.checked {
		return lock, status, nil
	}
	var stored *string
	if err := tx.QueryRow(ctx, `select route from issues where key = $1`, *owner.IssueKey).Scan(&stored); err != nil {
		return store.OwnerLock{}, nil, err
	}
	locked := ""
	if stored != nil {
		locked = *stored
	}
	if locked != route.route {
		return store.OwnerLock{}, nil, core.ErrStaleResolution
	}
	return lock, status, nil
}
