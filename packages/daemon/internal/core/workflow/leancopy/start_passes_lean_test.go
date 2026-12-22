//go:build leancopy && cgo

package leancopy

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/leanlink"
)

// The start pass of an agent-available fact runs again while it freed an agent (LEGION's ruling of
// 2026-12-19 11:23:24Z, INFRA-6532): the passes, their termination and their control, each pass a starting pass, and
// the single pass planted as the fault, refuted by HeldRelease.agent_available_none_ready, with a control where no
// pass frees an agent.

var startPasses = leanlink.NewTheorems("../../lean", "Cores.Workflow.StartPasses",
	"Workflow.StartPasses.startPasses_induct",
	"Workflow.StartPasses.startPasses_enough",
	"Workflow.StartPasses.startPasses_last",
	"Workflow.StartPasses.startPasses_once")

func TestLean_StartPasses_startPasses_induct(t *testing.T) {
	startPasses.Check(t, "Workflow.StartPasses.startPasses_induct")
}

func TestLean_StartPasses_startPasses_enough(t *testing.T) {
	startPasses.Check(t, "Workflow.StartPasses.startPasses_enough")
}

func TestLean_StartPasses_startPasses_last(t *testing.T) {
	startPasses.Check(t, "Workflow.StartPasses.startPasses_last")
}

func TestLean_StartPasses_startPasses_once(t *testing.T) {
	startPasses.Check(t, "Workflow.StartPasses.startPasses_once")
}

var startPassSpec = leanlink.NewTheorems("../../lean", "Cores.Workflow.Proofs",
	"Workflow.startPass_spec")

func TestLean_startPass_spec(t *testing.T) {
	startPassSpec.Check(t, "Workflow.startPass_spec")
}

var startPassOnce = leanlink.NewTheorems("../../lean", "Cores.Workflow.Faults.StartPassOnce",
	"Workflow.Faults.StartPassOnce.fires",
	"Workflow.Faults.StartPassOnce.fixed",
	"Workflow.Faults.StartPassOnce.valid",
	"Workflow.Faults.StartPassOnce.refutes",
	"Workflow.Faults.StartPassOnce.control")

func TestLean_Faults_StartPassOnce_fires(t *testing.T) {
	startPassOnce.Check(t, "Workflow.Faults.StartPassOnce.fires")
}

func TestLean_Faults_StartPassOnce_fixed(t *testing.T) {
	startPassOnce.Check(t, "Workflow.Faults.StartPassOnce.fixed")
}

func TestLean_Faults_StartPassOnce_valid(t *testing.T) {
	startPassOnce.Check(t, "Workflow.Faults.StartPassOnce.valid")
}

func TestLean_Faults_StartPassOnce_refutes(t *testing.T) {
	startPassOnce.Check(t, "Workflow.Faults.StartPassOnce.refutes")
}

func TestLean_Faults_StartPassOnce_control(t *testing.T) {
	startPassOnce.Check(t, "Workflow.Faults.StartPassOnce.control")
}
