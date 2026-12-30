//go:build testhooks

package testserver

import (
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/testwait"
)

type conversation struct {
	w      CommandWitness
	As     http.Handler
	Writer *apitest.RecordedWriter
	Script *atomic.Pointer[apitest.ScriptedDecisions]
	Last   string
}

func (w CommandWitness) Converse(t *testing.T, as http.Handler) *conversation {
	t.Helper()
	writer := &apitest.RecordedWriter{Answer: apitest.HarbourAnswer}
	script := StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{}, "", func(a *core.AgentListener) { api.ServerDepsForTest(api.AgentListenerSForTest(a)).ChangeWriter = writer })
	return &conversation{w: w, As: as, Writer: writer, Script: script}
}

func (c *conversation) Ask(t *testing.T, words, answer string, decisions *apitest.ScriptedDecisions) string {
	t.Helper()
	c.Script.Store(decisions)
	c.Writer.Say(answer)
	asked := c.Writer.Count()
	c.Last = AskAndWait(t, c.As, api.GoingRunInputForTest{Words: words, Line: "ask", Continues: c.Last})
	return c.Writer.Since(asked)
}

func (c *conversation) File(t *testing.T, words string) string {
	t.Helper()
	c.Script.Store(&apitest.ScriptedDecisions{Yes: []string{"op:create"}, Picks: map[string]string{"project:$0": apitest.CommandWitnessProject}})
	c.Writer.Say(`{"issues":[{"title":"Change the lock of the gate"}]}`)
	asked := c.Writer.Count()
	res := apitest.DispatchRequest(t, c.As, http.MethodPost, apitest.CommandBarRuns, api.GoingRunInputForTest{Words: words, Line: "do", Continues: c.Last}, "")
	apitest.RequireCommandStatus(t, "start a change run", res, http.StatusCreated)
	c.Last = apitest.DecodeBody[struct{ ID string }](t, res).ID
	path := apitest.CommandBarRuns + "/" + c.Last
	testwait.Until(t, "the plan to wait for its person", func() (string, bool) {
		read := apitest.DispatchRequest(t, c.As, http.MethodGet, path, nil, "")
		apitest.RequireCommandStatus(t, "read the run", read, http.StatusOK)
		state := apitest.DecodeBody[struct{ State string }](t, read).State
		if state == "failed" || state == "done" {
			t.Fatalf("the change run made no plan: %s", read.Body)
		}
		return state, state == "waiting"
	})
	apitest.RequireCommandStatus(t, "stop the run", apitest.DispatchRequest(t, c.As, http.MethodPut, path+"/state", map[string]string{"state": "stopped"}, ""), http.StatusOK)
	return c.Writer.Since(asked)
}

func (c *conversation) RequireEarlierAnswer(t *testing.T, when string, given bool) {
	t.Helper()
	for line, input := range map[string]string{
		"a question": c.Ask(t, "and who wrote it", "Nothing more is written there.", &apitest.ScriptedDecisions{}),
		"a change":   c.File(t, "file an issue for that in "+apitest.CommandWitnessProject),
	} {
		if strings.Contains(input, apitest.HarbourAnswer) != given {
			t.Errorf("%s, %s was given the earlier answer: %t, want %t; the model read:\n%s", when, line, !given, given, input)
		}
	}
}

func StartBarRun(t *testing.T, as http.Handler, input api.GoingRunInputForTest) string {
	t.Helper()
	res := apitest.DispatchRequest(t, as, http.MethodPost, apitest.CommandBarRuns, input, "")
	apitest.RequireCommandStatus(t, "start a run", res, http.StatusCreated)
	return apitest.DecodeBody[struct{ ID string }](t, res).ID
}

func (w CommandWitness) TokenFor(t *testing.T, project string) http.Handler {
	t.Helper()
	minted := apitest.DispatchRequest(t, w.Alice, http.MethodPost, "/api/v1/me/agent-tokens", map[string]any{"name": "for " + project, "projects": []string{project}}, "")
	apitest.RequireCommandStatus(t, "mint a token for one project", minted, http.StatusCreated)
	token := apitest.DecodeBody[apitest.AgentTokenResponse](t, minted).Token
	return http.HandlerFunc(func(res http.ResponseWriter, r *http.Request) {
		r.Header.Set("Authorization", "Bearer "+token)
		w.Handler.ServeHTTP(res, r.WithContext(t.Context()))
	})
}
