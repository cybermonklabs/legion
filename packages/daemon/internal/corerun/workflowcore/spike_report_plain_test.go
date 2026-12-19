//go:build !(leancore && cgo)

package workflowcore

// SpikeStepReport says which step answered this test binary's applies.
func SpikeStepReport() string { return "spike: every composed step answered by the Go core" }
