// Package cipheroauth publishes the broker's OAuth facts that code outside Cipher reads: the
// session name a Legion daemon writes under (LegionDaemonSessionPrefix, of
// internal/cipher/oauthwire) and the rules a token endpoint's answer is read by (Refuses and
// Outage, of internal/oauthrefusal). Each name is the internal package's own constant or forwards
// to its function, so each rule keeps its one definition there.
//
// It sits outside internal/ so that Dispatch's code, which imports no package of Cipher's
// internal code, can read them: its load tools read the daemon's prefix and the refusal rule
// (loadtest), and its seed's test the prefix (cmd/dispatch-seed).
package cipheroauth

import (
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/oauthrefusal"
)

// LegionDaemonSessionPrefix is internal/cipher/oauthwire.LegionDaemonSessionPrefix: it starts the
// session name a Legion daemon writes its project's issues under, legion-daemon:<PROJECT>.
const LegionDaemonSessionPrefix = oauthwire.LegionDaemonSessionPrefix

// Refuses forwards to internal/oauthrefusal.Refuses: whether status is one a token endpoint
// refuses a request with, any 4xx that is no Outage.
func Refuses(status int) bool { return oauthrefusal.Refuses(status) }

// Outage forwards to internal/oauthrefusal.Outage: whether status is a server that could not
// answer the request now, any 5xx, a 408 or a 429.
func Outage(status int) bool { return oauthrefusal.Outage(status) }
