// Package cipherwire publishes the secrets broker's wire facts (internal/cipher/wire) that the
// broker's callers outside its tree hold their own code to, so each fact keeps its one definition
// there. It holds only constants of that package: internal/cipher/wire stays the one place each
// is described and changed. It is a package of its own, outside internal/, because Dispatch's
// tests read it, and Dispatch imports no package under github.com/sjawhar/envoy/internal/ of
// Envoy's or the broker's.
package cipherwire

import "github.com/sjawhar/envoy/internal/cipher/wire"

// RelayedDeadline is internal/cipher/wire.RelayedDeadline: how long the broker lets the two routes
// Dispatch's server relays work (GET /v1/pending and POST /v1/grants/{id}/revoke-by-approver),
// which Dispatch's broker client must wait past.
const RelayedDeadline = wire.RelayedDeadline
