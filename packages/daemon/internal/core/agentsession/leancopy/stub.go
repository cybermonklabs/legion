//go:build !(leancopy && cgo)

// Package leancopy names the Lean copy of the agent-session core for leanlink: the exports of the
// Lean module Cores.AgentSession.Link, whose archive is lake build Cores.AgentSession.Link:archive
// in internal/core/lean. Its encoders, readers and marks of the core's types are in codec.go, and
// the saved schedules' format in schedule.go. Only tests import this package.
package leancopy

import "github.com/sjawhar/legion/daemon/internal/core/leanlink"

var AgentSession = leanlink.Module{Name: "Cores.AgentSession.Link"}
