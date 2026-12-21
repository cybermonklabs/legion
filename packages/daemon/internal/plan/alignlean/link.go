//go:build leancopy && cgo

// Package alignlean binds the Lean plan alignment for the plan comparison test.
package alignlean

/*
#include <lean/lean.h>

lean_object* initialize_cores_Cores_PlanAlign_Link(uint8_t builtin);
lean_object* cores_plan_align_roundtrip(uint32_t kind, lean_object* bytes);

static void* align_init(void) { return (void*)initialize_cores_Cores_PlanAlign_Link; }
static void* align_roundtrip(void) { return (void*)cores_plan_align_roundtrip; }
*/
import "C"

import "github.com/sjawhar/legion/daemon/internal/core/leanlink"

var Copy = leanlink.Module{Name: "Cores.PlanAlign.Link", InitFn: C.align_init(), RoundTripFn: C.align_roundtrip()}
