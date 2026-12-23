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

const markOpening = "[Legion question "

func questionMark(id string) string { return markOpening + strconv.Quote(id) + "]" }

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

const recordedCallsIntro = "Earlier `gh`, `dispatch` and `web_search` calls for this message, in call order. " +
	"Calls to those tools for this message that do not appear here did not run. " +
	"Use the recorded results. Before retrying an uncertain write, confirm it did not take effect."

const pausedInstructions = "The project is paused. Read tools still run. GitHub and Dispatch tool writes are refused until the project resumes. " +
	"If a requested write cannot run because of the pause, say so in your reply."

const recordedOutputChars = 4000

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

type form struct {
	kind  Kind
	text  string
	needs string
}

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
