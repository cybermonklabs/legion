package api

import (
	"context"
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/going/question"
	"github.com/sjawhar/envoy/internal/contracts"
)

type countedAnswerer struct{ calls atomic.Int64 }

func (c *countedAnswerer) Run(context.Context, going.Request, func(going.Event) error) error {
	c.calls.Add(1)
	return nil
}

func TestWithTheDecisionModelOffTheBarOnlySearches(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	for _, words := range []string{
		"how many open bugs are there",
		"close FERRY-1",
		"the ramp sticks in frost, make it a bug",
		"why is FERRY-1 late, and close it",
	} {
		res := dispatchRequest(t, w.alice, http.MethodPost, commandBarLines, goingLineInput{Words: words,
			Context: &goingContextInput{Project: commandWitnessProject}}, "")
		requireCommandStatus(t, "read the first line", res, http.StatusOK)
		if got := decodeBody[goingLine](t, res); got.Line != question.LineSearch || !got.Decided {
			t.Errorf("with no decision model, %q gives the line %+v, want search, decided: the first hit stays on top", words, got)
		}
	}
}

func TestWithTheDecisionModelOffTheCardAnswersNothingAndCallsNoModel(t *testing.T) {
	t.Parallel()
	answerer := &countedAnswerer{}
	handler, database, deps, _ := newRegisteredTestServer(t, testServerOptions{answerer: answerer, planningOff: true, clock: clocktest.Held()})
	rig := goingRoutesRig{handler: handler, server: directServer(deps), database: database}
	if rig.server.deps.Decider != nil {
		t.Fatal("this test needs a server with no decision model")
	}
	response := rig.ask(t, "alice", map[string]any{"words": "which issues are open?"})
	if response.Code != http.StatusCreated {
		t.Fatalf("ask with no decision model: status=%d body=%s", response.Code, response.Body.String())
	}
	run := decodeBody[askedRun](t, response)
	if frames := rig.awaitTerminal(t, run.ID); len(frames) != 1 ||
		frames[0] != fmt.Sprintf(`1 %s {"code":"%s"}`, contracts.GoingEventError, contracts.GoingErrorNoModelConfigured) {
		t.Fatalf("the record holds %v, want the one no-model-configured frame", frames)
	}
	if called := answerer.calls.Load(); called != 0 {
		t.Fatalf("the card called the chat model %d times with the planning off, want none", called)
	}
}
