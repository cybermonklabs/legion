//go:build testhooks

package testserver

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

func init() {
	ReadRowDrives["GET /api/v2/controller-feeds/{id}/parts/{offset}"] = apitest.RowDrive{
		Target:     "/api/v2/controller-feeds/1/parts/0",
		FromMemory: "the test reader has no authenticated controller session",
		Status:     http.StatusNotFound,
	}
}
