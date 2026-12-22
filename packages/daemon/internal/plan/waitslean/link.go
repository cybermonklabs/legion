//go:build leancopy && cgo

// Package waitslean binds the plan-waits Lean archive for the plan comparison test.
package waitslean

/*
#include <lean/lean.h>

lean_object* initialize_cores_Cores_PlanWaits_Link(uint8_t builtin);
lean_object* cores_plan_waits_rank(uint32_t kind, lean_object* bytes);

static void* wait_init(void) { return (void*)initialize_cores_Cores_PlanWaits_Link; }
static void* wait_rank(void) { return (void*)cores_plan_waits_rank; }
*/
import "C"

import "github.com/sjawhar/legion/daemon/internal/core/leanlink"

var Copy = leanlink.Module{Name: "Cores.PlanWaits.Link", InitFn: C.wait_init(), RoundTripFn: C.wait_rank()}
