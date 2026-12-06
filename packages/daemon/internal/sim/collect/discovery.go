package collect

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"

	"github.com/sjawhar/legion/daemon/internal/sim/raw"
)

// writeDiscoveryScope records the census repository as the one discovery scope. A collection
// that names none writes no scope: no repository's pull requests are its population. Another
// repository that is skipped or unreadable is no gap of the census repository's population.
func (c *collection) writeDiscoveryScope() error {
	if c.out == "" || c.census == "" {
		return nil
	}
	body, err := json.Marshal(raw.DiscoveryScope{Repositories: []string{c.census}, Reasons: []raw.DiscoveryProblem{}})
	if err != nil {
		return err
	}
	if held, whole, err := c.held(raw.RawDiscoveryFile); err != nil {
		return err
	} else if whole && bytes.Equal(held, body) {
		digest := sha256.Sum256(held)
		return c.took(raw.RawDiscoveryFile, digest[:])
	}
	return c.put(raw.RawDiscoveryFile, body)
}
