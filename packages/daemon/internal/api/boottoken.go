package api

import (
	"context"
	"encoding/hex"
	"sync"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// Both current and prior hashes are required so a store wrapper cannot silently make an older
// shim's token unknown after a restart.
type BootTokenStore interface {
	ClaimByBootTokenHash(ctx context.Context, hash []byte) (supervise.Claim, bool, error)
	ClaimByPriorBootTokenHash(ctx context.Context, hash []byte) (supervise.Claim, uint64, bool, error)
}

// BootToken is what a boot token resolves to: the claim its launch was minted for and that
// launch's generation. Stale is a token whose claim has launched again since, so the pane holding
// it answers for a generation the claim has left.
type BootToken struct {
	Claim      claim.Token
	Generation uint64
	Stale      bool
}

// BootTokens resolves the boot token a pane presents — the shim's hello on every connection, the
// agent's registration once — to the launch it was minted for.
//
// A restarted daemon must distinguish a replaced launch from an unknown token so the worker
// stream can stop an older shim. The store keeps replaced hashes until the claim is deleted;
// the mint record also recognises launches this process persisted before archival was available.
type BootTokens struct {
	store BootTokenStore

	mu     sync.Mutex
	minted map[string]BootToken
}

func NewBootTokens(store BootTokenStore) *BootTokens {
	return &BootTokens{store: store, minted: map[string]BootToken{}}
}

// Resolve is the launch token was minted for, and false for a token no launch minted — or none
// this process saw and the store no longer holds. The token itself is hashed here and never kept.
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

// Recording is store with every launch it persists remembered: a claim written with a boot token
// hash is a launch that token was minted for. Machines write through it.
func (b *BootTokens) Recording(store supervise.Store) supervise.Store {
	return recordingStore{Store: store, tokens: b}
}

type recordingStore struct {
	supervise.Store
	tokens *BootTokens
}

// Every method that writes a claim is wrapped, so a launch is remembered whichever write carried
// its boot token hash.
func (s recordingStore) AdmitClaim(ctx context.Context, c supervise.Claim) (supervise.Claim, error) {
	bound, err := s.Store.AdmitClaim(ctx, c)
	if err != nil {
		return supervise.Claim{}, err
	}
	s.written(bound)
	return bound, nil
}

func (s recordingStore) PutClaim(ctx context.Context, c supervise.Claim) error {
	if err := s.Store.PutClaim(ctx, c); err != nil {
		return err
	}
	s.written(c)
	return nil
}

func (s recordingStore) PutClaimAndDelivery(ctx context.Context, c supervise.Claim, d supervise.Delivery) error {
	if err := s.Store.PutClaimAndDelivery(ctx, c, d); err != nil {
		return err
	}
	s.written(c)
	return nil
}

func (s recordingStore) RetireDelivery(ctx context.Context, c supervise.Claim, deliveryID string) error {
	if err := s.Store.RetireDelivery(ctx, c, deliveryID); err != nil {
		return err
	}
	s.written(c)
	return nil
}

func (s recordingStore) ReleaseHolds(ctx context.Context, c supervise.Claim, holds []supervise.Hold) ([]supervise.Hold, error) {
	freed, err := s.Store.ReleaseHolds(ctx, c, holds)
	if err != nil {
		return nil, err
	}
	s.written(c)
	return freed, nil
}

func (s recordingStore) written(c supervise.Claim) {
	if len(c.BootTokenHash) > 0 {
		s.tokens.mu.Lock()
		s.tokens.minted[hex.EncodeToString(c.BootTokenHash)] = BootToken{Claim: c.Token, Generation: c.Generation}
		s.tokens.mu.Unlock()
	}
}
