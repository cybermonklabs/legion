package oauthstore

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/accesscount"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
)

var ErrMintedGrantNotLive = errors.New("oauthstore: no live minted grant")

type MintedGrant struct {
	ID                          string
	PlaceholderSHA256           string
	Subject, Session, Principal string

	Scopes []string

	Claims oauthwire.Claims

	ExpiresAt time.Time

	EntryDigest string
}

// HoldGrant locks the counts that grant names (HoldAccess) and then reads whether a table still holds
// the grant live, since a loss deletes the grant after it has raised the counts. So the mint compares no
// counts, and starts a decision that has read none.
func (s *Store) HoldGrant(ctx context.Context, grant MintedGrant) error {
	if err := s.HoldAccess(accesscount.Track(ctx), grant.Claims); err != nil {
		return err
	}
	var live bool
	if err := s.db(ctx).QueryRow(ctx, `select exists (select from result_grants where id = $1 and expires_at > now())
		or exists (select from `+approveGrantsLive+` and a.id = $1)`, grant.ID).Scan(&live); err != nil {
		return fmt.Errorf("oauthstore: read the grant again: %w", err)
	}
	if !live {
		return ErrMintedGrantNotLive
	}
	return nil
}
