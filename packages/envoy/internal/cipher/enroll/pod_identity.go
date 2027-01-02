package enroll

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// ErrNotAPod is a live enrollment that is not a pod's, or a pod's that recorded no verified
// account or issuer (one made before the broker recorded the issuer): it names no pod whose
// identity the broker verified.
var ErrNotAPod = errors.New("the enrollment is not a pod's verified enrollment")

// PodIdentity is what the broker verified about a live pod enrollment when it was made: the pod,
// the ServiceAccount subject and the issuer URL of the pod token that proved it, and the key the
// enrollment holds. Created is when the enrollment was made, which a later enrollment of the same
// pod is after and which a renewal does not move.
type PodIdentity struct {
	PodUID         string
	ServiceAccount string
	Issuer         string
	Thumbprint     string
	Created        time.Time
}

// LivePodIdentity reads the PodIdentity of enrollment id while it is live as Lookup reads
// liveness: not revoked, within its lease and not of a pod that the operator ended (ofEndedPod).
// An end counts from when it is stored, before it cuts the lease, so that a route that checks a
// proof through Lookup and then reads the identity cannot answer for a pod whose end was stored
// between the two reads. It answers ErrNotLive when no live enrollment has that id and
// ErrNotAPod when the live one names no verified pod.
func (s *Service) LivePodIdentity(ctx context.Context, id string) (PodIdentity, error) {
	if _, err := uuid.Parse(id); err != nil {
		return PodIdentity{}, ErrNotLive
	}
	var kind string
	var subject, issuer *string
	var p PodIdentity
	err := s.Store.Pool.QueryRow(ctx, `select e.kind, e.runtime_id, e.subject, e.issuer, e.thumbprint, e.created_at from enrollments e
		where e.id=$1 and e.revoked_at is null and enrollment_lease_live(e.lease_expires_at) and not `+ofEndedPod, id).
		Scan(&kind, &p.PodUID, &subject, &issuer, &p.Thumbprint, &p.Created)
	if errors.Is(err, pgx.ErrNoRows) {
		return PodIdentity{}, ErrNotLive
	}
	if err != nil {
		return PodIdentity{}, err
	}
	if kind != "pod" || p.PodUID == "" || subject == nil || *subject == "" || issuer == nil || *issuer == "" {
		return PodIdentity{}, ErrNotAPod
	}
	p.ServiceAccount, p.Issuer = *subject, *issuer
	return p, nil
}
