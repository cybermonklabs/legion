//go:build testhooks

package testserver

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

var _ = apitest.AddRows(readDriveCopies, "readDriveCopies", map[string]driveCopy{
	"GET /api/v2/priorities":           {From: "GET /api/v1/priorities"},
	"GET /api/v2/priorities/{id}/acts": {From: "GET /api/v1/priorities/{id}/history", Target: "/api/v2/priorities/$priority/acts"},
})
