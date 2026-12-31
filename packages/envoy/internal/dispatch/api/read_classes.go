package api

import (
	apiaccess "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/access"
)

const asOfCallerV2Row = "GET /api/v2/me"

func asOfCallerRows(name string) bool {
	return name == apiaccess.AsOfCallerRow || name == asOfCallerV2Row
}

const asOfMemberReadsRow = "GET /api/v1/reference-reads"
const asOfMemberReadsV2Row = "GET /api/v2/reference-reads"

func asOfMemberReadsRows(name string) bool {
	return name == asOfMemberReadsRow || name == asOfMemberReadsV2Row
}

func callerIntrospectionRoutes(name string) bool {
	switch name {
	case "GET " + OpenAPIV2Path, "POST /api/v2/me/capability-checks", "GET /api/v2/me/invocations/{id}":
		return true
	}
	return false
}

// Read, in its own row file: the one field the read-only gate and the as_of gate read (refuseLimitedToken,
