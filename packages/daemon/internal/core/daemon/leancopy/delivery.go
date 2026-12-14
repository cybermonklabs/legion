//go:build leancopy && cgo

package leancopy

/*
#include <lean/lean.h>

lean_object* initialize_cores_Cores_Daemon_DeliveryLink(uint8_t builtin);
lean_object* cores_daemon_delivery_load(lean_object* bytes);
lean_object* cores_daemon_delivery_step(lean_object* state, lean_object* bytes);
lean_object* cores_daemon_delivery_roundtrip(uint32_t kind, lean_object* bytes);

static void* ld_init(void) { return (void*)initialize_cores_Cores_Daemon_DeliveryLink; }
static void* ld_load(void) { return (void*)cores_daemon_delivery_load; }
static void* ld_step(void) { return (void*)cores_daemon_delivery_step; }
static void* ld_roundtrip(void) { return (void*)cores_daemon_delivery_roundtrip; }
*/
import "C"

import "github.com/sjawhar/legion/daemon/internal/core/leanlink"

// Delivery is the module Cores.Daemon.DeliveryLink, the copy of the routed step; the archive the
// daemon package's test binary links is lake build Cores.Daemon.Link:archive in internal/core/lean.
// Its encoders, readers and marks are in delivery_codec.go.
var Delivery = leanlink.Module{Name: "Cores.Daemon.DeliveryLink", InitFn: C.ld_init(), LoadFn: C.ld_load(),
	StepFn: C.ld_step(), RoundTripFn: C.ld_roundtrip()}
