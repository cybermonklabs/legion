package daemon

import (
	"context"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// recipientRole is the role of token's claim: the role of the step its agent runs, as the claim's
// machine holds it, or as its stored claim records it where the supervisor holds no machine of it
// (heldClaim), which its pod-update sweep and its delivery gate judge it by (podClaimRoles,
// supervise.Deps.DeliveryWaits), and, where the store holds no claim of token, its slot's name,
// which is the role of a claim named for its role. A numbered agent's slot (`critic-2`) names no
// role, and a row to it is delivered only to a claim this daemon supervises (deliverHeld).
func (r *outbox) recipientRole(ctx context.Context, token claim.Token) (claim.Role, error) {
	held, err := r.heldClaim(ctx, nil, token)
	if err != nil {
		return "", err
	}
	if role := held.Role; role != "" {
		return role, nil
	}
	slot, _ := token.Slot() // DecodeOutboxPayload validates the token.
	return claim.Role(slot), nil
}
