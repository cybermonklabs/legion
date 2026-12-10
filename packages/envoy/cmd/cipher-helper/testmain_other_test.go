// packages/envoy/cmd/cipher-helper/testmain_other_test.go
//go:build !linux

package main

import (
	"os"
	"testing"
)

// TestMain is main_test.go's off linux, where no test starts this binary as a session to register
// with the helper, and TestVersionNamesTheStampedRelease is the one test that links the stamped
// build.
func TestMain(m *testing.M) { os.Exit(runHelperTests(m, "TestVersionNamesTheStampedRelease")) }
