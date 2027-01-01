//go:build !(leancopy && cgo)

package leancopy

import "github.com/sjawhar/legion/daemon/internal/core/lean/leanlink"

var TaskGraph = leanlink.Module{Name: "Cores.TaskGraph.Link"}
