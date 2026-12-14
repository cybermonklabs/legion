//go:build leancopy && cgo

package leancopy

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/leanlink"
)

var deliveryWitnesses = &leanlink.Theorems{Project: "../../lean", Module: "Cores.Daemon.DeliveryWitnesses", Names: []string{
	"Daemon.DeliveryWitness.toldAndCarried_ends_the_entry",
}}

func TestLean_toldAndCarried_ends_the_entry(t *testing.T) {
	deliveryWitnesses.Check(t, "Daemon.DeliveryWitness.toldAndCarried_ends_the_entry")
}
