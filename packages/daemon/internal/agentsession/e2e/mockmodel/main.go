// Command mockmodel serves Anthropic Messages and OpenAI Responses for harness tests.
//
//	go run ./packages/daemon/internal/agentsession/e2e/mockmodel --scenario FILE --listen 127.0.0.1:0 [--record FILE]
//
// It prints its base URL on the first line of standard output once it listens, and serves until
// it gets SIGINT or SIGTERM. Configure the provider with that base URL and any token.
// With --record, FILE records each matched request after the reply or cancellation.
// FILE.started records them before any scenario delay. The request field contains
// the JSON object; request_bytes is the exact body in base64. Only the Anthropic
// beta header is copied to the record.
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
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

func main() {
	scenarioPath := flag.String("scenario", "", "the scenario file (YAML or JSON); none quotes each prompt back")
	listen := flag.String("listen", "127.0.0.1:0", "the address to listen on")
	recordPath := flag.String("record", "", "append each request to this file as one JSON line")
	holdDir := flag.String("hold-dir", "", "coordinate held-model replies with the test at this directory")
	flag.Parse()
	if err := run(*scenarioPath, *listen, *recordPath, *holdDir); err != nil {
		fmt.Fprintln(os.Stderr, "mockmodel:", err)
		os.Exit(1)
	}
}

func run(scenarioPath, listen, recordPath, holdDir string) error {
	scenario, err := loadScenario(scenarioPath)
	if err != nil {
		return err
	}
	var rec, started *recorder
	if recordPath != "" {
		f, err := os.OpenFile(recordPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		defer f.Close()
		rec = &recorder{out: f}
		f, err = os.OpenFile(recordPath+".started", os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		defer f.Close()
		started = &recorder{out: f}
	}
	ln, err := net.Listen("tcp", listen)
	if err != nil {
		return err
	}
	server := &http.Server{Handler: &mock{scenario: scenario, rec: rec, started: started, holdDir: holdDir}, ReadHeaderTimeout: 10 * time.Second}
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
	started  *recorder
	holdDir  string
}

func (m *mock) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	received := time.Now()
	messages := strings.HasSuffix(r.URL.Path, "/messages")
	responses := strings.HasSuffix(r.URL.Path, "/responses")
	if r.Method != http.MethodPost || !(messages || responses) {
		http.Error(w, "the mock model answers POST …/messages and POST …/responses", http.StatusNotFound)
		return
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	e := entry{Received: received, Path: r.URL.Path, Request: body, RequestBytes: body}
	if betas := r.Header.Values("anthropic-beta"); len(betas) > 0 {
		e.Headers = http.Header{"Anthropic-Beta": betas}
	}
	var compact bool
	var requestFault string
	if messages {
		var req request
		if err := json.Unmarshal(body, &req); err != nil {
			http.Error(w, "the request is no Anthropic Messages request: "+err.Error(), http.StatusBadRequest)
			return
		}
		e.Model, e.Stream = req.Model, req.Stream
		e.Prompt, e.Step = req.promptAndStep()
		compact = req.Compaction.Type == "summarize"
		if detail, code := req.invalidToolChange(e.Headers); detail != "" {
			e.Fail = "invalid_request"
			m.started.add(e)
			invalidAnthropicRequest(w, detail, code)
			e.Answered = time.Now()
			m.rec.add(e)
			return
		}
		if err := req.validateHistory(body, e.Headers); err != nil {
			requestFault = err.Error()
		} else if _, checksImages := m.scenario.ImageLimits[e.Model]; checksImages {
			requestFault = req.imageFault(m.scenario.ImageLimits)
		}
		if requestFault == "" {
			requestFault = req.contextFault(m.scenario.ContextWindows[e.Model])
		}
	} else {
		var req responsesRequest
		if err := json.Unmarshal(body, &req); err != nil {
			http.Error(w, "the request is no OpenAI Responses request: "+err.Error(), http.StatusBadRequest)
			return
		}
		e.Model, e.Stream = req.Model, req.Stream
		e.Prompt, e.Step, compact, err = req.promptAndStep()
		if err != nil {
			http.Error(w, "the request has invalid Responses input: "+err.Error(), http.StatusBadRequest)
			return
		}
	}
	// Consecutive user content can share a message; the fixture marker is its final line.
	lastLine := e.Prompt[strings.LastIndexByte(e.Prompt, '\n')+1:]
	if sid, ok := strings.CutPrefix(lastLine, "e2e-resume: history-memory "); ok {
		w.Header().Set("X-Legion-Mock-History-Session", sid)
	}
	a := m.scenario.answer(e.Model, e.Prompt, e.Step, compact)
	limit := m.scenario.RequestBytes[e.Model]
	tooManyBytes := limit > 0 && len(body) > limit
	e.Rule, e.Fail, e.Calls = a.Rule, a.Do.Fail, callNames(a.Do)
	if tooManyBytes {
		e.Fail = "provider request byte limit exceeded"
	} else if requestFault != "" {
		e.Fail = requestFault
	}
	if tooManyBytes || requestFault != "" {
		e.Calls = nil
	}
	m.started.add(e)
	defer func() {
		e.Answered = time.Now()
		m.rec.add(e)
	}()
	if tooManyBytes {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusRequestEntityTooLarge)
		_, _ = io.WriteString(w, `{"type":"error","error":{"type":"request_too_large","message":"provider request byte limit exceeded"}}`)
		return
	}
	if requestFault != "" {
		invalidRequest(w, requestFault)
		return
	}
	if err := synchronize(r.Context(), a.Do); err != nil {
		if r.Context().Err() != nil {
			e.Canceled = true
		} else {
			http.Error(w, err.Error(), http.StatusInternalServerError)
		}
		return
	}
	if a.Rule == "busy-model" {
		start := time.Now()
		if err := holdReply(r.Context(), m.holdDir, e.Prompt); err != nil {
			if r.Context().Err() != nil {
				e.Canceled = true
			} else {
				http.Error(w, err.Error(), http.StatusInternalServerError)
			}
			return
		}
		e.Delay = time.Since(start)
	}
	if a.Do.DelayMS > 0 {
		start := time.Now()
		select {
		case <-time.After(time.Duration(a.Do.DelayMS) * time.Millisecond):
			e.Delay += time.Since(start)
		case <-r.Context().Done():
			e.Canceled = true
			return
		}
	}
	if r.Context().Err() != nil {
		e.Canceled = true
		return
	}
	switch {
	case a.Do.SSEFile != "" && a.Do.Fail == "":
		startStream(w)
		_, _ = w.Write(a.Do.sse)
	case responses:
		replyResponses(w, e.Model, len(body), a.Do, e.Step, e.Stream)
	case a.Do.Fail != "" && a.Do.Fail != "cut":
		failure(w, a.Do.Fail)
	case e.Stream:
		stream(w, e.Model, len(body), a.Do, e.Step)
	default:
		whole(w, e.Model, len(body), a.Do, e.Step)
	}
}

func startStream(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
}

func sendSSE(w http.ResponseWriter, event string, data []byte) {
	if event != "" {
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, data)
	} else {
		fmt.Fprintf(w, "data: %s\n\n", data)
	}
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
}

func cutStream(w http.ResponseWriter) {
	if h, ok := w.(http.Hijacker); ok {
		if conn, _, err := h.Hijack(); err == nil {
			_ = conn.Close()
		}
	}
}

func midpoint(text string) int {
	i := len(text) / 2
	for i > 0 && i < len(text) && text[i]&0xC0 == 0x80 {
		i++
	}
	return i
}

func failureStatus(w http.ResponseWriter, fail string) int {
	switch fail {
	case "bad_request":
		return http.StatusBadRequest
	case "unavailable":
		return http.StatusServiceUnavailable
	case "overloaded":
		return 529
	case "rate_limit":
		w.Header().Set("retry-after", "1")
		return http.StatusTooManyRequests
	default:
		return http.StatusInternalServerError
	}
}

func stepInput(c Call, step int) json.RawMessage {
	if c.Input == nil {
		return json.RawMessage(`{}`)
	}
	encoded, _ := json.Marshal(c.Input)
	return json.RawMessage(strings.ReplaceAll(string(encoded), "{{step}}", fmt.Sprint(step)))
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

func holdReply(ctx context.Context, dir, prompt string) error {
	id, ok := strings.CutPrefix(prompt, "e2e-busy-model: ")
	phase, session, split := strings.Cut(id, "/")
	if dir == "" || !ok || !split || (phase != "1" && phase != "2") || len(session) != 36 ||
		strings.IndexFunc(session, func(r rune) bool {
			return !strings.ContainsRune("0123456789abcdef-", r)
		}) >= 0 {
		return fmt.Errorf("busy-model: expected a hold directory and a phase/session ID")
	}
	ready := filepath.Join(dir, "ready-"+phase+"-"+session)
	f, err := os.OpenFile(ready, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer os.Remove(ready)
	if err := f.Close(); err != nil {
		return err
	}
	release := filepath.Join(dir, "release-"+phase)
	poll := time.NewTicker(20 * time.Millisecond)
	defer poll.Stop()
	for {
		if _, err := os.Stat(release); err == nil {
			return nil
		} else if !os.IsNotExist(err) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-poll.C:
		}
	}
}

func callNames(st Step) []string {
	var names []string
	for _, c := range st.Calls {
		names = append(names, c.Name)
	}
	return names
}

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
	Headers      http.Header     `json:"headers"`
}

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
