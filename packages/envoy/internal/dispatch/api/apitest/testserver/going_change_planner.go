//go:build testhooks

package testserver

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/goingagent"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func AgentWrites(writer goingagent.Writer) func(*goingagent.Agent, *going.AgentListener) {
	return func(agent *goingagent.Agent, _ *going.AgentListener) {
		agent.Writer, agent.Proser = writer, nil
		if proser, streams := writer.(goingagent.Proser); streams {
			agent.Proser = proser
		}
	}
}

func StartChangePlanner(t *testing.T, served *api.ServerForTest, first *apitest.ScriptedDecisions, titles string, limit ...func(*goingagent.Agent, *going.AgentListener)) *atomic.Pointer[apitest.ScriptedDecisions] {
	t.Helper()
	current := ScriptDecisions(t, served, first)
	api.ServerDepsForTest(served).ChangeWriter = apitest.ScriptedTitles(titles)
	RunPlanner(t, served, limit...)
	return current
}

// scriptDecisions makes served's decision model a stand-in that answers from the current script.
func ScriptDecisions(t *testing.T, served *api.ServerForTest, first *apitest.ScriptedDecisions) *atomic.Pointer[apitest.ScriptedDecisions] {
	t.Helper()
	current := new(atomic.Pointer[apitest.ScriptedDecisions])
	current.Store(first)
	provider := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		script := current.Load()
		if r.Method != http.MethodPost {
			if r.Header.Get("Authorization") != "" || r.ContentLength > 0 {
				t.Errorf("a %s that asks no decision sent a token or a body", r.Method)
			}
			w.WriteHeader(http.StatusMethodNotAllowed)
			w.(http.Flusher).Flush()
			if script.Warmed != nil {
				select {
				case script.Warmed <- struct{}{}:
				default:
				}
			}
			return
		}
		var asked struct {
			State     json.RawMessage
			Questions map[string]agentloop.Question
		}
		body, err := io.ReadAll(r.Body)
		if err == nil && script.Seen != nil {
			script.Seen(body)
		}
		if err == nil {
			err = json.Unmarshal(body, &asked)
		}
		if err != nil {
			t.Errorf("decode the decision request: %v", err)
		}
		select {
		case <-script.Faults:
			_, _ = w.Write([]byte("{}"))
			return
		default:
		}
		if script.FaultOn != "" && bytes.Contains(body, []byte(script.FaultOn)) {
			_, _ = w.Write([]byte("{}"))
			return
		}
		if script.Shown != nil {
			script.Shown.Lock()
			script.Shown.States = append(script.Shown.States, string(asked.State))
			script.Shown.Unlock()
		}
		if script.Held != nil && (script.HoldOn == "" || bytes.Contains(body, []byte(script.HoldOn))) {
			select {
			case script.Held <- struct{}{}:
			case <-r.Context().Done():
			}
			select {
			case <-script.Release:
			case <-r.Context().Done():
				close(script.Left)
				return
			}
		}
		answers := make(map[string]agentloop.Decision)
		for id, question := range asked.Questions {
			answer := agentloop.Decision{Type: question.Type, Confidence: 1}
			if question.Type == "noul" {
				if slices.Contains(script.Yes, id) {
					answer.Noul = 1
				}
				answers[id] = answer
				continue
			}
			var options map[string]string
			if err := json.Unmarshal(question.Criteria, &options); err != nil {
				t.Errorf("read the options of %s: %v", id, err)
			}
			answer.Choice = script.Picks[id]
			if whole, _, part := strings.Cut(id, agentloop.PartOf); part {
				answer.Choice = ""
				for _, pick := range []string{script.Picks[id], script.Picks[whole]} {
					if _, offered := options[pick]; offered && answer.Choice == "" {
						answer.Choice = pick
					}
				}
			}
			for _, usual := range []string{"none", "unchanged", "nobody", "any", "open", "same"} {
				if _, offered := options[usual]; offered && answer.Choice == "" {
					answer.Choice = usual
				}
			}
			if answer.Choice == "" {
				answer.Choice = slices.Sorted(maps.Keys(options))[0]
			}
			if _, offered := options[answer.Choice]; !offered {
				t.Errorf("%s offers no %q: %v", id, answer.Choice, options)
			}
			answer.Probabilities = map[string]float64{answer.Choice: 1}
			answers[id] = answer
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"model": "jev-test", "answers": answers,
			"usage": map[string]int{"input_tokens": cmp.Or(script.In, 1), "output_tokens": cmp.Or(script.Out, 1)}})
	}))
	if first.Opening > 0 {
		provider.Listener = &openingListener{Listener: provider.Listener, opening: first.Opening}
	}
	provider.Start()
	testcleanup.Add(t, provider.Close)
	api.ServerDepsForTest(served).Decider = core.NewDeciderForTest(core.DeciderFieldsForTest{Timeout: time.Second, Model: agentloop.Model{ID: "jev-test", Endpoint: agentloop.Endpoint{
		Kind: agentloop.SystemOne, BaseURL: provider.URL,
		Token: func(context.Context) (string, error) { return "dispatch-test-key", nil },
	}}})
	return current
}

type openingListener struct {
	net.Listener
	opening time.Duration
	first   sync.Once
}

func (l *openingListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	slow := false
	l.first.Do(func() { slow = true })
	if !slow {
		return conn, nil
	}
	return &openingConn{Conn: conn, opening: l.opening}, nil
}

type openingConn struct {
	net.Conn
	opening time.Duration
	opened  sync.Once
}

func (c *openingConn) Read(p []byte) (int, error) {
	c.opened.Do(func() { time.Sleep(c.opening) })
	return c.Conn.Read(p)
}

// runPlanner starts a planner of served, as a server starts one, and stops it at the test's end.
func RunPlanner(t *testing.T, served *api.ServerForTest, limit ...func(*goingagent.Agent, *going.AgentListener)) *going.AgentListener {
	t.Helper()
	ctx, stop := context.WithCancel(t.Context())
	agent, listener := AgentOf(served, ctx)
	for _, set := range limit {
		set(agent, listener)
	}
	ran := make(chan error, 1)
	go func() { ran <- agent.Run(ctx) }()
	testcleanup.Add(t, func() {
		stop()
		if t.Failed() {
			return
		}
		if err := testwait.Receive(t, "the agent to stop", ran); err != nil {
			t.Errorf("the agent's loop ended with %v", err)
		}
		stopInTest(listener)
	})
	return listener
}

func (w CommandWitness) Ask(t *testing.T, input going.GoingRunInputForTest) string {
	t.Helper()
	res := apitest.DispatchRequest(t, w.Alice, http.MethodPost, apitest.CommandBarRuns, input, "")
	apitest.RequireCommandStatus(t, "start a command-bar run", res, http.StatusCreated)
	return apitest.CommandBarRuns + "/" + apitest.DecodeBody[struct{ ID string }](t, res).ID
}

func (w CommandWitness) Reaches(t *testing.T, path, state string) going.GoingRunWithPlanForTest {
	t.Helper()
	return testwait.Until(t, "the run to be "+state, func() (going.GoingRunWithPlanForTest, bool) {
		res := apitest.DispatchRequest(t, w.Alice, http.MethodGet, path, nil, "")
		apitest.RequireCommandStatus(t, "read the run", res, http.StatusOK)
		run := apitest.DecodeBody[going.GoingRunWithPlanForTest](t, res)
		if run.State == "failed" && state != "failed" {
			t.Fatalf("the run failed: %s", res.Body)
		}
		return run, run.State == state
	})
}

func (w CommandWitness) Replies(t *testing.T, path string) string {
	t.Helper()
	var words string
	if err := w.Db.Pool.QueryRow(t.Context(), `select coalesce(string_agg(data->>'text', ' ' order by sequence), '')
		from going_run_events where run_id = $1::uuid and name = 'reply'`, strings.TrimPrefix(path, apitest.CommandBarRuns+"/")).Scan(&words); err != nil {
		t.Fatal(err)
	}
	return words
}

func (w CommandWitness) Approve(t *testing.T, path string) {
	t.Helper()
	plan := w.Reaches(t, path, "waiting").Plan
	var ticks []apitest.CommandTick
	for _, row := range plan.Rows {
		ticks = append(ticks, apitest.CommandTick{Row: row.Number, Tick: true})
	}
	apitest.RequireCommandStatus(t, "approve the plan", w.Review(t, path, *plan, ticks...), http.StatusOK)
}

func (w CommandWitness) RequireRowsDone(t *testing.T, run going.GoingRunWithPlanForTest, count int) {
	t.Helper()
	if len(run.Plan.Rows) != count {
		t.Fatalf("plan = %+v, want %d rows", run.Plan, count)
	}
	for _, row := range run.Plan.Rows {
		if row.State != "done" || row.Reason != "" {
			t.Fatalf("change %d is %s: %s", row.Number+1, row.State, row.Reason)
		}
	}
}
