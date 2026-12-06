package approval

import "github.com/sjawhar/envoy/internal/cipher/requests"

// PageToken is pageToken, for a test that needs a page's token at an expiry no page renders: one
// already past, from the session secret its browser holds.
var PageToken = pageToken

// ReplicaWithMachine constructs another page process on the same configuration.
func ReplicaWithMachine(p *Page, machine *requests.Machine) (*Page, error) {
	cfg := p.cfg
	cfg.Machine = machine
	return New(cfg)
}
