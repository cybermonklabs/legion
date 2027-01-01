package cli_test

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/clikit"
)

// TestDaemonModuleImportsClikit is c-contract-output part (11): a package of the daemon module
// imports clikit, the command-line kit of the envoy module, and writes an answer with it.
func TestDaemonModuleImportsClikit(t *testing.T) {
	var out strings.Builder
	if err := (clikit.Output{Fields: "id"}).Write(&out, clikit.Resource, []byte(`{"id":"a"}`), ""); err != nil {
		t.Fatal(err)
	}
	if out.String() != "a\n" {
		t.Errorf("clikit wrote %q, want %q", out.String(), "a\n")
	}
}
