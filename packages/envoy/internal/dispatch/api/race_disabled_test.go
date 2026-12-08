//go:build !race

package api

// raceEnabled reports whether the package was built with the race detector. What reads it is the
// two tests of the work of the walks of the list of terms (spec_form_terms_work_test.go): in the
// race build each walks both its sizes and holds what each walk found, and counts no work, since a
// count is the same in either build and the race job builds no counted test binary; the plain run
// that envoy-go-race-impossible's step "Test what the race build cannot run at all or at full size"
// makes of them counts it (ci_job_reads.py names each test that reads this constant there).
const raceEnabled = false
