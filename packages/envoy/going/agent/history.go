package agent

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going/agentwire"
)

// historyLimit is the most the whole steps of a run's history may hold: a run whose last
// agentwire.WholeTurns model turns pass it stops with ReasonHistoryTooLarge, as the server fails
// one at its claim.
const historyLimit = 2 << 20

// ReasonHistoryTooLarge is the stop reason of a run whose last agentwire.WholeTurns model turns
// pass historyLimit, so no model call can be given them.
const ReasonHistoryTooLarge = "HISTORY_TOO_LARGE: the last 8 model turns of this run, each with its tool results, pass 2 MiB, which no model call can be given"

// noteLimit is the most bytes of a step's note: the one line a run's history gives in place of
// an older step's body.
const noteLimit = 500

// modelBody is the body of a saved model step: the reply's prose and the tool calls it asked
// for, the output tokens the call wrote, and whether the reply is one in prose that a guard held
// back, so the turn went on past it: the no-plan guard (saveNoPlan), after which conversation tells
// the model that nothing changed (noPlanTold), or the block guard (saveBlockClaim), after which it
// tells the model that no block was drawn (blockClaimNote).
type modelBody struct {
	Text    string     `json:"text"`
	Calls   []toolCall `json:"calls"`
	Output  int        `json:"output_tokens"`
	NoPlan  bool       `json:"no_plan,omitempty"`
	NoBlock bool       `json:"no_block,omitempty"`
}

// toolCall is one tool call a model step asked for: the provider's id for it, the tool and its
// arguments as the model wrote them, and whether the build that saved it knew no tool of that
// name: the model made the name up, and the call was answered as no tool of the run.
type toolCall struct {
	ID        string          `json:"id"`
	Tool      string          `json:"tool"`
	Arguments json.RawMessage `json:"arguments"`
	Unknown   bool            `json:"unknown,omitempty"`
}

// knownTools is the names of the run's tools (tools), the ones a saved step may name.
func (w *worker) knownTools() map[string]bool {
	tools := w.tools(0)
	known := make(map[string]bool, len(tools))
	for _, tool := range tools {
		known[tool.Name] = true
	}
	return known
}

// unknownTool is the reason a run fails with whose saved steps name a tool this build does not
// know, "" where each names one it knows: each call of a model step that its build knew names one
// of the run's tools, and so does each tool step, but a row of the run's plan, which names a tool
// of Dispatch. Such a step was saved by a build that has the tool; replayed to the model, its call
// would be answered as no tool of the run and the run would go on without it. A step saved only
// as its note names no tool here.
func (w *worker) unknownTool() string {
	known := w.knownTools()
	unknown := func(step agentwire.SavedStep, tool string) string {
		return fmt.Sprintf("%s: step %d of this run names the tool %q, which this build of the agent does not know", agentwire.CodeUnknownTool, step.Step, tool)
	}
	for _, step := range w.history {
		switch step.Kind {
		case agentwire.StepModel:
			var body modelBody
			if json.Unmarshal(step.Body, &body) != nil {
				continue
			}
			for _, call := range body.Calls {
				if !call.Unknown && !known[call.Tool] {
					return unknown(step, call.Tool)
				}
			}
		case agentwire.StepTool:
			var body toolBody
			if json.Unmarshal(step.Body, &body) != nil {
				continue
			}
			if body.Row != nil {
				if _, held := dispatchTool(body.Call.Tool); !held {
					return unknown(step, body.Call.Tool)
				}
			} else if !known[body.Call.Tool] {
				return unknown(step, body.Call.Tool)
			}
		}
	}
	return ""
}

// toolBody is the body of a saved tool step: the call, what the model was told of its result,
// and whether that is a refusal; for a row of the run's plan that the agent ran (runRows), the
// row; and for a read whose answer the model was given only the first bytes of, the whole answer
// the server gave (keepWhole), which a block is drawn from (ReadWholeResult). Whole is no member
// of the body: no model call is given the whole answer, and the history's bound does not count
// it. The step is sent with it beside the body (agentwire.StepRequest.Whole), which the server
// saves in a column of its own, and the run's history keeps the body alone (saveTool), as the
// server's claim answers it.
type toolBody struct {
	Call   toolCall           `json:"call"`
	Result string             `json:"result"`
	Error  bool               `json:"error"`
	Row    *agentwire.PlanRow `json:"row,omitempty"`
	Whole  json.RawMessage    `json:"-"`
}

// note is text cut to noteLimit bytes, at a rune's start, on one line.
func note(text string) string {
	text = strings.Join(strings.Fields(text), " ")
	if len(text) <= noteLimit {
		return text
	}
	cut := noteLimit
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}
	return text[:cut] + "…"
}

// wholeBytes is the bytes of the whole steps of history, which historyLimit bounds.
func wholeBytes(history []agentwire.SavedStep) int {
	whole := 0
	for _, step := range history {
		whole += len(step.Body)
	}
	return whole
}

// lastWhole is the steps of history's last agentwire.WholeTurns model turns whole, each with all
// its tool results, and each older step as its note, as the server answers a claim: the history
// the next step starts from.
func lastWhole(history []agentwire.SavedStep) []agentwire.SavedStep {
	from := agentwire.WholeFrom(history)
	out := make([]agentwire.SavedStep, len(history))
	for i, step := range history {
		if step.Step < from {
			step.Body = nil
		}
		out[i] = step
	}
	return out
}

// nowLayout is how the person's message states the time now, from which the model writes each
// time as the issue page shows it ("2 days ago").
const nowLayout = "2006-01-02 15:04 UTC"

// askedNow is how the model is given the person's words of the run: this line, then the words
// and the end of their line, as every step gives them (conversation) and Auto-review's call
// (reviewText) too, and as a fake chat model reads a run's words (agenttest.Asked).
func askedNow(words string) string {
	return "The person asks now:\n" + words + "\n"
}

// conversation is what the next step of run gives the model, from history: one message of the
// person's words, with the turns of the conversation before this run, the time now, the page they
// asked from, the read of the page's issue the run made before its first model call (readPage)
// and the notes of the run's older steps; then each whole step, a model step as the reply it was
// and its tool steps as that reply's results. The person's answer to a plan, Auto-review's and
// each row of the plan that ran are told the model as the person's next message, and so is the
// note after a reply in prose that a guard held back: nothing changed (noPlanTold), or no block
// was drawn (blockClaimNote). A tool call whose result was not saved is answered as unsaved, so
// each call has its result, as the providers require; a tool step whose model step is only a note
// is told as a note. The result of each step withheld names, its note's too, is told as withheld
// (withheldHistory). Each result the model is told gives each priority and time it holds also as
// the issue page shows it, a time relative to now (shownResult).
func conversation(run *agentwire.ClaimedRun, history []agentwire.SavedStep, withheld map[int]string, now time.Time) ([]agentloop.Message, error) {
	var opening strings.Builder
	if len(run.Turns) > 0 {
		opening.WriteString("Earlier in this conversation, oldest first:\n")
		for _, turn := range run.Turns {
			fmt.Fprintf(&opening, "- The person asked: %s\n", turn.Words)
			for _, line := range turn.Notes {
				fmt.Fprintf(&opening, "  - %s\n", line)
			}
		}
		opening.WriteString("\n")
	}
	opening.WriteString(askedNow(run.Words))
	fmt.Fprintf(&opening, "\nThe time now: %s.\n", now.UTC().Format(nowLayout))
	if len(run.Context) > 0 && string(run.Context) != "null" {
		fmt.Fprintf(&opening, "\nThe page the person asks from, %s:\n%s\n", storedDataNote, run.Context)
	}
	// page is the result of the read of the page's issue, which the run made before any model
	// step; modelled is set once history holds a model step.
	var page string
	modelled := false
	var older []string
	var steps []agentloop.Message
	// asked is the tool calls of the last model step, in its order, and pending those of them no
	// tool step has answered yet.
	var asked []toolCall
	pending := map[string]bool{}
	results := func() *agentloop.Message {
		if steps[len(steps)-1].Role != agentloop.ToolRole {
			steps = append(steps, agentloop.Message{Role: agentloop.ToolRole})
		}
		return &steps[len(steps)-1]
	}
	closeCalls := func() {
		for _, call := range asked {
			if pending[call.ID] {
				message := results()
				message.Blocks = append(message.Blocks, toolResult(call, "this call's result was not saved; call the tool again if you need it", true))
			}
		}
		asked = nil
		clear(pending)
	}
	// told adds text to the person's message that follows the steps so far.
	told := func(text string) {
		if len(steps) == 0 || steps[len(steps)-1].Role != agentloop.User {
			steps = append(steps, agentloop.Message{Role: agentloop.User})
		}
		message := &steps[len(steps)-1]
		message.Blocks = append(message.Blocks, agentloop.Block{Kind: agentloop.TextBlock, Text: text})
	}
	history = withheldHistory(history, withheld)
	for _, step := range history {
		modelled = modelled || step.Kind == agentwire.StepModel
		if len(step.Body) == 0 {
			older = append(older, fmt.Sprintf("step %d (%s): %s", step.Step, step.Kind, step.Note))
			continue
		}
		switch step.Kind {
		case agentwire.StepModel:
			closeCalls()
			var body modelBody
			if err := json.Unmarshal(step.Body, &body); err != nil {
				return nil, fmt.Errorf("read step %d of run %s: %w", step.Step, run.ID, err)
			}
			reply := agentloop.Message{Role: agentloop.Assistant}
			if body.Text != "" {
				reply.Blocks = append(reply.Blocks, agentloop.Block{Kind: agentloop.TextBlock, Text: body.Text})
			}
			for _, call := range body.Calls {
				reply.Blocks = append(reply.Blocks, agentloop.Block{Kind: agentloop.ToolCallBlock, ToolCallID: call.ID, Name: call.Tool, Input: call.Arguments})
				asked = append(asked, call)
				pending[call.ID] = true
			}
			if len(reply.Blocks) == 0 {
				reply.Blocks = []agentloop.Block{{Kind: agentloop.TextBlock, Text: "(no reply)"}}
			}
			steps = append(steps, reply)
			if body.NoPlan {
				told(noPlanTold(run.Kind))
			}
			if body.NoBlock {
				told(blockClaimNote)
			}
		case agentwire.StepTool:
			var body toolBody
			if err := json.Unmarshal(step.Body, &body); err != nil {
				return nil, fmt.Errorf("read step %d of run %s: %w", step.Step, run.ID, err)
			}
			if body.Row != nil {
				closeCalls()
				told(fmt.Sprintf("Change %d of plan %d, %s %s: %s", body.Row.Row, body.Row.Plan, body.Call.Tool, body.Call.Arguments, shownResult(body.Result, now)))
				continue
			}
			if !modelled && body.Call.ID == pageCallID {
				page = shownResult(body.Result, now)
				continue
			}
			if !pending[body.Call.ID] {
				older = append(older, fmt.Sprintf("step %d (tool %s): %s", step.Step, body.Call.Tool, step.Note))
				continue
			}
			message := results()
			message.Blocks = append(message.Blocks, toolResult(body.Call, shownResult(body.Result, now), body.Error))
			delete(pending, body.Call.ID)
		case agentwire.StepPerson:
			closeCalls()
			var body agentwire.PersonStep
			if err := json.Unmarshal(step.Body, &body); err != nil {
				return nil, fmt.Errorf("read step %d of run %s: %w", step.Step, run.ID, err)
			}
			told(personText(body))
		case agentwire.StepReview:
			closeCalls()
			var body reviewBody
			if err := json.Unmarshal(step.Body, &body); err != nil {
				return nil, fmt.Errorf("read step %d of run %s: %w", step.Step, run.ID, err)
			}
			told(fmt.Sprintf("Auto-review read plan %d against the person's words, which ask for changes %v; the changes it let through run without waiting, and every other change waits for the person's approval.", body.Plan, body.Asked))
		default:
			return nil, fmt.Errorf("step %d of run %s is of kind %q, which this build does not read", step.Step, run.ID, step.Kind)
		}
	}
	closeCalls()
	if page != "" {
		fmt.Fprintf(&opening, "\nThe page's issue, as read gave it before your first call:\n%s\n", page)
	}
	if len(older) > 0 {
		fmt.Fprintf(&opening, "\nThe earlier steps of this run, as one-line notes:\n- %s\n", strings.Join(older, "\n- "))
	}
	messages := []agentloop.Message{{Role: agentloop.User, Blocks: []agentloop.Block{{Kind: agentloop.TextBlock, Text: opening.String()}}}}
	return append(messages, steps...), nil
}

// withheldNote is what the model is told in place of a result its content filter refused a call
// that held (worker.withhold).
const withheldNote = "this result is withheld: the chat model's content filter refused a model call that held it. Do without it, and tell the person you could not read it."

// withheldHistory is history with the result of each tool step withheld names told as
// withheldNote, in its body and in its note.
func withheldHistory(history []agentwire.SavedStep, withheld map[int]string) []agentwire.SavedStep {
	if len(withheld) == 0 {
		return history
	}
	out := make([]agentwire.SavedStep, len(history))
	for i, step := range history {
		if tool, held := withheld[step.Step]; held {
			step.Note = tool + ": " + withheldNote
			var body toolBody
			if len(step.Body) > 0 && json.Unmarshal(step.Body, &body) == nil {
				body.Result, body.Error = withheldNote, false
				if encoded, err := json.Marshal(body); err == nil {
					step.Body = encoded
				}
			}
		}
		out[i] = step
	}
	return out
}

// storedResult reports whether a saved tool step's result holds data that people, agents, GitHub
// or a web page wrote (resultText marks it with storedDataNote), in its body or, for an older step
// saved as its note alone, in its note; with the step's tool.
func storedResult(step agentwire.SavedStep) (string, bool) {
	if len(step.Body) == 0 {
		tool, _, _ := strings.Cut(step.Note, " ")
		return tool, strings.Contains(step.Note, storedDataNote)
	}
	var body toolBody
	if json.Unmarshal(step.Body, &body) != nil {
		return "", false
	}
	return body.Call.Tool, strings.HasPrefix(body.Result, storedDataNote)
}

// toolResult is the block that answers call with result.
func toolResult(call toolCall, result string, isError bool) agentloop.Block {
	return agentloop.Block{
		Kind: agentloop.ToolResultBlock, ToolCallID: call.ID, Name: call.Tool, IsError: isError,
		Content: []agentloop.Block{{Kind: agentloop.TextBlock, Text: result}},
	}
}

// personText is what the model is told of the person's answer to a plan: the changes they
// approved and those they left out, which run as the steps after it say; or the words they asked
// another plan with, beside the rows of the plan those words revise.
func personText(step agentwire.PersonStep) string {
	var text strings.Builder
	if step.Revise != "" {
		fmt.Fprintf(&text, "The person read plan %d and asks for another plan in its place, which you propose with propose_plan. They say:\n%s\n\nThe changes of plan %d, none of which ran:\n", step.Plan, step.Revise, step.Plan)
		for _, row := range step.Rows {
			fmt.Fprintf(&text, "- %d: %s %s\n", row.Row, row.Tool, row.Arguments)
		}
		return text.String()
	}
	fmt.Fprintf(&text, "The person approved plan %d", step.Plan)
	if len(step.Unticked) > 0 {
		fmt.Fprintf(&text, ", leaving out changes %v, which do not run", step.Unticked)
	}
	text.WriteString(". Each approved change ran as follows; say in a few words what was done, and propose nothing more unless the person asks.")
	return text.String()
}
