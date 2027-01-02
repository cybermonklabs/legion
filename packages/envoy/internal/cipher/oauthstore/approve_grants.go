package oauthstore

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type ApproveGrants struct {
	Store *Store
}

const approveGrantsLive = `approve_grants a join launcher_credentials c on c.id = a.credential_id
	where a.expires_at > now() and c.revoked_at is null and c.expires_at > now()`

func placeholderSHA256(placeholder string) string {
	sum := sha256.Sum256([]byte(placeholder))
	return hex.EncodeToString(sum[:])
}

func (s *Store) CreateApproveGrant(ctx context.Context, grant MintedGrant, credentialID, password string) (MintedGrant, error) {
	grant.PlaceholderSHA256 = placeholderSHA256(password)
	extra, err := json.Marshal(grant.Claims)
	if err != nil {
		return MintedGrant{}, fmt.Errorf("oauthstore: encode the approve grant's claims: %w", err)
	}
	if err := s.storeGrant(ctx, grant.Claims, func(ctx context.Context) error {
		if _, err := s.db(ctx).Exec(ctx, `insert into approve_grants
			(id, placeholder_sha256, credential_id, subject, session, principal, scopes, extra, entry_digest, expires_at)
			values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)`,
			grant.ID, grant.PlaceholderSHA256, credentialID, grant.Subject, grant.Session, grant.Principal, grant.Scopes, extra, grant.EntryDigest, grant.ExpiresAt); err != nil {
			return fmt.Errorf("oauthstore: write the approve grant: %w", err)
		}
		return nil
	}); err != nil {
		return MintedGrant{}, err
	}
	return grant, nil
}

func (g ApproveGrants) MintedByPlaceholder(ctx context.Context, sha256Hex string) (MintedGrant, error) {
	return g.live(ctx, `a.placeholder_sha256 = $1`, sha256Hex)
}

func (g ApproveGrants) MintedByApplicationHashes(ctx context.Context, historical, compact string) (MintedGrant, error) {
	return g.live(ctx, `a.placeholder_sha256 in ($1, $2)`, historical, compact)
}

func (g ApproveGrants) MintedByID(ctx context.Context, id string) (MintedGrant, error) {
	if _, err := uuid.Parse(id); err != nil {
		return MintedGrant{}, ErrMintedGrantNotLive
	}
	return g.live(ctx, `a.id = $1`, id)
}

func (g ApproveGrants) live(ctx context.Context, where string, args ...any) (MintedGrant, error) {
	var grant MintedGrant
	var extra []byte
	err := g.Store.db(ctx).QueryRow(ctx, `select a.id::text, a.placeholder_sha256, a.subject, a.session, a.principal, a.scopes, a.extra, a.expires_at, a.entry_digest
		from `+approveGrantsLive+` and `+where, args...).
		Scan(&grant.ID, &grant.PlaceholderSHA256, &grant.Subject, &grant.Session, &grant.Principal, &grant.Scopes, &extra, &grant.ExpiresAt, &grant.EntryDigest)
	if errors.Is(err, pgx.ErrNoRows) {
		return MintedGrant{}, ErrMintedGrantNotLive
	}
	if err != nil {
		return MintedGrant{}, fmt.Errorf("oauthstore: read the approve grant: %w", err)
	}
	if err := json.Unmarshal(extra, &grant.Claims); err != nil {
		return MintedGrant{}, fmt.Errorf("oauthstore: decode the approve grant's claims: %w", err)
	}
	return grant, nil
}
