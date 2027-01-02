//go:build !(leancopy && cgo)

package leancopy

import "github.com/cybermonklabs/legion/packages/daemon/internal/core/agentsession/leancopy/leanlink"

var AgentSession = leanlink.Module{Name: "Cores.AgentSession.Link"}
