//go:build !linux

package launcher

import "testing"

// inMicroVMStage skips t outside Linux: a microVM role's namespaces need Linux, and under Linux
// inMicroVMStage runs the case in a stage of its own PID namespace (memoryguard_linux_test.go).
func inMicroVMStage(t *testing.T) bool {
	t.Skip("a microVM role's namespaces need Linux")
	return false
}
