// Package cipherwire publishes the secrets broker's wire facts (internal/cipher/wire) that the
// broker's callers outside its tree hold their own code to, so each fact keeps its one definition
// there. It holds only constants of that package: internal/cipher/wire stays the one place each
// is described and changed. It is a package of its own, outside internal/, so that Dispatch's
// tests read these facts without importing the broker's internal code.
package cipherwire

import "github.com/cybermonklabs/legion/packages/envoy/internal/cipher/wire"

// RelayedDeadline is internal/cipher/wire.RelayedDeadline: how long the broker lets the two routes
// Dispatch's server relays work (GET /v1/pending and POST /v1/grants/{id}/revoke-by-approver),
// which Dispatch's broker client must wait past.
const RelayedDeadline = wire.RelayedDeadline

// CallerMargin is internal/cipher/wire.CallerMargin: how far below a caller's timeout a bounded
// route must end, which Dispatch's broker client's window keeps past RelayedDeadline.
const CallerMargin = wire.CallerMargin
