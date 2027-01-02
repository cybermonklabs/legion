package main

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const (
	v1BodyLimit = 4 << 20
)

type failsAfter struct {
	data string
	read bool
}

func (f *failsAfter) Read(p []byte) (int, error) {
	if f.read {
		return 0, errors.New("connection reset by peer")
	}
	f.read = true
	return copy(p, f.data), nil
}

func TestAV1BodyIsJudgedByItsDecodeAndTheReadOfItsRest(t *testing.T) {
	t.Parallel()
	overTheLimit := strings.Repeat(" ", v1BodyLimit)
	for _, row := range []struct {
		name    string
		body    io.Reader
		status  int
		message string
	}{
		{name: "the decode and the rest read cleanly", body: strings.NewReader(`{"a":1}`), status: 0, message: ""},
		{name: "the rest runs past the limit", body: strings.NewReader(`{"a":1}` + overTheLimit), status: http.StatusRequestEntityTooLarge, message: apiBodyTooLarge},
		{name: "the rest fails to read", body: &failsAfter{data: `{"a":1}`}, status: http.StatusBadRequest, message: "invalid json"},
		{name: "a syntax error, and the rest reads cleanly", body: strings.NewReader(`{"a":x} and more`), status: http.StatusBadRequest, message: "invalid json"},
		{name: "a syntax error, and the rest runs past the limit", body: strings.NewReader(`x` + overTheLimit), status: http.StatusRequestEntityTooLarge, message: apiBodyTooLarge},
		{name: "the decode runs past the limit", body: strings.NewReader(`"` + strings.Repeat("x", v1BodyLimit) + `"`), status: http.StatusRequestEntityTooLarge, message: apiBodyTooLarge},
		{name: "an empty body", body: strings.NewReader(""), status: http.StatusBadRequest, message: "invalid json"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			request := httptest.NewRequest(http.MethodPost, "/v1/messages/send", row.body)
			request.ContentLength = -1
			var into any
			status, message := readAPIBody(httptest.NewRecorder(), request, &into)
			if status != row.status || message != row.message {
				t.Fatalf("readAPIBody = %d %q, want %d %q", status, message, row.status, row.message)
			}
		})
	}
}
