//go:build leancopy && cgo

// Package leancopy names the Lean copy of internal/core for leanlink: the exports of the Lean module
// Cores.Core.Link. Its archive is lake build Cores.Core.Link:archive in internal/core/lean.
package leancopy

/*
#include <lean/lean.h>

lean_object* initialize_cores_Cores_Core_Link(uint8_t builtin);
lean_object* cores_core_roundtrip(uint32_t kind, lean_object* bytes);

static void* lc_init(void) { return (void*)initialize_cores_Cores_Core_Link; }
static void* lc_roundtrip(void) { return (void*)cores_core_roundtrip; }
*/
import "C"

import "github.com/sjawhar/legion/daemon/internal/core/leanlink"

var Copy = leanlink.Module{Name: "Cores.Core.Link", InitFn: C.lc_init(), RoundTripFn: C.lc_roundtrip()}
