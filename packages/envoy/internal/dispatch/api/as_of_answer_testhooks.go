//go:build testhooks

package api

// misnamedAbsentPanics is true: in the testhooks build, every test binary and dispatchd-test, a
// past-time answer that names what it may not leave out panics (misnamedAbsent), so the test or
// the run that reached it stops on the bug.
const misnamedAbsentPanics = true
