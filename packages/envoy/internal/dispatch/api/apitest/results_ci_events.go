//go:build testhooks

package apitest

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/githubtest"
)

func PostSignedDelivery(t *testing.T, route http.Handler, secret, event, id string, body []byte, headers map[string]string) {
	t.Helper()
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write(body)
	request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/webhook/github", bytes.NewReader(body))
	request.Header.Set("X-GitHub-Delivery", id)
	request.Header.Set("X-GitHub-Event", event)
	request.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	for name, value := range headers {
		request.Header.Set(name, value)
	}
	response := httptest.NewRecorder()
	route.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("the listener's route answered the %s delivery %s %d: %s", event, id, response.Code, response.Body.String())
	}
}

func CiReadProblems(counter *githubtest.Counter) []string {
	summary := counter.Summary()
	if summary == "UNKNOWN" {
		return []string{"UNKNOWN: GitHub took no request at all, so its count cannot say that no request read CI"}
	}
	var problems []string
	for _, kind := range ciReadKinds {
		if asked := counter.Count(kind); asked != 0 {
			problems = append(problems, fmt.Sprintf("%s: GitHub took %d requests of kind %s (%s), want none", kind, asked, kind, summary))
		}
	}
	return problems
}
