//go:build testhooks

package apitest

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"testing"
)

func (want MatrixWant) Created() MatrixWant {
	want.Status = http.StatusCreated
	return want
}

func RequireNoStandIn(t *testing.T, response *httptest.ResponseRecorder) {
	t.Helper()
	if standInPattern.MatchString(response.Body.String()) {
		t.Errorf("the check's answer holds a stand-in id: %s", response.Body)
	}
}

var standInPattern = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-8[0-9a-f]{3}-[0-9a-f]{4}-[0-9a-f]{12}`)
