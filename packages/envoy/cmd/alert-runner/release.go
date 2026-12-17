//go:build !alertcontrol

// The release build of the runner, the one the Envoy image and Bazel's :alert-runner build: it
// holds no control break. broken is the constant false and breakForControl the constant empty
// string, so the compiler drops every branch a break guards and the control's announcement with
// them (TestAReleaseBuildHoldsNoControlBreak). control.go is the build with breaks.

package main

// breakForControl is empty: a release build names no break, and an -X of it changes nothing.
const breakForControl = ""

// broken is false for every break.
func broken(string) bool { return false }

// controlDedupeSuffix adds nothing to a dedupe key.
func controlDedupeSuffix() string { return "" }
