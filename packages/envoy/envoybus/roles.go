package envoybus

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	RoleLive        listenerwire.RoleState = roles.Live
	RoleUnclaimed   listenerwire.RoleState = roles.Unclaimed
	RoleLapsed      listenerwire.RoleState = roles.Lapsed
	ForwardFenceAge time.Duration          = roles.ForwardFenceAge
)

var ErrForwardStoredTooLate error = roles.ErrForwardStoredTooLate

// RoleResolution is a claim and the liveness facts of its holder from the same resolution.
type RoleResolution struct {
	State                  listenerwire.RoleState
	Holder                 string
	HolderState            listenerwire.SessionState
	LastSeen               int64
	ClaimRevision          uint64
	HolderClientInstanceID string
	HolderHandedBack       bool
	HolderEpoch            uint64
	HolderClaimedAt        int64
}

// RoleReads reads role claims and their holders on its publisher's connection.
type RoleReads struct{ reader *roles.Buckets }

// RoleReads returns claim and session reads with the deployment's liveness windows.
func (p *Publisher) RoleReads(live, horizon time.Duration) *RoleReads {
	return &RoleReads{reader: roles.NewBuckets(p.client, roles.Windows{Live: live, Horizon: horizon})}
}

// Resolve reads the role claim and its holder with the private reader's bounds and error distinctions.
func (r *RoleReads) Resolve(ctx context.Context, role string) (RoleResolution, error) {
	read, err := roles.ResolveHolder(ctx, r.reader, r.reader, role)
	return RoleResolution{State: read.State, Holder: read.Holder, HolderState: read.HolderState,
		LastSeen: read.LastSeen, ClaimRevision: read.ClaimRevision, HolderClientInstanceID: read.HolderClientInstanceID,
		HolderHandedBack: read.HolderHandedBack, HolderEpoch: read.HolderEpoch, HolderClaimedAt: read.HolderClaimedAt}, err
}

// WatchControllerClaims wakes the project whose controller claim was written.
func (r *RoleReads) WatchControllerClaims(ctx context.Context, wake func(project string)) error {
	return r.reader.WatchControllerClaims(ctx, wake)
}

// ValidRoleClaimKey reports whether key has the listener's accepted kept-role claim spelling.
func ValidRoleClaimKey(key string) bool { return roles.ValidClaimKey(key) }

// ResolutionTooOld reports whether the role-forward fence has ended.
func ResolutionTooOld(resolvedAt, now time.Time) bool { return roles.ResolutionTooOld(resolvedAt, now) }

// ForwardStoredTooLate retains the forward's resolution and acknowledgement-window fence.
func ForwardStoredTooLate(resolvedAt, storedAt time.Time, ackWindow time.Duration) bool {
	return roles.ForwardStoredTooLate(resolvedAt, storedAt, ackWindow)
}
