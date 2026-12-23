package oauthwire

// DeliveryProposal is saved with the original content before it is committed. A later
// lookup must never invent one for a message whose original writer could not prove it.
type DeliveryProposal struct {
	ID        string `json:"proposal_id"`
	Session   string `json:"session"`
	BindingID string `json:"session_binding_id"`
}

// DeliveryAddress reports the saved decision and the registrations in its original
// set that remain authorized now. Pending and withheld answers name no registration.
type DeliveryAddress struct {
	DeliveryProposal
	State         string   `json:"state"`
	Registrations []string `json:"registration_ids,omitempty"`
}

type DeliveryAddressRequest struct {
	DeliveryProposal
	StreamID string `json:"stream_id"`
	Sequence uint64 `json:"stream_sequence"`
	Confirm  bool   `json:"confirm"`
}
