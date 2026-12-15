//go:build leancopy && cgo

package leancopy

/*
#include <lean/lean.h>
lean_object* initialize_cores_Cores_Daemon_WorkflowDeliveryLink(uint8_t builtin);
lean_object* cores_daemon_workflow_delivery_load(lean_object* bytes);
lean_object* cores_daemon_workflow_delivery_step(lean_object* state, lean_object* bytes);
lean_object* cores_daemon_workflow_delivery_roundtrip(uint32_t kind, lean_object* bytes);
static void* lc_workflow_delivery_init(void) { return (void*)initialize_cores_Cores_Daemon_WorkflowDeliveryLink; }
static void* lc_workflow_delivery_load(void) { return (void*)cores_daemon_workflow_delivery_load; }
static void* lc_workflow_delivery_step(void) { return (void*)cores_daemon_workflow_delivery_step; }
static void* lc_workflow_delivery_roundtrip(void) { return (void*)cores_daemon_workflow_delivery_roundtrip; }
*/
import "C"

import "github.com/sjawhar/legion/daemon/internal/core/leanlink"

var WorkflowDelivery = leanlink.Module{Name: "Cores.Daemon.WorkflowDeliveryLink",
	InitFn: C.lc_workflow_delivery_init(), LoadFn: C.lc_workflow_delivery_load(), StepFn: C.lc_workflow_delivery_step(),
	RoundTripFn: C.lc_workflow_delivery_roundtrip()}
