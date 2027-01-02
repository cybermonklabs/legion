package sightkit

import (
	"bytes"
	"encoding/json"

	"log/slog"
	"maps"

	"net/http"

	"slices"
	"strconv"

	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// ReplayedRefusal marks the refusal of a repeat as replayed where the repeat names something Hidden from its caller. A
// failure of the server is no answer to the repeat, so it isn't marked.
type ReplayedRefusal struct {
	http.ResponseWriter
	Hidden bool
}

func (w *ReplayedRefusal) WriteHeader(status int) {
	if w.Hidden && status < http.StatusInternalServerError {
		w.Header().Set(contracts.IdempotencyReplayedHeader, "?1")
		MergeWriteVary(w.Header(), nil)
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *ReplayedRefusal) Unwrap() http.ResponseWriter { return w.ResponseWriter }

type KeyedAnswer struct {
	wirekit.HeldRefusal `dispatch:"private"`
	W                   http.ResponseWriter `json:"-" dispatch:"private"`
	Request             *http.Request       `json:"-" dispatch:"private"`
	header              http.Header
	status              int
	Body                bytes.Buffer `json:"-" dispatch:"private"`
	Passed              bool         `json:"-" dispatch:"private"`
	passedCode          string
	Recipients          *model.WriteRecipients `json:"-" dispatch:"private"`
	Unkeyed             bool                   `json:"-" dispatch:"private"`
	StepReads           json.RawMessage        `json:"-" dispatch:"private"`
}

// RefusalCode is the code that a refusal's body states, "" where it states none. Of a refusal too
// long to keep it is "" too, unless the write that passed the limit completed the body.
func (a *KeyedAnswer) RefusalCode() string {
	if a.Passed {
		return a.passedCode
	}
	return wirekit.KeptRefusalCode(a.Body.Bytes())
}

func (a *KeyedAnswer) Header() http.Header {
	if a.header == nil {
		a.header = a.W.Header().Clone()
	}
	return a.header
}

func (a *KeyedAnswer) WriteHeader(status int) {
	if a.status == 0 {
		a.status = status
	}
}

func (a *KeyedAnswer) Write(p []byte) (int, error) {
	if a.status == 0 {
		a.status = http.StatusOK
	}
	if a.Passed {
		return a.W.Write(p)
	}
	if a.Body.Len()+len(p) <= wirekit.KeyedAnswerKept {
		return a.Body.Write(p)
	}
	a.Passed = true
	if a.status >= http.StatusBadRequest {
		a.passedCode = wirekit.KeptRefusalCode(slices.Concat(a.Body.Bytes(), p))
	}
	a.NoteRefusal(a.W)
	if a.Recipients != nil {
		body := append(a.Body.Bytes(), p...)
		err := DeliverWriteAnswer(a.W, a.Request, a.FinalStatus(), a.Header(), body, a.Recipients)
		a.Body = bytes.Buffer{}
		return len(p), err
	}
	a.writeHeader()
	if _, err := a.W.Write(a.Body.Bytes()); err != nil {
		return 0, err
	}
	a.Body = bytes.Buffer{}
	return a.W.Write(p)
}

func (a *KeyedAnswer) ReplaceBody(body []byte) {
	a.Body = *bytes.NewBuffer(body)
	a.Header().Set("Content-Length", strconv.Itoa(len(body)))
}

func (a *KeyedAnswer) writeHeader() {
	if a.Unkeyed {
		header := a.Header()
		clear(a.W.Header())
		maps.Copy(a.W.Header(), header)
		a.W.WriteHeader(a.FinalStatus())
		return
	}
	for key, values := range a.header {
		if strings.EqualFold(key, "Vary") {
			MergeWriteVary(a.W.Header(), values)
		} else {
			a.W.Header()[key] = values
		}
	}
	a.W.WriteHeader(a.FinalStatus())
}

func (a *KeyedAnswer) FinalStatus() int {
	if a.status == 0 {
		return http.StatusOK
	}
	return a.status
}

func (a *KeyedAnswer) Deliver() {
	if a.Passed {
		return
	}
	a.NoteRefusal(a.W)
	if a.Unkeyed {
		a.writeHeader()
		if a.Body.Len() > 0 {
			if _, err := a.W.Write(a.Body.Bytes()); err != nil {
				slog.Warn("dispatch: write json failed", "error", err)
			}
		}
		return
	}
	_ = DeliverWriteAnswer(a.W, a.Request, a.FinalStatus(), a.Header(), a.Body.Bytes(), a.Recipients)
}
