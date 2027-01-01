//go:build !(leancopy && cgo)

package leancopy

import "github.com/sjawhar/legion/daemon/internal/core/agentsession/leancopy/leanlink"

var TaskGraph = leanlink.Module{Name: "Cores.TaskGraph.Link"}
