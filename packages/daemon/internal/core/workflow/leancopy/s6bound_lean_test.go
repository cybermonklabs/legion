//go:build leancopy && cgo

package leancopy

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/leanlink"
)

// The lost worker's restarts within the hour stay below the deployment's launch_failure_limit (INFRA-6532, the copy's
// S6Bound), only a lost worker writes the points that bound counts (S6LostFrame), and each planted fault, the bound
// removed or cleared at a ready agent, breaks that guarantee.

var s6LostFrame = leanlink.NewTheorems("../../lean", "Cores.Workflow.S6LostFrame", "Workflow.step_lostWorkers")

func TestLean_S6LostFrame_step_lostWorkers(t *testing.T) {
	s6LostFrame.Check(t, "Workflow.step_lostWorkers")
}

var s6GuaranteesStop = leanlink.NewTheorems("../../lean", "Cores.Workflow.S6Guarantees",
	"Workflow.lost_worker_stopped", "Workflow.retry_entry_writes")

func TestLean_S6Guarantees_lost_worker_stopped(t *testing.T) {
	s6GuaranteesStop.Check(t, "Workflow.lost_worker_stopped")
}

func TestLean_S6Guarantees_retry_entry_writes(t *testing.T) {
	s6GuaranteesStop.Check(t, "Workflow.retry_entry_writes")
}

var s6Bound = leanlink.NewTheorems("../../lean", "Cores.Workflow.S6Bound", "Workflow.S6Bound.restarts_bounded")

func TestLean_S6Bound_restarts_bounded(t *testing.T) {
	s6Bound.Check(t, "Workflow.S6Bound.restarts_bounded")
}

var s6RestartUnbounded = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.S6RestartUnbounded",
	"Workflow.Faults.S6RestartUnbounded.fires", "Workflow.Faults.S6RestartUnbounded.control",
	"Workflow.Faults.S6RestartUnbounded.refutes")

func TestLean_Faults_S6RestartUnbounded_fires(t *testing.T) {
	s6RestartUnbounded.Check(t, "Workflow.Faults.S6RestartUnbounded.fires")
}

func TestLean_Faults_S6RestartUnbounded_control(t *testing.T) {
	s6RestartUnbounded.Check(t, "Workflow.Faults.S6RestartUnbounded.control")
}

func TestLean_Faults_S6RestartUnbounded_refutes(t *testing.T) {
	s6RestartUnbounded.Check(t, "Workflow.Faults.S6RestartUnbounded.refutes")
}

var s6RestartReadyClears = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.S6RestartReadyClears",
	"Workflow.Faults.S6RestartReadyClears.fires", "Workflow.Faults.S6RestartReadyClears.control",
	"Workflow.Faults.S6RestartReadyClears.refutes")

func TestLean_Faults_S6RestartReadyClears_fires(t *testing.T) {
	s6RestartReadyClears.Check(t, "Workflow.Faults.S6RestartReadyClears.fires")
}

func TestLean_Faults_S6RestartReadyClears_control(t *testing.T) {
	s6RestartReadyClears.Check(t, "Workflow.Faults.S6RestartReadyClears.control")
}

func TestLean_Faults_S6RestartReadyClears_refutes(t *testing.T) {
	s6RestartReadyClears.Check(t, "Workflow.Faults.S6RestartReadyClears.refutes")
}
