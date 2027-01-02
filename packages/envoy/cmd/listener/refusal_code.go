package main

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"runtime/debug"
	"sync"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

// requireRefusalCode holds a 503 refusal to naming its cause in its code, one of listenerwire's
// Code constants (listenerwire.IsCode), which is how a client tells the causes apart. A 503 body
// whose code is empty, blank or not listenerwire's is a fault of the route that wrote it: a running
// listener logs it and answers as written, and a test binary whose TestMain set
// codelessRefusals.recording keeps it, to fail the run with. A body that holds no error is no
// refusal, so it needs no code. writeJSON calls it for a writer no checkRefusalCodes serves, whose
// writer judges the bytes instead.
func requireRefusalCode(value any) {
	body, err := json.Marshal(value)
	if err != nil || !codeless(body) {
		return
	}
	var stack []byte
	if recordingRefusals() {
		stack = debug.Stack()
	}
	noteCodelessRefusal(body, stack)
}

// checkRefusalCodes serves next through a writer that sees every answer next writes, by whatever
// call writes it: writeJSON, http.Error, or WriteHeader and Write. Once next returns, a 503 whose
// body is codeless is noted as requireRefusalCode notes one. A request whose writer already passes
// through such a check is served as it is, so each answer is judged once.
func checkRefusalCodes(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if refusalCodesChecked(w) {
			next.ServeHTTP(w, r)
			return
		}
		checked := &refusalCheckedWriter{ResponseWriter: w}
		next.ServeHTTP(checked, r)
		if checked.codeless() {
			noteCodelessRefusal(checked.body, checked.stack)
		}
	})
}

// refusalCheckedRoutes registers each route on mux behind checkRefusalCodes.
type refusalCheckedRoutes struct{ mux *http.ServeMux }

func (r refusalCheckedRoutes) Handle(pattern string, handler http.Handler) {
	r.mux.Handle(pattern, checkRefusalCodes(handler))
}

func (r refusalCheckedRoutes) HandleFunc(pattern string, handler func(http.ResponseWriter, *http.Request)) {
	r.Handle(pattern, http.HandlerFunc(handler))
}

// refusalCheckedWriter keeps the status of the answer written through it and, when that status is
// 503, the body (its first maxCheckedRefusalBody bytes) and, in a test binary, the stack that wrote
// the status.
type refusalCheckedWriter struct {
	http.ResponseWriter
	status int
	body   []byte
	stack  []byte
}

const maxCheckedRefusalBody = 64 << 10

func (w *refusalCheckedWriter) WriteHeader(status int) {
	if w.status == 0 && status >= http.StatusOK {
		w.status = status
		if status == http.StatusServiceUnavailable && recordingRefusals() {
			w.stack = debug.Stack()
		}
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *refusalCheckedWriter) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	if w.status == http.StatusServiceUnavailable && len(w.body) < maxCheckedRefusalBody {
		w.body = append(w.body, p[:min(len(p), maxCheckedRefusalBody-len(w.body))]...)
	}
	return w.ResponseWriter.Write(p)
}

// Unwrap is the writer under the check, which http.ResponseController reaches through to flush or
// to take the connection.
func (w *refusalCheckedWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *refusalCheckedWriter) codeless() bool {
	return w.status == http.StatusServiceUnavailable && codeless(w.body)
}

// refusalCodesChecked reports whether w, or a writer it wraps (Unwrap), is a refusalCheckedWriter.
func refusalCodesChecked(w http.ResponseWriter) bool {
	for {
		switch next := w.(type) {
		case *refusalCheckedWriter:
			return true
		case interface{ Unwrap() http.ResponseWriter }:
			w = next.Unwrap()
		default:
			return false
		}
	}
}

// codeless reports whether body is a 503 refusal that names no listenerwire code: a body that is
// no JSON object (plain text, as http.Error writes it, or none at all), or a JSON object with an
// error member whose code is not a string listenerwire.IsCode accepts: missing, null, another
// JSON type, blank or unknown. A JSON object with no error member is no refusal.
func codeless(body []byte) bool {
	var refusal map[string]json.RawMessage
	if json.Unmarshal(body, &refusal) != nil || refusal == nil {
		return true
	}
	if _, isRefusal := refusal["error"]; !isRefusal {
		return false
	}
	var code string
	return json.Unmarshal(refusal["code"], &code) != nil || !listenerwire.IsCode(code)
}

func recordingRefusals() bool {
	codelessRefusals.Lock()
	defer codelessRefusals.Unlock()
	return codelessRefusals.recording
}

func noteCodelessRefusal(body, stack []byte) {
	codelessRefusals.Lock()
	recording := codelessRefusals.recording
	if recording {
		codelessRefusals.seen = append(codelessRefusals.seen, string(body)+"\n"+string(stack))
	}
	codelessRefusals.Unlock()
	if !recording {
		slog.Error("listener: a 503 refusal names no listenerwire code; a client can tell its cause only by its words", "body", string(body))
	}
}

var codelessRefusals struct {
	sync.Mutex
	recording bool
	seen      []string
}
