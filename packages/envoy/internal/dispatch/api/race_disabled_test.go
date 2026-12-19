//go:build !race

package api

// raceEnabled reports whether the package was built with the race detector. What reads it is the
// two tests of the work of the walks of the list of terms (spec_form_terms_work_test.go) and the
// two pre-mortem conversion tests (premortem_convert_test.go): in the race build each runs its
// behavioral proofs and builds no test binary of its own, and the plain run that
// api_norace_counted_test makes of them builds the counted and fault binaries (it names them, and
// go_name_lists.py holds that a plain unit runs each test that reads this constant).
const raceEnabled = false
