package main

import "net/http"

// wrapServedForTest, where set, wraps the handler each HTTP listener of this process serves
// (newHTTPServer). Only a test build sets it, from an init function of a test file in the test
// binary that the memory tests start as the server (run_bounds_hooks_test.go); in every other
// build it stays nil and the listener serves the handler unwrapped.
var wrapServedForTest func(http.Handler) http.Handler
