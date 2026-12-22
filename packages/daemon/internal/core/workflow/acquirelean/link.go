//go:build leancopy && cgo

// Package acquirelean names the Lean copy of the workflow core's take-in rule for leanlink: the export
// of the Lean module Cores.Workflow.Acquire.Link, whose archive is
// //packages/daemon/internal/core/lean:acquire_archive.
package acquirelean

/*
#include <lean/lean.h>

lean_object* initialize_cores_Cores_Workflow_Acquire_Link(uint8_t builtin);
lean_object* cores_workflow_acquire(uint32_t kind, lean_object* bytes);

static void* acquire_init(void) { return (void*)initialize_cores_Cores_Workflow_Acquire_Link; }
static void* acquire_roundtrip(void) { return (void*)cores_workflow_acquire; }
*/
import "C"

import "github.com/sjawhar/legion/daemon/internal/core/leanlink"

// Copy answers type number 0 with the copy's decision of an encoded AcquireRequest, and type number 1
// with its TakenInMayStart of two encoded Booleans.
var Copy = leanlink.Module{Name: "Cores.Workflow.Acquire.Link", InitFn: C.acquire_init(),
	RoundTripFn: C.acquire_roundtrip()}
