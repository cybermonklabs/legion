//go:build !linux

// This half exists so that importing procreap is harmless off Linux, as toolwrap's
// namespace_other.go does for namespaces. A package with only Linux files is skipped by a
// `./...` wildcard, so it looks fine on its own; an **import** of it from a package that does
// build elsewhere is not skipped, and the wildcard then fails with "build constraints exclude all
// Go files". That is how `//packages/daemon:go_vet_darwin` broke: the executor's forker.go imports
// this package unconditionally, and the driver imports the executor.
//
// Everything here reads the proc filesystem, which is Linux's, so each call answers the same
// refusal rather than pretending to work. A caller that reaches one of these off Linux has a
// design error, and the error says so.

package procreap

import (
	"errors"
	"syscall"
)

// ErrNotLinux is every answer this package can give off Linux. Reading a process tree, signalling
// a descendant and reaping orphans are all /proc work, and nothing portable stands in for them.
var ErrNotLinux = errors.New("procreap: reading and signalling a process tree needs Linux's /proc")

// Descendant is declared here so a caller off Linux still compiles against the same type.
type Descendant struct {
	PID, Parent, Depth int
	Live               bool
}

// StartTime answers that it has none: off Linux there is no /proc/<pid>/stat to read a process's
// start from, and a pid without its start time is not an identity — so false, never a zero that a
// caller might compare.
func StartTime(int) (uint64, bool) { return 0, false }

// Alive answers false rather than true: a caller that cannot read the process tree must not be
// told a process it may not even own is alive.
//
// That is the safe answer to "may I signal this?" and the UNSAFE answer to "is it gone?", which is
// the question a drain asks — a containment check that cannot look must bias to not-ended. It is
// safe here only because no portable caller asks a containment question: every caller of Alive,
// Descendants and the Signal/Reap/Kill functions is in a _linux.go file, and the one portable
// caller, the executor's forker, uses StartTime alone. A new portable caller must not ask this.
func Alive(int, uint64) bool { return false }

func Descendants(int) ([]Descendant, error) { return nil, ErrNotLinux }

func SignalDescendant(_, _, _ int, _ syscall.Signal) error { return ErrNotLinux }

func SignalDescendants(int, syscall.Signal) error { return ErrNotLinux }

func ReapDescendants(int) (bool, error) { return false, ErrNotLinux }

// KillDescendants has nothing to return, so it says what it did not do. Silence here would look
// exactly like a kill that found nothing to end.
func KillDescendants(_ int, log func(string, ...any)) {
	if log != nil {
		log("procreap: %v", ErrNotLinux)
	}
}
