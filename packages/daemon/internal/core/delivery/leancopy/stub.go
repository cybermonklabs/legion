//go:build !(leancopy && cgo)

package leancopy

import "github.com/sjawhar/legion/daemon/internal/core/leanlink"

// Copy names the module Cores.Delivery.Link; this build links no Lean, so every call answers
// leanlink.ErrNotLinked.
var Copy = leanlink.Module{Name: "Cores.Delivery.Link"}
