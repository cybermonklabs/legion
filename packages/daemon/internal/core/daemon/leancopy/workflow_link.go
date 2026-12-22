//go:build leancopy && cgo

package leancopy

/*
#include <lean/lean.h>

lean_object* initialize_cores_Cores_Daemon_WorkflowLink(uint8_t builtin);
lean_object* cores_daemon_workflow_load(lean_object* bytes);
lean_object* cores_daemon_workflow_step(lean_object* state, lean_object* bytes);
lean_object* cores_daemon_workflow_step_fault_no_owner_check(lean_object* state, lean_object* bytes);
lean_object* cores_daemon_workflow_roundtrip(uint32_t kind, lean_object* bytes);

static void* lc_workflow_init(void) { return (void*)initialize_cores_Cores_Daemon_WorkflowLink; }
static void* lc_workflow_load(void) { return (void*)cores_daemon_workflow_load; }
static void* lc_workflow_step(void) { return (void*)cores_daemon_workflow_step; }
static void* lc_workflow_no_owner_check(void) { return (void*)cores_daemon_workflow_step_fault_no_owner_check; }
static void* lc_workflow_roundtrip(void) { return (void*)cores_daemon_workflow_roundtrip; }
*/
import "C"

import "github.com/sjawhar/legion/daemon/internal/core/leanlink"

// Workflow is the Lean copy of the routed step (Cores.Daemon.WorkflowLink, whose archive holds the
// table's and the workflow core's links too), and FaultNoOwnerCheck its planted comparison fault.
var (
	Workflow = leanlink.Module{Name: "Cores.Daemon.WorkflowLink", InitFn: C.lc_workflow_init(),
		LoadFn: C.lc_workflow_load(), StepFn: C.lc_workflow_step(), RoundTripFn: C.lc_workflow_roundtrip()}
	FaultNoOwnerCheck = leanlink.Module{Name: "Cores.Daemon.Faults.WorkflowCompare no_owner_check",
		InitFn: C.lc_workflow_init(), LoadFn: C.lc_workflow_load(), StepFn: C.lc_workflow_no_owner_check()}
)
