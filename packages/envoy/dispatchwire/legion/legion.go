// Package legion holds the public JSON shapes of what Dispatch stores of a Legion daemon.
package legion

import (
	"encoding/json"
	"time"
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

// LegionFenceAnswer is the Legion fence of a project: the epoch below which Dispatch refuses a write of the
// project's daemon, and who raised it. Both of the last are null where nobody raised it.
type LegionFenceAnswer struct {
	Project  string     `json:"project"`
	Epoch    int64      `json:"epoch"`
	RaisedAt *time.Time `json:"raised_at"`
	RaisedBy *string    `json:"raised_by"`
}

// LegionOutageRecord is one item of a project's Legion outage: the issue that records it, and whether the
// outage has ended.
type LegionOutageRecord struct {
	Project string `json:"project"`
	Item    int64  `json:"item"`
	Issue   string `json:"issue"`
	Ended   bool   `json:"ended"`
}
