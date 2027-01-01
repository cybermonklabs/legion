//go:build testhooks

package apitest

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

const AnswerRoomHeadroom = 2000

func BoundedAnswer() string {
	return strings.Repeat("word ", contracts.DispatchEventBodyMax/len("word "))
}

func AskDirective(t *testing.T, markdown, blockID string) string {
	t.Helper()
	for line := range strings.SplitSeq(markdown, "\n") {
		if strings.HasPrefix(line, ":::ask{#"+blockID+" ") || strings.HasPrefix(line, ":::ask{#"+blockID+"}") {
			return line
		}
	}
	t.Fatalf("the document holds no %s block:\n%.500s", blockID, markdown)
	return ""
}

func RefusedTooLarge(t *testing.T, response *httptest.ResponseRecorder) bool {
	t.Helper()
	if response.Code != http.StatusRequestEntityTooLarge {
		return false
	}
	var body struct{ Code, Error string }
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode the refusal %.300s: %v", response.Body.String(), err)
	}
	code := apicode.CapExceededTooLarge.V1Name()
	if strings.HasPrefix(response.Header().Get("Content-Type"), "application/problem+json") {
		code = apicode.CapExceededTooLarge.Name()
	}
	return body.Code == code && strings.HasPrefix(body.Error, "document too large to store: ")
}
