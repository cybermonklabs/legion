package daemon

import "github.com/sjawhar/legion/daemon/internal/claim"

// recipientRole is the role of token's claim: the role of the step its agent runs, as the claim's
// machine holds it, which its pod-update sweep and its delivery gate judge it by (podClaimRoles,
// supervise.Deps.DeliveryWaits), and, where this daemon supervises no claim of token, its slot's
// name, which is the role of a claim named for its role. A numbered agent's slot (`critic-2`) names
// no role, and a row to it is delivered only to a claim this daemon supervises (deliverHeld).
func (r *outbox) recipientRole(token claim.Token) claim.Role {
	if role := r.supervisedClaim(token).Claim.Role; role != "" {
		return role
	}
	slot, _ := token.Slot() // DecodeOutboxPayload validates the token.
	return claim.Role(slot)
}
