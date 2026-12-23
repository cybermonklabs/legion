package store_test

import "github.com/sjawhar/envoy/internal/dispatch/api"

// init enables misnamed-answer panics for this test binary. Its TestMain is in package store,
// which cannot import api, since api imports store. An init of this external package runs before
// TestMain and every test.
func init() { api.PanicOnMisnamedAbsentForTest() }
