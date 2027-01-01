//go:build testhooks

package apitest

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

const EventStream = "text/event-stream"

func Accepting(accept string, request *http.Request) *http.Request {
	request.Header.Set("Accept", accept)
	return request
}

func StreamRequest(t *testing.T, handler http.Handler, target, login string) *httptest.ResponseRecorder {
	t.Helper()
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, Accepting(EventStream, NewDispatchRequest(t, http.MethodGet, target, nil, login)))
	return response
}

// RequireStreamWhenNamed holds target, whose run has ended, to one rule: an Accept that names
// text/event-stream gets the draft's stream, and every other request the JSON read.
func RequireStreamWhenNamed(t *testing.T, handler http.Handler, target, login string) {
	t.Helper()
	get := func(accept, tag string) *httptest.ResponseRecorder {
		request := NewDispatchRequest(t, http.MethodGet, target, nil, login)
		if accept != "" {
			request.Header.Set("Accept", accept)
		}
		if tag != "" {
			request.Header.Set("If-None-Match", tag)
		}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if varied := varyFields(response.Header()); !slices.Contains(varied, "accept") {
			t.Errorf("GET %s accepting %q: Vary = %q, want Accept in it", target, accept, varied)
		}
		return response
	}
	var tag string
	for _, accept := range []string{"", "*/*", "application/json", "text/*", "text/event-stream;q=0", "text/event-streams", `application/json;profile="a,text/event-stream,b"`} {
		response := get(accept, "")
		if response.Code != http.StatusOK || !strings.HasPrefix(response.Header().Get("Content-Type"), "application/json") || !json.Valid(response.Body.Bytes()) {
			t.Errorf("GET %s accepting %q answered %d %q %s, want the JSON read", target, accept, response.Code, response.Header().Get("Content-Type"), response.Body)
		}
		tag = response.Header().Get("ETag")
		if tag == "" {
			t.Errorf("GET %s accepting %q carries no ETag, want the JSON read's", target, accept)
		}
	}
	for _, accept := range []string{EventStream, "application/json, text/event-stream;q=0.5", "TEXT/Event-Stream; charset=utf-8", `application/json;profile="a,b", text/event-stream`} {
		response := get(accept, tag)
		if response.Code != http.StatusOK || response.Header().Get("Content-Type") != EventStream {
			t.Errorf("GET %s accepting %q answered %d %q %s, want the stream", target, accept, response.Code, response.Header().Get("Content-Type"), response.Body)
			continue
		}
		if kept := response.Header().Get("Cache-Control"); kept != "no-store" {
			t.Errorf("GET %s accepting %q: the stream's Cache-Control = %q, want no-store", target, accept, kept)
		}
		if streamed := response.Header().Get("ETag"); streamed != "" {
			t.Errorf("GET %s accepting %q: the stream carries the ETag %q, want none", target, accept, streamed)
		}
		if frames := StreamFrames(response.Body.String()); !slices.Equal(frames, []string{"end {}"}) {
			t.Errorf("GET %s accepting %q streamed %q, want one end frame", target, accept, frames)
		}
	}
}

func varyFields(header http.Header) []string {
	var fields []string
	for _, line := range header.Values("Vary") {
		for field := range strings.SplitSeq(line, ",") {
			fields = append(fields, strings.ToLower(strings.TrimSpace(field)))
		}
	}
	return fields
}
