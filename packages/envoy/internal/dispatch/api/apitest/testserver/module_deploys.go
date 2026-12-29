//go:build testhooks

package testserver

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

var _ = apitest.AddRows(readDriveCopies, "readDriveCopies", map[string]driveCopy{
	"GET /api/v2/deploys": {From: "GET /api/v1/deploys"},
})
