//go:build !(leancopy && cgo)

package leancopy

import "github.com/sjawhar/legion/daemon/internal/core/leanlink"

// Sessions names the module Cores.Daemon.SessionsLink; this build links no Lean, so every call
// answers leanlink.ErrNotLinked.
var Sessions = leanlink.Module{Name: "Cores.Daemon.SessionsLink"}
