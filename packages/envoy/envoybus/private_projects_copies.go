package envoybus

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
)

// PrivateProjectsCopies is what the message server that leads the list's store says of the store's
// copies: its name, the start of its term, and each copy that is missing or not current. Behind is
// empty where every copy is current.
type PrivateProjectsCopies struct {
	Leader      string
	LeaderSince time.Time
	Behind      string
}

// SameTerm reports whether one server led at both answers, without a break between them.
func (c PrivateProjectsCopies) SameTerm(other PrivateProjectsCopies) bool {
	return bus.StreamLeader{Name: c.Leader, Since: c.LeaderSince}.Is(bus.StreamLeader{Name: other.Leader, Since: other.LeaderSince})
}

// Copies asks the server that leads the list's store for the state of its copies. An answer of
// another server is an error, as a refusal is.
func (p *PrivateProjects) Copies(ctx context.Context) (PrivateProjectsCopies, error) {
	copies, err := p.writer.Copies(ctx)
	return PrivateProjectsCopies{Leader: copies.Leader.Name, LeaderSince: copies.Leader.Since, Behind: copies.Behind}, err
}
