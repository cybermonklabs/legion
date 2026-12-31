//go:build testhooks

package apitest

import (
	"net/http"
	"net/http/httptest"
	"strings"
)

type WidgetBody struct {
	Title string  `json:"title"`
	Owner *string `json:"owner"`
}

type WidgetResolved struct {
	State string `json:"state"`
}

func RawJSONRequest(method, target, body string) *http.Request {
	request := httptest.NewRequest(method, target, strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	return request
}

type JSONBodyTail struct{ Name, Text string }

func JSONBodyTails() []JSONBodyTail {
	return []JSONBodyTail{
		{"bracket", "]"},
		{"brace", "}"},
		{"brace and words", "} garbage"},
		{"bracket and object", `] {"body":"A second value."}`},
	}
}
