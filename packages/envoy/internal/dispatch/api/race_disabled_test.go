//go:build !race

package api

// raceEnabled reports whether the package was built with the race detector. What reads it is the
// two tests of the work of the walks of the list of terms (spec_form_terms_work_test.go): in the
// race build each walks both its sizes and holds what each walk found, and counts no work, since a
// count is the same in either build and api_test's race run builds no counted test binary; the
// plain run that //packages/envoy/internal/dispatch/api:api_norace_test makes of them counts it
// (its -test.run names them, and go_name_lists.py holds that a plain target runs each test that
// reads this constant).
const raceEnabled = false
