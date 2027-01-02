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

// HistoricalMailFloorSubject is the one request subject of the question about a mailbox's floor: Dispatch
// asks a listener for a session's floor on it, with the session in the body, and Dispatch alone publishes it.
const HistoricalMailFloorSubject = "envoy.dispatch.historical-mail-floor.v1"

// HistoricalMailFloorQueue is the queue group of the listeners that answer HistoricalMailFloorSubject.
const HistoricalMailFloorQueue = "envoy-historical-mail-floor"

// HistoricalMailFloorReplyPrefix begins the inbox of an answer about a mailbox's floor: the prefix and one
// token. Dispatch alone subscribes to it, and the listeners publish on it.
const HistoricalMailFloorReplyPrefix = "envoy.dispatch.historical-mail-floor-reply."

// EdgeControllerClaimPrefix is addressed by the edge's granted project and machine.
const EdgeControllerClaimPrefix = "envoy.dispatch.edge-controller-claim."

// EdgeControllerClaimReplyPrefix carries the result to that edge machine alone.
const EdgeControllerClaimReplyPrefix = "envoy.dispatch.edge-controller-claim-reply."

const EdgeControllerClaimQueue = "dispatch-edge-controller-claim"

// EdgeControllerStateProject is reserved for reads of sessions admitted by the named edge.
const EdgeControllerStateProject = "state"
