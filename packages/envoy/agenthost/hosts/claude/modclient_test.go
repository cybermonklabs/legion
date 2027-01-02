package claude

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agenthost/abi"
	"github.com/sjawhar/envoy/agenthost/abi/mod"
)

const testHoldMS = 200

var testHold = testHoldMS * time.Millisecond

type terminal struct {
	t       *testing.T
	runtime string
	handoff string
	config  string
	env     map[string]string
}

func newTerminal(t *testing.T, session string) *terminal {
	t.Helper()
	runtime, err := os.MkdirTemp("/tmp", "ce")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(runtime) })
	term := &terminal{
		t:       t,
		runtime: runtime,
		handoff: filepath.Join(runtime, "plugin", "sessions", "4242", "session-id"),
		config:  filepath.Join(runtime, "config"),
	}
	term.env = map[string]string{
		"XDG_RUNTIME_DIR":   runtime,
		"CLAUDE_CONFIG_DIR": term.config,
		PollHoldVariable:    strconv.Itoa(testHoldMS),
	}
	if session != "" {
		term.goesTo(session)
	}
	return term
}

func (term *terminal) goesTo(session string) {
	term.t.Helper()
	if err := os.MkdirAll(filepath.Dir(term.handoff), 0o700); err != nil {
		term.t.Fatal(err)
	}
	if err := os.WriteFile(term.handoff, []byte(session+"\n"), 0o600); err != nil {
		term.t.Fatal(err)
	}
}

func (term *terminal) socket(session string) string {
	term.t.Helper()
	path, err := mod.SocketPath(session, func(name string) string { return term.env[name] })
	if err != nil {
		term.t.Fatal(err)
	}
	return path
}

func (term *terminal) options(session string) Options {
	return Options{
		SessionID:   session,
		Getenv:      func(name string) string { return term.env[name] },
		HandoffFile: term.handoff,
		Warn:        func(string) {},
	}
}

func (term *terminal) start(session string) *Sink {
	term.t.Helper()
	sink, err := Start(term.t.Context(), term.options(session))
	if err != nil {
		term.t.Fatal(err)
	}
	term.t.Cleanup(func() { _ = sink.Close() })
	return sink
}

type modClient struct {
	t        *testing.T
	instance string
	path     string
	batches  int
	polls    int
	pollWait time.Duration
}

func newMod(t *testing.T, instance, path string) *modClient {
	return &modClient{t: t, instance: instance, path: path}
}

type reply struct {
	status int
	body   []byte
}

func (a reply) decode(t *testing.T, into any) {
	t.Helper()
	if err := json.Unmarshal(a.body, into); err != nil {
		t.Fatalf("the answer %s is not JSON: %v", a.body, err)
	}
}

func ask(t *testing.T, path, method, route string, header http.Header, body []byte, wait time.Duration) reply {
	t.Helper()
	client := &http.Client{
		Timeout: wait,
		Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var dialer net.Dialer
			return dialer.DialContext(ctx, "unix", path)
		}},
	}
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	request, err := http.NewRequestWithContext(t.Context(), method, mod.URLBase+route, reader)
	if err != nil {
		t.Fatal(err)
	}
	for name, values := range header {
		request.Header[name] = values
	}
	response, err := client.Do(request)
	if err != nil {
		return reply{status: 0, body: []byte(err.Error())}
	}
	defer response.Body.Close()
	text, _ := io.ReadAll(response.Body)
	return reply{status: response.StatusCode, body: text}
}

func (c *modClient) post(route string, body any, number *int) reply {
	c.t.Helper()
	text, ok := body.([]byte)
	if !ok {
		var err error
		if text, err = json.Marshal(body); err != nil {
			c.t.Fatal(err)
		}
	}
	header := http.Header{"Content-Type": {"application/json"}}
	if c.instance != "" {
		header.Set(mod.InstanceHeader, c.instance)
	}
	if number != nil {
		header.Set(mod.NumberHeader, strconv.Itoa(*number))
	}
	wait := 2 * time.Second
	if route == mod.RouteRequests {
		wait = cmp.Or(c.pollWait, 4*testHold)
	}
	return ask(c.t, c.path, http.MethodPost, route, header, text, wait)
}

func (c *modClient) events(events ...mod.Event) reply {
	c.t.Helper()
	c.batches++
	return c.batch(c.batches, events...)
}

func (c *modClient) batch(number int, events ...mod.Event) reply {
	c.t.Helper()
	return c.post(mod.RouteEvents, mod.EventsBody{Events: events}, &number)
}

func (c *modClient) hello(session string) reply {
	c.t.Helper()
	return c.events(mod.Event{Kind: mod.EventHello, SessionID: session, ClaudeVersion: "2.1.355"})
}

func (c *modClient) poll() (reply, mod.RequestsBody) {
	c.t.Helper()
	return c.pollNumbered(c.polls + 1)
}

func (c *modClient) pollNumbered(number int) (reply, mod.RequestsBody) {
	c.t.Helper()
	got := c.post(mod.RouteRequests, []byte("{}"), &number)
	var body mod.RequestsBody
	if got.status == http.StatusOK {
		got.decode(c.t, &body)
		c.polls = number
	}
	return got, body
}

func (c *modClient) pollFor(call string) mod.Request {
	c.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		got, body := c.poll()
		if got.status != http.StatusOK {
			c.t.Fatalf("poll: %d %s", got.status, got.body)
		}
		for _, request := range body.Requests {
			if request.Call == call {
				return request
			}
		}
	}
	c.t.Fatalf("no %s request reached mod %s", call, c.instance)
	return mod.Request{}
}

func (c *modClient) result(id string, value any) reply {
	c.t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		c.t.Fatal(err)
	}
	return c.post(mod.RouteResults, mod.ResultsBody{Results: []mod.Result{{ID: id, OK: true, Value: raw}}}, nil)
}

func health(t *testing.T, path string) mod.HealthBody {
	t.Helper()
	got := ask(t, path, http.MethodGet, mod.RouteHealth, nil, nil, 2*time.Second)
	if got.status != http.StatusOK {
		t.Fatalf("GET %s: %d %s", mod.RouteHealth, got.status, got.body)
	}
	var body mod.HealthBody
	got.decode(t, &body)
	return body
}

func eventually(t *testing.T, what string, within time.Duration, holds func() bool) {
	t.Helper()
	deadline := time.Now().Add(within)
	for !holds() {
		if time.Now().After(deadline) {
			t.Fatalf("%s did not happen within %s", what, within)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

type evidence struct {
	mu   sync.Mutex
	seen []string
}

func (e *evidence) settled(got abi.Evidence) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.seen = append(e.seen, got.Status)
}

func (e *evidence) statuses() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return strings.Join(e.seen, ",")
}

type warnings struct {
	mu   sync.Mutex
	said []string
}

func (w *warnings) warn(text string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.said = append(w.said, text)
}

func (w *warnings) all() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]string(nil), w.said...)
}

func (term *terminal) startWarning(session string) (*Sink, *warnings) {
	term.t.Helper()
	warned := &warnings{}
	options := term.options(session)
	options.Warn = warned.warn
	sink, err := Start(term.t.Context(), options)
	if err != nil {
		term.t.Fatal(err)
	}
	term.t.Cleanup(func() { _ = sink.Close() })
	return sink, warned
}
