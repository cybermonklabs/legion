//go:build !race

package natscallout

// raceEnabled reports whether the package was built with the race detector. What reads it is the
// restart storm (storm_test.go), which opens fewer connections under -race: its clients run in the
// test's own process, and the detector's instrumentation makes each connect several times the
// cost, so at full size the setup itself fails on a loaded runner before anything under test has
// started. Its full-size run is natscallout_alone_test (BUILD.bazel), in the plain build and alone
// (exclusive-if-local), and natscallout_storm_race_test runs the smaller one, under -race and alone too.
const raceEnabled = false
