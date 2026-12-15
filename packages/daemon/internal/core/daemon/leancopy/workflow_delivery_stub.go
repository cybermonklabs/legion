//go:build !(leancopy && cgo)

package leancopy

import "github.com/sjawhar/legion/daemon/internal/core/leanlink"

var WorkflowDelivery = leanlink.Module{Name: "Cores.Daemon.WorkflowDeliveryLink"}
