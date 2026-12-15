//go:build leancopy && cgo

package leancopy

/*
#include <lean/lean.h>

lean_object* initialize_cores_Cores_Delivery_Link(uint8_t builtin);
lean_object* cores_delivery_load(lean_object* bytes);
lean_object* cores_delivery_step(lean_object* held, lean_object* bytes);
lean_object* cores_delivery_roundtrip(uint32_t kind, lean_object* bytes);

static void* lc_init(void) { return (void*)initialize_cores_Cores_Delivery_Link; }
static void* lc_load(void) { return (void*)cores_delivery_load; }
static void* lc_step(void) { return (void*)cores_delivery_step; }
static void* lc_roundtrip(void) { return (void*)cores_delivery_roundtrip; }
*/
import "C"

import "github.com/sjawhar/legion/daemon/internal/core/leanlink"

// Copy is the module Cores.Delivery.Link; its archive is lake build Cores.Delivery.Link:archive in
// internal/core/lean.
var Copy = leanlink.Module{Name: "Cores.Delivery.Link", InitFn: C.lc_init(), LoadFn: C.lc_load(),
	StepFn: C.lc_step(), RoundTripFn: C.lc_roundtrip()}
