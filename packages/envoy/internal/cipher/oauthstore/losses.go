package oauthstore

import (
	"context"
	"slices"

	"authelia.com/provider/oauth2"

	"github.com/sjawhar/envoy/internal/cipher/accesscount"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

// HoldAccess locks the counts of person and projects until the transaction of ctx ends, and answers
// accesscount.ErrMoved where access was lost since the decision of ctx read them. A trade calls it
// before every other statement of its transaction, since a note of a loss takes the counts before
// the tokens. Counts that the transaction holds already are not locked again.
func (s *Store) HoldAccess(ctx context.Context, person string, projects []string) error {
	state, err := txOf(ctx)
	if err != nil {
		return err
	}
	var names []accesscount.Name
	if person != "" {
		names = append(names, accesscount.Person(person))
	}
	for _, project := range projects {
		names = append(names, accesscount.Project(project))
	}
	names = slices.DeleteFunc(names, func(name accesscount.Name) bool { return state.held[name] })
	if err := accesscount.Hold(ctx, state.tx, names, accesscount.From(ctx)); err != nil {
		return err
	}
	for _, name := range names {
		state.held[name] = true
	}
	return nil
}

func (s *Store) holdTokenAccess(ctx context.Context, request oauth2.Requester) error {
	session, err := sessionOf(request)
	if err != nil {
		return err
	}
	claims, err := oauthwire.ReadClaims(session.Extra)
	if err != nil {
		return err
	}
	return s.HoldAccess(ctx, claims.Person, claims.Projects)
}

// storeGrant runs write in the transaction of ctx, or in one of its own, once it holds what claims name.
func (s *Store) storeGrant(ctx context.Context, claims oauthwire.Claims, write func(context.Context) error) error {
	ctx, err := s.BeginTX(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = s.Rollback(ctx) }()
	if err := s.HoldAccess(ctx, claims.Person, claims.Projects); err != nil {
		return err
	}
	if err := write(ctx); err != nil {
		return err
	}
	return s.Commit(ctx)
}

// EndTokensSQL ends the active rows of oauth_access_tokens for which where holds. It locks them in
// the order of their signatures, as each statement does that ends several tokens, so that two that
// end the same tokens never wait for each other.
func EndTokensSQL(where string) string {
	return `with named as materialized (select signature from oauth_access_tokens
			where active and ` + where + ` order by signature for no key update)
		update oauth_access_tokens t set active = false from named where t.signature = named.signature`
}
