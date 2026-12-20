//go:build !(leancopy && cgo)

// Package leancopy names the Lean copy of the composed step's obligation table for leanlink: the
// exports of the Lean module Cores.Daemon.TableLink, whose archive is lake build
// Cores.Daemon.TableLink:archive in internal/core/lean. Its encoders, readers and marks of the
// table's types are in codec.go.
package leancopy

import "github.com/sjawhar/legion/daemon/internal/core/leanlink"

var Table = leanlink.Module{Name: "Cores.Daemon.TableLink"}
