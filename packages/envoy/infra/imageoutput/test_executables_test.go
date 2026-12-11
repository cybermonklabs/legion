package imageoutput

import (
	"testing"

	"github.com/sjawhar/envoy/testexec"
)

// The parent modules' checks skip this module's go.mod boundary. Read its own files with the
// same fork-lock guard (docs/testing.md at the repository's root, "A file a test runs").
func TestEveryProgramFileIsWrittenUnderTheForkLock(t *testing.T) {
	testexec.RequireGuarded(t, ".")
}
