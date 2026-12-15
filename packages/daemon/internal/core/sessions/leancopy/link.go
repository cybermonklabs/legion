//go:build leancopy && cgo

package leancopy

/*
#include <lean/lean.h>

lean_object* initialize_cores_Cores_Sessions_Link(uint8_t builtin);
lean_object* cores_sessions_load(lean_object* bytes);
lean_object* cores_sessions_step(lean_object* state, lean_object* bytes);
lean_object* cores_sessions_roundtrip(uint32_t kind, lean_object* bytes);

static void* lc_init(void) { return (void*)initialize_cores_Cores_Sessions_Link; }
static void* lc_load(void) { return (void*)cores_sessions_load; }
static void* lc_step(void) { return (void*)cores_sessions_step; }
static void* lc_roundtrip(void) { return (void*)cores_sessions_roundtrip; }
*/
import "C"

import "github.com/sjawhar/legion/daemon/internal/core/leanlink"

var Copy = leanlink.Module{Name: "Cores.Sessions.Link", InitFn: C.lc_init(), LoadFn: C.lc_load(), StepFn: C.lc_step(),
	RoundTripFn: C.lc_roundtrip()}
