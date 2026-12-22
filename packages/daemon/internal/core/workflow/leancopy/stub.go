//go:build !(leancopy && cgo)

package leancopy

import "github.com/sjawhar/legion/daemon/internal/core/leanlink"

var (
	Copy                = leanlink.Module{Name: "Cores.Workflow.Link"}
	FaultMovedAt        = leanlink.Module{Name: "Cores.Workflow.Faults.Compare moved_at"}
	FaultMovedBack      = leanlink.Module{Name: "Cores.Workflow.Faults.Compare moved_back"}
	FaultUnspentDropped = leanlink.Module{Name: "Cores.Workflow.Faults.Compare unspent_dropped"}
	ReadAnswer          = leanlink.Module{Name: "Cores.Workflow.Link read answer"}
	ChildTodo           = leanlink.Module{Name: "Cores.Workflow.Link child todo"}
)
