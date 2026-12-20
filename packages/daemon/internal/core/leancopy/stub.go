//go:build !(leancopy && cgo)

// Package leancopy names the Lean copy of internal/core for leanlink: the exports of the Lean module
// Cores.Core.Link. Its archive is lake build Cores.Core.Link:archive in internal/core/lean.
package leancopy

import "github.com/sjawhar/legion/daemon/internal/core/leanlink"

var Copy = leanlink.Module{Name: "Cores.Core.Link"}
