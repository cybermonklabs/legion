package api

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

func TestReadJSONBodyRefusesAnythingButWhiteSpaceAfterItsValue(t *testing.T) {
	t.Parallel()
	const value = `{"name":"sample"}`
	const limit = 64
	const extraValue = "request body must contain one JSON value"
	const capMessage = "request body exceeds 64 bytes"
	tooLarge := errorf(apicode.RequestTooLarge, capMessage)
	for _, test := range []struct {
		name    string
		suffix  string
		status  int
		code    string
		message string
	}{
		{name: "one value"},
		{name: "trailing white space", suffix: " \n \n"},
		{"stray bracket", "]", http.StatusBadRequest, "INVALID_JSON", extraValue},
		{"stray brace", "}", http.StatusBadRequest, "INVALID_JSON", extraValue},
		{"second value", " {}", http.StatusBadRequest, "INVALID_JSON", extraValue},
		{"syntax error", " x", http.StatusBadRequest, "INVALID_JSON", extraValue},
		{"white space past the cap", strings.Repeat(" ", limit+1-len(value)), http.StatusRequestEntityTooLarge, "REQUEST_TOO_LARGE", capMessage},
	} {
		t.Run(test.name, func(t *testing.T) {
			body := value + test.suffix
			request := httptest.NewRequest(http.MethodPost, "/api/v1/artifacts", strings.NewReader(body))
			request.Header.Set("Content-Type", "application/json")
			var decoded struct {
				Name string `json:"name"`
			}
			read, err := readJSONBody(request, &decoded, limit, tooLarge)
			if test.status == 0 {
				if err != nil || decoded.Name != "sample" || string(read) != body {
					t.Fatalf("readJSONBody returned %q, name=%q, error=%v; want %q and sample without error", read, decoded.Name, err, body)
				}
				return
			}
			var refusal *apiError
			if !errors.As(err, &refusal) {
				t.Fatalf("readJSONBody error = %v; want an apiError", err)
			}
			code, status := refusalPair(request, refusal.code)
			if status != test.status || code != test.code || refusal.message != test.message {
				t.Fatalf("readJSONBody refused %d %s %q; want %d %s %q", status, code, refusal.message, test.status, test.code, test.message)
			}
			if test.status == http.StatusRequestEntityTooLarge && refusal != tooLarge {
				t.Fatal("readJSONBody did not return the supplied tooLarge refusal")
			}
		})
	}
}
