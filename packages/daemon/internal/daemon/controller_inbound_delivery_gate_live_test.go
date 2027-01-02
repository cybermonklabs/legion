//go:build e2e

package daemon

import "testing"

// TestControllerRigDeliveryGateOnLive proves the controller inbound rig itself runs as production does: it starts
// the rig and nothing else, and startControllerInboundRig starts scratch Dispatch and the listener with
// DISPATCH_CONTROLLER_DELIVERY_GATE=on and creates ENVOY_CONTROLLER_FEED_RECEIPTS, which it reads back before
// any step. Its control is the same run with CONTROLLER_INBOUND_FEED_RECEIPTS=off: the stream is missing, so the
// rig must fail at its start-up receipt read ("receipt read: ENVOY_CONTROLLER_FEED_RECEIPTS is not readable at
// rig start"). scripts/e2e/controller-inbound-rig.sh --case delivery-gate runs it.
//
//nolint:paralleltest // startControllerInboundRig owns the process environment through fixtureenv.Live.
func TestControllerRigDeliveryGateOnLive(t *testing.T) {
	r := startControllerInboundRig(t, controllerInboundScript, "GATEON", nil)
	t.Logf("controller session %s started with the delivery gate on and the receipt stream read back", r.controllerSession())
}
