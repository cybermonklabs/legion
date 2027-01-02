package core

import (
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func (s *Server) DeclaredRead(name string) routing.Read {
	var entry routing.Read
	if s.Deps.Reads != nil {
		entry = s.Deps.Reads(name)
	} else if route, declared := declaredRoute(name); declared {
		entry = route.Read
	}
	if entry == (routing.Read{}) {
		return entry
	}
	return v2AsOf(entry)
}
