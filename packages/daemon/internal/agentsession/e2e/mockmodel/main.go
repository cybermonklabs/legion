// Command mockmodel serves Anthropic Messages and OpenAI Responses for harness tests.
//
//	go run ./packages/daemon/internal/agentsession/e2e/mockmodel --scenario FILE --listen 127.0.0.1:0 [--record FILE]
//
// It prints its base URL on the first line of standard output once it listens, and serves until
// it gets SIGINT or SIGTERM. A harness can use api anthropic-messages or openai-responses,
// that base URL and any token. With --record, FILE contains one JSON line per completed
// reply in completion order, including the request body and its anthropic-beta header
// if present. FILE.started records the same requests before any scenario delay, with
// a zero answered timestamp, including requests cancelled before the mock replies.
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
	server := &http.Server{Handler: &mock{scenario: scenario, rec: rec, started: started}, ReadHeaderTimeout: 10 * time.Second}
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
	e := entry{Received: received, Path: r.URL.Path, Request: body}
	if betas := r.Header.Values("anthropic-beta"); len(betas) > 0 {
		e.Headers = http.Header{"Anthropic-Beta": betas}
	}
	var requestFault string
	if messages {
		var req request
		if err := json.Unmarshal(body, &req); err != nil {
			http.Error(w, "the request is no Anthropic Messages request: "+err.Error(), http.StatusBadRequest)
			return
		}
		e.Model, e.Stream = req.Model, req.Stream
		e.Prompt, e.Step = req.promptAndStep()
		if detail, code := req.invalidToolChange(e.Headers); detail != "" {
			e.Fail = "invalid_request"
			m.started.add(e)
			invalidAnthropicRequest(w, detail, code)
			e.Answered = time.Now()
			m.rec.add(e)
			return
		}
		if _, checksImages := m.scenario.ImageLimits[e.Model]; checksImages {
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
		e.Prompt, e.Step = req.promptAndStep()
	}
	if sid, ok := strings.CutPrefix(e.Prompt, "e2e-resume: history-memory "); ok {
		w.Header().Set("X-Legion-Mock-History-Session", sid)
	}
	a := m.scenario.answer(e.Model, e.Prompt, e.Step)
	limit := m.scenario.RequestBytes[e.Model]
	tooManyBytes := messages && limit > 0 && len(body) > limit
	if tooManyBytes {
		a.Do.Fail = "provider request byte limit exceeded"
	} else if requestFault != "" {
		a.Do.Fail = requestFault
	}
	e.Rule, e.Fail, e.Calls = a.Rule, a.Do.Fail, callNames(a.Do)
	m.started.add(e)
	var delay time.Duration
	if a.Do.DelayMS > 0 {
		start := time.Now()
		select {
		case <-time.After(time.Duration(a.Do.DelayMS) * time.Millisecond):
			delay = time.Since(start)
		case <-r.Context().Done():
			return
		}
	}
	switch {
	case tooManyBytes:
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusRequestEntityTooLarge)
		_, _ = io.WriteString(w, `{"type":"error","error":{"type":"request_too_large","message":"provider request byte limit exceeded"}}`)
	case requestFault != "":
		invalidRequest(w, requestFault)
	case responses:
		replyResponses(w, e.Model, len(body), a.Do, e.Step, e.Stream)
	case a.Do.Fail != "" && a.Do.Fail != "cut":
		failure(w, a.Do.Fail)
	case e.Stream:
		stream(w, e.Model, len(body), a.Do, e.Step)
	default:
		whole(w, e.Model, len(body), a.Do, e.Step)
	}
	e.Answered = time.Now()
	e.Delay = delay
	m.rec.add(e)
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

func callNames(st Step) []string {
	if st.Fail != "" && st.Fail != "cut" {
		return nil
	}
	var names []string
	for _, c := range st.Calls {
		names = append(names, c.Name)
	}
	return names
}

// entry is one recorded request.
type entry struct {
	N        int             `json:"n"`
	Received time.Time       `json:"received"`
	Answered time.Time       `json:"answered"`
	Delay    time.Duration   `json:"delay_ns,omitempty"`
	Path     string          `json:"path"`
	Model    string          `json:"model"`
	Stream   bool            `json:"stream"`
	Prompt   string          `json:"prompt"`
	Step     int             `json:"step"`
	Rule     string          `json:"rule"`
	Fail     string          `json:"fail,omitempty"`
	Calls    []string        `json:"calls,omitempty"`
	Request  json.RawMessage `json:"request"`
	Headers  http.Header     `json:"headers"`
}

// recorder appends entries in the order they reach this file, one JSON line each.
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
