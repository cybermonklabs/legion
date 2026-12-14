//go:build leancopy && cgo

package leancopy

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/leanlink"
)

var deliveryWitnesses = leanlink.NewTheorems("../../lean", "Cores.Daemon.DeliveryWitnesses",
	"Daemon.DeliveryWitness.toldAndCarried_ends_the_entry")

func TestLean_toldAndCarried_ends_the_entry(t *testing.T) {
	deliveryWitnesses.Check(t, "Daemon.DeliveryWitness.toldAndCarried_ends_the_entry")
}

// The delivery instance of the table's C5 premises: the delivery core opens only Opens the table
// takes, and moots only by a withdrawal the table reads, so StepDelivery routes no Open or Moot the
// table refuses.
var deliveryC5 = leanlink.NewTheorems("../../lean", "Cores.Daemon.DeliveryC5",
	"Daemon.delivery_opens_valid", "Daemon.delivery_moots_withdraw")

func TestLean_delivery_opens_valid(t *testing.T) { deliveryC5.Check(t, "Daemon.delivery_opens_valid") }
func TestLean_delivery_moots_withdraw(t *testing.T) {
	deliveryC5.Check(t, "Daemon.delivery_moots_withdraw")
}

// The delivery Go's rule before core.Withdrawal (a Moot by the producer's own words) refutes
// delivery_moots_withdraw, and the unchanged copy moots by a withdrawal at the same event.
var deliveryMootByWhy = leanlink.NewTheorems("../../lean", "Cores.Daemon.Faults.DeliveryMootByWhy",
	"Daemon.Faults.DeliveryMootByWhy.refutes", "Daemon.Faults.DeliveryMootByWhy.valid")

func TestLean_moot_by_why_breaks_delivery_moots_withdraw(t *testing.T) {
	deliveryMootByWhy.Check(t, "Daemon.Faults.DeliveryMootByWhy.refutes")
	deliveryMootByWhy.Check(t, "Daemon.Faults.DeliveryMootByWhy.valid")
}
