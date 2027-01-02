package activity

// Unknown stands beside a figure that is not known. The figure is null in the answer, never 0,
// and Reason is a code that software reads while Detail says why in the words a person reads.
// Beside a known figure the Unknown member is null. A proved zero is a known 0 with a null
// Unknown.
type Unknown struct {
	Reason string `json:"reason"`
	Detail string `json:"detail"`
}

const (
	// ReasonNotConfigured is the reason of a figure whose source the deployment sets no reader of.
	ReasonNotConfigured = "not_configured"
	// ReasonStoreRefused is the reason of a figure whose store read was refused or failed.
	ReasonStoreRefused = "store_refused"
	// ReasonNotGranted is the reason of a figure whose store view Dispatch's reader may not read.
	ReasonNotGranted = "not_granted"
	// ReasonSourceBehind is the reason of a figure whose source was read through an earlier cut than
	// the request's. A reader adds reasons of its own for causes that only it meets.
	ReasonSourceBehind = "source_behind"
)

// NewUnknown is the Unknown of a reason and its detail.
func NewUnknown(reason, detail string) *Unknown { return &Unknown{Reason: reason, Detail: detail} }

// Known is a known figure with no Unknown beside it.
func Known[T any](value T) (*T, *Unknown) { return &value, nil }

// NotKnown is a null figure beside the Unknown that says why.
func NotKnown[T any](reason, detail string) (*T, *Unknown) { return nil, NewUnknown(reason, detail) }
