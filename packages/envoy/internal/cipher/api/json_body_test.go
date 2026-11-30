package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestReadJSONRefusesAnythingButWhiteSpaceAfterItsValue(t *testing.T) {
	t.Parallel()
	const value = `{"name":"sample"}`
	const invalidCode = "INVALID_BODY"
	const extraValue = "body must be one valid JSON object: body must contain one JSON value"
	for _, test := range []struct {
		name    string
		suffix  string
		status  int
		code    string
		message string
	}{
		{name: "one value"},
		{name: "trailing white space", suffix: " \n \n"},
		{"stray bracket", "]", http.StatusBadRequest, invalidCode, extraValue},
		{"stray brace", "}", http.StatusBadRequest, invalidCode, extraValue},
		{"second value", " {}", http.StatusBadRequest, invalidCode, extraValue},
		{"syntax error", " x", http.StatusBadRequest, invalidCode, extraValue},
		{"white space past the cap", strings.Repeat(" ", maxJSONBodyBytes+1-len(value)), http.StatusRequestEntityTooLarge,
			"REQUEST_TOO_LARGE", fmt.Sprintf("request body exceeds %d bytes", maxJSONBodyBytes)},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(value+test.suffix))
			response := httptest.NewRecorder()
			var decoded struct {
				Name string `json:"name"`
			}
			accepted := readJSON(response, request, &decoded, invalidCode)
			if test.status == 0 {
				if !accepted || decoded.Name != "sample" || response.Body.Len() != 0 {
					t.Fatalf("readJSON accepted=%t, name=%q, response=%s; want acceptance of sample without a refusal", accepted, decoded.Name, response.Body)
				}
				return
			}
			var refusal struct {
				Code  string `json:"code"`
				Error string `json:"error"`
			}
			if err := json.Unmarshal(response.Body.Bytes(), &refusal); err != nil {
				t.Fatalf("readJSON accepted=%t, status=%d, response=%q: %v", accepted, response.Code, response.Body, err)
			}
			if accepted || response.Code != test.status || refusal.Code != test.code || refusal.Error != test.message {
				t.Fatalf("readJSON accepted=%t, status=%d, code=%s, message=%q; want refusal %d %s %q", accepted, response.Code, refusal.Code, refusal.Error, test.status, test.code, test.message)
			}
		})
	}
}

func TestReadHoldBodyRefusesAnythingButWhiteSpaceAfterItsValue(t *testing.T) {
	t.Parallel()
	const value = `{"name":"sample"}`
	const extraValue = "body must be one valid JSON object: the body holds more than one JSON value, or does not decode"
	for _, test := range []struct {
		name    string
		suffix  string
		status  int
		code    string
		message string
	}{
		{name: "one value"},
		{name: "trailing white space", suffix: " \n \n"},
		{"stray bracket", "]", http.StatusBadRequest, "bad_request", extraValue},
		{"stray brace", "}", http.StatusBadRequest, "bad_request", extraValue},
		{"second value", " {}", http.StatusBadRequest, "bad_request", extraValue},
		{"syntax error", " x", http.StatusBadRequest, "bad_request", extraValue},
		{"white space past the cap", strings.Repeat(" ", maxJSONBodyBytes+1-len(value)), http.StatusRequestEntityTooLarge,
			"too_large", fmt.Sprintf("request body exceeds %d bytes", maxJSONBodyBytes)},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(value+test.suffix))
			response := httptest.NewRecorder()
			var decoded struct {
				Name string `json:"name"`
			}
			accepted := readHoldBody(response, request, &decoded)
			if test.status == 0 {
				if !accepted || decoded.Name != "sample" || response.Body.Len() != 0 {
					t.Fatalf("readHoldBody accepted=%t, name=%q, response=%s; want acceptance of sample without a refusal", accepted, decoded.Name, response.Body)
				}
				return
			}
			var refusal holdRefusal
			if err := json.Unmarshal(response.Body.Bytes(), &refusal); err != nil {
				t.Fatalf("readHoldBody accepted=%t, status=%d, response=%q: %v", accepted, response.Code, response.Body, err)
			}
			if accepted || response.Code != test.status || refusal.Error != test.code || refusal.Message != test.message {
				t.Fatalf("readHoldBody accepted=%t, status=%d, code=%s, message=%q; want refusal %d %s %q", accepted, response.Code, refusal.Error, refusal.Message, test.status, test.code, test.message)
			}
		})
	}
}
