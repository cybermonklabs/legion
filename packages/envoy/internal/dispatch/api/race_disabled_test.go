//go:build !race

package api

// raceEnabled reports whether the package was built with the race detector. The tests that count
// their work in the counted test binary (countedWalkBinary) read it: in the race build each runs
// its checks but counts no work, since a count is the same in either build and api_test's race run
// builds no counted test binary; the plain run that api_norace_counted_test makes of them counts it
// (BUILD.bazel's NORACE_COUNTED names them, and go_name_lists.py holds that a plain unit runs each
// test that reads this constant). The two pre-mortem conversion tests (premortem_convert_test.go)
// read it too: in the race build each runs its behavioral proofs and builds no test binary of its
// own, and the plain run builds their fault binaries.
const raceEnabled = false
