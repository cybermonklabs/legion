package api

import (
	"context"
	"encoding/hex"
	"sync"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type BootTokenStore interface {
	ClaimByBootTokenHash(ctx context.Context, hash []byte) (supervise.Claim, bool, error)
	ClaimByPriorBootTokenHash(ctx context.Context, hash []byte) (supervise.Claim, uint64, bool, error)
}

type BootToken struct {
	Claim      claim.Token
	Generation uint64
	Stale      bool
}

type BootTokens struct {
	store BootTokenStore

	mu     sync.Mutex
	minted map[string]BootToken
}

func NewBootTokens(store BootTokenStore) *BootTokens {
	return &BootTokens{store: store, minted: map[string]BootToken{}}
}

func (b *BootTokens) Resolve(ctx context.Context, token string) (BootToken, bool, error) {
	hash := supervise.HashBootToken(token)
	c, ok, err := b.store.ClaimByBootTokenHash(ctx, hash)
	if err != nil {
		return BootToken{}, false, err
	}
	if ok {
		return BootToken{Claim: c.Token, Generation: c.Generation}, true, nil
	}
	b.mu.Lock()
	launch, ok := b.minted[hex.EncodeToString(hash)]
	b.mu.Unlock()
	if ok {
		launch.Stale = true
		return launch, true, nil
	}
	c, generation, found, err := b.store.ClaimByPriorBootTokenHash(ctx, hash)
	if err != nil || !found {
		return BootToken{}, false, err
	}
	return BootToken{Claim: c.Token, Generation: generation, Stale: true}, true, nil
}

func (b *BootTokens) Recording(store supervise.Store) supervise.Store {
	return recordingStore{Store: store, tokens: b}
}

type recordingStore struct {
	supervise.Store
	tokens *BootTokens
}

func (s recordingStore) AdmitClaim(ctx context.Context, c supervise.Claim) (supervise.Claim, error) {
	bound, err := s.Store.AdmitClaim(ctx, c)
	if err != nil {
		return supervise.Claim{}, err
	}
	s.written(bound)
	return bound, nil
}

func (s recordingStore) PutClaim(ctx context.Context, c supervise.Claim) (bool, error) {
	over, err := s.Store.PutClaim(ctx, c)
	if err != nil {
		return false, err
	}
	s.written(c)
	return over, nil
}

func (s recordingStore) PutClaimAndDelivery(ctx context.Context, c supervise.Claim, d supervise.Delivery) (bool, error) {
	over, err := s.Store.PutClaimAndDelivery(ctx, c, d)
	if err != nil {
		return false, err
	}
	s.written(c)
	return over, nil
}

func (s recordingStore) RetireDelivery(ctx context.Context, c supervise.Claim, deliveryID string) (bool, error) {
	over, err := s.Store.RetireDelivery(ctx, c, deliveryID)
	if err != nil {
		return false, err
	}
	s.written(c)
	return over, nil
}

func (s recordingStore) ReleaseHolds(ctx context.Context, c supervise.Claim, holds []supervise.Hold) ([]supervise.Hold, bool, error) {
	freed, over, err := s.Store.ReleaseHolds(ctx, c, holds)
	if err != nil {
		return nil, false, err
	}
	s.written(c)
	return freed, over, nil
}

func (s recordingStore) written(c supervise.Claim) {
	if len(c.BootTokenHash) > 0 {
		s.tokens.mu.Lock()
		s.tokens.minted[hex.EncodeToString(c.BootTokenHash)] = BootToken{Claim: c.Token, Generation: c.Generation}
		s.tokens.mu.Unlock()
	}
}
