//go:build !(leancopy && cgo)

package leancopy

import "github.com/sjawhar/legion/daemon/internal/core/leanlink"

var (
	Copy            = leanlink.Module{Name: "Cores.Workflow.Link"}
	FaultMovedAt    = leanlink.Module{Name: "Cores.Workflow.Faults.Compare moved_at"}
	FaultMovedBack  = leanlink.Module{Name: "Cores.Workflow.Faults.Compare moved_back"}
	ReadAnswer      = leanlink.Module{Name: "Cores.Workflow.Link read answer"}
	ChildFirstStart = leanlink.Module{Name: "Cores.Workflow.Link child first start"}
)
