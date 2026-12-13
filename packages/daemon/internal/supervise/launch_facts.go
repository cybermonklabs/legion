package supervise

import "github.com/sjawhar/legion/daemon/internal/runtime"

type ProcessBackend struct {
	Backend runtime.Backend `json:"backend"`
	Generation uint64 `json:"generation"`
	Incarnation string `json:"incarnation"`
}

func (p ProcessBackend) Matches(c Claim) bool {
	_, known := runtime.Backends[p.Backend]
	return known && p.Backend != "" && p.Generation != 0 && p.Generation == c.Generation &&
		c.Locator != nil && p.Incarnation == c.Locator.Incarnation
}

func launchedBackend(backend runtime.Backend, generation uint64, loc runtime.Locator) ProcessBackend {
	backend = runtime.Of(backend)
	if _, known := runtime.Backends[backend]; !known { return ProcessBackend{} }
	return ProcessBackend{Backend: backend, Generation: generation, Incarnation: loc.Incarnation}
}
