// Package legion holds the public JSON shapes of what Dispatch stores of a Legion daemon.
package legion

import (
	"encoding/json"
	"time"
)

// OutageEffectDispositionHeader describes a successful write's effect, not the outage item's state.
// When a server omits it, the caller has no disposition for the effect.
const OutageEffectDispositionHeader = "Dispatch-Outage-Effect-Disposition"

const (
	OutageApplied         = "applied"
	OutageOnlyRecorded    = "receipt_only"
	OutageAlreadyRecorded = "already_recorded"
)

// ProjectControllerWrite names the sessions of a project's controller, without the member actor,
// which names its writer. Dispatch tells a null member from an absent one.
type ProjectControllerWrite struct {
	Session       json.RawMessage `json:"session" required:"true"`
	StatusSession json.RawMessage `json:"status_session"`
	Revision      json.RawMessage `json:"revision"`
}

// ProjectControllerRecord is a project's controller as Dispatch stores it.
type ProjectControllerRecord struct {
	Session       *string    `json:"session"`
	StatusSession *string    `json:"status_session"`
	WrittenAt     *time.Time `json:"written_at"`
	Revision      *int64     `json:"revision" minimum:"0"`
}
