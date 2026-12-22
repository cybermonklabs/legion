//go:build leancopy && cgo

package leanlink

/*
#include <lean/lean.h>
#include <pthread.h>
#include <signal.h>
#include <stdint.h>
#include <string.h>

// ll_self names the calling OS thread, so a call can tell whether it already runs on the Lean
// thread (run, Batch).
static uintptr_t ll_self(void) { return (uintptr_t)pthread_self(); }

typedef lean_object* (*ll_init_fn)(uint8_t);
typedef lean_object* (*ll_load_fn)(lean_object*);
typedef lean_object* (*ll_step_fn)(lean_object*, lean_object*);
typedef lean_object* (*ll_roundtrip_fn)(uint32_t, lean_object*);

// The Go runtime's handlers that Lean's initializer may replace: its stack guard takes SIGSEGV and
// SIGBUS, and its IO setup SIGPIPE. Go needs its own, since a nil dereference in Go is a SIGSEGV
// that its handler turns into a panic.
static const int ll_guarded[] = {SIGSEGV, SIGBUS, SIGPIPE};
#define LL_GUARDED (sizeof(ll_guarded) / sizeof(ll_guarded[0]))

static int ll_init(void* init) {
	struct sigaction saved[LL_GUARDED];
	for (size_t i = 0; i < LL_GUARDED; i++) sigaction(ll_guarded[i], NULL, &saved[i]);
	lean_object* res = ((ll_init_fn)init)(1);
	int ok = lean_io_result_is_ok(res);
	lean_dec_ref(res);
	lean_io_mark_end_initialization();
	for (size_t i = 0; i < LL_GUARDED; i++) sigaction(ll_guarded[i], &saved[i], NULL);
	return ok;
}

static lean_object* ll_bytes(const void* p, size_t n) {
	lean_object* b = lean_alloc_sarray(1, n, n);
	if (n > 0) memcpy(lean_sarray_cptr(b), p, n);
	return b;
}

// ll_some is the field of an Option's some, owned by the caller, or NULL for none; it consumes r.
static lean_object* ll_some(lean_object* r) {
	if (lean_is_scalar(r)) return NULL;
	lean_object* v = lean_ctor_get(r, 0);
	lean_inc(v);
	lean_dec(r);
	return v;
}

static lean_object* ll_load(void* f, const void* p, size_t n) {
	return ll_some(((ll_load_fn)f)(ll_bytes(p, n)));
}

// ll_step consumes state, so a state no one else holds is updated in place. It returns the
// Option's pair, or NULL.
static lean_object* ll_step(void* f, lean_object* state, const void* p, size_t n) {
	return ll_some(((ll_step_fn)f)(state, ll_bytes(p, n)));
}

static lean_object* ll_roundtrip(void* f, uint32_t kind, const void* p, size_t n) {
	return ll_some(((ll_roundtrip_fn)f)(kind, ll_bytes(p, n)));
}

static lean_object* ll_fst(lean_object* pair) {
	lean_object* v = lean_ctor_get(pair, 0);
	lean_inc(v);
	return v;
}

static lean_object* ll_snd(lean_object* pair) {
	lean_object* v = lean_ctor_get(pair, 1);
	lean_inc(v);
	return v;
}

static size_t ll_size(lean_object* b) { return lean_sarray_size(b); }
static uint8_t* ll_data(lean_object* b) { return lean_sarray_cptr(b); }
static void ll_dec(lean_object* o) { lean_dec(o); }
*/
import "C"

import (
	"fmt"
	"runtime"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"
)

// Available says whether this build links Lean.
const Available = true

// Lean's runtime runs on one OS thread that only Lean calls use, so its initializer, its
// thread-local heap and every object a handle holds stay on the thread that made them.
var (
	startOnce sync.Once
	calls     chan func()
	// leanThread is the Lean thread's ll_self, set once that thread starts. The goroutine locked to
	// it is the only one that runs there, so a call that finds itself on it is inside a Batch.
	leanThread atomic.Uintptr
	// inited holds each initialized module's answer (an error, or nil), keyed by its InitFn. It is
	// written only on the Lean thread, so two first calls of one module initialize it once.
	inited sync.Map
)

func onLeanThread() bool {
	t := leanThread.Load()
	return t != 0 && uintptr(C.ll_self()) == t
}

// run runs f on the Lean thread and waits for it. Each call there costs a hand-off between two OS
// threads, which under CPU contention waits for the scheduler twice; inside a Batch, f runs in
// place instead.
func run(name string, f func()) {
	if onLeanThread() {
		f()
		return
	}
	startOnce.Do(func() {
		calls = make(chan func())
		go func() {
			runtime.LockOSThread()
			leanThread.Store(uintptr(C.ll_self()))
			for c := range calls {
				c()
			}
		}()
	})
	done := make(chan struct{})
	timer := time.AfterFunc(Deadline, func() {
		panic(fmt.Sprintf("leanlink: a call of %s ran past the deadline of %s", name, Deadline))
	})
	calls <- func() {
		f()
		close(done)
	}
	<-done
	timer.Stop()
}

// Batch runs f on the Lean thread, where every Lean call f makes (Load, Step, Close, RoundTrip)
// runs in place: a comparison of many events pays for one hand-off to that thread, not one per
// call. Deadline bounds f as a whole, and every other goroutine's Lean calls wait until it returns,
// so a batch is one comparison, not a whole test. A Batch inside a Batch runs in place.
func Batch(name string, f func()) {
	run(name, f)
}

func (m Module) init() error {
	if v, ok := inited.Load(m.InitFn); ok {
		err, _ := v.(error)
		return err
	}
	var err error
	run(m.Name+" initializer", func() {
		if v, ok := inited.Load(m.InitFn); ok {
			err, _ = v.(error)
			return
		}
		if C.ll_init(m.InitFn) == 0 {
			err = fmt.Errorf("leanlink: the initializer of %s failed", m.Name)
		}
		inited.Store(m.InitFn, err)
	})
	return err
}

func copyBytes(b *C.lean_object) []byte {
	out := C.GoBytes(unsafe.Pointer(C.ll_data(b)), C.int(C.ll_size(b)))
	C.ll_dec(b)
	return out
}

func data(b []byte) (unsafe.Pointer, C.size_t) {
	if len(b) == 0 {
		return nil, 0
	}
	return unsafe.Pointer(&b[0]), C.size_t(len(b))
}

// Handle holds a state of the copy between events.
type Handle struct {
	m     Module
	state *C.lean_object
}

// Load decodes a state in the copy.
func (m Module) Load(state []byte) (*Handle, error) {
	if m.LoadFn == nil {
		return nil, fmt.Errorf("leanlink: %s exports no state", m.Name)
	}
	if err := m.init(); err != nil {
		return nil, err
	}
	var s *C.lean_object
	run(m.Name+" load", func() {
		p, n := data(state)
		s = C.ll_load(m.LoadFn, p, n)
	})
	if s == nil {
		return nil, fmt.Errorf("leanlink: %s did not decode the state", m.Name)
	}
	return &Handle{m: m, state: s}, nil
}

// Step applies one encoded event to the handle's state and keeps the next state. It returns the
// copy's encoding of the next state and the effects. After an error the handle holds no state.
// Every read and write of the handle's state runs on the Lean thread, so calls on one handle from
// several goroutines are applied one after another.
func (h *Handle) Step(event []byte) ([]byte, error) {
	if h.m.StepFn == nil {
		return nil, fmt.Errorf("leanlink: %s exports no step", h.m.Name)
	}
	var out []byte
	var err error
	run(h.m.Name+" step", func() {
		if h.state == nil {
			err = fmt.Errorf("leanlink: the handle of %s holds no state", h.m.Name)
			return
		}
		p, n := data(event)
		pair := C.ll_step(h.m.StepFn, h.state, p, n)
		h.state = nil
		if pair == nil {
			err = fmt.Errorf("leanlink: %s did not decode the event", h.m.Name)
			return
		}
		h.state = C.ll_fst(pair)
		out = copyBytes(C.ll_snd(pair))
		C.ll_dec(pair)
	})
	return out, err
}

// Close drops the handle's state.
func (h *Handle) Close() {
	run(h.m.Name+" close", func() {
		if h.state != nil {
			C.ll_dec(h.state)
			h.state = nil
		}
	})
}

// RoundTrip has the copy decode a value of type number kind and encode it again.
func (m Module) RoundTrip(kind uint32, value []byte) ([]byte, error) {
	if m.RoundTripFn == nil {
		return nil, fmt.Errorf("leanlink: %s exports no round trip", m.Name)
	}
	if err := m.init(); err != nil {
		return nil, err
	}
	var out []byte
	ok := false
	run(m.Name+" round trip", func() {
		p, n := data(value)
		b := C.ll_roundtrip(m.RoundTripFn, C.uint32_t(kind), p, n)
		if b == nil {
			return
		}
		ok = true
		out = copyBytes(b)
	})
	if !ok {
		return nil, fmt.Errorf("leanlink: %s did not decode the value of type %d", m.Name, kind)
	}
	return out, nil
}
