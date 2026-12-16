//go:build leancopy && cgo

package leancopy

/*
#include <lean/lean.h>

lean_object* initialize_cores_Cores_Workflow_Link(uint8_t builtin);
lean_object* cores_workflow_load(lean_object* bytes);
lean_object* cores_workflow_roundtrip(uint32_t kind, lean_object* bytes);
lean_object* cores_workflow_step(lean_object* state, lean_object* bytes);
lean_object* cores_workflow_recorded(lean_object* state, lean_object* bytes);
lean_object* cores_workflow_step_fault_moved_at(lean_object* state, lean_object* bytes);
lean_object* cores_workflow_step_fault_moved_back(lean_object* state, lean_object* bytes);

static void* lc_init(void) { return (void*)initialize_cores_Cores_Workflow_Link; }
static void* lc_load(void) { return (void*)cores_workflow_load; }
static void* lc_roundtrip(void) { return (void*)cores_workflow_roundtrip; }
static void* lc_step(void) { return (void*)cores_workflow_step; }
static void* lc_recorded(void) { return (void*)cores_workflow_recorded; }
static void* lc_moved_at(void) { return (void*)cores_workflow_step_fault_moved_at; }
static void* lc_moved_back(void) { return (void*)cores_workflow_step_fault_moved_back; }
*/
import "C"

import "github.com/sjawhar/legion/daemon/internal/core/leanlink"

var (
	Copy = leanlink.Module{Name: "Cores.Workflow.Link", InitFn: C.lc_init(), LoadFn: C.lc_load(),
		StepFn: C.lc_step(), RoundTripFn: C.lc_roundtrip()}
	// Recorded steps as Copy does and answers the encoding of Go's Recorded of each event's report.
	Recorded = leanlink.Module{Name: "Cores.Workflow.Link recorded", InitFn: C.lc_init(), LoadFn: C.lc_load(),
		StepFn: C.lc_recorded()}
	FaultMovedAt = leanlink.Module{Name: "Cores.Workflow.Faults.Compare moved_at", InitFn: C.lc_init(),
		LoadFn: C.lc_load(), StepFn: C.lc_moved_at()}
	FaultMovedBack = leanlink.Module{Name: "Cores.Workflow.Faults.Compare moved_back", InitFn: C.lc_init(),
		LoadFn: C.lc_load(), StepFn: C.lc_moved_back()}
)
