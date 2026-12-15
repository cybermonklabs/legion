//go:build leancopy && cgo

package leancopy

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/leanlink"
)

var workflowProofs = leanlink.NewTheorems("../../lean", "Cores.Daemon.WorkflowProofs",
	"Daemon.workflow_obligation_created", "Daemon.workflow_obligation_kept", "Daemon.workflow_owner_told_at_check",
	"Daemon.workflow_outage_item_holds", "Daemon.workflow_keeps_inv", "Daemon.workflow_obligation_created_coverage",
	"Daemon.workflow_obligation_kept_coverage", "Daemon.workflow_owner_told_at_check_coverage",
	"Daemon.workflow_outage_item_holds_coverage",
)

func TestLean_workflow_obligation_created(t *testing.T) {
	workflowProofs.Check(t, "Daemon.workflow_obligation_created")
}

func TestLean_workflow_obligation_kept(t *testing.T) {
	workflowProofs.Check(t, "Daemon.workflow_obligation_kept")
}

func TestLean_workflow_owner_told_at_check(t *testing.T) {
	workflowProofs.Check(t, "Daemon.workflow_owner_told_at_check")
}

func TestLean_workflow_outage_item_holds(t *testing.T) {
	workflowProofs.Check(t, "Daemon.workflow_outage_item_holds")
}

func TestLean_workflow_keeps_inv(t *testing.T) {
	workflowProofs.Check(t, "Daemon.workflow_keeps_inv")
}

func TestLean_workflow_obligation_created_coverage(t *testing.T) {
	workflowProofs.Check(t, "Daemon.workflow_obligation_created_coverage")
}

func TestLean_workflow_obligation_kept_coverage(t *testing.T) {
	workflowProofs.Check(t, "Daemon.workflow_obligation_kept_coverage")
}

func TestLean_workflow_owner_told_at_check_coverage(t *testing.T) {
	workflowProofs.Check(t, "Daemon.workflow_owner_told_at_check_coverage")
}

func TestLean_workflow_outage_item_holds_coverage(t *testing.T) {
	workflowProofs.Check(t, "Daemon.workflow_outage_item_holds_coverage")
}

var (
	startBound   = fault("WorkflowStartBound", "start_bound_breaks_workflow_obligation_created")
	dropsOpen    = fault("WorkflowDropsOpen", "drops_open_breaks_workflow_obligation_created")
	mootPassed   = fault("WorkflowMootPassed", "moot_passed_breaks_workflow_obligation_kept")
	noOwnerCheck = fault("WorkflowNoOwnerCheck", "no_owner_check_breaks_workflow_owner_told_at_check")
	skipsOutage  = fault("WorkflowSkipsOutage", "skips_outage_breaks_workflow_outage_item_holds")
)

func TestLean_start_bound_breaks_workflow_obligation_created(t *testing.T) {
	startBound.Check(t, startBound.Names[0])
}

func TestLean_drops_open_breaks_workflow_obligation_created(t *testing.T) {
	dropsOpen.Check(t, dropsOpen.Names[0])
}

func TestLean_skips_outage_breaks_workflow_outage_item_holds(t *testing.T) {
	skipsOutage.Check(t, skipsOutage.Names[0])
}

func TestLean_moot_passed_breaks_workflow_obligation_kept(t *testing.T) {
	mootPassed.Check(t, mootPassed.Names[0])
}

func TestLean_no_owner_check_breaks_workflow_owner_told_at_check(t *testing.T) {
	noOwnerCheck.Check(t, noOwnerCheck.Names[0])
}
