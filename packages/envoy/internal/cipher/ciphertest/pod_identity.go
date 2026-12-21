package ciphertest

// PodAudience is the audience MintAccountToken already signs for.
// A scratch Dispatch uses it as DISPATCH_OIDC_AUDIENCE, without another verifier.
func (r *Rig) PodAudience() string { return podAudience }
