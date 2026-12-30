//go:build testhooks

package testserver

import (
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

func ReferenceTargetMembers(t *testing.T, response *httptest.ResponseRecorder) []displaymodel.ReferenceTarget {
	t.Helper()
	answer := apitest.DecodeBody[struct {
		Targets []displaymodel.ReferenceTarget `json:"targets"`
		Items   []displaymodel.ReferenceTarget `json:"items"`
	}](t, response)
	return append(answer.Targets, answer.Items...)
}
