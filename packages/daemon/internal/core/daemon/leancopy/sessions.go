//go:build leancopy && cgo

package leancopy

/*
#include <lean/lean.h>

lean_object* initialize_cores_Cores_Daemon_SessionsLink(uint8_t builtin);
lean_object* cores_daemon_sessions_load(lean_object* bytes);
lean_object* cores_daemon_sessions_step(lean_object* state, lean_object* bytes);
lean_object* cores_daemon_sessions_roundtrip(uint32_t kind, lean_object* bytes);

static void* ls_init(void) { return (void*)initialize_cores_Cores_Daemon_SessionsLink; }
static void* ls_load(void) { return (void*)cores_daemon_sessions_load; }
static void* ls_step(void) { return (void*)cores_daemon_sessions_step; }
static void* ls_roundtrip(void) { return (void*)cores_daemon_sessions_roundtrip; }
*/
import "C"

import "github.com/sjawhar/legion/daemon/internal/core/leanlink"

// Sessions is the module Cores.Daemon.SessionsLink, the copy of the composed step of both cores and
// the table; the archive the daemon package's test binary links is lake build Cores.Daemon.Link:archive
// in internal/core/lean. Its encoders, readers and marks are in sessions_codec.go.
var Sessions = leanlink.Module{Name: "Cores.Daemon.SessionsLink", InitFn: C.ls_init(), LoadFn: C.ls_load(),
	StepFn: C.ls_step(), RoundTripFn: C.ls_roundtrip()}
