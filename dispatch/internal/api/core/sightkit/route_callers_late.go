package sightkit

import (
	"net/http"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apicode"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core/wirekit"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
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
