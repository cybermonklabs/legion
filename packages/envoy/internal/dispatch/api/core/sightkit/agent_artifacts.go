package sightkit

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func agentOwnerKey(session string) string {
	return "agent/" + session
}

func RequestSessionID(r *http.Request) (string, error) {
	session := r.PathValue("session_id")
	if !text.IsSessionID(session) {
		return "", wirekit.Errorf(apicode.InvalidSessionID,
			"session_id %q is not a session id: it must be non-empty and hold no /, ?, #, whitespace, control character or <>\"'`[]|", session)
	}
	return session, nil
}

func (target ArtifactTarget) OwnsEvents() bool {
	return target.Session == ""
}
