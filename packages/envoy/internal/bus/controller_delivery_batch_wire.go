package bus

const (
	ControllerDeliveryBatchReserveOperation = "reserve-batch"
	ControllerDeliveryBatchFinishOperation  = "finish-batch"
)

// ControllerDeliveryBatchReservation proposes one permit for a recipient.
type ControllerDeliveryBatchReservation struct {
	SessionID string         `json:"session_id"`
	Permit    DeliveryPermit `json:"permit"`
}

// ControllerDeliveryBatchReserveRequest asks the authority to bind permits at current epochs.
type ControllerDeliveryBatchReserveRequest struct {
	Reservations []ControllerDeliveryBatchReservation `json:"reservations"`
}

// ControllerDeliveryBatchAdmission reports the decision for one input position. A nonzero epoch
// denotes a bound permit. A pending claim takes precedence over current controller membership.
type ControllerDeliveryBatchAdmission struct {
	Epoch      uint64 `json:"epoch"`
	Controller bool   `json:"controller"`
	Pending    bool   `json:"pending"`
}

// ControllerDeliveryBatchFinishRequest records terminal broker results in one transaction.
type ControllerDeliveryBatchFinishRequest struct {
	Results []ControllerDeliveryFinishRequest `json:"results"`
}
