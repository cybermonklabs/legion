package event

import "github.com/google/uuid"

// UseBegun is written by the log alone, through BeginMCPUse under the session's lease, before one
// send of a planned call to an outside server. A call has at most one: once it is in the log, a
// send that may have reached the server is never sent again.
type UseBegun struct {
	UseID             uuid.UUID  `json:"use_id"`
	CallID            string     `json:"call_id"`
	Server            string     `json:"server"`
	Via               UseVia     `json:"via"`
	Helper            *UseHelper `json:"helper,omitempty"`
	DriverIncarnation *uuid.UUID `json:"driver_incarnation,omitempty"`
}

// UseVia is the process that sends a use.
type UseVia string

const (
	// UseViaHelper: a pooled stdio server the executor's helper holds, covered by that executor
	// incarnation's process evidence.
	UseViaHelper UseVia = "helper"
	// UseViaDriver: the driver process itself, over HTTP, covered by its own result, its
	// incarnation's completion record, or proof that incarnation exited.
	UseViaDriver UseVia = "driver"
)

// UseHelper names the helper a pooled use goes through: its executor incarnation, the generation
// it runs in, and the launch ticket it started under. A use takes no fork right of its own.
type UseHelper struct {
	Incarnation
	Generation int64     `json:"generation"`
	AttemptID  uuid.UUID `json:"attempt_id"`
}

// Valid reports whether u names one send, its call and server, and exactly the sender its route
// has.
func (u UseBegun) Valid() bool {
	if u.UseID == uuid.Nil || u.CallID == "" || u.Server == "" {
		return false
	}
	switch u.Via {
	case UseViaHelper:
		h := u.Helper
		return u.DriverIncarnation == nil && h != nil && h.ExecutorID != "" && h.Incarnation.Incarnation != uuid.Nil &&
			h.Generation > 0 && h.AttemptID != uuid.Nil
	case UseViaDriver:
		return u.Helper == nil && u.DriverIncarnation != nil && *u.DriverIncarnation != uuid.Nil
	}
	return false
}
