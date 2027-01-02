package api

import (
	"context"
	"encoding/hex"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type BootTokenStore interface {
	ClaimByBootTokenHash(ctx context.Context, hash []byte) (supervise.Claim, bool, error)
}

type BootToken struct {
	Claim      claim.Token
	Generation uint64
	Stale      bool
}

type harnessBoot struct {
	delivery     sync.Mutex
	launch       BootToken
	valid        func(context.Context) bool
	revoked      context.Context
	promoted     func() bool
	admitContext func(context.Context, func() bool) bool
	admit        func(func() bool) bool
	release      context.CancelFunc
}

type BootTokens struct {
	WithSocketClaim func(context.Context, claim.Token, func(supervise.Claim) error) error
	WatchIncumbent  func(runtime.Locator) runtime.HarnessObservation
	Watch           func(supervise.Claim) runtime.HarnessObservation
	Serving         func(supervise.Claim) bool
	Published       func(claim.Token) (supervise.Claim, bool)
	store           BootTokenStore

	mu      sync.Mutex
	minted  map[string]BootToken
	pending map[string]*harnessBoot
}

func NewBootTokens(store BootTokenStore) *BootTokens {
	return &BootTokens{store: store, minted: map[string]BootToken{}}
}

// AllowHarnessBoot lets the shim complete its initial handshake before the
// client can report readiness. The pending hash never enters the claim store.
func (b *BootTokens) AllowHarnessBoot(token claim.Token, generation uint64, hash []byte, permit runtime.HarnessBoot) func() {
	key := hex.EncodeToString(hash)
	revoked, release := context.WithCancel(permit.Revoked)
	entry := &harnessBoot{launch: BootToken{Claim: token, Generation: generation}, valid: permit.Valid,
		revoked: revoked, promoted: permit.Promoted, admit: permit.Admit, admitContext: permit.AdmitContext, release: release}
	for {
		b.mu.Lock()
		if b.pending == nil {
			b.pending = make(map[string]*harnessBoot)
		}
		old := b.pending[key]
		if old == nil {
			b.pending[key] = entry
			b.mu.Unlock()
			break
		}
		b.mu.Unlock()
		// Do not block unrelated boot tokens behind a socket write. The
		// entry may have changed while we waited for the old admission.
		old.delivery.Lock()
		b.mu.Lock()
		current := b.pending[key] == old
		if current {
			old.release()
			b.pending[key] = entry
		}
		b.mu.Unlock()
		old.delivery.Unlock()
		if current {
			break
		}
	}
	return func() {
		entry.delivery.Lock()
		defer entry.delivery.Unlock()
		b.mu.Lock()
		defer b.mu.Unlock()
		if b.pending[key] == entry {
			delete(b.pending, key)
			if entry.promoted == nil || !entry.promoted() {
				entry.release()
			}
		}
	}
}

func (b *BootTokens) ResolveHello(ctx context.Context, token string) (BootToken, bool, error) {
	launch, known, err := b.Resolve(ctx, token)
	if err != nil || known {
		return launch, known, err
	}
	key := hex.EncodeToString(supervise.HashBootToken(token))
	b.mu.Lock()
	entry := b.pending[key]
	b.mu.Unlock()
	if entry == nil || entry.revoked.Err() != nil || !entry.valid(ctx) || ctx.Err() != nil {
		return BootToken{}, false, ctx.Err()
	}
	if !b.currentHarnessBoot(key, entry) {
		return BootToken{}, false, nil
	}
	return entry.launch, true, nil
}

// BindHello closes a provisional stream on revocation, including while the
// peer is waiting for HelloAck. Do not hold the registry lock over the caller.
func (b *BootTokens) BindHello(ctx context.Context, boot string, owner claim.Token, generation uint64, disconnect func()) (func() bool, func(), *runtime.HelloPermit) {
	var stopProof func() bool
	var lifetime sync.Mutex
	bind := func(parent context.Context, admit func(context.Context, func() bool) bool, valid func() bool) (func() bool, func(), *runtime.HelloPermit) {
		lost, cancel := context.WithCancel(parent)
		stop := context.AfterFunc(lost, disconnect)
		bounded := func(ctx context.Context, apply func() bool) bool {
			lifetime.Lock()
			defer lifetime.Unlock()
			return ctx.Err() == nil && lost.Err() == nil && admit(ctx, apply)
		}
		permit := &runtime.HelloPermit{Claim: owner, Generation: generation, Revoked: lost, Disconnect: cancel,
			AdmitContext: bounded, Admit: func(apply func() bool) bool { return bounded(context.Background(), apply) }}
		return valid, func() {
			lifetime.Lock()
			defer lifetime.Unlock()
			if stopProof != nil {
				stopProof()
				stopProof = nil
			}
			stop()
			cancel()
		}, permit
	}
	key := hex.EncodeToString(supervise.HashBootToken(boot))
	b.mu.Lock()
	entry := b.pending[key]
	b.mu.Unlock()
	if entry == nil {
		c, found, served, err := b.openingClaim(ctx, supervise.HashBootToken(boot))
		deny := func() bool { return false }
		nop := func() {}
		if err != nil || !found || c.Token != owner || c.Generation != generation || !served {
			return deny, nop, nil
		}
		parent := context.Background()
		var current *runtime.HelloPermit
		var proof runtime.HarnessObservation
		if c.BoundHarness != nil {
			proof = b.Watch(c)
		} else if c.Locator != nil && c.Locator.Sandbox != nil && b.WatchIncumbent != nil {
			proof = b.WatchIncumbent(*c.Locator)
		}
		if c.BoundHarness != nil || c.Locator != nil && c.Locator.Sandbox != nil && b.WatchIncumbent != nil {
			if proof.Terminal || proof.Admit == nil || !proof.Current() {
				return deny, nop, nil
			}
			parent = proof.Revoked
		}
		published := func() (supervise.Claim, bool) {
			if b.Published == nil {
				return c, current.Owns(c.OwnerRevision)
			}
			live, ok := b.Published(owner)
			return live, ok && live.Token == owner && live.Generation == generation && live.Handoff == nil &&
				!live.Over && !live.StopHolds() && current.Owns(live.OwnerRevision) &&
				(!current.Owns(c.OwnerRevision) || supervise.SameClaimOwner(c, live))
		}
		// Both movement and admission hold the transition gate. The lifetime
		// lock also orders installing this late subscription with release.
		pair := func(live supervise.Claim) bool {
			if proof.Admit == nil {
				proof = b.WatchIncumbent(*live.Locator)
				if proof.Revoked == nil || proof.Terminal || proof.Admit == nil {
					current.Disconnect()
					return false
				}
				current.PinLauncher(proof.Revoked)
				stopProof = context.AfterFunc(proof.Revoked, current.Disconnect)
			}
			return proof.Revoked.Err() == nil
		}
		admit := func(ctx context.Context, apply func() bool) bool {
			live, ok := published()
			if !ok {
				return false
			}
			if c.BoundHarness == nil {
				if live.BoundHarness != nil {
					return false
				}
				if live.Locator == nil || live.Locator.Sandbox == nil || b.WatchIncumbent == nil {
					if !b.serves(live) {
						return false
					}
					return apply()
				}
				if !pair(live) {
					return false
				}
			}
			if proof.AdmitContext != nil {
				return proof.AdmitContext(ctx, apply)
			}
			return proof.Admit != nil && !proof.Terminal && proof.Admit(apply)
		}
		valid := func() bool { return current.Open(func() {}) }
		check, release, permit := bind(parent, admit, valid)
		current = permit
		permit.Incumbent = c.BoundHarness == nil
		permit.PinOwner(c.OwnerRevision)
		permit.Publish = func() bool { _, ok := published(); return ok }
		if c.Locator == nil && c.BoundHarness == nil && b.WatchIncumbent != nil {
			permit.Paired = func() {
				lifetime.Lock()
				defer lifetime.Unlock()
				if permit.Revoked.Err() != nil {
					return
				}
				if live, ok := published(); ok && live.Locator != nil && live.Locator.Sandbox != nil && !pair(live) {
					permit.Disconnect()
				}
			}
		}
		permit.Open = func(install func()) bool {
			for ctx.Err() == nil {
				var retry, applied bool
				use := func(row supervise.Claim) error {
					if ctx.Err() != nil || row.Token != owner || row.Generation != generation ||
						!supervise.SameClaimOwner(c, row) && !permit.Owns(row.OwnerRevision) && !supervise.DirectOwnerSuccessor(c, row) {
						return runtime.ErrTokenRefused
					}
					if b.Published != nil {
						live, ok := b.Published(owner)
						if !ok || !supervise.SameClaimOwner(live, row) {
							retry = ok && supervise.DirectOwnerSuccessor(live, row)
							return nil
						}
					}
					// Do not take the unbounded launcher lookup under this row.
					// The pinned proof checks the exact session in UseContext.
					observed := b.Published != nil && (row.BoundHarness != nil ||
						row.Locator != nil && row.Locator.Sandbox != nil && b.WatchIncumbent != nil)
					if !observed && !b.serves(row) || !permit.AlignOpening(ctx, c.OwnerRevision, row.OwnerRevision) {
						return runtime.ErrTokenRefused
					}
					permit.UseContext(ctx, owner, generation, func() {
						if ctx.Err() == nil && permit.Owns(row.OwnerRevision) && permit.Publish() {
							applied = true
							install()
						}
					})
					return nil
				}
				var err error
				if b.WithSocketClaim != nil {
					err = b.WithSocketClaim(ctx, owner, use)
				} else {
					row, found, readErr := b.store.ClaimByBootTokenHash(ctx, supervise.HashBootToken(boot))
					if readErr != nil || !found {
						return false
					}
					err = use(row)
				}
				if err != nil || !retry || applied || !waitForPublication(ctx) {
					return applied && err == nil
				}
			}
			return false
		}
		return check, release, permit
	}
	valid := func() bool {
		if entry.launch.Claim != owner || entry.launch.Generation != generation || ctx.Err() != nil ||
			entry.revoked.Err() != nil || !entry.valid(ctx) {
			return false
		}
		return b.currentHarnessBoot(key, entry)
	}
	admit := func(ctx context.Context, apply func() bool) bool {
		use := func() bool {
			entry.delivery.Lock()
			defer entry.delivery.Unlock()
			return ctx.Err() == nil && b.currentHarnessBoot(key, entry) && apply()
		}
		if entry.admitContext != nil {
			return entry.admitContext(ctx, use)
		}
		return entry.admit != nil && entry.admit(use)
	}
	return bind(entry.revoked, admit, valid)
}

// Deletion alone is never evidence that a write committed. A captured
// permit can outlive the entry only when the same live launcher promoted it.
func (b *BootTokens) currentHarnessBoot(key string, entry *harnessBoot) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.currentHarnessBootLocked(key, entry)
}

func (b *BootTokens) currentHarnessBootLocked(key string, entry *harnessBoot) bool {
	current := b.pending[key]
	return entry.revoked.Err() == nil && (current == entry || current == nil && entry.promoted != nil && entry.promoted())
}

func (b *BootTokens) serves(c supervise.Claim) bool {
	if c.Handoff != nil || b.Serving != nil && !b.Serving(c) {
		return false
	}
	if c.BoundHarness == nil {
		return true
	}
	if b.Serving == nil || b.Watch == nil {
		return false
	}
	proof := b.Watch(c)
	return !proof.Terminal && proof.Admit != nil && proof.Current()
}

func waitForPublication(ctx context.Context) bool {
	if _, bounded := ctx.Deadline(); !bounded {
		return false
	}
	select {
	case <-ctx.Done():
		return false
	case <-time.After(time.Millisecond):
		return true
	}
}

func (b *BootTokens) openingClaim(ctx context.Context, hash []byte) (supervise.Claim, bool, bool, error) {
	for {
		row, ok, err := b.store.ClaimByBootTokenHash(ctx, hash)
		if err != nil || !ok || ctx.Err() != nil {
			return row, ok, false, err
		}
		if b.serves(row) {
			return row, true, true, nil
		}
		if b.Published == nil {
			return row, true, false, nil
		}
		live, found := b.Published(row.Token)
		if found && supervise.SameClaimOwner(live, row) {
			return row, true, b.serves(row), nil
		}
		if !found || !supervise.CompatibleSocketOwner(live, row) && !supervise.CompatibleSocketOwner(row, live) || !waitForPublication(ctx) {
			return row, true, false, nil
		}
	}
}

func (b *BootTokens) Resolve(ctx context.Context, token string) (BootToken, bool, error) {
	hash := supervise.HashBootToken(token)
	c, ok, served, err := b.openingClaim(ctx, hash)
	if err != nil {
		return BootToken{}, false, err
	}
	if ok {
		if !served {
			return BootToken{}, false, nil
		}
		return BootToken{Claim: c.Token, Generation: c.Generation}, true, nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	launch, ok := b.minted[hex.EncodeToString(hash)]
	if !ok {
		return BootToken{}, false, nil
	}
	launch.Stale = true
	return launch, true, nil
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
