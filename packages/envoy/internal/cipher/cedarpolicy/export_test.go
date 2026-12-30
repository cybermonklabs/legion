package cedarpolicy

import "github.com/sjawhar/envoy/internal/cipher/policy"

// DecidedAtForTest is the repositories at each of which an action on name is decided, and nil for one
// question with an empty target.
func (s *Snapshot) DecidedAtForTest(action policy.Action, name string, target policy.Target) []string {
	return s.decidedAt(action, name, target)
}
