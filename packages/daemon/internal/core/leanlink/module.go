// Package leanlink runs a core's Lean copy inside a Go test binary: the copy's static archive is
// linked through cgo, and each call carries bytes of the internal/core/leancodec encoding in and
// out while Lean keeps the state between events. Only the build with the tags leancopy and cgo
// links Lean (link.go); every other build gets stub.go, whose Available is false, so a plain
// go test, Bazel and the production binary need no Lean. Only tests import this package.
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

// Module names the C symbols of one Lean module that exports a core's copy: its initializer
// (initialize_cores_<module>), and the functions it exports. LoadFn and StepFn are nil for a
// module with no state, such as the shared leaf's.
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
