package leanlink

import "os"

// Expected says whether this run expects a linked Lean copy: a build with the tag leancopy, as in the
// build of a copy's comparison, or a run whose LEGION_LEAN_EXPECTED is 1.
// Where Expected holds and Available does not, the binary was built without cgo or without its
// entry's archive, and a comparison with the copy must fail rather than skip: a skip would report
// a comparison that never ran.
func Expected() bool { return leancopyTag || os.Getenv("LEGION_LEAN_EXPECTED") == "1" }
