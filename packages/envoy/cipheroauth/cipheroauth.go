// Package cipheroauth publishes the broker's OAuth facts that code outside Cipher reads: the
// session name a Legion daemon writes under (LegionDaemonSessionPrefix, of
// internal/cipher/oauthwire) and the rule a token endpoint's refusal is read by (Refuses, of
// internal/oauthrefusal). Each name is the internal package's own constant or forwards to its
// function, so each rule keeps its one definition there.
//
// It sits outside internal/ so that Dispatch's load tools (loadtest), which read the daemon's
// prefix and the refusal rule, and its seed's test (cmd/dispatch-seed), which reads the prefix,
// read them without importing Cipher's internal code.
package cipheroauth

import (
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/oauthrefusal"
)

// LegionDaemonSessionPrefix is internal/cipher/oauthwire.LegionDaemonSessionPrefix: it starts the
// session name a Legion daemon writes its project's issues under, legion-daemon:<PROJECT>.
const LegionDaemonSessionPrefix = oauthwire.LegionDaemonSessionPrefix

const (
	ScopeLegionRuntime         = oauthwire.ScopeLegionRuntime
	LegionRuntimeSessionPrefix = oauthwire.LegionRuntimeSessionPrefix
)

// Refuses forwards to internal/oauthrefusal.Refuses: whether status is one a token endpoint
// refuses a request with, any 4xx that is no outage (internal/oauthrefusal.Outage).
func Refuses(status int) bool { return oauthrefusal.Refuses(status) }
