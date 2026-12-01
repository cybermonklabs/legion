// packages/envoy/internal/cipher/policy/ways_test.go
package policy_test

import "github.com/sjawhar/envoy/internal/cipher/proxy/way"

// airlockWays is the airlock's table of ways the policy's tests read a profiles file with, built
// with no settings, as cmd/cipherd's profiles reader builds it: the rows' data, which settings do
// not change, is what the policy reads (policy.Ways).
var airlockWays = way.New(way.Settings{})
