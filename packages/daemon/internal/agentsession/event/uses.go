package event

import "github.com/google/uuid"

// UseBegun is written by the log alone, through BeginMCPUse under the session's lease, before one
// send to an outside party: an MCP tool call to Server for CallID, or a hook's effect. Once a
// UseID is in the log that send is never made again.
type UseBegun struct {
	UseID             uuid.UUID  `json:"use_id"`
	CallID            string     `json:"call_id,omitempty"`
	Server            string     `json:"server,omitempty"`
	Hook              *UseHook   `json:"hook,omitempty"`
	Via               UseVia     `json:"via"`
	Helper            *UseHelper `json:"helper,omitempty"`
	DriverIncarnation *uuid.UUID `json:"driver_incarnation,omitempty"`
}

// UseVia is the process that sends a use.
type UseVia string

const (
	UseViaHelper UseVia = "helper"
	UseViaDriver UseVia = "driver"
)

// UseHook names a hook's use by the hook point it fired at: Key is the opaque per-session key of
// that point, and TriggerSeq the seq of the event that triggered it, when one did.
type UseHook struct {
	Key        string `json:"key"`
	HookID     string `json:"hook_id"`
	SourceKind string `json:"source_kind"`
	SourceName string `json:"source_name"`
	TriggerSeq int64  `json:"trigger_seq,omitempty"`
	Subject    string `json:"subject,omitempty"`
}

// UseHelper names the helper a pooled use goes through: its executor incarnation, its generation
// and that generation's cgroup instance, and the launch ticket it started under. A use takes no
// fork right of its own.
type UseHelper struct {
	Incarnation
	Generation int64     `json:"generation"`
	CgroupID   uint64    `json:"cgroup_id"`
	AttemptID  uuid.UUID `json:"attempt_id"`
}

// Valid reports whether u names one send, what it is for, and exactly the sender its route has.
func (u UseBegun) Valid() bool {
	if u.UseID == uuid.Nil {
		return false
	}
	if h := u.Hook; h != nil {
		if u.Server != "" || h.Key == "" || h.HookID == "" || h.SourceKind == "" || h.SourceName == "" || h.TriggerSeq < 0 {
			return false
		}
	} else if u.CallID == "" || u.Server == "" {
		return false
	}
	switch u.Via {
	case UseViaHelper:
		h := u.Helper
		return u.DriverIncarnation == nil && h != nil && h.ExecutorID != "" && h.Incarnation.Incarnation != uuid.Nil &&
			h.Generation > 0 && h.CgroupID != 0 && h.AttemptID != uuid.Nil
	case UseViaDriver:
		return u.Helper == nil && u.DriverIncarnation != nil && *u.DriverIncarnation != uuid.Nil
	}
	return false
}
