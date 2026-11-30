//go:build leanlink && cgo

package lean

/*
#cgo CFLAGS: -I${SRCDIR}/.lake/build/cgo/include
#cgo LDFLAGS: -L${SRCDIR}/.lake/build/cgo -lclassifylink -lpthread -ldl -lm -lrt
#include <lean/lean.h>
#include <signal.h>

lean_object* initialize_classify_Classify_Link(uint8_t builtin);
lean_object* classify_serve(lean_object* line);
void lean_initialize_thread(void);

// Set on each thread that ran lean_initialize_thread or the module initializer. A cgo call runs
// on whichever OS thread its goroutine is on, so each thread is made ready on its first call.
static __thread int thread_ready;

// What init_copy answers.
enum { copy_started, copy_failed, copy_signals_lost };

// init_copy runs the module initializer once, on the calling thread, and puts back what the Lean
// runtime's own setup changed of the Go runtime's signal handling: the handler of each signal
// (Lean ignores SIGPIPE, and takes SIGSEGV and SIGBUS where no handler is installed) and the
// calling thread's alternate signal stack (Lean's stack-overflow guard installs one of
// SIGSTKSZ bytes in place of Go's 32 KiB one, which Go's handlers run on). Go needs its own: a
// nil dereference in Go is a SIGSEGV its handler turns into a panic.
static int init_copy(void) {
	struct sigaction saved[NSIG];
	stack_t saved_stack;
	for (int s = 1; s < NSIG; s++) sigaction(s, NULL, &saved[s]);
	sigaltstack(NULL, &saved_stack);
	lean_set_panic_messages(false);
	lean_object* res = initialize_classify_Classify_Link(1);
	lean_set_panic_messages(true);
	int started = lean_io_result_is_ok(res);
	if (!started) lean_io_result_show_error(res);
	lean_dec_ref(res);
	lean_io_mark_end_initialization();
	int kept = sigaltstack(&saved_stack, NULL) == 0;
	for (int s = 1; s < NSIG; s++) {
		struct sigaction now;
		// A signal sigaction cannot read (SIGKILL's and SIGSTOP's handlers, the C library's own
		// signals) is one the initializer could not change either.
		if (sigaction(s, NULL, &now) == 0 && (now.sa_sigaction != saved[s].sa_sigaction || now.sa_flags != saved[s].sa_flags)) {
			kept &= sigaction(s, &saved[s], NULL) == 0;
		}
	}
	thread_ready = 1;
	return !started ? copy_failed : !kept ? copy_signals_lost : copy_started;
}

// serve hands one line to the copy and answers the copy's answer, a Lean string, with its bytes
// in *bytes and their count in *len. The caller copies the bytes, then drops the string (release).
static lean_object* serve(const char* line, size_t n, const char** bytes, size_t* len) {
	if (!thread_ready) {
		lean_initialize_thread();
		thread_ready = 1;
	}
	lean_object* answer = classify_serve(lean_mk_string_from_bytes(line, n));
	*bytes = lean_string_cstr(answer);
	*len = lean_string_size(answer) - 1;
	return answer;
}

static void release(lean_object* answer) { lean_dec_ref(answer); }
*/
import "C"

import (
	"bytes"
	"sync"
	"unsafe"
)

// started runs the copy's module initializer on its first call and answers, on that call and on
// every later one, what init_copy answered.
var started = sync.OnceValue(func() C.int { return C.init_copy() })

// Serve answers one line of the call protocol (LeanWire.serve in packages/envoy/leanwire)
// with the linked Lean copy. It runs the copy's module initializer on its first call, and panics
// on that call and every later one when the initializer failed or the Go runtime's signal
// handling could not be put back, since no answer of such a copy would mean anything.
func Serve(line []byte) []byte {
	switch started() {
	case C.copy_failed:
		panic("classify/lean: the Lean copy's module initializer failed")
	case C.copy_signals_lost:
		panic("classify/lean: the Go runtime's signal handlers or alternate signal stack could not be put back after the Lean copy's module initializer")
	}
	var p *C.char
	if len(line) > 0 {
		p = (*C.char)(unsafe.Pointer(&line[0]))
	}
	var answer *C.char
	var n C.size_t
	s := C.serve(p, C.size_t(len(line)), &answer, &n)
	defer C.release(s)
	return bytes.Clone(unsafe.Slice((*byte)(unsafe.Pointer(answer)), n))
}
