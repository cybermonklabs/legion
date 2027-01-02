package requestkit

const AsOfCallerV2Row = "GET /api/v2/me"

const AsOfMemberReadsRow = "GET /api/v2/reference-reads"

func CallerIntrospectionRoutes(name string) bool {
	switch name {
	case "GET " + OpenAPIV2Path, "GET /api/v2/me/invocations/{id}":
		return true
	}
	return false
}

// Read, in its own row file: the one field the read-only gate and the as_of gate read (refuseLimitedToken,
