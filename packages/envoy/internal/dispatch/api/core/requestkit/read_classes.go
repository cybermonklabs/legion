package requestkit

const AsOfCallerV2Row = "GET /api/v2/me"

const AsOfMemberReadsRow = "GET /api/v1/reference-reads"
const AsOfMemberReadsV2Row = "GET /api/v2/reference-reads"

func AsOfMemberReadsRows(name string) bool {
	return name == AsOfMemberReadsRow || name == AsOfMemberReadsV2Row
}

func CallerIntrospectionRoutes(name string) bool {
	switch name {
	case "GET " + OpenAPIV2Path, "POST /api/v2/me/capability-checks", "GET /api/v2/me/invocations/{id}":
		return true
	}
	return false
}

// Read, in its own row file: the one field the read-only gate and the as_of gate read (refuseLimitedToken,
