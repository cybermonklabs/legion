package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/cipher/wire"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/signins",
	Caller:      callerRule{Kind: callerPerson},
	Sight:       sightOwn,
	Description: "List the caller's own sign-ins on their machines (`agent-secrets login`), one per box key they have not revoked, each naming the machine's account, the key's thumbprint, when the person signed in there and when that machine last used it. Nobody lists another person's: Dispatch names the person from its own session.",
	Handler:     (*server).listSignIns,
	Successor:   successorIs(http.MethodGet, "/me/signins"),
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape: routeShape{
		// GET /v1/person-signins (cipher.Client.SignIns).
		Status: http.StatusOK, Response: wire.PersonSignInsResponse{},
	},
})
