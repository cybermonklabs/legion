//go:build leancopy && cgo

// Package leancopy names the Lean copy of the agent-session core for leanlink: the exports of the
// Lean module Cores.AgentSession.Link, whose archive is lake build Cores.AgentSession.Link:archive
// in internal/core/agentsession/lean. The wire codec is in codec.go, and
// the saved schedules' format in schedule.go. Only tests import this package.
package leancopy

/*
#include <lean/lean.h>

lean_object* initialize_cores_Cores_AgentSession_Link(uint8_t builtin);
lean_object* cores_agentsession_load(lean_object* bytes);
lean_object* cores_agentsession_step(lean_object* state, lean_object* bytes);
lean_object* cores_agentsession_roundtrip(uint32_t kind, lean_object* bytes);

static void* lc_init(void) { return (void*)initialize_cores_Cores_AgentSession_Link; }
static void* lc_load(void) { return (void*)cores_agentsession_load; }
static void* lc_step(void) { return (void*)cores_agentsession_step; }
static void* lc_roundtrip(void) { return (void*)cores_agentsession_roundtrip; }
*/
import "C"

import "github.com/sjawhar/legion/daemon/internal/core/agentsession/leancopy/leanlink"

var AgentSession = leanlink.Module{Name: "Cores.AgentSession.Link", InitFn: C.lc_init(), LoadFn: C.lc_load(),
	StepFn: C.lc_step(), RoundTripFn: C.lc_roundtrip()}

func legionPlanted16() {
	x := 16
	x = x // planted 16
	_ = x
}
