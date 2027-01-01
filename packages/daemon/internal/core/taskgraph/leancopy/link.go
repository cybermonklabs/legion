//go:build leancopy && cgo

// Package leancopy names the Lean copy of taskgraph.Decide for leanlink: the export of the Lean
// module Cores.TaskGraph.Link in internal/core/taskgraph/lean. Only tests import this package.
package leancopy

/*
#include <lean/lean.h>

lean_object* initialize_cores_Cores_TaskGraph_Link(uint8_t builtin);
lean_object* cores_taskgraph_decide(uint32_t kind, lean_object* bytes);

static void* lc_init(void) { return (void*)initialize_cores_Cores_TaskGraph_Link; }
static void* lc_decide(void) { return (void*)cores_taskgraph_decide; }
*/
import "C"

import "github.com/sjawhar/legion/daemon/internal/core/agentsession/leancopy/leanlink"

var TaskGraph = leanlink.Module{Name: "Cores.TaskGraph.Link", InitFn: C.lc_init(), RoundTripFn: C.lc_decide()}
