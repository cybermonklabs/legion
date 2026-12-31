//go:build testhooks

package apitest

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/agentloop"
	_ "github.com/cybermonklabs/legion/packages/envoy/agentloop/protocols"
	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/modelpace"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/modeltest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/reviewer"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const (
	AskWriter       = "s-writer"
	RewriteMarker   = "You write a text again for its reader."
	DefineMarker    = "You define words for a reader."
	RewriteQuestion = "Ship the reviewer?\nWe spin up the node."
	RewriteBody     = "Ship the reviewer?\nThe held ask's test fails on its first call; ship it today or wait for a fix."
	AgentAnswer     = "The node is the test runner. Its first call fails until the store answers."
)

func StandInModel(url string) reviewer.Model {
	return reviewer.Model{
		Model: agentloop.Model{Endpoint: agentloop.Endpoint{
			Kind: agentloop.OpenAIChat, BaseURL: url,
			Token: func(context.Context) (string, error) { return "stand-in", nil },
		}, ID: "reviewer", Effort: "off"},
		Timeout: 20 * time.Second,
	}
}

func StandInProxy(t *testing.T, standIn string) *httputil.ReverseProxy {
	t.Helper()
	target, err := url.Parse(standIn)
	if err != nil {
		t.Fatalf("read the stand-in's URL: %v", err)
	}
	transport := &http.Transport{}
	testcleanup.Add(t, transport.CloseIdleConnections)
	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.Transport = transport
	return proxy
}

func ServedAs(t *testing.T, standIn, named, served string) string {
	t.Helper()
	from, err := json.Marshal(named)
	if err != nil {
		t.Fatal(err)
	}
	to, err := json.Marshal(served)
	if err != nil {
		t.Fatal(err)
	}
	from, to = append([]byte(`"model":`), from...), append([]byte(`"model":`), to...)
	proxy := StandInProxy(t, standIn)
	proxy.ModifyResponse = func(response *http.Response) error {
		body, err := io.ReadAll(response.Body)
		_ = response.Body.Close()
		if err != nil {
			return err
		}
		body = bytes.ReplaceAll(body, from, to)
		response.Body = io.NopCloser(bytes.NewReader(body))
		response.ContentLength = -1
		response.Header.Del("Content-Length")
		return nil
	}
	server := httptest.NewServer(proxy)
	testcleanup.Add(t, server.Close)
	return server.URL
}

func PollUntil(t *testing.T, within time.Duration, what string, condition func() bool) {
	t.Helper()
	if !testwait.Holds(within, 10*time.Millisecond, condition) {
		t.Fatalf("%s: not within %s", what, within)
	}
}

type RewriteListener struct {
	Mu           sync.Mutex
	Capabilities []string
	State        string
	Sends        []map[string]any
	LookupHold   <-chan struct{}
	LookupsHeld  int
	SendHold     <-chan struct{}
	SendArrived  chan<- struct{}
}

func (l *RewriteListener) SetState(state string) {
	l.Mu.Lock()
	defer l.Mu.Unlock()
	l.State = state
}

func (l *RewriteListener) HoldLookups(t *testing.T) (held func() int, release func()) {
	t.Helper()
	hold, release := HeldReply(t)
	l.Mu.Lock()
	defer l.Mu.Unlock()
	l.LookupHold = hold
	return func() int {
		l.Mu.Lock()
		defer l.Mu.Unlock()
		return l.LookupsHeld
	}, release
}

func HeldReply(t *testing.T) (<-chan struct{}, func()) {
	t.Helper()
	hold := make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(hold) }) }
	testcleanup.Add(t, release)
	return hold, release
}

type ListenerFrame struct {
	Id, Mode, Body, Payload string
	Actor                   model.Actor
}

func (l *RewriteListener) Frames() []ListenerFrame {
	l.Mu.Lock()
	defer l.Mu.Unlock()
	var frames []ListenerFrame
	for _, send := range l.Sends {
		payload, _ := send["payload"].(string)
		var frame struct {
			Event struct {
				Actor   model.Actor    `json:"actor"`
				Payload map[string]any `json:"payload"`
			} `json:"event"`
			Delivery struct {
				Mode string `json:"mode"`
			} `json:"delivery"`
		}
		if json.Unmarshal([]byte(payload), &frame) != nil {
			continue
		}
		id, _ := frame.Event.Payload["id"].(string)
		body, _ := frame.Event.Payload["body"].(string)
		frames = append(frames, ListenerFrame{Id: id, Mode: frame.Delivery.Mode, Body: body, Payload: payload, Actor: frame.Event.Actor})
	}
	return frames
}

func RewriteJSON(t *testing.T, body string, multiple bool, options ...map[string]string) string {
	t.Helper()
	encoded, err := json.Marshal(map[string]any{"body": body, "options": options, "multiple": multiple})
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

func Option(label, description string) map[string]string {
	return map[string]string{"label": label, "description": description}
}

func KeptRewrite(t *testing.T) string {
	return RewriteJSON(t, RewriteBody, false,
		Option("Ship it", "Release it today, with the failing test."), Option("Do not file", "Wait until the test passes."))
}

type RewriteRigOptions struct {
	Clock           clock.Clock
	Settle          time.Duration
	Deployment      string
	Anthropic       bool
	Pace            *modelpace.Caller
	Timeout         time.Duration
	Rules           []modeltest.Rule
	Served          string
	DefineBound     time.Duration
	Logger          *slog.Logger
	BuildCommit     string
	Kind            agentloop.Kind
	TestHooks       bool
	DocsTestOptions DocsTestOptions
	Metrics         *metrics.Registry
	Tracer          pgx.QueryTracer
}

func WaitAskRewrite(t *testing.T, database *store.Store, id, state string) string {
	t.Helper()
	var reason string
	testwait.Until(t, "ask "+id+"'s rewrite to end "+state, func() (string, bool) {
		var current string
		if err := database.Pool.QueryRow(context.Background(), `
			select state, coalesce(reason, '') from ask_rewrites where ask_id = $1::uuid`, id).Scan(&current, &reason); err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("%s (%q)", current, reason), current == state
	})
	return reason
}

func RewriteOf(t *testing.T, handler http.Handler, target, login, id string) *model.TextRewrite {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodGet, target, nil, login)
	if response.Code != http.StatusOK {
		t.Fatalf("%s's read of %s: %d %s", login, target, response.Code, response.Body.String())
	}
	var tree any
	if err := json.Unmarshal(response.Body.Bytes(), &tree); err != nil {
		t.Fatal(err)
	}
	var found *model.TextRewrite
	var walk func(any)
	walk = func(node any) {
		switch value := node.(type) {
		case map[string]any:
			if value["id"] == id || value["key"] == id {
				if raw, held := value["rewrite"]; held && found == nil {
					encoded, _ := json.Marshal(raw)
					found = &model.TextRewrite{}
					if err := json.Unmarshal(encoded, found); err != nil {
						t.Fatalf("decode the rewrite of %s in %s: %v", id, target, err)
					}
				}
			}
			for _, child := range value {
				walk(child)
			}
		case []any:
			for _, child := range value {
				walk(child)
			}
		}
	}
	walk(tree)
	return found
}

const RefinedBody = "Ship the reviewer?\nThe node is the test runner, and its first call fails until the store answers; ship it today or wait for a fix."

func RefineRule(t *testing.T) modeltest.Rule {
	return modeltest.Rule{Contains: "<writer_answer>", Reply: modeltest.Reply{Text: RewriteJSON(t, RefinedBody, false,
		Option("Ship it", "Release it today; the test fails until the store answers."),
		Option("Do not file", "Wait until the store answers and the test passes."))}}
}

type RewriteRun struct {
	Run, State, Calls                  string
	Reason, QuestionMessage            *string
	StartedAt                          time.Time
	FinishedAt, FirstTextAt, RefinedAt *time.Time
}

func AwaitRunRecord(t *testing.T, logged *LogBuffer, run string) map[string]string {
	t.Helper()
	return testwait.Until(t, "the model aid run record "+run, func() (map[string]string, bool) {
		found := RunRecordOf(t, logged, run)
		return found, found != nil
	})
}

func RunRecordOf(t *testing.T, logged *LogBuffer, run string) map[string]string {
	t.Helper()
	for _, record := range RunRecords(t, logged, "") {
		if record["run"] == run {
			return record
		}
	}
	return nil
}

func RewriteDocument(holding string) string {
	return "# Rollout\n\nThe plan for the rollout.\n\n:::ask{urgency=\"med\"}\nShip the reviewer?\nWe spin up the node.\n\n" +
		"- Ship it: Release it today.\n- Do not file: " + holding + "\n:::\n"
}

type DeletedAskSubject struct{ Name, Document, Ask string }

var runRecordPattern = regexp.MustCompile(`(\w+)=("(?:[^"\\]|\\.)*"|\S*)`)

func RunRecords(t *testing.T, logged *LogBuffer, aid string) []map[string]string {
	t.Helper()
	var records []map[string]string
	for line := range strings.Lines(logged.String()) {
		if !strings.Contains(line, `msg="dispatch: model aid run"`) {
			continue
		}
		pairs := map[string]string{}
		for _, match := range runRecordPattern.FindAllStringSubmatch(line, -1) {
			value := match[2]
			if unquoted, err := strconv.Unquote(value); err == nil {
				value = unquoted
			}
			pairs[match[1]] = value
		}
		if aid == "" || pairs["aid"] == aid {
			records = append(records, pairs)
		}
	}
	return records
}
