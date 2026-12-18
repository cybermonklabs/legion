//go:build !race

package api

// raceEnabled reports whether the package was built with the race detector. What reads it is the
// two tests of the work of the walks of the list of terms (spec_form_terms_work_test.go) and the
// test of the work of a level-two judgment (spec_form_workload_test.go): in the race build each
// runs its checks but counts no work, since a count is the same in either build and api_test's race
// run builds no counted test binary; the plain run that api_norace_counted_test makes of them
// counts it (it names them, and go_name_lists.py holds that a plain unit runs each test that reads
// this constant).
const raceEnabled = false
