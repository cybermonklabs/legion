//go:build !race

package api

// raceEnabled reports whether the package was built with the race detector.
// Host-built fault and counted test binaries run in the plain api_norace_test;
// race builds retain the behavioral proofs. go_name_lists.py verifies that the
// plain selection includes each test that reads this constant.
const raceEnabled = false
