package statekit

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core/sightkit"
)

type ServerSessionsState struct {
	SessionRecords sightkit.SessionRecords `json:"-" dispatch:"private"`
}
