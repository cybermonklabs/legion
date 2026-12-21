//go:build !(leancopy && cgo)

// Package leancopy names the Lean model of the notice core for leanlink: the exports of the Lean
// module Cores.Notice.Link, whose archive is lake build Cores.Notice.Link:archive in
// internal/core/lean. Its encoders, readers and marks of the core's types are in codec.go.
package leancopy

import "github.com/sjawhar/legion/daemon/internal/core/leanlink"

var Core = leanlink.Module{Name: "Cores.Notice.Link"}

var CarrierCore = leanlink.Module{Name: "Cores.Notice.Link.carrierStep"}
