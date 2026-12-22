// Command mockmodel serves Anthropic Messages and OpenAI Responses from a test scenario.
//
//	go run ./packages/daemon/internal/agentsession/e2e/mockmodel --scenario FILE --listen 127.0.0.1:0 [--record FILE]
//
// It prints its base URL on the first line of standard output once it listens, and serves until
// it gets SIGINT or SIGTERM. Configure the provider with that base URL and any token.
// With --record, each matched request is one JSON line after the reply or cancellation.
// The request field contains the JSON object; request_bytes is its exact body in base64.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"
)

func main() {
	scenarioPath := flag.String("scenario", "", "the scenario file (YAML or JSON); none quotes each prompt back")
	listen := flag.String("listen", "127.0.0.1:0", "the address to listen on")
	recordPath := flag.String("record", "", "append each request to this file as one JSON line")
	flag.Parse()
	if err := run(*scenarioPath, *listen, *recordPath); err != nil {
		fmt.Fprintln(os.Stderr, "mockmodel:", err)
		os.Exit(1)
	}
}

func run(scenarioPath, listen, recordPath string) error {
	scenario, err := loadScenario(scenarioPath)
	if err != nil {
		return err
	}
	var rec *recorder
	if recordPath != "" {
		f, err := os.OpenFile(recordPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		defer f.Close()
		rec = &recorder{out: f}
	}
	ln, err := net.Listen("tcp", listen)
	if err != nil {
		return err
	}
	server := &http.Server{Handler: &mock{scenario: scenario, rec: rec}, ReadHeaderTimeout: 10 * time.Second}
	fmt.Printf("http://%s\n", ln.Addr())
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = server.Shutdown(shutdown)
	}()
	if err := server.Serve(ln); err != nil && err != http.ErrServerClosed {
		return err
	}
	return nil
}

type mock struct {
	scenario Scenario
	rec      *recorder
}

func (m *mock) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	received := time.Now()
	responses := strings.HasSuffix(r.URL.Path, "/responses")
	if r.Method != http.MethodPost || (!responses && !strings.HasSuffix(r.URL.Path, "/messages")) {
		http.Error(w, "the mock model answers POST …/messages or …/responses only", http.StatusNotFound)
		return
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	var model, prompt, requestFault string
	var streaming, compact bool
	var step int
	if responses {
		var req responsesRequest
		if err := json.Unmarshal(body, &req); err != nil {
			http.Error(w, "the request is no OpenAI Responses request: "+err.Error(), http.StatusBadRequest)
			return
		}
		prompt, step, compact, err = req.promptAndStep()
		if err != nil {
			http.Error(w, "the request has invalid Responses input: "+err.Error(), http.StatusBadRequest)
			return
		}
		model, streaming = req.Model, req.Stream
	} else {
		var req request
		if err := json.Unmarshal(body, &req); err != nil {
			http.Error(w, "the request is no Anthropic Messages request: "+err.Error(), http.StatusBadRequest)
			return
		}
		prompt, step = req.promptAndStep()
		model, streaming, compact = req.Model, req.Stream, req.Compaction.Type == "summarize"
		if _, checksImages := m.scenario.ImageLimits[model]; checksImages {
			requestFault = req.imageFault(m.scenario.ImageLimits)
		}
		if requestFault == "" {
			requestFault = req.contextFault(m.scenario.ContextWindows[model])
		}
	}
	if sid, ok := strings.CutPrefix(prompt, "e2e-resume: history-memory "); ok {
		w.Header().Set("X-Legion-Mock-History-Session", sid)
	}
	a := m.scenario.answer(model, prompt, step, compact)
	e := entry{
		Received: received, Path: r.URL.Path, Model: model, Stream: streaming,
		Prompt: prompt, Step: step, Rule: a.Rule, Fail: a.Do.Fail, Request: body, RequestBytes: body,
	}
	defer func() {
		e.Answered = time.Now()
		m.rec.add(e)
	}()
	if err := synchronize(r.Context(), a.Do); err != nil {
		if r.Context().Err() != nil {
			e.Canceled = true
		} else {
			http.Error(w, err.Error(), http.StatusInternalServerError)
		}
		return
	}
	if a.Do.DelayMS > 0 {
		start := time.Now()
		select {
		case <-time.After(time.Duration(a.Do.DelayMS) * time.Millisecond):
			e.Delay = time.Since(start)
		case <-r.Context().Done():
			e.Canceled = true
			return
		}
	}
	if r.Context().Err() != nil {
		e.Canceled = true
		return
	}
	if a.Do.SSEFile == "" {
		e.Calls = callNames(a.Do)
	}
	if limit := m.scenario.RequestBytes[model]; limit > 0 && len(body) > limit {
		e.Fail = "provider request byte limit exceeded"
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusRequestEntityTooLarge)
		_, _ = io.WriteString(w, `{"type":"error","error":{"type":"request_too_large","message":"provider request byte limit exceeded"}}`)
		return
	}
	if requestFault != "" {
		e.Fail = requestFault
		invalidRequest(w, requestFault)
		return
	}
	if a.Do.Fail != "" && a.Do.Fail != "cut" {
		failure(w, a.Do.Fail)
		return
	}
	if a.Do.SSEFile != "" {
		sseHeaders(w)
		_, _ = w.Write(a.Do.sse)
		return
	}
	switch {
	case responses:
		responsesStream(w, model, len(body), a.Do, step)
	case streaming:
		stream(w, model, len(body), a.Do, step)
	default:
		whole(w, model, len(body), a.Do, step)
	}
}

func synchronize(ctx context.Context, st Step) error {
	if st.SignalFile != "" {
		f, err := os.OpenFile(st.SignalFile, os.O_CREATE|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		if err := f.Close(); err != nil {
			return err
		}
	}
	if st.WaitFile == "" {
		return ctx.Err()
	}
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if _, err := os.Stat(st.WaitFile); err == nil {
			return nil
		} else if !os.IsNotExist(err) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
		}
	}
}

func sseHeaders(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
}

func sseEvent(w http.ResponseWriter, flusher http.Flusher, name string, fields map[string]any) {
	fields["type"] = name
	encoded, _ := json.Marshal(fields)
	fmt.Fprintf(w, "event: %s\ndata: %s\n\n", name, encoded)
	if flusher != nil {
		flusher.Flush()
	}
}

func cutStream(w http.ResponseWriter) {
	if hijacker, ok := w.(http.Hijacker); ok {
		if conn, _, err := hijacker.Hijack(); err == nil {
			_ = conn.Close()
		}
	}
}

func textMidpoint(text string) int {
	half := len(text) / 2
	for half > 0 && half < len(text) && text[half]&0xC0 == 0x80 {
		half++
	}
	return half
}

func callNames(st Step) []string {
	var names []string
	for _, c := range st.Calls {
		names = append(names, c.Name)
	}
	return names
}

// entry is one recorded request.
type entry struct {
	N            int             `json:"n"`
	Received     time.Time       `json:"received"`
	Answered     time.Time       `json:"answered"`
	Delay        time.Duration   `json:"delay_ns,omitempty"`
	Path         string          `json:"path"`
	Model        string          `json:"model"`
	Stream       bool            `json:"stream"`
	Prompt       string          `json:"prompt"`
	Step         int             `json:"step"`
	Rule         string          `json:"rule"`
	Fail         string          `json:"fail,omitempty"`
	Canceled     bool            `json:"canceled,omitempty"`
	Calls        []string        `json:"calls,omitempty"`
	Request      json.RawMessage `json:"request"`
	RequestBytes []byte          `json:"request_bytes"`
}

// recorder appends entries to its file, one JSON line each, in the order their answers ended.
type recorder struct {
	mu  sync.Mutex
	n   int
	out io.Writer
}

func (r *recorder) add(e entry) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.n++
	e.N = r.n
	line, err := json.Marshal(e)
	if err != nil {
		e.Request = nil
		line, _ = json.Marshal(e)
	}
	if _, err := r.out.Write(append(line, '\n')); err != nil {
		fmt.Fprintln(os.Stderr, "mockmodel: record:", err)
	}
}
