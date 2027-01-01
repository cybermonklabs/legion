package main

import "testing"

// TestSourceScripts runs the c-source scenarios of testdata/source.
func TestSourceScripts(t *testing.T) {
	t.Parallel()
	commandScripts(t, "source")
}
