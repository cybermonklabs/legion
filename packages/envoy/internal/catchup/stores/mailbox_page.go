package stores

import (
	"context"
	"errors"
	"sync"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

// MailboxPage reads single entries of the mailboxes between two readings of their identity. Its reads may run at the
// same time, and all of them have to end before Close.
type MailboxPage struct {
	store      *Store
	connection reconnects
	before     Identity

	mu      sync.Mutex
	highest uint64
}

// OpenMailboxPage begins at an identity that the call has read already, so it asks for nothing.
func (s *Store) OpenMailboxPage(before Identity) *MailboxPage {
	return &MailboxPage{store: s, connection: s.connection(), before: before}
}

// Identity is the identity at which the page began.
func (p *MailboxPage) Identity() Identity { return p.before }

// Read asks the leader once for the entry at seq. What it returns counts only once Close has agreed. MissingNumber
// tells the error of a number that is not there, which proves no loss. An entry with a broken header comes together with
// bus.ErrBrokenHeader.
func (p *MailboxPage) Read(ctx context.Context, seq uint64) (bus.StreamValue, error) {
	got, err := bus.ReadExactValue(ctx, p.store.api, native.MailboxStream, seq)
	if err != nil && !errors.Is(err, bus.ErrBrokenHeader) {
		return bus.StreamValue{}, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.highest = max(p.highest, seq)
	return got.Value, err
}

// Close reads the identity again. It fails if the identity or the connection is another one, if the last number went
// back, or if an entry was read above it.
func (p *MailboxPage) Close(ctx context.Context) (Identity, error) {
	after, err := p.store.ReadMailboxIdentity(ctx)
	if err != nil {
		return Identity{}, err
	}
	if after.Name != p.before.Name {
		return Identity{}, bus.ErrStreamIdentityChanged
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if after.Info.State.LastSeq < max(p.before.Info.State.LastSeq, p.highest) {
		return Identity{}, bus.ErrStreamWentBack
	}
	if err := p.store.sameConnection(p.connection); err != nil {
		return Identity{}, err
	}
	return after, nil
}
