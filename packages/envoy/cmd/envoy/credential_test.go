package main

import "testing"

// TestCredentialScripts runs the c-credentials scenarios of testdata/credential, beside the
// settings scenarios of testdata/settings that TestConfigScripts runs.
func TestCredentialScripts(t *testing.T) {
	t.Parallel()
	commandScripts(t, "credential")
}
