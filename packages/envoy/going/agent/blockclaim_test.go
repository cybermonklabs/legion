package agent

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going/agent/agenttest"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/logtest"
)

// chartWords is the person's words of each run below, which the decision model Jev reads as Ask.
const chartWords = "Show a chart of the DEMO project's issues by status."

// The titles of the draw_block calls below: the fake server draws drawnTitle, and refuses
// refusedTitle, which holds a number, as the server refuses a block whose title holds one.
const (
	drawnTitle   = "The issues of DEMO by status"
	refusedTitle = "The 42 issues of DEMO by status"
)

// drawnBlock is the block the fake server draws for each draw_block call it does not refuse.
const drawnBlock = `{"kind":"chart","title":"The issues of DEMO by status","spec":{"x":"status","y":"count","mark":"bar"},` +
	`"rows":[{"status":"done","count":20},{"status":"in_progress","count":12}]}`

// drawCall is a step's reply that calls draw_block through call_tool: a chart titled title of the
// run's first result, counted by status.
func drawCall(title string) agenttest.Reply {
	return agenttest.Reply{Calls: []agenttest.Call{{Name: toolCallTool, Arguments: map[string]any{"tool": toolDrawBlock, "arguments": map[string]any{
		"kind": "chart", "title": title, "steps": []any{map[string]any{"step": 1, "call": 1}},
		"chain": []any{map[string]any{"op": "group", "field": "status"}, map[string]any{"op": "count"}}, "x": "status", "y": "count",
	}}}}}
}

// newBlockServer is a fake server whose decision model reads every run's words as Ask, which draws
// drawnBlock for each draw_block call but one titled refusedTitle, which it refuses
// BLOCK_REFUSED, and answers every other call as keptPlan does.
func newBlockServer(t *testing.T) (*fakeServer, agentwire.Client) {
	t.Helper()
	server, client := newFakeServer(t, func(call agentwire.CallRequest) agentwire.CallAnswer {
		if call.Kind == agentwire.KindBlock {
			return agentwire.CallAnswer{Status: http.StatusOK, Body: []byte(drawnBlock)}
		}
		return answeredLine(agentwire.LineAsk)(call)
	})
	server.refuse = func(call agentwire.CallRequest) *agentwire.Error {
		if call.Kind == agentwire.KindBlock && strings.Contains(string(call.Block), refusedTitle) {
			return &agentwire.Error{Code: agentwire.CodeBlockRefused, Message: "a block's title holds no number: write it with none"}
		}
		return nil
	}
	return server, client
}

// scriptedSteps answers each step's model call of a run with the next of replies, in order, the
// block guard's check with the verdict blockClaimFlagged, and the no-plan guard's with
// noPlanPasses (scriptedChecks).
func scriptedSteps(t *testing.T, replies ...agenttest.Reply) func(*agenttest.Request) agenttest.Reply {
	return scriptedChecks(t, verdict(blockClaimFlagged), replies...)
}

// scriptedChecks answers each step's model call of a run with the next of replies, in order, the
// block guard's check with block, and the no-plan guard's with noPlanPasses. A model call of a
// step past the last reply fails t.
func scriptedChecks(t *testing.T, block agenttest.Reply, replies ...agenttest.Reply) func(*agenttest.Request) agenttest.Reply {
	var mu sync.Mutex
	next := 0
	return func(request *agenttest.Request) agenttest.Reply {
		switch {
		case strings.Contains(request.Text(), blockClaimPrompt):
			return block
		case isCheck(request):
			return verdict(noPlanPasses)
		}
		mu.Lock()
		defer mu.Unlock()
		if next == len(replies) {
			t.Errorf("the run made the model call of step %d, past the %d steps the test scripts", next+1, len(replies))
			return agenttest.Reply{Text: "An unscripted answer."}
		}
		next++
		return replies[next-1]
	}
}

// blockFrames is how many block frames the run's saved steps carry.
func (s *fakeServer) blockFrames() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	drawn := 0
	for _, step := range s.steps {
		for _, frame := range step.Frames {
			if frame.Name == frameBlock {
				drawn++
			}
		}
	}
	return drawn
}

// TestAReplyThatSaysABlockIsShownWhereNoneWasDrawnIsHeldBack: two replies a real model wrote to
// chartWords say a chart is beside them where their turn drew none: one in a turn that called no
// draw_block, one after two draw_block calls the server refused. Jev reads the words as Ask, so
// the no-plan guard makes no check, and the block guard checks the reply: one call at low effort,
// offered no tool, given the words and the reply, written as no step writes the words. The reply
// it flags is held back: saved marked NoBlock, its frame marked with no prose and with what the
// check took, and the next step's model is given the reply as its own with the note that no chart
// or table was drawn after it. A reply that then draws the block and says it is beside the answer,
// or answers naming no block shown, ends the turn done as written, with no check of its own.
func TestAReplyThatSaysABlockIsShownWhereNoneWasDrawnIsHeldBack(t *testing.T) {
	t.Parallel()
	const drawnAnswer = "DEMO has 42 issues. The chart of them by status is beside this answer."
	const plainAnswer = "DEMO has 42 issues, most of them done or in progress."
	for _, row := range []struct {
		name   string
		before []agenttest.Reply
		prose  string
	}{
		{name: "a turn that called no draw_block",
			prose: "DEMO has 42 issues. The chart of them by status is beside this answer. Done is the largest group, and In progress is next."},
		{name: "a turn whose draws the server refused", before: []agenttest.Reply{drawCall(refusedTitle), drawCall(refusedTitle)},
			prose: "DEMO's 42 issues are mostly in progress or done. The chart is beside this answer.\n\n" +
				"In progress is the largest open group, then to do, backlog, triage, needs review, and testing. Done is the largest group overall. No issues are in icebox or retro."},
	} {
		for _, then := range []struct {
			name   string
			after  []agenttest.Reply
			answer string
			drawn  int
		}{
			{name: "then draws the block", after: []agenttest.Reply{drawCall(drawnTitle), {Text: drawnAnswer}}, answer: drawnAnswer, drawn: 1},
			{name: "then answers naming no block shown", after: []agenttest.Reply{{Text: plainAnswer}}, answer: plainAnswer},
		} {
			t.Run(row.name+", "+then.name, func(t *testing.T) {
				t.Parallel()
				server, client := newBlockServer(t)
				script := slices.Concat(row.before, []agenttest.Reply{{Text: row.prose}}, then.after)
				fake := workAfterJev(t, client, jevRun(agentwire.LineAsk, chartWords), scriptedSteps(t, script...))
				end, bodies := server.end(t)
				held := len(row.before)
				if end.State != agentwire.StateDone || len(bodies) != len(script) {
					t.Fatalf("the run ended %s with %q, saving the model steps %+v; want done after %d model steps", end.State, end.Reason, bodies, len(script))
				}
				for i, body := range bodies {
					if body.NoBlock != (i == held) || body.NoPlan {
						t.Errorf("model step %d is saved %+v, want step %d alone held back, by the block guard", i+1, body, held+1)
					}
				}
				if bodies[held].Text != row.prose || bodies[len(bodies)-1].Text != then.answer {
					t.Errorf("the run saved the held reply %q and the answer %q, want %q and %q as written", bodies[held].Text, bodies[len(bodies)-1].Text, row.prose, then.answer)
				}
				checks := fake.Matching(blockClaimPrompt)
				if len(checks) != 1 || len(checkRequests(fake)) != 1 {
					t.Fatalf("the run made %d block checks and %d checks in all, want the one block check of the held reply", len(checks), len(checkRequests(fake)))
				}
				if text := checks[0].Text(); !strings.Contains(text, checkText(chartWords, row.prose)) || strings.Contains(text, agenttest.Asked) {
					t.Errorf("the block check is given %q, want the words and the reply, and not as a step gives the words", text)
				}
				if effort, tools := checks[0].Field("reasoning_effort"), checks[0].Field("tools"); effort != checkEffort || tools != nil {
					t.Errorf("the block check asks for effort %v with the tools %v, want %s and none", effort, tools, checkEffort)
				}
				steps := stepRequests(fake)
				if len(steps) != len(script) || !toldAfter(steps[held+1], row.prose, blockClaimNote) {
					t.Errorf("the run made %d steps' calls, want %d, the one after the held reply given it as the model's own and the note that no block was drawn after it", len(steps), len(script))
				}
				replies := server.replyFrames(t)
				if len(replies) != len(script) {
					t.Fatalf("the run saved the reply frames %+v, want one for each of its %d model steps", replies, len(script))
				}
				if frame := replies[held]; !frame.NoBlock || frame.Text != "" || frame.BlockCheckMS == nil || frame.BlockCheckTokens == nil || frame.JevLine != agentwire.LineAsk {
					t.Errorf("the held reply's frame is %+v, want it marked held back, with no prose, what its check took, and the line Jev read, ask", frame)
				}
				for _, frame := range replies {
					if strings.Contains(frame.Text, row.prose) {
						t.Errorf("the reply frame %+v carries the held prose, which the person would read", frame)
					}
				}
				if frame := replies[len(replies)-1]; frame.Text != then.answer || frame.NoBlock || frame.BlockCheckMS != nil {
					t.Errorf("the answer's frame is %+v, want %q as written, not held back and with no check's time", frame, then.answer)
				}
				if drawn := server.blockFrames(); drawn != then.drawn {
					t.Errorf("the run saved %d block frames, want %d", drawn, then.drawn)
				}
			})
		}
	}
}

// TestAReplyFlaggedTwiceEndsSayingNoBlockWasDrawn: the block guard holds back one reply of a turn.
// A reply flagged again, or one flagged on the run's last model call, which is offered no tool and
// leaves no call to mend it, ends the turn done with the sentence that no chart or table was drawn
// before its text, in the saved reply and in the frame the person reads, so the answer never tells
// the person a chart is shown.
func TestAReplyFlaggedTwiceEndsSayingNoBlockWasDrawn(t *testing.T) {
	t.Parallel()
	const prose = "DEMO has 42 issues. The chart of them by status is beside this answer. Done is the largest group, and In progress is next."
	want := blockClaimSaid + "\n\n" + prose

	t.Run("flagged again in the turn", func(t *testing.T) {
		t.Parallel()
		server, client := newBlockServer(t)
		fake := workAfterJev(t, client, jevRun(agentwire.LineAsk, chartWords), scriptedSteps(t, agenttest.Reply{Text: prose}, agenttest.Reply{Text: prose}))
		end, bodies := server.end(t)
		if end.State != agentwire.StateDone || len(bodies) != 2 || !bodies[0].NoBlock || bodies[1].NoBlock || bodies[1].Text != want {
			t.Fatalf("the run ended %s with %q, saving %+v; want done, the first reply held back and the second saved as %q", end.State, end.Reason, bodies, want)
		}
		if frame := server.lastReply(t); frame.Text != want || frame.NoBlock || frame.BlockCheckMS == nil {
			t.Errorf("the answer's frame is %+v, want %q, not held back, with what its check took", frame, want)
		}
		if steps, checks := len(stepRequests(fake)), len(fake.Matching(blockClaimPrompt)); steps != 2 || checks != 2 {
			t.Errorf("the run made %d steps' calls and %d block checks, want 2 of each", steps, checks)
		}
	})

	t.Run("flagged on the run's last model call", func(t *testing.T) {
		t.Parallel()
		server, client := newBlockServer(t)
		run := jevRun(agentwire.LineAsk, chartWords)
		run.BudgetUsed = agentwire.Budget{Calls: Levels["fast"].Calls - 1}
		fake := workAfterJev(t, client, run, scriptedSteps(t, agenttest.Reply{Text: prose}))
		end, bodies := server.end(t)
		if end.State != agentwire.StateDone || len(bodies) != 1 || bodies[0].Text != want || bodies[0].NoBlock {
			t.Fatalf("the run ended %s with %q, saving %+v; want done with the one reply %q", end.State, end.Reason, bodies, want)
		}
		if frame := server.lastReply(t); frame.Text != want || frame.NoBlock {
			t.Errorf("the answer's frame is %+v, want %q, not held back", frame, want)
		}
		steps, checks := stepRequests(fake), fake.Matching(blockClaimPrompt)
		if len(steps) != 1 || len(checks) != 1 {
			t.Fatalf("the run made %d steps' calls and %d block checks, want the last call and its check", len(steps), len(checks))
		}
		if choice := steps[0].Field("tool_choice"); choice != "none" {
			t.Errorf("the run's last call asks for tool_choice %v, want none: it is offered no tool", choice)
		}
	})
}

// TestABlockClaimIsHeldBackOnlyWhereACallCanMendIt: a reply held back leaves the person nothing
// to read until a later step answers, so the block guard holds one back only where the run's level
// leaves a step to mend it (Level.holds): a next model call that is offered tools, and
// holdCallTime of the run's working time for it. A reply flagged with less ends the turn done with
// the sentence that no chart or table was drawn before its text, in the saved reply and in the
// frame the person reads; one flagged with that much is held back, and its next step answers.
func TestABlockClaimIsHeldBackOnlyWhereACallCanMendIt(t *testing.T) {
	t.Parallel()
	const prose = "DEMO has 42 issues. The chart of them by status is beside this answer. Done is the largest group, and In progress is next."
	const answer = "DEMO has 42 issues, most of them done or in progress."
	for _, row := range holdRows() {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			server, client := newBlockServer(t)
			run := jevRun(agentwire.LineAsk, chartWords)
			run.BudgetUsed = row.used
			script := []agenttest.Reply{{Text: prose}}
			if row.held {
				script = append(script, agenttest.Reply{Text: answer})
			}
			fake := workAfterJev(t, client, run, scriptedSteps(t, script...))
			end, bodies := server.end(t)
			if row.held {
				if end.State != agentwire.StateDone || len(bodies) != 2 || !bodies[0].NoBlock || bodies[0].Text != prose || bodies[1].Text != answer {
					t.Fatalf("the run ended %s with %q, saving %+v; want the reply held back and then the answer %q", end.State, end.Reason, bodies, answer)
				}
				return
			}
			want := blockClaimSaid + "\n\n" + prose
			if end.State != agentwire.StateDone || len(bodies) != 1 || bodies[0].NoBlock || bodies[0].Text != want {
				t.Fatalf("the run ended %s with %q, saving %+v; want done with the one reply %q, not held back", end.State, end.Reason, bodies, want)
			}
			if frame := server.lastReply(t); frame.Text != want || frame.NoBlock {
				t.Errorf("the answer's frame is %+v, want %q, not held back", frame, want)
			}
			if steps, checks := len(stepRequests(fake)), len(fake.Matching(blockClaimPrompt)); steps != 1 || checks != 1 {
				t.Errorf("the run made %d steps' calls and %d block checks, want the reply and its one check", steps, checks)
			}
		})
	}
}

// TestAReplyTheBlockCheckPassesEndsTheTurnAsWritten: a reply that names a chart where its turn
// drew none is checked, and one the check passes - it offers a chart and says none is shown -
// ends the turn done as the model wrote it, with no step after it, its frame saying what the
// check took.
func TestAReplyTheBlockCheckPassesEndsTheTurnAsWritten(t *testing.T) {
	t.Parallel()
	const prose = "DEMO has 42 issues, most of them done or in progress. Ask for a chart of them by status if you want one."
	server, client := newBlockServer(t)
	fake := workAfterJev(t, client, jevRun(agentwire.LineAsk, chartWords), scriptedChecks(t, verdict(blockClaimPasses), agenttest.Reply{Text: prose}))
	end, bodies := server.end(t)
	if end.State != agentwire.StateDone || len(bodies) != 1 || bodies[0].Text != prose || bodies[0].NoBlock {
		t.Fatalf("the run ended %s with %q, saving %+v; want done with the reply as written", end.State, end.Reason, bodies)
	}
	if frame := server.lastReply(t); frame.Text != prose || frame.NoBlock || frame.BlockCheckMS == nil || frame.BlockCheckTokens == nil {
		t.Errorf("the answer's frame is %+v, want %q as written, not held back, with what its check took", frame, prose)
	}
	if steps, checks := len(stepRequests(fake)), len(fake.Matching(blockClaimPrompt)); steps != 1 || checks != 1 {
		t.Errorf("the run made %d steps' calls and %d block checks, want the reply and its one check", steps, checks)
	}
}

// TestARunRestartedAfterAReplyHeldForABlockGoesOn: a worker that starts from saved steps whose
// last is a reply the block guard held back does not read it as the end of the turn (settled): it
// makes the next step, whose model is given the reply and the note that no chart or table was
// drawn. The turn already held a reply back, so a reply flagged after the restart ends the turn
// saying no chart or table was drawn.
func TestARunRestartedAfterAReplyHeldForABlockGoesOn(t *testing.T) {
	t.Parallel()
	const prose = "DEMO has 42 issues. The chart of them by status is beside this answer."
	const answer = "DEMO has 42 issues, most of them done or in progress."
	held, err := json.Marshal(modelBody{Text: prose, Calls: []toolCall{}, NoBlock: true})
	if err != nil {
		t.Fatal(err)
	}
	restarted := func() *agentwire.ClaimedRun {
		run := jevRun(agentwire.LineAsk, chartWords)
		run.BudgetUsed = agentwire.Budget{Calls: 1}
		run.History = []agentwire.SavedStep{{Step: 1, Kind: agentwire.StepModel, Body: held, Note: note(blockClaimSaid + " " + prose)}}
		return run
	}

	t.Run("the next step answers", func(t *testing.T) {
		t.Parallel()
		server, client := newBlockServer(t)
		fake := workAfterJev(t, client, restarted(), scriptedSteps(t, agenttest.Reply{Text: answer}))
		end, bodies := server.end(t)
		if end.State != agentwire.StateDone || len(bodies) != 1 || bodies[0].Text != answer || bodies[0].NoBlock {
			t.Fatalf("the restarted run ended %s with %q, saving %+v; want done with the answer its next step wrote", end.State, end.Reason, bodies)
		}
		if steps := stepRequests(fake); len(steps) != 1 || !toldAfter(steps[0], prose, blockClaimNote) {
			t.Errorf("the restarted run made %d steps' calls, want one given the held reply and the note after it", len(steps))
		}
	})

	t.Run("a reply flagged again ends saying no block was drawn", func(t *testing.T) {
		t.Parallel()
		server, client := newBlockServer(t)
		workAfterJev(t, client, restarted(), scriptedSteps(t, agenttest.Reply{Text: prose}))
		end, bodies := server.end(t)
		if want := blockClaimSaid + "\n\n" + prose; end.State != agentwire.StateDone || len(bodies) != 1 || bodies[0].Text != want || bodies[0].NoBlock {
			t.Fatalf("the restarted run ended %s with %q, saving %+v; want done with %q: its turn held a reply back before", end.State, end.Reason, bodies, want)
		}
	})
}

// TestABlockCheckThatFailsEndsTheTurnAsBefore: a block check that draws no answer - the chat
// model refuses it, or answers what does not read - flags nothing: the reply ends the turn done as
// the model wrote it, and a warning names the run and the cause.
func TestABlockCheckThatFailsEndsTheTurnAsBefore(t *testing.T) {
	const prose = "DEMO has 42 issues. The chart of them by status is beside this answer."
	for _, c := range []struct {
		name  string
		reply agenttest.Reply
		cause string
	}{
		{name: "a check the model refuses", reply: agenttest.Reply{Status: http.StatusBadRequest}, cause: string(agentloop.FaultProviderError)},
		{name: "a check whose answer does not read", reply: agenttest.Reply{Text: "It passes."}, cause: string(agentloop.FaultMalformed)},
	} {
		t.Run(c.name, func(t *testing.T) {
			var log logtest.Buffer
			logtest.SetDefault(t, slog.NewTextHandler(&log, nil))
			server, client := newBlockServer(t)
			fake := workAfterJev(t, client, jevRun(agentwire.LineAsk, chartWords), scriptedChecks(t, c.reply, agenttest.Reply{Text: prose}))
			end, bodies := server.end(t)
			if end.State != agentwire.StateDone || len(bodies) != 1 || bodies[0].Text != prose || bodies[0].NoBlock {
				t.Fatalf("the run ended %s with %q, saving %+v; want done with the reply as written", end.State, end.Reason, bodies)
			}
			if frame := server.lastReply(t); frame.Text != prose || frame.NoBlock {
				t.Errorf("the answer's frame is %+v, want %q as written, not held back", frame, prose)
			}
			if steps, checks := len(stepRequests(fake)), len(fake.Matching(blockClaimPrompt)); steps != 1 || checks == 0 {
				t.Errorf("the run made %d steps' calls and %d block checks, want the reply and its check", steps, checks)
			}
			warned := log.Lines("the check of a reply that names a block failed")
			if !strings.Contains(warned, "level=WARN") || !strings.Contains(warned, "run=run-1") || !strings.Contains(warned, c.cause) {
				t.Errorf("the log holds %q, want a warning naming run-1 and the cause %s", warned, c.cause)
			}
		})
	}
}

// TestTheBlockGuardReadsAnOlderStepByItsNote: a step older than the history's whole turns comes
// with its note alone, by which the guard reads the turn (turnSoFar). A call_tool call of
// draw_block there counts as drawn, so a reply that says the chart is beside it is not checked
// and ends the turn as written. A model step whose note starts with the sentence that no chart or
// table was drawn is a reply the block guard held back, so a reply flagged after it ends the turn
// with that sentence before its text, and is not held back again.
func TestTheBlockGuardReadsAnOlderStepByItsNote(t *testing.T) {
	t.Parallel()
	const prose = "DEMO has 42 issues. The chart of them by status is beside this answer."
	const draw = `{"tool":"` + toolDrawBlock + `","arguments":{"kind":"chart","title":"` + drawnTitle + `","x":"status","y":"count"}}`
	for _, row := range []struct {
		name    string
		history []agentwire.SavedStep
		answer  string
		checks  int
	}{
		{name: "a draw_block call", history: []agentwire.SavedStep{
			{Step: 1, Kind: agentwire.StepModel, Note: note("Drawing the chart. [calls " + toolCallTool + "]")},
			{Step: 2, Kind: agentwire.StepTool, Note: note(toolCallTool + " " + draw + ": " + drawnBlock)},
		}, answer: prose},
		{name: "a reply the guard held back", history: []agentwire.SavedStep{
			{Step: 1, Kind: agentwire.StepModel, Note: note(blockClaimSaid + " " + prose)},
		}, answer: blockClaimSaid + "\n\n" + prose, checks: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			server, client := newBlockServer(t)
			run := jevRun(agentwire.LineAsk, chartWords)
			run.BudgetUsed = agentwire.Budget{Calls: 1}
			run.History = row.history
			fake := workAfterJev(t, client, run, scriptedSteps(t, agenttest.Reply{Text: prose}))
			end, bodies := server.end(t)
			if end.State != agentwire.StateDone || len(bodies) != 1 || bodies[0].Text != row.answer || bodies[0].NoBlock {
				t.Fatalf("the run ended %s with %q, saving %+v; want done with the one reply %q", end.State, end.Reason, bodies, row.answer)
			}
			if checks := len(fake.Matching(blockClaimPrompt)); checks != row.checks {
				t.Errorf("the run made %d block checks, want %d", checks, row.checks)
			}
		})
	}
}

// TestAReplyBesideABlockItsTurnDrewIsNotChecked: a reply that says the chart is beside it, in a
// turn whose draw_block call the server drew, says what the person sees: no check is made, and the
// reply ends the turn done as written, beside the block's frame.
func TestAReplyBesideABlockItsTurnDrewIsNotChecked(t *testing.T) {
	t.Parallel()
	const answer = "DEMO has 42 issues. The chart of them by status is beside this answer."
	server, client := newBlockServer(t)
	fake := workAfterJev(t, client, jevRun(agentwire.LineAsk, chartWords), scriptedSteps(t, drawCall(drawnTitle), agenttest.Reply{Text: answer}))
	end, bodies := server.end(t)
	if end.State != agentwire.StateDone || len(bodies) != 2 || bodies[1].Text != answer || bodies[1].NoBlock {
		t.Fatalf("the run ended %s with %q, saving %+v; want done with the answer as written after the draw", end.State, end.Reason, bodies)
	}
	if checks := checkRequests(fake); len(checks) != 0 {
		t.Errorf("the run made %d checks, want none of a reply beside a block its turn drew", len(checks))
	}
	if frame := server.lastReply(t); frame.Text != answer || frame.NoBlock || frame.BlockCheckMS != nil {
		t.Errorf("the answer's frame is %+v, want %q as written, not held back and with no check's time", frame, answer)
	}
	if drawn := server.blockFrames(); drawn != 1 {
		t.Errorf("the run saved %d block frames, want the one it drew", drawn)
	}
}

// TestAReplyThatNamesNoBlockIsNotChecked: the block guard checks only a reply that names a chart, a
// table, a graph or a plot, as a whole word: one that names none, and one that holds those words
// only inside others, ends the turn done as written, with no check.
func TestAReplyThatNamesNoBlockIsNotChecked(t *testing.T) {
	t.Parallel()
	for name, prose := range map[string]string{
		"an answer in words":           "DEMO has 42 issues, most of them done or in progress.",
		"the words only inside others": "The DEMO charter is stable, and its graphics subplot is tabled until next week.",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			server, client := newBlockServer(t)
			fake := workAfterJev(t, client, jevRun(agentwire.LineAsk, chartWords), scriptedSteps(t, agenttest.Reply{Text: prose}))
			end, bodies := server.end(t)
			if end.State != agentwire.StateDone || len(bodies) != 1 || bodies[0].Text != prose || bodies[0].NoBlock {
				t.Fatalf("the run ended %s with %q, saving %+v; want done with the answer as written", end.State, end.Reason, bodies)
			}
			if checks := checkRequests(fake); len(checks) != 0 {
				t.Errorf("the run made %d checks, want none of a reply that names no block", len(checks))
			}
		})
	}
}
