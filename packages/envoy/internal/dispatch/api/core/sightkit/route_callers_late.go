package sightkit

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func ProvesResultsToken(credential *model.Credential) bool {
	return credential != nil && credential.ResultsOnly && credential.CI != nil
}

func RequestNativeSessionID(r *http.Request) (string, error) {
	session := r.PathValue("session_id")
	if !native.ValidNativeSessionID(session) {
		return "", wirekit.Errorf(apicode.InvalidSessionID,
			"session_id %q is not a session id Envoy routes: 1 to %d bytes of letters, digits, -, /, _ and =",
			session, native.NativeSessionIDMaxBytes)
	}
	return session, nil
}

func ActsForAnySession(caller model.Actor, human bool) bool {
	return human || caller.Credential.Holds(model.ScopePerson)
}
