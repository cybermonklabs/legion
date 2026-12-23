package oauthwire

import "math"

const DeliveryPublisherNATSTokenHeader = "X-Envoy-Publisher-NATS-Token"

// DeliveryAdmissionRequest is exchanged only between a verified serving listener and the broker.
// The revision on begin comes from Dispatch's live public answer for every named project.
type DeliveryAdmissionRequest struct {
	Operation  string           `json:"operation"`
	Publisher  string           `json:"publisher_id,omitempty"`
	Promise    string           `json:"promise_id,omitempty"`
	Write       *DeliveryWriteKey   `json:"write,omitempty"`
	Disposition DeliveryDisposition `json:"disposition,omitempty"`
	Public     map[string]int64 `json:"public_revisions,omitempty"`
	Project    string           `json:"project,omitempty"`
	Revision   int64            `json:"preparing_revision,omitempty"`
}

// DeliveryAdmission reports whether the requested operation finished. Close returns ready only
// when no admitted transport can still write a frame for the exact closed revision.
type DeliveryAdmission struct {
	Ready bool `json:"ready"`
	Publisher string `json:"publisher_id,omitempty"`
	Disposition DeliveryDisposition `json:"disposition,omitempty"`
}

// DeliveryWriteKey names the final write, not a delivery attempt or connection.
// The notice and its full frame are alternative variants of the same delivery.
type DeliveryWriteKey struct {
	Registration string `json:"registration_id"`
	Stream       string `json:"stream_lifetime"`
	Sequence     uint64 `json:"stream_sequence"`
	Transport    string `json:"transport"`
	Variant      string `json:"write_variant"`
}

func (k DeliveryWriteKey) Valid() bool {
	return k.Registration != "" && k.Stream != "" && len(k.Stream) <= 256 && k.Sequence > 0 && k.Sequence <= math.MaxInt64 &&
		(k.Transport == "nats" || k.Transport == "socket") && (k.Variant == "frame" || k.Variant == "notice")
}

type DeliveryDisposition string

const (
	DeliveryAdmitted      DeliveryDisposition = "admitted"
	DeliveryPending       DeliveryDisposition = "pending"
	DeliveryAccepted      DeliveryDisposition = "accepted"
	DeliveryUnsent        DeliveryDisposition = "unsent"
	DeliveryFencedUnknown DeliveryDisposition = "fenced_unknown"
)
