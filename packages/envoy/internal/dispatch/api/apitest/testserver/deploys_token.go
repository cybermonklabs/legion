//go:build testhooks

package testserver

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func MustDeployRecorderRows(t *testing.T, value string) core.DeployRecorderRows {
	t.Helper()
	rows, err := api.ParseDeployRecorderRows(value)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}
