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
	"github.com/sjawhar/legion/daemon/internal/dispatchtool"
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
		fmt.Fprintf(&b, "What has changed on your issue since you stopped:\n%s\n\n", note)
	}
	if len(req.Earlier) > 0 {
		b.WriteString("Legion asked you the message below before, and stopped before your reply reached the asker. " +
			"Your conversation does not show that earlier answer. " + recordedCallsIntro + " Use what Legion recorded of each rather than make it again:\n")
		b.WriteString(recordedCallsText(req.Earlier))
		b.WriteString("\n")
	}
	fmt.Fprintf(&b, "%s asked you, in %s:\n%s", req.Question.Asker, req.Question.Where, req.Question.Text)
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
	b.WriteString("Legion stopped while you were answering the message above, before your reply reached the asker. " +
		"Do not answer that message from the start again. Finish the turn you were in, then reply by calling the `reply` tool " +
		"with kind, text and needs, as the rules above say: only your first reply in that form reaches the asker.")
	if req.paused() {
		b.WriteString("\n\nLegion has paused your project, and until it resumes the daemon makes no write in your name: your tools run their reads, " +
			"and refuse every write as the call's result. When the message asks for a write, say in your reply that the project is paused and the write was not made.")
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
const recordedCallsIntro = "Here is every gh, dispatch and web_search call that Legion recorded while you answered this message, in the order you made them, with what Legion recorded of each. " +
	"A gh, dispatch or web_search call that you made while answering this message, after its prompt, and that this list does not hold did not run: Legion records each such call before it runs it."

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
			b.WriteString("its outcome is unknown. Legion stopped while it ran and recorded no result, so it may or may not have run. " +
				"If it writes, find out whether it took effect before you make it again.\n")
			continue
		}
		output := recordedOutput(*record.Result)
		switch {
		case record.RefusedBeforeRun():
			fmt.Fprintf(&b, "it did not run:\n%s\n", output)
		case record.Exit == nil:
			fmt.Fprintf(&b, "it may have run. Legion recorded this of it:\n%s\n", output)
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

// systemPrompt is the loop's short system prompt, under the question's mark at the head of the
// prompt promptText writes: who the agent is and that it answers while it is not running, from its
// own conversation above; when it replies and when it calls a tool; where the daemon posts the
// reply, and that the agent posts no copy of it; its tools (reply, and those the request offers:
// gh, with the sentence on where gh runs and what every call names that the gh tool's description
// and its refusals carry too, ghtool.Usage.Checkout; dispatch, named with the session it runs as,
// and when the agent can use it to write; web_search, with the sources its reply names), the
// Legion footer and the loop's mark the tools put on what they post, the bounds of each tool's
// calls and of the model calls, and, while the project is paused as the answer starts
// (Request.Paused), that its tools run their reads and refuse every write; then the work it
// declines, and how it replies.
//
// It has the model reply as soon as it can answer, on whichever call that is, having made first
// each write the message asks for, and make a tool call only to do what the message asks for or
// for what the reply needs and the conversation does not hold: never one to try a tool, to wait or
// to pass a turn, and `--help` only before a command the message asks for. The bounds are limits,
// not targets: the model replies as soon as it can.
func systemPrompt(req Request, bounds config.AnswerBounds) string {
	names := []string{"`" + replyTool + "`"}
	for _, t := range req.offeredTools() {
		names = append(names, "`"+t.name+"`")
	}
	var b strings.Builder
	fmt.Fprintf(&b, "You are the %s of issue %s (session %s, phase %s), and the conversation above is yours.", req.Agent.Role, req.Agent.Issue, req.Agent.Session, req.Agent.Phase)
	b.WriteString(" You are not running now. Legion resumed your conversation for one message to you. Answer it as yourself.\n\n")
	b.WriteString("Your conversation is your first source. Answer from it what it holds. " +
		"Reply as soon as you can answer. You can reply on any model call. " +
		"If the message asks for a write and you make it, make it before you reply. " +
		"Make a tool call only to do what the message asks for, or to get something that your reply needs and your conversation does not hold. " +
		"Never make a tool call to try a tool, to wait or to pass a turn. " +
		"Use `--help` only before a command that the message asks for.\n\n")
	b.WriteString("The daemon posts your reply where the message reached you:\n" +
		"- In the same comment thread.\n" +
		"- On the same ask.\n" +
		"- As the reply to the Dispatch message.\n" +
		"- To the Envoy session that asked.\n\n" +
		"Never post your answer or a copy of it with any tool, including `gh`.\n\n")
	fmt.Fprintf(&b, "Your tools now: %s. ", strings.Join(names, ", "))
	fmt.Fprintf(&b, "The `gh` tool is GitHub's own command line with your GitHub access. %s Give it gh's arguments without the leading gh. Its description lists the commands it takes and gives an example. ", req.Agent.GHUsage.Checkout())
	b.WriteString("Every comment or review that you post with it carries your Legion footer, which the tool adds. Do not write a footer.\n\n")
	if req.Dispatch != nil {
		fmt.Fprintf(&b, "The `dispatch` tool is Dispatch's own command line, run as your own session, %s. "+
			"Use it to read any issue. Its description lists the commands it runs, and it refuses every other command. "+
			"Every comment or message that you post with it carries the loop's mark, which the tool adds. "+
			"Never use `comment`, `message` or `send-to-agent` to post your answer or a copy of it. "+
			"Use a `dispatch` write only if the message explicitly asks you to:\n"+
			"- Post other content somewhere else, such as on another issue, in another thread, or to another agent.\n"+
			"- Resolve a comment.\n\n", req.Agent.Session)
	}
	if req.WebSearch != nil {
		b.WriteString("The `web_search` tool runs one web search for you. Use it only for facts that your conversation and your other tools do not hold. " +
			"If you use it, name in your reply the address of each source you use.\n\n")
	}
	b.WriteString("The other tools that your conversation used are not available now: reading and editing files, running commands, and your Legion and Envoy tools. Do not call them. ")
	limits := []string{fmt.Sprintf("at most %d gh calls", bounds.GHCalls)}
	if req.Dispatch != nil {
		limits = append(limits, fmt.Sprintf("at most %d dispatch calls, counted apart from its gh calls", bounds.GHCalls))
	}
	if req.WebSearch != nil {
		limits = append(limits, fmt.Sprintf("at most %d web searches", websearch.MaxSearches))
	}
	and := " and "
	if len(limits) > 1 {
		and = ", and "
	}
	fmt.Fprintf(&b, "This answer may make %s%sat most %d model calls. These are limits, not targets. "+
		"Nothing you write after your last model call reaches the asker, so reply before it ends.\n\n", strings.Join(limits, ", "), and, bounds.ModelCalls)
	if req.paused() {
		writes := "a gh comment, review, merge or other write"
		if req.Dispatch != nil {
			writes += ", and the dispatch writes " + strings.Join(dispatchtool.WriteCommands, ", ")
		}
		fmt.Fprintf(&b, "Legion has paused your project, and until it resumes the daemon makes no write in your name: your tools run their reads, and refuse every write (%s) as the call's result. When the message asks for a write, say in your reply that the project is paused and the write was not made.\n\n", writes)
	}
	b.WriteString("Decline work your tools cannot do, such as work that needs your working copy or a run of your phase: say plainly that you cannot do it now and what it needs, and do not promise to do it later. Say plainly when you do not know.\n\n")
	b.WriteString("Reply by calling the `reply` tool once, with all three of kind, text and needs. Only your first reply in this form reaches the asker. Text you write outside it reaches no one. " +
		"The daemon ends this run the moment it takes your reply, so that call then shows as aborted: the reply was taken all the same. The kinds:\n")
	b.WriteString("- \"answered\": text is your answer to the message; needs is \"\". Use \"answered\" only for a text that gives what the message asks.\n")
	b.WriteString("- \"not_answered\": you cannot answer from your conversation or what your tools read; text says so to the asker, and needs says what you would need, such as your working copy. A reply whose text says that you do not know or cannot find what the message asks is \"not_answered\", even when the text adds related facts that you hold.\n")
	b.WriteString("- \"needs_work\": the message asks for work your tools cannot do; text tells the asker you cannot do it now, and needs names the work.\n")
	if req.MayAskNothing {
		b.WriteString("- \"none\": the message asks nothing of you; text is \"\" and needs is \"\".\n")
	}
	b.WriteString("\nThe message follows.")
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
	schema.Properties.Kind.Description = `The reply's kind, one of "answered", "not_answered" and "needs_work". Use "answered" only for a text that gives what the message asks. A text that says you do not know or cannot find what the message asks is "not_answered", even when it adds related facts that you hold.`
	schema.Properties.Text.Description = "What the asker reads. Never empty."
	schema.Properties.Needs.Description = "For not_answered, what you would need to answer, such as your working copy; for needs_work, the work the message asks for. Never empty for those two kinds; empty for answered."
	if mayAskNothing {
		schema.Properties.Kind.Description = `The reply's kind, one of "answered", "not_answered", "needs_work" and "none". Use "answered" only for a text that gives what the message asks. A text that says you do not know or cannot find what the message asks is "not_answered", even when it adds related facts that you hold.`
		schema.Properties.Text.Description = "What the asker reads. Never empty, but for none, where it is empty."
		schema.Properties.Needs.Description = "For not_answered, what you would need to answer, such as your working copy; for needs_work, the work the message asks for. Never empty for those two kinds; empty for answered and for none."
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
