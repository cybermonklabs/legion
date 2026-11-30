package textcheck

import (
	"testing"

	"github.com/sjawhar/envoy/testexec"
)

func TestEveryProgramFileIsWrittenUnderTheForkLock(t *testing.T) {
	testexec.RequireGuarded(t, "../..")
}
