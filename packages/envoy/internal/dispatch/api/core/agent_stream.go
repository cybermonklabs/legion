package core

import (
	"strings"

	"github.com/google/uuid"
)

const TooManyAgentViews = "too many live views are open in Dispatch at the moment, so nothing was sent. Try again."

func AgentStreamSessionID(raw string) (string, string) {
	id := strings.TrimSpace(raw)
	if id == "" {
		return "", "session_id is required"
	}
	if _, err := uuid.Parse(id); err != nil {
		return "", "session_id must be a session uuid"
	}
	return id, ""
}
