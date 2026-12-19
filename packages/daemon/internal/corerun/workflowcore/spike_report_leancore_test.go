//go:build leancore && cgo

package workflowcore

import (
	"fmt"

	"github.com/sjawhar/legion/daemon/internal/core/leanstep"
)

// SpikeStepReport says which step answered this test binary's applies (spike: the suite on the
// Lean-compiled step must show it took its steps there).
func SpikeStepReport() string {
	return fmt.Sprintf("spike: %d composed steps answered by the Lean-compiled step", leanstep.Calls())
}
