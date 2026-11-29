//go:build leanclassify

package classify

/*
#cgo CFLAGS: -I${SRCDIR}/leancore/dist/include
#cgo LDFLAGS: -L${SRCDIR}/leancore/dist/lib -Wl,--start-group -lleanclassify -lInit -lleanrt -Wl,--end-group -lc++ -lc++abi -lgmp -luv -lpthread -ldl -lm -lrt
#include <lean/lean.h>
#include <signal.h>
#include <stdlib.h>
#include <string.h>

lean_object* initialize_leancore_Classify(uint8_t builtin);
lean_object* lc_step(lean_object* request);
void lean_initialize_thread(void);

// Signals whose handlers the Go runtime installs and Lean's runtime may replace (its stack-overflow
// guard takes SIGSEGV and SIGBUS, and its IO setup SIGPIPE). Go needs its own: a nil dereference
// in Go is a SIGSEGV its handler turns into a panic.
static const int lc_guarded[] = {SIGSEGV, SIGBUS, SIGPIPE};
#define LC_GUARDED (sizeof(lc_guarded) / sizeof(lc_guarded[0]))

// Set on the threads that ran lean_initialize_thread (or the module initializer). cgo calls run on
// whichever OS thread the goroutine is on, so each thread is made ready on its first call.
static __thread int lc_thread_ready;

// lc_init runs the module initializer once, on the calling thread, and puts back the handlers it
// replaced. It returns a bit mask of the guarded signals whose handler Lean had replaced (bit i for
// lc_guarded[i]), or -1 when the initializer failed.
static int lc_init(void) {
	struct sigaction saved[LC_GUARDED], after;
	int replaced = 0;
	for (size_t i = 0; i < LC_GUARDED; i++) sigaction(lc_guarded[i], NULL, &saved[i]);
	lean_set_panic_messages(false);
	lean_object* res = initialize_leancore_Classify(1);
	lean_set_panic_messages(true);
	int ok = lean_io_result_is_ok(res);
	lean_dec_ref(res);
	lean_io_mark_end_initialization();
	for (size_t i = 0; i < LC_GUARDED; i++) {
		sigaction(lc_guarded[i], NULL, &after);
		if (after.sa_handler != saved[i].sa_handler || after.sa_flags != saved[i].sa_flags) replaced |= 1 << i;
		sigaction(lc_guarded[i], &saved[i], NULL);
	}
	lc_thread_ready = 1;
	return ok ? replaced : -1;
}

// lc_call hands request to the Lean step and returns its answer in a buffer the caller frees.
static char* lc_call(const char* request, size_t n, size_t* answer_len) {
	if (!lc_thread_ready) {
		lean_initialize_thread();
		lc_thread_ready = 1;
	}
	lean_object* answer = lc_step(lean_mk_string_from_bytes(request, n));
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
	"sync/atomic"
	"unsafe"
)

var (
	leanOnce     sync.Once
	leanReplaced int
	// leanCalls counts the calls into the Lean implementation, so a test run can say how many of
	// its tests reached it.
	leanCalls atomic.Int64
)

// leanInit runs the Lean module initializer once per process and panics if it failed.
func leanInit() {
	leanOnce.Do(func() {
		leanReplaced = int(C.lc_init())
		if leanReplaced < 0 {
			panic("classify: the Lean module initializer failed")
		}
	})
}

// leanCall sends one request to the Lean step and returns its answer.
func leanCall(request []byte) []byte {
	leanInit()
	leanCalls.Add(1)
	var n C.size_t
	var p *C.char
	if len(request) > 0 {
		p = (*C.char)(unsafe.Pointer(&request[0]))
	}
	out := C.lc_call(p, C.size_t(len(request)), &n)
	defer C.free(unsafe.Pointer(out))
	return C.GoBytes(unsafe.Pointer(out), C.int(n))
}

// leanSignalsReplaced is the bit mask of lc_guarded signals (SIGSEGV, SIGBUS, SIGPIPE) whose Go
// handler the Lean initializer had replaced before lc_init put it back.
func leanSignalsReplaced() int {
	leanInit()
	return leanReplaced
}
