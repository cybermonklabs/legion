//go:build leancopy && cgo

// Package acquirelean names the Lean copy of the workflow core's acquisition rules for leanlink: the export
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

// Copy answers type 0 with Acquire of an encoded request, type 1 with TakenInMayStart of two
// Booleans, and type 2 with the AcknowledgeTakeover outcome string for a request, session and revision.
var Copy = leanlink.Module{Name: "Cores.Workflow.Acquire.Link", InitFn: C.acquire_init(),
	RoundTripFn: C.acquire_roundtrip()}
