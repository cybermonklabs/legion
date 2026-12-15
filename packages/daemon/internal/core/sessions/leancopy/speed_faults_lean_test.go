//go:build leancopy && cgo

package leancopy

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/leanlink"
)

var l7Faults = leanlink.NewTheorems("../../lean", "Cores.Sessions.Faults.L7",
	"Sessions.Faults.L7.refutes", "Sessions.Faults.L7.valid",
	"Sessions.Faults.L7.ready_refutes", "Sessions.Faults.L7.ready_valid")

var l12Faults = leanlink.NewTheorems("../../lean", "Cores.Sessions.Faults.L12",
	"Sessions.Faults.L12.owed_refutes", "Sessions.Faults.L12.owed_valid",
	"Sessions.Faults.L12.owed_ready_refutes", "Sessions.Faults.L12.owed_ready_valid",
	"Sessions.Faults.L12.queue_refutes", "Sessions.Faults.L12.queue_valid",
	"Sessions.Faults.L12.queue_ready_refutes", "Sessions.Faults.L12.queue_ready_valid")

func TestLean_l7_refutes(t *testing.T)       { l7Faults.Check(t, "Sessions.Faults.L7.refutes") }
func TestLean_l7_valid(t *testing.T)         { l7Faults.Check(t, "Sessions.Faults.L7.valid") }
func TestLean_l7_ready_refutes(t *testing.T) { l7Faults.Check(t, "Sessions.Faults.L7.ready_refutes") }
func TestLean_l7_ready_valid(t *testing.T)   { l7Faults.Check(t, "Sessions.Faults.L7.ready_valid") }
func TestLean_l12_owed_refutes(t *testing.T) { l12Faults.Check(t, "Sessions.Faults.L12.owed_refutes") }
func TestLean_l12_owed_valid(t *testing.T)   { l12Faults.Check(t, "Sessions.Faults.L12.owed_valid") }
func TestLean_l12_owed_ready_refutes(t *testing.T) {
	l12Faults.Check(t, "Sessions.Faults.L12.owed_ready_refutes")
}
func TestLean_l12_owed_ready_valid(t *testing.T) {
	l12Faults.Check(t, "Sessions.Faults.L12.owed_ready_valid")
}
func TestLean_l12_queue_refutes(t *testing.T) {
	l12Faults.Check(t, "Sessions.Faults.L12.queue_refutes")
}
func TestLean_l12_queue_valid(t *testing.T) { l12Faults.Check(t, "Sessions.Faults.L12.queue_valid") }
func TestLean_l12_queue_ready_refutes(t *testing.T) {
	l12Faults.Check(t, "Sessions.Faults.L12.queue_ready_refutes")
}
func TestLean_l12_queue_ready_valid(t *testing.T) {
	l12Faults.Check(t, "Sessions.Faults.L12.queue_ready_valid")
}
