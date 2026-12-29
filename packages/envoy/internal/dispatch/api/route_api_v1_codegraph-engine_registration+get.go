package api

import "net/http"

const codegraphRegistrationPath = "/api/v1/codegraph-engine/registration"

var _ = declareRoute(routeDecl{
	Method: http.MethodGet, Pattern: codegraphRegistrationPath,
	Caller: callerRule{Kind: CallerCodegraphRegistration}, Sight: sightDeployment,
	ProjectOf: projectPathCodegraphOwner, Read: readNoHistory,
	Description: "Read the live registration of one CodeGraph engine. Supply its lowercase SHA-256 hash and test=true or test=false. The release gate's verified Google identity or an administrator of the owner project may read it.",
	Handler:     (*server).readCodegraphRegistration,
	Shape:       routeShape{Status: http.StatusOK, Response: codegraphRegistrationResponse{}, Params: codegraphRegistrationQuery{}},
})
