//go:build leancopy && cgo

package leancopy

/*
#include <lean/lean.h>

lean_object* initialize_cores_Cores_Workflow_Link(uint8_t builtin);
lean_object* cores_workflow_load(lean_object* bytes);
lean_object* cores_workflow_roundtrip(uint32_t kind, lean_object* bytes);
lean_object* cores_workflow_step(lean_object* state, lean_object* bytes);
lean_object* cores_workflow_step_fault_moved_at(lean_object* state, lean_object* bytes);
lean_object* cores_workflow_step_fault_moved_back(lean_object* state, lean_object* bytes);
lean_object* cores_workflow_step_fault_unspent_dropped(lean_object* state, lean_object* bytes);
lean_object* cores_workflow_read_answer(uint32_t kind, lean_object* bytes);
lean_object* cores_workflow_child_todo(uint32_t kind, lean_object* bytes);
lean_object* cores_workflow_parent_status(uint32_t kind, lean_object* bytes);
lean_object* cores_workflow_incomplete_subtree(uint32_t kind, lean_object* bytes);
lean_object* cores_workflow_tree_close(uint32_t kind, lean_object* bytes);

static void* lc_init(void) { return (void*)initialize_cores_Cores_Workflow_Link; }
static void* lc_load(void) { return (void*)cores_workflow_load; }
static void* lc_roundtrip(void) { return (void*)cores_workflow_roundtrip; }
static void* lc_step(void) { return (void*)cores_workflow_step; }
static void* lc_moved_at(void) { return (void*)cores_workflow_step_fault_moved_at; }
static void* lc_moved_back(void) { return (void*)cores_workflow_step_fault_moved_back; }
static void* lc_unspent_dropped(void) { return (void*)cores_workflow_step_fault_unspent_dropped; }
static void* lc_read_answer(void) { return (void*)cores_workflow_read_answer; }
static void* lc_child_todo(void) { return (void*)cores_workflow_child_todo; }
static void* lc_parent_status(void) { return (void*)cores_workflow_parent_status; }
static void* lc_incomplete_subtree(void) { return (void*)cores_workflow_incomplete_subtree; }
static void* lc_tree_close(void) { return (void*)cores_workflow_tree_close; }
*/
import "C"

import "github.com/sjawhar/legion/daemon/internal/core/leanlink"

var (
	Copy = leanlink.Module{Name: "Cores.Workflow.Link", InitFn: C.lc_init(), LoadFn: C.lc_load(),
		StepFn: C.lc_step(), RoundTripFn: C.lc_roundtrip()}
	FaultMovedAt = leanlink.Module{Name: "Cores.Workflow.Faults.Compare moved_at", InitFn: C.lc_init(),
		LoadFn: C.lc_load(), StepFn: C.lc_moved_at()}
	FaultMovedBack = leanlink.Module{Name: "Cores.Workflow.Faults.Compare moved_back", InitFn: C.lc_init(),
		LoadFn: C.lc_load(), StepFn: C.lc_moved_back()}
	FaultUnspentDropped = leanlink.Module{Name: "Cores.Workflow.Faults.Compare unspent_dropped", InitFn: C.lc_init(),
		LoadFn: C.lc_load(), StepFn: C.lc_unspent_dropped()}
	// ReadAnswer is the copy's models of a read (Link.readAnswerBytes), which has the round trip's
	// shape; the kind names the model (ReadAnswerWrite, ReadDigestOnlyMatch, ReadDigestOnlyNoMatch).
	ReadAnswer = leanlink.Module{Name: "Cores.Workflow.Link read answer", InitFn: C.lc_init(),
		RoundTripFn: C.lc_read_answer()}
	ChildTodo = leanlink.Module{Name: "Cores.Workflow.Link child todo", InitFn: C.lc_init(),
		RoundTripFn: C.lc_child_todo()}
	parentStatusCopy = leanlink.Module{Name: "Cores.Workflow.Link parent status", InitFn: C.lc_init(),
		RoundTripFn: C.lc_parent_status()}
	incompleteSubtreeCopy = leanlink.Module{Name: "Cores.Workflow.Link incomplete subtree", InitFn: C.lc_init(),
		RoundTripFn: C.lc_incomplete_subtree()}
	treeCloseCopy = leanlink.Module{Name: "Cores.Workflow.Link tree close", InitFn: C.lc_init(),
		RoundTripFn: C.lc_tree_close()}
)
