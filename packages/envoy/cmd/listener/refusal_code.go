package main

import (
	"encoding/json"
	"log/slog"
	"runtime/debug"
	"sync"

	"github.com/sjawhar/envoy/listenerwire"
)

// requireRefusalCode holds a 503 refusal to naming its cause in its code, one of listenerwire's
// Code constants (listenerwire.IsCode), which is how a client tells the causes apart. A 503 body
// whose code is empty, blank or not listenerwire's is a fault of the route that wrote it: a running
// listener logs it and answers as written, and a test binary whose TestMain set
// codelessRefusals.recording keeps it, to fail the run with. A body that holds no error is no
// refusal, so it needs no code.
func requireRefusalCode(value any) {
	body, err := json.Marshal(value)
	if err != nil || !codeless(body) {
		return
	}
	codelessRefusals.Lock()
	recording := codelessRefusals.recording
	if recording {
		codelessRefusals.seen = append(codelessRefusals.seen, string(body)+"\n"+string(debug.Stack()))
	}
	codelessRefusals.Unlock()
	if !recording {
		slog.Error("listener: a 503 refusal names no listenerwire code; a client can tell its cause only by its words", "body", string(body))
	}
}

// codeless reports whether body is a refusal, a JSON object with an error member, whose code is
// not a string listenerwire.IsCode accepts: missing, null, another JSON type, blank or unknown.
func codeless(body []byte) bool {
	var refusal map[string]json.RawMessage
	if json.Unmarshal(body, &refusal) != nil {
		return false
	}
	if _, isRefusal := refusal["error"]; !isRefusal {
		return false
	}
	var code string
	return json.Unmarshal(refusal["code"], &code) != nil || !listenerwire.IsCode(code)
}

var codelessRefusals struct {
	sync.Mutex
	recording bool
	seen      []string
}
