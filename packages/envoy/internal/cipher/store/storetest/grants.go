package storetest

import (
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/accesscount"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/placeholder"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// Grant stores grant as a trade does, with what a stored grant needs and grant does not name. One
// whose end has passed stands in the table as a live one, since a token is minted only of a live grant.
func Grant(t testing.TB, s *oauthstore.Store, grant oauthstore.MintedGrant) oauthstore.MintedGrant {
	t.Helper()
	if uuid.Validate(grant.ID) != nil {
		grant.ID = uuid.NewString()
	}
	grant.PlaceholderSHA256, grant.EntryDigest = placeholder.Hash(grant.ID), placeholder.Hash("example entry")
	if grant.Scopes == nil {
		grant.Scopes = []string{}
	}
	stored := grant
	if !stored.ExpiresAt.After(time.Now()) {
		stored.ExpiresAt = time.Now().Add(time.Hour)
	}
	if err := s.CreateResultGrant(accesscount.Track(testwait.Context(t)), stored); err != nil {
		t.Fatalf("store the grant: %v", err)
	}
	return grant
}
