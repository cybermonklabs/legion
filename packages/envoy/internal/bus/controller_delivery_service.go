package bus

// ControllerDeliveryServicePrefix names the private request subjects for Dispatch delivery permits.
const ControllerDeliveryServicePrefix = "envoy.dispatch.controller-delivery."

// ControllerDeliveryReplyPrefix is the service's only publishable reply family.
const ControllerDeliveryReplyPrefix = "envoy.dispatch.controller-delivery-reply."

// ControllerProjectionOperatorPrefix names the cutover operator's requests to one Dispatch worker.
// Only the ControllerCutoverOperator grant publishes here; no listener does.
const ControllerProjectionOperatorPrefix = "envoy.dispatch.controller-projection."

// ControllerProjectionReplyPrefix is the only reply family of ControllerProjectionOperatorPrefix.
const ControllerProjectionReplyPrefix = "envoy.dispatch.controller-projection-reply."

const ControllerDeliveryServiceQueue = "dispatch-controller-delivery"

// EdgeControllerClaimPrefix is addressed by the edge's granted project and machine.
const EdgeControllerClaimPrefix = "envoy.dispatch.edge-controller-claim."

// EdgeControllerClaimReplyPrefix carries the result to that edge machine alone.
const EdgeControllerClaimReplyPrefix = "envoy.dispatch.edge-controller-claim-reply."

const EdgeControllerClaimQueue = "dispatch-edge-controller-claim"

// EdgeControllerStateProject is reserved for reads of sessions admitted by the named edge.
const EdgeControllerStateProject = "state"
