package core

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func agentOwnerKey(session string) string {
	return "agent/" + session
}

func RequestSessionID(path PathValues) (string, error) {
	session := path.PathValue("session_id")
	if !text.IsSessionID(session) {
		return "", Errorf(apicode.InvalidSessionID,
			"session_id %q is not a session id: it must be non-empty and hold no /, ?, #, whitespace, control character or <>\"'`[]|", session)
	}
	return session, nil
}

func (target ArtifactTarget) OwnsEvents() bool {
	return target.Session == ""
}
