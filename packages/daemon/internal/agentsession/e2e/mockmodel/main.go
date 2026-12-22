// Command mockmodel is a model provider for harness tests and trials: an Anthropic Messages
// endpoint that answers each request from a scenario file and records every request it got.
//
//	go run ./packages/daemon/internal/agentsession/e2e/mockmodel --scenario FILE --listen 127.0.0.1:0 [--record FILE]
//
// It prints its base URL on the first line of standard output once it listens, and serves until
// it gets SIGINT or SIGTERM. A harness reaches it through a provider entry of its model table with
// api anthropic-messages, that base URL and any token. With --record, each request is one JSON
// line of FILE, written once its answer is sent: when it came and was answered, its model, prompt
// and step, the rule that answered it, and the request's own body.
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
	if r.Method != http.MethodPost || !strings.HasSuffix(r.URL.Path, "/messages") {
		http.Error(w, "the mock model answers POST …/messages only", http.StatusNotFound)
		return
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	var req request
	if err := json.Unmarshal(body, &req); err != nil {
		http.Error(w, "the request is no Anthropic Messages request: "+err.Error(), http.StatusBadRequest)
		return
	}
	prompt, step := req.promptAndStep()
	if sid, ok := strings.CutPrefix(prompt, "e2e-resume: history-memory "); ok {
		w.Header().Set("X-Legion-Mock-History-Session", sid)
	}
	a := m.scenario.answer(req.Model, prompt, step)
	var requestFault string
	if _, checksImages := m.scenario.ImageLimits[req.Model]; checksImages {
		requestFault = req.imageFault(m.scenario.ImageLimits)
	}
	if requestFault == "" {
		requestFault = req.contextFault(m.scenario.ContextWindows[req.Model])
	}
	tooManyBytes := m.scenario.RequestBytes[req.Model] > 0 && len(body) > m.scenario.RequestBytes[req.Model]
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
		a.Do.Fail = "provider request byte limit exceeded"
	case requestFault != "":
		invalidRequest(w, requestFault)
		a.Do.Fail = requestFault
	case a.Do.Fail != "" && a.Do.Fail != "cut":
		failure(w, a.Do.Fail)
	case req.Stream:
		stream(w, req.Model, len(body), a.Do, step)
	default:
		whole(w, req.Model, len(body), a.Do, step)
	}
	m.rec.add(entry{
		Received: received, Answered: time.Now(), Path: r.URL.Path, Model: req.Model, Stream: req.Stream,
		Prompt: prompt, Step: step, Rule: a.Rule, Fail: a.Do.Fail, Calls: callNames(a.Do), Request: body,
		Delay: delay,
	})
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
