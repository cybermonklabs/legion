package daemon

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"sync"
	"time"
)

type rigDaemonCall struct {
	At     string          `json:"at"`
	Method string          `json:"method"`
	Path   string          `json:"path"`
	Status int             `json:"status"`
	Body   json.RawMessage `json:"body"`
	Answer json.RawMessage `json:"answer"`
}

type rigCalls struct {
	target string
	url    string
	client *http.Client
	mu     sync.Mutex
	calls  []rigDaemonCall
}

func (c *rigCalls) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	at := time.Now().UTC().Format(time.RFC3339Nano)
	body, err := io.ReadAll(req.Body)
	if err != nil {
		c.keep(rigDaemonCall{At: at, Method: req.Method, Path: req.URL.Path, Status: http.StatusBadRequest, Body: json.RawMessage("null"), Answer: rigJSON([]byte(err.Error()))})
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	call := rigDaemonCall{At: at, Method: req.Method, Path: req.URL.Path, Body: rigJSON(body)}
	forward, err := http.NewRequestWithContext(req.Context(), req.Method, c.target+req.URL.RequestURI(), bytes.NewReader(body))
	if err == nil {
		forward.Header = req.Header.Clone()
		var response *http.Response
		if response, err = c.client.Do(forward); err == nil {
			defer response.Body.Close()
			var answer []byte
			if answer, err = io.ReadAll(response.Body); err == nil {
				call.Status, call.Answer = response.StatusCode, rigJSON(answer)
				c.keep(call)
				for name, values := range response.Header {
					if name != "Content-Length" && name != "Connection" && name != "Keep-Alive" {
						w.Header()[name] = values
					}
				}
				w.WriteHeader(response.StatusCode)
				_, _ = w.Write(answer)
				return
			}
		}
	}
	call.Status, call.Answer = http.StatusBadGateway, rigJSON([]byte(err.Error()))
	c.keep(call)
	http.Error(w, err.Error(), http.StatusBadGateway)
}

func (c *rigCalls) keep(call rigDaemonCall) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls = append(c.calls, call)
}

func (c *rigCalls) all() []rigDaemonCall {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]rigDaemonCall{}, c.calls...)
}

func rigJSON(body []byte) json.RawMessage {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return json.RawMessage("null")
	}
	if json.Valid(trimmed) {
		return json.RawMessage(trimmed)
	}
	encoded, err := json.Marshal(string(body))
	if err != nil {
		return json.RawMessage("null")
	}
	return encoded
}
