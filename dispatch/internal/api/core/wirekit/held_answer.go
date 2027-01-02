package wirekit

import (
	"bytes"
	"maps"
	"net/http"
	"strconv"
	"strings"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apicode"
	"github.com/cybermonklabs/legion/dispatch/internal/apirefusal"
)

// HeldAnswer is the answer a handler wrote before its caller decided to send it.
type HeldAnswer struct {
	HeldRefusal `dispatch:"private"`
	outer       http.ResponseWriter
	header      http.Header
	status      int
	body        bytes.Buffer
	Code        apicode.Code `json:"-" dispatch:"private"`
	callStatus  int
}

// HoldAnswer starts an answer to w's request with the headers that w has.
func HoldAnswer(w http.ResponseWriter) *HeldAnswer {
	return &HeldAnswer{outer: w, header: w.Header().Clone()}
}

func (answer *HeldAnswer) Header() http.Header { return answer.header }

// Unwrap gives http.ResponseController and accesslog.MarkClosedByClient the request's own writer.
func (answer *HeldAnswer) Unwrap() http.ResponseWriter { return answer.outer }

// RecordRefusalCode keeps the code of the refusal the handler wrote, so that it implements
// apirefusal.CodeRecorder: only the answer that goes out hands its code to the request's writer.
func (answer *HeldAnswer) RecordRefusalCode(code apicode.Code, callStatus int) {
	answer.Code, answer.callStatus = code, callStatus
}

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

// Send writes the answer to the writer it was held from, whose headers it replaces.
func (answer *HeldAnswer) Send() {
	answer.sendHead()
	if answer.status != 0 {
		answer.outer.WriteHeader(answer.status)
		_, _ = answer.outer.Write(answer.body.Bytes())
	}
}

func (answer *HeldAnswer) sendHead() {
	clear(answer.outer.Header())
	maps.Copy(answer.outer.Header(), answer.header)
	answer.NoteRefusal(answer.outer)
	if !answer.Code.IsZero() {
		apirefusal.RecordCode(answer.outer, answer.Code, answer.callStatus)
	}
}
