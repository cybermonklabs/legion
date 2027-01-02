package oauthstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type ResultGrants struct {
	store *Store
}

func (s *Store) ResultGrants() ResultGrants { return ResultGrants{store: s} }

func (s *Store) CreateResultGrant(ctx context.Context, grant MintedGrant) error {
	extra, err := json.Marshal(grant.Claims)
	if err != nil {
		return fmt.Errorf("oauthstore: encode the result grant's claims: %w", err)
	}
	return s.storeGrant(ctx, grant.Claims, func(ctx context.Context) error {
		if _, err := s.db(ctx).Exec(ctx, `insert into result_grants (id, placeholder_sha256, subject, session, principal, scopes, extra, entry_digest, expires_at)
			values ($1, $2, $3, $4, $5, $6, $7, $8, $9)`,
			grant.ID, grant.PlaceholderSHA256, grant.Subject, grant.Session, grant.Principal, grant.Scopes, extra, grant.EntryDigest, grant.ExpiresAt); err != nil {
			return fmt.Errorf("oauthstore: write the result grant: %w", err)
		}
		return nil
	})
}

func (g ResultGrants) MintedByPlaceholder(ctx context.Context, sha256Hex string) (MintedGrant, error) {
	return g.live(ctx, `placeholder_sha256 = $1`, sha256Hex)
}

func (g ResultGrants) MintedByApplicationHashes(ctx context.Context, historical, compact string) (MintedGrant, error) {
	return g.live(ctx, `placeholder_sha256 in ($1, $2)`, historical, compact)
}

func (g ResultGrants) MintedByID(ctx context.Context, id string) (MintedGrant, error) {
	if _, err := uuid.Parse(id); err != nil {
		return MintedGrant{}, ErrMintedGrantNotLive
	}
	return g.live(ctx, `id = $1`, id)
}

func (g ResultGrants) live(ctx context.Context, where string, args ...any) (MintedGrant, error) {
	var grant MintedGrant
	var extra []byte
	err := g.store.db(ctx).QueryRow(ctx, `select id::text, placeholder_sha256, subject, session, principal, scopes, extra, entry_digest, expires_at
		from result_grants where `+where+` and expires_at > now()`, args...).
		Scan(&grant.ID, &grant.PlaceholderSHA256, &grant.Subject, &grant.Session, &grant.Principal, &grant.Scopes, &extra, &grant.EntryDigest, &grant.ExpiresAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return MintedGrant{}, ErrMintedGrantNotLive
	}
	if err != nil {
		return MintedGrant{}, fmt.Errorf("oauthstore: read the result grant: %w", err)
	}
	if err := json.Unmarshal(extra, &grant.Claims); err != nil {
		return MintedGrant{}, fmt.Errorf("oauthstore: decode the result grant's claims: %w", err)
	}
	return grant, nil
}
