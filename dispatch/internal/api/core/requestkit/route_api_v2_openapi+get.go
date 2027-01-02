package requestkit

import "github.com/cybermonklabs/legion/dispatch/internal/api/core"

const openAPIV2Pattern = "/openapi"

const (
	OpenAPIV2Path = "/api/v2" + openAPIV2Pattern
	// OpenAPIInternalPath is the address of the document of the calls under /api/internal.
	OpenAPIInternalPath = core.InternalPrefix + "/openapi"
)
