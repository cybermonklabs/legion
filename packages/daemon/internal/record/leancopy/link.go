//go:build leancopy && cgo

package leancopy

/*
#include <lean/lean.h>

lean_object* initialize_cores_Cores_Close_Link(uint8_t builtin);
lean_object* cores_close_roundtrip(uint32_t kind, lean_object* bytes);
lean_object* cores_close_judge(uint32_t kind, lean_object* bytes);

static void* lc_init(void) { return (void*)initialize_cores_Cores_Close_Link; }
static void* lc_roundtrip(void) { return (void*)cores_close_roundtrip; }
static void* lc_judge(void) { return (void*)cores_close_judge; }
*/
import "C"

import "github.com/sjawhar/legion/daemon/internal/core/leanlink"

var (
	// Copy is the close core's copy for the codec's round trip.
	Copy = leanlink.Module{Name: "Cores.Close.Link", InitFn: C.lc_init(), RoundTripFn: C.lc_roundtrip()}
	// Judge answers by its kind (JudgeWait and the others) through the round trip's signature: the
	// close core keeps no state, so its judge is one function of bytes, as the round trip is.
	Judge = leanlink.Module{Name: "Cores.Close.Link judge", InitFn: C.lc_init(), RoundTripFn: C.lc_judge()}
)
