//go:build testhooks

package testserver

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

var _ = apitest.AddRows(readDriveCopies, "readDriveCopies", map[string]driveCopy{
	"GET /api/v2/projects/{key}/architecture":         {From: "GET /api/v1/projects/{key}/architecture"},
	"GET /api/v2/projects/{key}/architecture-sources": {From: "GET /api/v1/projects/{key}/architecture-sources"},
})
