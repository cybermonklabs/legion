//go:build !(leancopy && cgo)

package leancopy

import "github.com/sjawhar/legion/daemon/internal/core/leanlink"

// Delivery names the module Cores.Daemon.DeliveryLink; this build links no Lean, so every call
// answers leanlink.ErrNotLinked.
var Delivery = leanlink.Module{Name: "Cores.Daemon.DeliveryLink"}
