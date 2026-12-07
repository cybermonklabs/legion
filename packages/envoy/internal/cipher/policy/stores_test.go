package policy_test

import (
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
)

const listLag = policytest.ListLag

func stale(t *testing.T, store secretstore.Store) *policytest.StaleStore {
	t.Helper()
	return policytest.Stale(t, store)
}

// localARN is the ARN prefix the AWS store's fake gave every secret when the version-digest
// goldens of these tests were taken. The version digests each secret's source, so a golden holds
// for the sources it was taken over and no others.
const localARN = "arn:aws:secretsmanager:local:000000000000:secret:"

// arnSourced is store with each source the one the goldens were taken over (localARN and the
// secret's name) in place of the memory store's own, and Read taking it back: the digest
// goldens then hold the bytes they always held, over the memory store.
type arnSourced struct{ *memory.Store }

func (a arnSourced) List(ctx context.Context, prefix string, opts secretstore.ReadOptions) ([]secretstore.Listing, error) {
	listings, err := a.Store.List(ctx, prefix, opts)
	for i := range listings {
		listings[i].Source = localARN + listings[i].ID
	}
	return listings, err
}

func (a arnSourced) Describe(ctx context.Context, id string, opts secretstore.ReadOptions) (secretstore.Listing, error) {
	ls, err := a.Store.Describe(ctx, id, opts)
	if err == nil {
		ls.Source = localARN + ls.ID
	}
	return ls, err
}

func (a arnSourced) Read(ctx context.Context, source string, _ secretstore.ReadOptions) (string, error) {
	id, ok := strings.CutPrefix(source, localARN)
	if !ok {
		return "", secretstore.ErrNotFound
	}
	return a.Store.Read(ctx, memory.Source(id), secretstore.ReadOptions{})
}
