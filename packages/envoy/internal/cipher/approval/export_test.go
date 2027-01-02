package approval

import "github.com/cybermonklabs/legion/packages/envoy/internal/cipher/requests"

func PageToken(secret []byte, expires int64, printed, scopes []string) string {
	digests, ok := scopeDigests(scopes)
	if !ok {
		panic("approval.PageToken: a scope_digest field is not record=digest")
	}
	return pageToken(secret, expires, printed, digests)
}

func ReplicaWithMachine(p *Page, machine *requests.Machine) (*Page, error) {
	cfg := p.cfg
	cfg.Machine = machine
	return New(cfg)
}
