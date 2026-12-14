//go:build !(leancopy && cgo)

package leancopy

import "github.com/sjawhar/legion/daemon/internal/core/leanlink"

var (
	Copy           = leanlink.Module{Name: "Cores.Workflow.Link"}
	Recorded       = leanlink.Module{Name: "Cores.Workflow.Link recorded"}
	FaultMovedAt   = leanlink.Module{Name: "Cores.Workflow.Faults.Compare moved_at"}
	FaultMovedBack = leanlink.Module{Name: "Cores.Workflow.Faults.Compare moved_back"}
)
