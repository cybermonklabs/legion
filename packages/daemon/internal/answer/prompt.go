package answer

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/websearch"
)

// markOpening opens the mark of every question (questionMark).
const markOpening = "[Legion question "

// questionMark is the line that opens each prompt an answer sends, naming its question's id, so a
// later run of the same question finds in the session what the earlier ones left of it (the
// restart read, restart.go): `[Legion question "<id>"]`, the id Go-quoted, so the line holds no
// line break of the id's and no two ids give one line. Oh My Pi keeps a prompt as the session's
// user message, whose text then opens with this line and a line break; no asker's text can come
// first, since the engine's own text opens every prompt.
func questionMark(id string) string { return markOpening + strconv.Quote(id) + "]" }

// promptText is the prompt of an answer whose session does not show the question's prompt: its
// first run, or a run of a question answered again whose earlier runs the session does not show
// (Oh My Pi ended before its session held them, a compaction that summarised them, or a database
// store's publish not confirmed at a kill). It holds the question's mark (questionMark), the loop's
// system prompt (systemPrompt), what changed on the issue since the agent stopped, and the
// question with who asked and where. Oh My Pi keeps it in the agent's session as the question's
// user message. Where the daemon recorded tool calls of an earlier run of the question
// (Request.Earlier), it also gives each of them with what Legion recorded of it
// (recordedCallsText), before the question, so no recorded write is made again unseen.
func promptText(req Request, bounds config.AnswerBounds) string {
	var b strings.Builder
	b.WriteString(questionMark(req.Question.ID))
	b.WriteString("\n")
	b.WriteString(systemPrompt(req, bounds))
	b.WriteString("\n\n")
	if note := strings.TrimSpace(req.ChangeNote); note != "" {
		fmt.Fprintf(&b, "Current issue status:\n%s\n\n", note)
	}
	if len(req.Earlier) > 0 {
		b.WriteString("An earlier answer was interrupted. Your conversation does not show that answer.\n\n" + recordedCallsIntro + "\n")
		b.WriteString(recordedCallsText(req.Earlier))
		b.WriteString("\n")
	}
	fmt.Fprintf(&b, "Message from %s in %s:\n%s", req.Question.Asker, req.Question.Where, req.Question.Text)
	return b.String()
}

// continuationText is the prompt of a run that goes on with an answer whose earlier run the
// session shows was cut off before any reply in form (the restart read): the question's mark, so a
// later run finds it as the same question's; that Legion stopped before the reply reached the
// asker, and that the model is to finish the turn it was in and reply, not answer the message from
// the start again, which the conversation above holds with the rules the first prompt gave; while
// the project is paused, that its tools refuse every write; and every tool call the daemon
// recorded of the earlier runs (Request.Earlier), with what Legion recorded of it
// (recordedCallsText).
func continuationText(req Request) string {
	var b strings.Builder
	b.WriteString(questionMark(req.Question.ID))
	b.WriteString("\n")
	b.WriteString("Continue the interrupted answer from the conversation above. " +
		"Use `reply` with `kind`, `text` and `needs`.")
	if req.paused() {
		b.WriteString("\n\n" + pausedInstructions)
	}
	if len(req.Earlier) > 0 {
		b.WriteString("\n\n" + recordedCallsIntro + "\n")
		b.WriteString(recordedCallsText(req.Earlier))
	}
	return b.String()
}

// recordedCallsIntro opens the list of what the daemon recorded of an earlier run's tool calls
// (recordedCallsText): that the list is every call of the three tools that record their calls
// (gh, dispatch and web_search) Legion made for this message, and that a call of those tools made
// while answering it, after its prompt, that the list does not hold did not run, since each of
// those tools records a call before it runs it and runs no call whose start it could not record
// (StartAnswerToolCall). It speaks of no other tool, `reply` included, which no tool records, and
// of nothing the agent did before the question's prompt.
const recordedCallsIntro = "Earlier `gh`, `dispatch` and `web_search` calls for this message, in call order. " +
	"Calls to those tools for this message that do not appear here did not run. " +
	"Use the recorded results. Before retrying an uncertain write, confirm it did not take effect."

const pausedInstructions = "The project is paused. Read tools still run. GitHub and Dispatch tool writes are refused until the project resumes. " +
	"If a requested write cannot run because of the pause, say so in your reply."

// recordedOutputChars is the most of a recorded call's output the restart prompt gives
// (recordedCallsText), in characters: an output past it is cut, with a note saying so.
const recordedOutputChars = 4000

// recordedCallsText is one line for each record, in seq order: the call's seq, its tool, its
// arguments as the tool ran them (argsArray), then the result the daemon recorded for it, cut to
// recordedOutputChars (recordedOutput) and fenced (fenced), or, where it recorded none, that its
// outcome is unknown. A call recorded with no exit did not run only where its tool refused it
// before it started (store.AnswerToolCall.RefusedBeforeRun); any other may have run, such as one
// the daemon stopped during, whose result says what is known of it.
func recordedCallsText(records []store.AnswerToolCall) string {
	records = slices.Clone(records)
	slices.SortStableFunc(records, func(a, b store.AnswerToolCall) int { return cmp.Compare(a.Seq, b.Seq) })
	var b strings.Builder
	for _, record := range records {
		fmt.Fprintf(&b, "\n- Call %d, `%s` with the arguments %s: ", record.Seq, record.Tool, argsArray(record.Args))
		if record.Result == nil {
			b.WriteString("its outcome is unknown. Legion recorded no result.\n")
			continue
		}
		output := recordedOutput(*record.Result)
		switch {
		case record.RefusedBeforeRun():
			fmt.Fprintf(&b, "it did not run:\n%s\n", output)
		case record.Exit == nil:
			fmt.Fprintf(&b, "it may have run. Recorded result:\n%s\n", output)
		case *record.Exit != 0:
			fmt.Fprintf(&b, "it ran and exited %d, with this output:\n%s\n", *record.Exit, output)
		default:
			fmt.Fprintf(&b, "it ran, with this output:\n%s\n", output)
		}
	}
	return b.String()
}

// recordedOutput is a recorded call's result as the restart prompt gives it: fenced (fenced), cut
// to its first recordedOutputChars characters where it is longer, with a note after the fence
// that Legion cut it, how much it held, and that a read can be made again to see the rest.
func recordedOutput(result string) string {
	runes := []rune(result)
	if len(runes) <= recordedOutputChars {
		return fenced(result)
	}
	return fenced(string(runes[:recordedOutputChars])) + fmt.Sprintf("\n(Legion cut this output to its first %d of its %d characters. "+
		"If the call is a read, make it again to see the rest.)", recordedOutputChars, len(runes))
}

// argsArray is args as a JSON array of strings, with no character escaped for HTML: the `<` of a
// body's Legion footer or mark stays `<`, as the tools wrote it, and is not escaped to `\u003c`.
func argsArray(args []string) string {
	var b strings.Builder
	encoder := json.NewEncoder(&b)
	encoder.SetEscapeHTML(false)
	_ = encoder.Encode(args)
	return strings.TrimSuffix(b.String(), "\n")
}

// closingTag finds the closing tags of the `result` family in a text, in any case and spacing a
// reader of markup takes as closing (`</result>`, `</RESULT >`, `</ result>`, `</result\n>`,
// `</result-2 x>`), naming each tag in its first group.
var closingTag = regexp.MustCompile(`(?i)<\s*/\s*(result[-\w]*)[^>]*>`)

// fenced is text between a `<result>` line and a `</result>` line. A recorded result can hold what
// an outside party wrote, such as a pull request's body that gh printed, so the fence's tag is the
// first of `result`, `result-1`, `result-2`, ... that no closing tag in the text names, in any form
// closingTag finds, in one scan of the text: no text of a result closes its own fence.
func fenced(text string) string {
	closed := map[string]bool{}
	for _, match := range closingTag.FindAllStringSubmatch(text, -1) {
		closed[strings.ToLower(match[1])] = true
	}
	tag := "result"
	for n := 1; closed[tag]; n++ {
		tag = "result-" + strconv.Itoa(n)
	}
	return "<" + tag + ">\n" + text + "\n</" + tag + ">"
}

// systemPrompt gives the agent the rules for one answer. Host tool descriptions give command details.
func systemPrompt(req Request, bounds config.AnswerBounds) string {
	names := []string{"`" + replyTool + "`"}
	for _, t := range req.offeredTools() {
		names = append(names, "`"+t.name+"`")
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Answer as the %s of %s (session %s, phase %s). Legion resumed your conversation to answer one message.\n\n", req.Agent.Role, req.Agent.Issue, req.Agent.Session, req.Agent.Phase)
	b.WriteString("Read your conversation first. Use tools only when needed now, to do requested work or find missing facts. " +
		"Read status once instead of waiting. Do not use `--watch` or `run watch`. " +
		"Skip probes and calls that only fill a turn.\n\n" +
		"Use `--help` only for a requested command. Finish any requested writes you choose to make before you reply.\n\n")
	fmt.Fprintf(&b, "Available tools: %s. %s\n\n", strings.Join(names, ", "), req.Agent.GHUsage.Checkout())
	limits := []string{fmt.Sprintf("at most %d gh calls", bounds.GHCalls)}
	if req.Dispatch != nil {
		limits = append(limits, fmt.Sprintf("at most %d dispatch calls (separate from gh)", bounds.GHCalls))
	}
	if req.WebSearch != nil {
		limits = append(limits, fmt.Sprintf("at most %d web searches", websearch.MaxSearches))
	}
	and := " and "
	if len(limits) > 1 {
		and = ", and "
	}
	fmt.Fprintf(&b, "Limits: %s%sat most %d model calls. On the last model call, use `reply` rather than another tool.\n\n",
		strings.Join(limits, ", "), and, bounds.ModelCalls)
	if req.paused() {
		b.WriteString(pausedInstructions + "\n\n")
	}
	b.WriteString("Call `reply` as soon as you can answer. Include `kind`, `text` and `needs`. " +
		"Legion takes the first valid reply even if the call shows as aborted when the run ends. " +
		"If the tool rejects your fields and you have another model call, correct the fields and retry.\n\n" +
		"Put your answer only in `reply`. When Legion posts a reply, it sends `text` in your name to the original thread, ask, message or Envoy session.\n\n")
	b.WriteString("- `answered`: Give the answer in `text`. Set `needs` to \"\".\n")
	b.WriteString("- `not_answered`: If your conversation and tools cannot answer, explain what is missing in `text`. Name what you need in `needs`.\n")
	b.WriteString("- `needs_work`: If you cannot do the requested work, explain why and what you need in `text`. Name the work in `needs`. Do not promise it later.\n")
	if req.MayAskNothing {
		b.WriteString("- `none`: Use this if the message asks nothing. Set `text` and `needs` to \"\". Legion posts no reply.\n")
	}
	return b.String()
}

// form is a reply in the form.
type form struct {
	kind  Kind
	text  string
	needs string
}

// replySchema is the JSON schema of the reply tool's arguments: one object of the form's three
// properties, kind, text and needs, each with the description the model reads, which names the
// kinds this message offers (none only for a message that may ask nothing) and what text and needs
// hold for each, and no check of any of it: no type but the object's own, no enum, no required
// property and no bar on other properties. Oh My Pi checks a call's arguments against its tool's
// schema before it hands the call to the engine (host_tool_call), and answers a call they fail with
// an error of its own and calls the model again, so a reply call that failed a check of the schema
// would never reach run.reply, and on the answer's last allowed model call the answer would run on
// to the model_calls bound. With none but the object's own type, every reply call whose arguments
// Oh My Pi can read as a JSON object reaches run.reply and parseReply judges its form; on the last
// allowed model call run.reply ends the answer as Malformed and leaves the call pending, so Oh My
// Pi starts no other model call. Oh My Pi refuses itself a call whose arguments it cannot read as
// a JSON object: no JSON, whatever the schema, and JSON of any other type, such as `[]` or
// `"answered"`, for the object's type; run.refusedReply reads that refusal.
//
// Oh My Pi sends a tool strict only where it can make the tool's schema strict, which takes every
// property typed: it makes each property the schema does not require nullable and required, and
// bars other properties, itself (packages/ai/src/utils/schema at the pin). So the reply, whose
// properties have no type, is never strict, and no provider constrains the reply's generation to
// the form; gh, dispatch and web_search can be (ghSchema, dispatchSchema, webSearchSchema), and
// the API and the endpoint decide whether they are (providers/openai-tool-strict.ts and
// providers/anthropic-tool-schema.ts at the pin). On the Anthropic Messages API Oh My Pi asks
// strict only of its own built-in tools python, edit, find and yield, so no loop tool is strict
// there. On the Codex Responses API it asks strict of every host tool, so gh, dispatch and
// web_search are strict there. On OpenAI's Responses API and on chat completions
// (openai-completions) it asks strict only at an endpoint it holds to support it, OpenAI's, Azure
// OpenAI's, Cerebras's, Together's, OpenRouter's and DeepSeek's, unless a route's compat says
// otherwise (supportsStrictMode, packages/catalog/src/compat/resolve.ts), so no loop tool is
// strict at any other, such as a gateway's; at those gh, dispatch and web_search are strict, but
// for chat completions at Cerebras's, or where a route's compat sets toolStrictMode all_strict,
// it sends every tool strict or none, and since the reply cannot be, none: gh, dispatch and
// web_search go without strict there too.
func replySchema(mayAskNothing bool) json.RawMessage {
	var schema replyArgsSchema
	schema.Type = "object"
	schema.Properties.Kind.Description = `"answered", "not_answered" or "needs_work".`
	schema.Properties.Text.Description = "Nonempty reply to the asker."
	schema.Properties.Needs.Description = "For not_answered, name what you need. For needs_work, name the work. Both require a nonempty value. For answered, use an empty string."
	if mayAskNothing {
		schema.Properties.Kind.Description = `"answered", "not_answered", "needs_work" or "none".`
		schema.Properties.Text.Description = "Nonempty reply to the asker. For none, use an empty string."
		schema.Properties.Needs.Description = "For not_answered, name what you need. For needs_work, name the work. Both require a nonempty value. For answered or none, use an empty string."
	}
	encoded, _ := json.Marshal(schema)
	return encoded
}

// replyArgsSchema is the shape of the reply form (replySchema). Its fields are structs rather than
// maps so the form is declared in one fixed order, kind, text, needs, and it is one Go value
// marshalled once, so no text is joined into JSON by hand.
type replyArgsSchema struct {
	Type       string `json:"type"`
	Properties struct {
		Kind  described `json:"kind"`
		Text  described `json:"text"`
		Needs described `json:"needs"`
	} `json:"properties"`
}

// described is a property of a schema that checks nothing, with the description the model reads.
type described struct {
	Description string `json:"description"`
}

// describedString is a string property of a schema with the description the model reads.
type describedString struct {
	Type        string `json:"type"`
	Description string `json:"description"`
}

// parseReply reads a reply call's arguments by the form's rules: one JSON object whose kind is one
// the request offers, whose text is not empty but for none, and whose needs is not empty for
// not_answered and needs_work.
func parseReply(value json.RawMessage, mayAskNothing bool) (form, error) {
	var reply struct {
		Kind  *string `json:"kind"`
		Text  *string `json:"text"`
		Needs *string `json:"needs"`
	}
	if err := json.Unmarshal(value, &reply); err != nil {
		return form{}, fmt.Errorf("the reply is not the reply form: %w", err)
	}
	if reply.Kind == nil || reply.Text == nil {
		return form{}, errors.New("the reply has no kind or no text")
	}
	f := form{kind: Kind(*reply.Kind), text: *reply.Text}
	if reply.Needs != nil {
		f.needs = *reply.Needs
	}
	switch f.kind {
	case Answered:
	case NotAnswered, NeedsWork:
		if strings.TrimSpace(f.needs) == "" {
			return form{}, fmt.Errorf("a %s reply names no needs", f.kind)
		}
	case None:
		if !mayAskNothing {
			return form{}, errors.New("the reply is none, which this message does not offer")
		}
		return f, nil
	default:
		return form{}, fmt.Errorf("the reply's kind %q is none of the form's", f.kind)
	}
	if strings.TrimSpace(f.text) == "" {
		return form{}, fmt.Errorf("a %s reply with no text", f.kind)
	}
	return f, nil
}
