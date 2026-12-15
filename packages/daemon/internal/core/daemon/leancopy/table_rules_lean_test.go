//go:build leancopy && cgo

package leancopy

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/leanlink"
)

var tableRules = leanlink.NewTheorems("../../lean", "Cores.Daemon.TableRules",
	"Daemon.validOutcome_iff_r7", "Daemon.withdrawing_iff_leaf", "Daemon.workflowWithdrawal_leaf",
	"Daemon.save_has_no_opener")

func TestLean_validOutcome_iff_r7(t *testing.T)  { tableRules.Check(t, "Daemon.validOutcome_iff_r7") }
func TestLean_withdrawing_iff_leaf(t *testing.T) { tableRules.Check(t, "Daemon.withdrawing_iff_leaf") }
func TestLean_workflowWithdrawal_leaf(t *testing.T) {
	tableRules.Check(t, "Daemon.workflowWithdrawal_leaf")
}
func TestLean_save_has_no_opener(t *testing.T) { tableRules.Check(t, "Daemon.save_has_no_opener") }
