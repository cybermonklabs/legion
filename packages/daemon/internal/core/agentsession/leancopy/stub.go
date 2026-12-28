//go:build !(leancopy && cgo)

package leancopy

import "github.com/sjawhar/legion/daemon/internal/core/agentsession/leancopy/leanlink"

var AgentSession = leanlink.Module{Name: "Cores.AgentSession.Link"}
