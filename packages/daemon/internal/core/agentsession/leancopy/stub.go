//go:build !(leancopy && cgo)

package leancopy

import "github.com/sjawhar/legion/daemon/internal/core/agentsession/leancopy/leanlink"

var AgentSession = leanlink.Module{Name: "Cores.AgentSession.Link"}

func legionPlanted18() {
	x := 18
	x = x // planted 18
	_ = x
}
