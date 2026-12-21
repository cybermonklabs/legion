//go:build leancopy && cgo

// Package leancopy names the Lean model of the notice core for leanlink: the exports of the Lean
// module Cores.Notice.Link, whose archive is lake build Cores.Notice.Link:archive in
// internal/core/lean. Its encoders, readers and marks of the core's types are in codec.go.
package leancopy

/*
#include <lean/lean.h>

lean_object* initialize_cores_Cores_Notice_Link(uint8_t builtin);
lean_object* cores_notice_load(lean_object* bytes);
lean_object* cores_notice_step(lean_object* state, lean_object* bytes);
lean_object* cores_notice_carrier_step(lean_object* state, lean_object* bytes);
lean_object* cores_notice_roundtrip(uint32_t kind, lean_object* bytes);

static void* lc_init(void) { return (void*)initialize_cores_Cores_Notice_Link; }
static void* lc_load(void) { return (void*)cores_notice_load; }
static void* lc_step(void) { return (void*)cores_notice_step; }
static void* lc_carrier_step(void) { return (void*)cores_notice_carrier_step; }
static void* lc_roundtrip(void) { return (void*)cores_notice_roundtrip; }
*/
import "C"

import "github.com/sjawhar/legion/daemon/internal/core/leanlink"

var Core = leanlink.Module{Name: "Cores.Notice.Link", InitFn: C.lc_init(), LoadFn: C.lc_load(),
	StepFn: C.lc_step(), RoundTripFn: C.lc_roundtrip()}

var CarrierCore = leanlink.Module{Name: "Cores.Notice.Link.carrierStep", InitFn: C.lc_init(), LoadFn: C.lc_load(),
	StepFn: C.lc_carrier_step()}
