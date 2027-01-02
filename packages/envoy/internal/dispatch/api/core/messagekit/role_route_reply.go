package messagekit

import (
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type RoleHolderReply struct {
	RouteForAPI string `json:"-" dispatch:"private"`
	Named       bool   `json:"-" dispatch:"private"`
}

func (r RoleHolderReply) Allows(route string) bool {
	return r.Named && r.RouteForAPI == route
}

// Route is the only route that Allows takes, and empty where it takes none.
func (r RoleHolderReply) Route() string {
	if !r.Named {
		return ""
	}
	return r.RouteForAPI
}

func ActsForSuccessorPrincipal(actor model.Actor, actsFor, principal string) bool {
	if !actor.Proven {
		return true
	}
	return actsFor != "" && actsFor == principal
}
