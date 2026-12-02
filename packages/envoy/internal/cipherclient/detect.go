// packages/envoy/internal/cipherclient/detect.go
package cipherclient

import "github.com/sjawhar/envoy/internal/cipher/identity"

// Skipped is one place a detector looked and found nothing it could trade, and why, in words a
// refusal prints as they stand.
type Skipped = identity.Skipped
