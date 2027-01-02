//go:build leanlink && cgo

package lean

/*
#cgo CFLAGS: -I${SRCDIR}/.lake/build/cgo/include
#cgo LDFLAGS: -Wl,--start-group
#cgo LDFLAGS: ${SRCDIR}/.lake/build/cgo/libairlock_Airlock.a
#cgo LDFLAGS: ${SRCDIR}/.lake/build/cgo/libairlock_LeanWire.a
#cgo LDFLAGS: ${SRCDIR}/.lake/build/cgo/libairlock_CipherBytes.a
#cgo LDFLAGS: ${SRCDIR}/.lake/build/cgo/libInit.a
#cgo LDFLAGS: ${SRCDIR}/.lake/build/cgo/libleanrt.a
#cgo LDFLAGS: ${SRCDIR}/.lake/build/cgo/libc++.a
#cgo LDFLAGS: ${SRCDIR}/.lake/build/cgo/libc++abi.a
#cgo LDFLAGS: ${SRCDIR}/.lake/build/cgo/libunwind.a
#cgo LDFLAGS: ${SRCDIR}/.lake/build/cgo/libgmp.a
#cgo LDFLAGS: ${SRCDIR}/.lake/build/cgo/libuv.a
#cgo LDFLAGS: -Wl,--end-group -lpthread -ldl -lm -lrt
#include <lean/lean.h>
#include <signal.h>
#include <stdlib.h>
#include <string.h>

lean_object* initialize_airlock_Airlock_Link(uint8_t builtin);
lean_object* airlock_serve(lean_object* line);
void lean_initialize_thread(void);

// The signals whose handlers the Go runtime installs and Lean's runtime may replace: its
// stack-overflow guard takes SIGSEGV and SIGBUS, and its IO setup SIGPIPE. Go needs its own, since
// a nil dereference in Go is a SIGSEGV its handler turns into a panic.
static const int guarded[] = {SIGSEGV, SIGBUS, SIGPIPE};
#define GUARDED (sizeof(guarded) / sizeof(guarded[0]))

// Set on each thread that ran lean_initialize_thread or the module initializer. A cgo call runs
// on whichever OS thread its goroutine is on, so each thread is made ready on its first call.
static __thread int thread_ready;

// init_copy runs the module initializer once, on the calling thread, puts back the handlers of
// the guarded signals, and answers 1, or 0 when the initializer failed.
static int init_copy(void) {
	struct sigaction saved[GUARDED];
	for (size_t i = 0; i < GUARDED; i++) sigaction(guarded[i], NULL, &saved[i]);
	lean_set_panic_messages(false);
	lean_object* res = initialize_airlock_Airlock_Link(1);
	lean_set_panic_messages(true);
	int ok = lean_io_result_is_ok(res);
	lean_dec_ref(res);
	lean_io_mark_end_initialization();
	for (size_t i = 0; i < GUARDED; i++) sigaction(guarded[i], &saved[i], NULL);
	thread_ready = 1;
	return ok;
}

// serve hands one line to the copy and answers its answer in a buffer the caller frees.
static char* serve(const char* line, size_t n, size_t* answer_len) {
	if (!thread_ready) {
		lean_initialize_thread();
		thread_ready = 1;
	}
	lean_object* answer = airlock_serve(lean_mk_string_from_bytes(line, n));
	size_t len = lean_string_size(answer) - 1;
	char* out = malloc(len ? len : 1);
	memcpy(out, lean_string_cstr(answer), len);
	lean_dec_ref(answer);
	*answer_len = len;
	return out;
}
*/
import "C"

import (
	"sync"
	"unsafe"
)

var initOnce sync.Once

// Serve answers one line of the call protocol (LeanWire.serve in packages/envoy/leanwire)
// with the linked Lean copy. It runs the copy's module initializer on its first call and panics
// when that fails, since no answer of a copy that did not start would mean anything.
func Serve(line []byte) []byte {
	initOnce.Do(func() {
		if C.init_copy() != 1 {
			panic("proxyrules/lean: the Lean copy's module initializer failed")
		}
	})
	var p *C.char
	if len(line) > 0 {
		p = (*C.char)(unsafe.Pointer(&line[0]))
	}
	var n C.size_t
	out := C.serve(p, C.size_t(len(line)), &n)
	defer C.free(unsafe.Pointer(out))
	return C.GoBytes(unsafe.Pointer(out), C.int(n))
}
