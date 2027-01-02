//go:build e2e

package daemon

import "testing"

// TestTaskEGateOnLayerLive checks the Task E (INFRA-9487, plan v71 line 104) gate-on layer by itself. With the layer's
// defaults the controller inbound rig starts with the controller delivery gate on for scratch Dispatch and the
// listener, and with ENVOY_CONTROLLER_FEED_RECEIPTS created and read back before any driver step. The layer's control
// is the same commit run with CONTROLLER_INBOUND_FEED_RECEIPTS=off: the stream is missing, so the rig must fail at its
// start-up receipt read ("receipt read: ENVOY_CONTROLLER_FEED_RECEIPTS is not readable at rig start").
//
//nolint:paralleltest // startControllerInboundRig owns the process environment through fixtureenv.Live.
func TestTaskEGateOnLayerLive(t *testing.T) {
	r := startControllerInboundRig(t, controllerInboundScript, "GATEON", nil)
	t.Logf("gate-on layer: controller session %s started with the delivery gate on and the receipt stream read back", r.controllerSession())
}
