package storetest

import (
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/placeholder"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Grant stores grant as a trade does, with what a stored grant needs and grant does not name.
func Grant(t testing.TB, s *oauthstore.Store, grant oauthstore.MintedGrant) oauthstore.MintedGrant {
	t.Helper()
	if uuid.Validate(grant.ID) != nil {
		grant.ID = uuid.NewString()
	}
	grant.PlaceholderSHA256, grant.EntryDigest = placeholder.Hash(grant.ID), placeholder.Hash("example entry")
	if grant.Scopes == nil {
		grant.Scopes = []string{}
	}
	if err := s.CreateResultGrant(testwait.Context(t), grant); err != nil {
		t.Fatalf("store the grant: %v", err)
	}
	return grant
}
