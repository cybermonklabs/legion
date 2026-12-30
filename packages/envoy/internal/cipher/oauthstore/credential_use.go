package oauthstore

import "github.com/sjawhar/envoy/internal/cipher/oauthwire"

// CredentialUse reads nullable facts through the claims' existing storage spelling. An absent
// held_for claim is not an explicit empty identity, and scope alone does not change authority.
func CredentialUse(principal string, claims oauthwire.Claims) oauthwire.NumberedUse {
	use := oauthwire.NumberedUse{Kind: oauthwire.UseRecord, Session: claims.Session, Principal: &principal, Principals: []string{}, CoveredBy: []int64{}}
	extra := claims.Extra()
	if value, ok := extra[oauthwire.ClaimPerson].(string); ok {
		use.Person = &value
	}
	if value, ok := extra[oauthwire.ClaimService].(string); ok {
		use.Service = &value
	}
	if value, ok := extra[oauthwire.ClaimHeldFor].(string); ok {
		use.HeldFor = &value
	}
	if value, ok := extra[oauthwire.ClaimProjectScope].(string); ok {
		use.ProjectScope = &value
	}
	if claims.Projects != nil {
		projects := claims.Projects
		use.Projects = &projects
	}
	return use
}
