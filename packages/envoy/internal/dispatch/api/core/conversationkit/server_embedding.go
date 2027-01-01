package conversationkit

import "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"

// Server is the core server with the methods of this package.
type Server struct {
	*core.Server
}

// Of is for a caller that holds only the server of core. A Server keeps nothing of its own, so each
// call may make one.
func Of(s *core.Server) *Server { return &Server{Server: s} }
