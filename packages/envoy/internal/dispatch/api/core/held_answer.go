package core

import (
	"bytes"
	"maps"
	"net/http"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
)

// HeldAnswer is the answer a handler wrote before its caller decided to send it.
type HeldAnswer struct {
	header  http.Header
	status  int
	body    bytes.Buffer
	refusal string
}

// HoldAnswer starts an answer to w's request with the headers that w has.
func HoldAnswer(w http.ResponseWriter) *HeldAnswer { return &HeldAnswer{header: w.Header().Clone()} }

func (answer *HeldAnswer) Header() http.Header { return answer.header }

// HoldRefusal keeps the name of the refusal the handler wrote, so that it implements
// accesslog.RefusalHolder: only the answer that goes out names it on the request's line.
func (answer *HeldAnswer) HoldRefusal(name string) { answer.refusal = name }

func (answer *HeldAnswer) WriteHeader(status int) {
	if answer.status == 0 {
		answer.status = status
	}
}

func (answer *HeldAnswer) Write(body []byte) (int, error) {
	answer.WriteHeader(http.StatusOK)
	return answer.body.Write(body)
}

// Rename writes to for each from in the headers and the body.
func (answer *HeldAnswer) Rename(from, to string) {
	for _, values := range answer.header {
		for index, value := range values {
			values[index] = strings.ReplaceAll(value, from, to)
		}
	}
	body := bytes.ReplaceAll(answer.body.Bytes(), []byte(from), []byte(to))
	answer.body = *bytes.NewBuffer(body)
	if answer.header.Get("Content-Length") != "" {
		answer.header.Set("Content-Length", strconv.Itoa(len(body)))
	}
}

// Send writes the answer to w, whose headers it replaces.
func (answer *HeldAnswer) Send(w http.ResponseWriter) {
	answer.sendHead(w)
	if answer.status != 0 {
		w.WriteHeader(answer.status)
		_, _ = w.Write(answer.body.Bytes())
	}
}

func (answer *HeldAnswer) sendHead(w http.ResponseWriter) {
	clear(w.Header())
	maps.Copy(w.Header(), answer.header)
	if answer.refusal != "" {
		accesslog.NoteRefusal(w, answer.refusal)
	}
}
