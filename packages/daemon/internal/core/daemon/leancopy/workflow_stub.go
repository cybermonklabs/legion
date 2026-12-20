//go:build !(leancopy && cgo)

package leancopy

import "github.com/sjawhar/legion/daemon/internal/core/leanlink"

var (
	Workflow          = leanlink.Module{Name: "Cores.Daemon.WorkflowLink"}
	FaultNoOwnerCheck = leanlink.Module{Name: "Cores.Daemon.Faults.WorkflowCompare no_owner_check"}
)
