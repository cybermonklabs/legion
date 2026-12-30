package core

import (
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/httpanswer"
)

const fileOpenReadBound = files.OpenTimeout + httpanswer.OwnBoundMargin

var artifactVersionReadBounds = map[string]time.Duration{
	"/api/v1/artifacts/{id}/versions/{number}":                74 * time.Second,
	"/api/v1/issues/{key}/artifacts/{slug}/versions/{number}": 59 * time.Second,
}

func declareArtifactVersionReadBound(w http.ResponseWriter, r *http.Request) {
	route, mounted := mountedRoute(r.Context())
	if !mounted {
		return
	}
	if bound, logged := artifactVersionReadBounds[route.Pattern]; logged {
		httpanswer.DeclareReadBound(w, bound)
	}
}
