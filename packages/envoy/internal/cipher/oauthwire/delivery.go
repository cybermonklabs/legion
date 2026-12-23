package oauthwire

import "time"

// DeliveryRegistration is a recipient issued by the broker. ID is never transferred to
// another credential or binding. Prepared registrations are not eligible recipients.
type DeliveryRegistration struct {
	ID           string    `json:"registration_id"`
	Session      string    `json:"session"`
	BindingID    string    `json:"session_binding_id"`
	Subject      string    `json:"subject"`
	Person       string    `json:"person,omitempty"`
	ProjectScope string    `json:"project_scope"`
	Projects     []string  `json:"projects,omitempty"`
	ExpiresAt    time.Time `json:"expires_at"`
	Active       bool      `json:"active"`
}

// DeliveryCredential is a verified credential, not a value accepted from an ordinary
// listener client. Cipher derives broker credentials from its own introspection; only the
// owning edge service may present the result of Dispatch personal-token admission.
type DeliveryCredential struct {
	Session      string    `json:"session"`
	BindingID    string    `json:"-"`
	Person       string    `json:"person"`
	ProjectScope string    `json:"project_scope"`
	Projects     []string  `json:"projects"`
	ExpiresAt    time.Time `json:"expires_at"`
	EdgeTokenID  string    `json:"token_id"`
}

// DeliveryRegistrationRequest is on the authenticated listener-to-broker route only.
// The broker never returns or persists Token. An edge provides Edge instead of Token.
type DeliveryRegistrationRequest struct {
	Operation string              `json:"operation"`
	Session   string              `json:"session"`
	ID        string              `json:"registration_id,omitempty"`
	Token     string              `json:"token,omitempty"`
	Edge      *DeliveryCredential `json:"edge,omitempty"`
	Publisher  string              `json:"publisher,omitempty"`
}

// DeliveryCurrent is the existing broker authority's reply for the exact proved holder.
// Registrations lists only active registrations of this generation.
type DeliveryCurrent struct {
	Session       string                 `json:"session"`
	BindingID     string                 `json:"session_binding_id"`
	Kind          string                 `json:"kind"`
	Person        string                 `json:"person,omitempty"`
	Registrations []DeliveryRegistration `json:"registrations,omitempty"`
}
