package leanlink

import "os"

// Expected says whether this run expects a linked Lean copy: a build with the tag leancopy, the
// build of the Lean entries' test binaries (internal/core/lean/cores.bzl), or a run whose
// LEGION_LEAN_EXPECTED is 1 (internal/core/lean/entry-test.sh sets it for every binary it runs).
// Where Expected holds and Available does not, the binary was built without cgo or without its
// entry's archive, and a comparison with the copy must fail rather than skip: a skip would report
// a comparison that never ran.
func Expected() bool { return leancopyTag || os.Getenv("LEGION_LEAN_EXPECTED") == "1" }
