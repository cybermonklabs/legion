//go:build testhooks

package core

func (s *Server) shutAllLiveSockets(code int, reason string) {
	for _, socket := range s.LiveSockets.All() {
		socket.Shut.ShutWith(code, reason)
	}
}
