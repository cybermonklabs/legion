//go:build testhooks

package graph

import "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"

// Of is for a caller that holds only the server of core. A Server keeps nothing of its own, so each
// call may make one.
func Of(s *core.Server) *Server { return &Server{Server: s} }
