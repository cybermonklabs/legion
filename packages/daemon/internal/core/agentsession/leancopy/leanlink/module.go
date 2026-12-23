// Package leanlink runs the agent-session Lean copy inside a Go test binary. cgo links the
// archive, and each call carries bytes to and from Lean, which keeps state between events.
// Without the leancopy and cgo tags the stub lets an ordinary Go test run without Lean.
//
// The link flags come from the environment, never from #cgo lines, so the package builds wherever
// the Lake project was built:
//
//	CGO_CFLAGS=-I<lean --print-prefix>/include
//	CGO_LDFLAGS=<the module's archive> -L<prefix>/lib/lean -L<prefix>/lib -Wl,--start-group
//	  -lInit -lleanrt -Wl,--end-group -l:libc++.a -l:libc++abi.a -l:libgmp.a -l:libuv.a
//	  -lpthread -ldl -lm -lrt
//
// The static forms -l:libc++.a and the others matter: with -lc++ the linker takes the toolchain's
// libc++.so, and the binary does not start.
package leanlink

import (
	"errors"
	"time"
	"unsafe"
)

// Module names the C initializer and functions exported by the agent-session Lean copy.
type Module struct {
	// Name is the Lean module, for messages.
	Name string
	// InitFn is lean_object* (*)(uint8_t builtin).
	InitFn unsafe.Pointer
	// LoadFn is lean_object* (*)(lean_object* bytes): Option State.
	LoadFn unsafe.Pointer
	// StepFn is lean_object* (*)(lean_object* state, lean_object* bytes): Option (State × ByteArray).
	StepFn unsafe.Pointer
	// RoundTripFn is lean_object* (*)(uint32_t kind, lean_object* bytes): Option ByteArray.
	RoundTripFn unsafe.Pointer
}

// Deadline bounds each Lean call. A Lean call cannot be preempted, so a call past it panics the
// test binary from a timer, and a hung copy fails the run instead of passing it.
var Deadline = 30 * time.Second

// ErrNotLinked is every call's answer in a build without the tags leancopy and cgo.
var ErrNotLinked = errors.New("leanlink: built without the tags leancopy and cgo, so no Lean copy is linked")
