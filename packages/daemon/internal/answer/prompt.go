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

const markOpening = "[Legion question "

func questionMark(id string) string { return markOpening + strconv.Quote(id) + "]" }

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

const recordedCallsIntro = "Here is every gh, dispatch and web_search call that Legion recorded while you answered this message, in the order you made them, with what Legion recorded of each. " +
	"A gh, dispatch or web_search call that you made while answering this message, after its prompt, and that this list does not hold did not run: Legion records each such call before it runs it."

const recordedOutputChars = 4000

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

func recordedOutput(result string) string {
	runes := []rune(result)
	if len(runes) <= recordedOutputChars {
		return fenced(result)
	}
	return fenced(string(runes[:recordedOutputChars])) + fmt.Sprintf("\n(Legion cut this output to its first %d of its %d characters. "+
		"If the call is a read, make it again to see the rest.)", recordedOutputChars, len(runes))
}

func argsArray(args []string) string {
	var b strings.Builder
	encoder := json.NewEncoder(&b)
	encoder.SetEscapeHTML(false)
	_ = encoder.Encode(args)
	return strings.TrimSuffix(b.String(), "\n")
}

var closingTag = regexp.MustCompile(`(?i)<\s*/\s*(result[-\w]*)[^>]*>`)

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
		"- As the reply to the Dispatch direct post.\n" +
		"- To the Envoy session that asked.\n\n" +
		"Never post your answer or a copy of it with any tool, including `gh`.\n\n")
	fmt.Fprintf(&b, "Your tools now: %s. ", strings.Join(names, ", "))
	fmt.Fprintf(&b, "The `gh` tool is GitHub's own command line with your GitHub access. %s Give it gh's arguments without the leading gh. Its description lists the commands it takes and gives an example. ", req.Agent.GHUsage.Checkout())
	b.WriteString("Every comment or review that you post with it carries your Legion footer, which the tool adds. Do not write a footer.\n\n")
	if req.Dispatch != nil {
		fmt.Fprintf(&b, "The `dispatch` tool is Dispatch's own command line, run as your own session, %s. "+
			"Use it to read any issue. Its description lists the commands it runs, and it refuses every other command. "+
			"Every comment that you post with it carries the loop's mark, which the tool adds. "+
			"Never use `comment` to post your answer or a copy of it. "+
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

type form struct {
	kind  Kind
	text  string
	needs string
}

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

type replyArgsSchema struct {
	Type       string `json:"type"`
	Properties struct {
		Kind  described `json:"kind"`
		Text  described `json:"text"`
		Needs described `json:"needs"`
	} `json:"properties"`
}

type described struct {
	Description string `json:"description"`
}

type describedString struct {
	Type        string `json:"type"`
	Description string `json:"description"`
}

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
