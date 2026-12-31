//go:build testhooks

package testserver

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/delivery"
)

func MustDeployRecorderRows(t *testing.T, value string) core.DeployRecorderRows {
	t.Helper()
	rows, err := delivery.ParseDeployRecorderRows(value)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}
