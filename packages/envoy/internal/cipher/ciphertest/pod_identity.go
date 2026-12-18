package ciphertest

// PodIssuerURL is the existing local issuer MintAccountToken signs under.
// A scratch Dispatch can trust it through DISPATCH_OIDC_ISSUER.
func (r *Rig) PodIssuerURL() string { return r.podIssuer.URL() }

// PodAudience is the audience MintAccountToken already signs for.
// A scratch Dispatch uses it as DISPATCH_OIDC_AUDIENCE, without another verifier.
func (r *Rig) PodAudience() string { return podAudience }
