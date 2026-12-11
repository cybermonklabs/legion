package approval

import "github.com/sjawhar/envoy/internal/cipher/requests"

// PageToken is pageToken over a form's printed records and its record=digest fields, read as
// ServeDecide reads them (scopeDigests), for a test that needs a page's token at an expiry no page
// renders: one already past, from the session secret its browser holds. A field scopeDigests
// refuses is the calling test's own mistake, and panics.
func PageToken(secret []byte, expires int64, printed, scopes []string) string {
	digests, ok := scopeDigests(scopes)
	if !ok {
		panic("approval.PageToken: a scope_digest field is not record=digest")
	}
	return pageToken(secret, expires, printed, digests, nil)
}

// ReplicaWithMachine constructs another page process on the same configuration.
func ReplicaWithMachine(p *Page, machine *requests.Machine) (*Page, error) {
	cfg := p.cfg
	cfg.Machine = machine
	return New(cfg)
}
