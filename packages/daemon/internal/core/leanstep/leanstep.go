//go:build leancore && cgo

// Package leanstep is the lean-core spike: it runs the Lean-compiled composed workflow step
// (Cores.Daemon.WorkflowLink's cores_daemon_workflow_step, which applies Daemon.stepWorkflow, the
// definition the Lean proofs are about) in place of daemon.StepWorkflow, one cgo call per step on
// the calling goroutine's OS thread. It carries the state and the event in the leancodec encoding
// the comparison tests already use (internal/core/daemon/leancopy), so the Go types stay what the
// runner loads, saves and carries.
//
// Link flags come from the environment, as for internal/core/leanlink (README.md of
// internal/core/lean): CGO_CFLAGS=-I<prefix>/include and CGO_LDFLAGS naming the
// Cores.Daemon.WorkflowLink archive and the Lean runtime.
package leanstep

/*
#include <lean/lean.h>
#include <signal.h>
#include <string.h>

// Not declared in lean.h; defined in libleanrt.
void lean_initialize_runtime_module(void);
void lean_initialize_thread(void);

lean_object* initialize_cores_Cores_Daemon_WorkflowLink(uint8_t builtin);
lean_object* cores_daemon_workflow_load(lean_object* bytes);
lean_object* cores_daemon_workflow_step(lean_object* run, lean_object* bytes);
lean_object* cores_daemon_workflow_step_fault_no_owner_check(lean_object* run, lean_object* bytes);

// ls_fault makes the composed step the planted comparison fault of Faults/WorkflowCompare.lean (no
// owner check after a work point): spike control, LEANSTEP_STEP=no_owner_check, to show that a suite
// run on the Lean step can see a Lean-side difference.
static int ls_fault;
static void ls_set_fault(int on) { ls_fault = on; }
lean_object* cores_workflow_load(lean_object* bytes);
lean_object* cores_workflow_step(lean_object* state, lean_object* bytes);

// Go's handlers that Lean's runtime initialisation may replace (its stack guard takes SIGSEGV and
// SIGBUS, its IO setup SIGPIPE): Go needs its own back, since Go turns a nil dereference's SIGSEGV
// into a panic.
static const int ls_guarded[] = {SIGSEGV, SIGBUS, SIGPIPE};
#define LS_GUARDED (sizeof(ls_guarded) / sizeof(ls_guarded[0]))

typedef struct { struct sigaction a[LS_GUARDED]; } ls_saved;

static void ls_save(ls_saved* s) {
	for (size_t i = 0; i < LS_GUARDED; i++) sigaction(ls_guarded[i], NULL, &s->a[i]);
}

static void ls_restore(ls_saved* s) {
	for (size_t i = 0; i < LS_GUARDED; i++) sigaction(ls_guarded[i], &s->a[i], NULL);
}

// ls_plain skips the runtime module's and each thread's initialisation, as leanlink does (spike:
// LEANSTEP_INIT=plain, to tell the two apart).
static int ls_plain;

static int ls_init(int plain) {
	ls_plain = plain;
	ls_saved saved;
	ls_save(&saved);
	if (!plain) lean_initialize_runtime_module();
	lean_object* res = initialize_cores_Cores_Daemon_WorkflowLink(1);
	int ok = lean_io_result_is_ok(res);
	lean_dec_ref(res);
	lean_io_mark_end_initialization();
	ls_restore(&saved);
	return ok;
}

// Each OS thread that calls Lean and was not made by Lean registers once, as Lean's FFI asks.
static __thread int ls_thread_ready;

static void ls_thread(void) {
	if (ls_thread_ready || ls_plain) return;
	ls_saved saved;
	ls_save(&saved);
	lean_initialize_thread();
	ls_restore(&saved);
	ls_thread_ready = 1;
}

static lean_object* ls_bytes(const void* p, size_t n) {
	lean_object* b = lean_alloc_sarray(1, n, n);
	if (n > 0) memcpy(lean_sarray_cptr(b), p, n);
	return b;
}

typedef lean_object* (*ls_load_fn)(lean_object*);
typedef lean_object* (*ls_step_fn)(lean_object*, lean_object*);

// ls_step loads state, applies event and answers the step's bytes (the next state, then the
// effects) as a ByteArray the caller releases with ls_dec. It answers 0, 1 where the state does not
// decode, 2 where the event does not. Both exports consume their arguments: Codec.decode hands
// the bytes to lean_byte_array_data, which takes them owned (lean.h).
static int ls_step(int composed, const void* s, size_t ns, const void* e, size_t ne, lean_object** out) {
	ls_thread();
	ls_load_fn load = composed ? cores_daemon_workflow_load : cores_workflow_load;
	ls_step_fn step = composed ? (ls_fault ? cores_daemon_workflow_step_fault_no_owner_check : cores_daemon_workflow_step) : cores_workflow_step;
	lean_object* loaded = load(ls_bytes(s, ns));
	if (lean_is_scalar(loaded)) return 1;
	lean_object* st = lean_ctor_get(loaded, 0);
	lean_inc(st);
	lean_dec(loaded);
	lean_object* r = step(st, ls_bytes(e, ne));
	if (lean_is_scalar(r)) return 2;
	lean_object* pair = lean_ctor_get(r, 0);
	lean_object* b = lean_ctor_get(pair, 1);
	lean_inc(b);
	lean_dec(r);
	*out = b;
	return 0;
}

static size_t ls_size(lean_object* b) { return lean_sarray_size(b); }
static uint8_t* ls_data(lean_object* b) { return lean_sarray_cptr(b); }
static void ls_dec(lean_object* o) { lean_dec(o); }
*/
import "C"

import (
	"errors"
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"unsafe"

	"github.com/sjawhar/legion/daemon/internal/core/daemon"
	daemoncopy "github.com/sjawhar/legion/daemon/internal/core/daemon/leancopy"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	wfcopy "github.com/sjawhar/legion/daemon/internal/core/workflow/leancopy"
)

var (
	initOnce sync.Once
	initErr  error
	calls    atomic.Int64
)

// Calls is how many steps the Lean code answered in this process.
func Calls() int64 { return calls.Load() }

// Init initialises the Lean runtime and the module once per process.
func Init() error {
	initOnce.Do(func() {
		plain := C.int(0)
		if os.Getenv("LEANSTEP_INIT") == "plain" {
			plain = 1
		}
		if os.Getenv("LEANSTEP_STEP") == "no_owner_check" {
			C.ls_set_fault(1)
		}
		if C.ls_init(plain) == 0 {
			initErr = errors.New("leanstep: the initializer of Cores.Daemon.WorkflowLink failed")
		}
	})
	return initErr
}

func ptr(b []byte) (unsafe.Pointer, C.size_t) {
	if len(b) == 0 {
		return nil, 0
	}
	return unsafe.Pointer(&b[0]), C.size_t(len(b))
}

func stepBytes(composed bool, state, event []byte) ([]byte, error) {
	if err := Init(); err != nil {
		return nil, err
	}
	which := C.int(0)
	if composed {
		which = 1
	}
	sp, sn := ptr(state)
	ep, en := ptr(event)
	var out *C.lean_object
	switch C.ls_step(which, sp, sn, ep, en, &out) {
	case 0:
	case 1:
		return nil, errors.New("leanstep: the Lean step did not decode the state")
	default:
		return nil, errors.New("leanstep: the Lean step did not decode the event")
	}
	calls.Add(1)
	b := C.GoBytes(unsafe.Pointer(C.ls_data(out)), C.int(C.ls_size(out)))
	C.ls_dec(out)
	return b, nil
}

// StepWorkflowBytes is the composed step over encoded bytes: EncodeWorkflowRun's run and
// EncodeWorkflowEvent's event in, EncodeWorkflowStep's answer out.
func StepWorkflowBytes(run, event []byte) ([]byte, error) { return stepBytes(true, run, event) }

// StepWorkflow is daemon.StepWorkflow answered by the Lean-compiled step.
func StepWorkflow(l daemon.Limits, s daemon.WorkflowState, e daemon.WorkflowEvent) (daemon.WorkflowState, []daemon.WorkflowEffect, error) {
	out, err := StepWorkflowBytes(daemoncopy.EncodeWorkflowRun(l, s), daemoncopy.EncodeWorkflowEvent(e))
	if err != nil {
		return daemon.WorkflowState{}, nil, err
	}
	next, effects, err := daemoncopy.DecodeWorkflowStep(out)
	if err != nil {
		return daemon.WorkflowState{}, nil, fmt.Errorf("leanstep: the Lean step's answer does not decode: %w", err)
	}
	return next, effects, nil
}

// StepIssueBytes is the per-issue workflow step over encoded bytes (Cores.Workflow.Link).
func StepIssueBytes(state, event []byte) ([]byte, error) { return stepBytes(false, state, event) }

// StepIssue is workflow.Step answered by the Lean-compiled step.
func StepIssue(s workflow.State, e workflow.Event) (workflow.State, []workflow.Effect, error) {
	out, err := StepIssueBytes(wfcopy.EncodeState(s), wfcopy.EncodeEvent(e))
	if err != nil {
		return workflow.State{}, nil, err
	}
	next, effects, err := wfcopy.DecodeStep(out)
	if err != nil {
		return workflow.State{}, nil, fmt.Errorf("leanstep: the Lean step's answer does not decode: %w", err)
	}
	return next, effects, nil
}
