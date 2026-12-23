package reqctx

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/sjawhar/envoy/agentloop"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/modelcall"
	core "github.com/sjawhar/legion/daemon/internal/core/agentsession"
)

// Each window opens with one checkpoint: the session's open checkpoint, or a compaction's. It holds
// the window's head, built then and only then, the window items that open the window, and the
// core's state at the seq it covers. The events a compaction covers stay in the log, which the
// history tool reads by range.

// Checkpoint is the checkpoint event a compaction by method writes: the window items that cover the
// log up to coversTo, coreState, the core's state there as core.EncodeState writes it (the checkpoint
// records that layout, core.StateVersion), and head, the head the new window's requests carry
// (WindowHead of the definition and tools as they are now).
func Checkpoint(method event.Method, coversTo int64, items []event.Item, coreState []byte, head event.WindowHead) (event.Event, error) {
	if items == nil {
		items = []event.Item{}
	}
	return event.New(event.KindCheckpoint, event.AuthorDriver, event.Checkpoint{
		Method: method, CoversToSeq: coversTo, CoreStateVersion: core.StateVersion, CoreState: coreState, WindowItems: items, WindowHead: &head,
	})
}

// Open is the checkpoint a driver writes when a session starts: it covers nothing, and it records
// the head of the session's first window.
func Open(head event.WindowHead, coreState []byte) (event.Event, error) {
	return Checkpoint(event.MethodOpen, 0, nil, coreState, head)
}

// covered is the part of w the compaction at coversTo replaces.
func covered(w Window, coversTo int64) Window {
	out := Window{Checkpoint: w.Checkpoint}
	for i, ev := range w.Events {
		if ev.Seq <= coversTo {
			out.Events = append(out.Events, ev)
			out.bodies = append(out.bodies, w.body(i))
		}
	}
	return out
}

// ShakeOptions bound what a shake clears.
type ShakeOptions struct {
	// MinBytes is the smallest output a shake clears; a smaller one costs less than its
	// placeholder saves. Zero clears every output.
	MinBytes int
}

// Shake is the window items a shake at coversTo opens the next window with, calling no model: the
// covered items as they stand, less the replies' reasoning, with each call output of MinBytes or
// more replaced by a placeholder that names the event holding it, and the call's outcome when it
// was not a plain success. When the covered events revise the notes document, the latest revision
// replaces the notes message an earlier soft compaction left and closes the items, so no later
// compaction reads an older revision than the one the model last saved.
func Shake(w Window, coversTo int64, opts ShakeOptions) ([]event.Item, error) {
	part := covered(w, coversTo)
	items, err := Items(part, Target{})
	if err != nil {
		return nil, err
	}
	notes, revised, err := notesRevision(part)
	if err != nil {
		return nil, err
	}
	outcomes := resultOutcomes(part)
	out := make([]event.Item, 0, len(items)+1)
	for _, item := range items {
		if revised && item.ID == notesID {
			continue
		}
		if item.Type == event.ItemFunctionCallOutput && outputSize(item) >= opts.MinBytes {
			item.Output = event.Parts{{Type: "input_text", Text: placeholder(item, outcomes)}}
		}
		out = append(out, item)
	}
	if revised && notes != "" {
		out = append(out, NotesItem(notes))
	}
	return out, nil
}

func outputSize(item event.Item) int {
	n := 0
	for _, part := range item.Output {
		n += len(part.Text) + len(part.ImageURL)
	}
	return n
}

// resultOutcomes is the outcome of each tool_result of w that was not a plain success, by seq: its
// status, or error for a tool that reported one.
func resultOutcomes(w Window) map[int64]string {
	outcomes := map[int64]string{}
	for i, ev := range w.Events {
		if ev.Kind != event.KindToolResult {
			continue
		}
		switch r := w.body(i).result; {
		case r == nil:
		case r.Status != event.StatusOK:
			outcomes[ev.Seq] = string(r.Status)
		case r.Result.IsError:
			outcomes[ev.Seq] = string(event.StatusError)
		}
	}
	return outcomes
}

func placeholder(item event.Item, outcomes map[int64]string) string {
	size := outputSize(item)
	seq, ok := resultSeq(item)
	switch {
	case !ok:
		return fmt.Sprintf("[This output, %d bytes, was cleared at a compaction. The history tool reads the log it came from.]", size)
	case outcomes[seq] != "":
		return fmt.Sprintf("[This output of a call that ended %s, %d bytes, was cleared at a compaction. The history tool reads it: seq %d.]",
			outcomes[seq], size, seq)
	}
	return fmt.Sprintf("[This output, %d bytes, was cleared at a compaction. The history tool reads it: seq %d.]", size, seq)
}

// notesRevision is the text of the newest notes revision among w's events, and whether w holds one.
func notesRevision(w Window) (string, bool, error) {
	var notes string
	var revised bool
	for _, ev := range w.Events {
		if ev.Kind != event.KindDocRevision {
			continue
		}
		doc, err := event.Decode[event.DocRevision](ev.Body)
		if err != nil {
			return "", false, fmt.Errorf("seq %d: %w", ev.Seq, err)
		}
		if doc.Doc == event.DocNotes {
			notes, revised = doc.Text, true
		}
	}
	return notes, revised, nil
}

// The lead-ins of the summary and notes messages a compaction opens a window with.
const (
	summaryLead = "Summary of the conversation before this point:\n\n"
	notesLead   = "Your notes document, as you last saved it:\n\n"
)

// SummaryItem is the message that opens a window with a summary of what came before.
func SummaryItem(summary string) event.Item {
	item := event.Text(event.RoleUser, summaryLead+summary)
	item.ID = summaryID
	return item
}

// NotesItem is the message that carries the latest revision of the notes document into a window
// whose summary or shake replaced the notes tool call that wrote it.
func NotesItem(text string) event.Item {
	item := event.Text(event.RoleUser, notesLead+text)
	item.ID = notesID
	return item
}

// The ids that mark the summary and notes messages a window opens with, so the next compaction
// finds them.
const (
	summaryID = "legion-summary"
	notesID   = "legion-notes"
)

// Summarizer asks a compaction model for a summary; its request offers no tools.
type Summarizer func(ctx context.Context, req modelcall.Request) (string, error)

// summaryInstructions is the compaction model's system prompt.
const summaryInstructions = `You write the summary that replaces the earlier part of an agent's conversation. ` +
	`The agent continues from your summary alone, with its role and tools unchanged. ` +
	`Update the previous summary, if one is given, with what the conversation after it adds. ` +
	`Keep the task, the person's instructions and decisions, what was done and found, the files and commands that matter, ` +
	`and what is left to do. Drop what no longer matters. Write the summary only.`

// toolOutputLimit is how much of one call's output the compaction model reads: its head and tail.
const toolOutputLimit = 2048

// SoftOptions bound a soft compaction.
type SoftOptions struct {
	// MaxInputTokens bounds each summary request, its instructions included; zero leaves it
	// unbounded.
	MaxInputTokens int
	// TailTokens is how much of the newest covered conversation the next window keeps word for
	// word after the summary; zero keeps none of it.
	TailTokens int
	// Tokens estimates what a request carries of an item; nil counts its text.
	Tokens func(event.Item) int
}

// Soft is the window items a soft compaction at coversTo opens the next window with: a summary
// that sum writes of the covered conversation, updating the previous summary, then the latest
// notes revision, then the newest covered conversation, up to opts.TailTokens, word for word. The
// events after coversTo follow the checkpoint word for word too. A covered conversation too large
// for one summary request is summarized in requests that each fit opts.MaxInputTokens, each
// updating the summary the one before wrote, so none of it is left out.
func Soft(ctx context.Context, w Window, coversTo int64, opts SoftOptions, sum Summarizer) ([]event.Item, error) {
	part := covered(w, coversTo)
	items, err := Items(part, Target{})
	if err != nil {
		return nil, err
	}
	var previous, notes string
	var conversation []event.Item
	for _, item := range items {
		switch item.ID {
		case summaryID:
			previous = strings.TrimPrefix(text(item.Content), summaryLead)
		case notesID:
			notes = strings.TrimPrefix(text(item.Content), notesLead)
		default:
			conversation = append(conversation, item)
		}
	}
	revision, revised, err := notesRevision(part)
	if err != nil {
		return nil, err
	}
	if revised {
		notes = revision
	}
	cut := tailStart(conversation, opts)
	summary, err := summarize(ctx, previous, conversation[:cut], opts.MaxInputTokens, sum)
	if err != nil {
		return nil, fmt.Errorf("soft compaction: %w", err)
	}
	out := make([]event.Item, 0, 2+len(conversation)-cut)
	if summary != "" {
		out = append(out, SummaryItem(summary))
	}
	if notes != "" {
		out = append(out, NotesItem(notes))
	}
	return append(out, conversation[cut:]...), nil
}

// tailStart is where the tail a soft compaction keeps word for word starts in items: the longest
// end of items within opts.TailTokens that starts at an exchange boundary, where no call before it
// waits for its output and the item is no call's output. len(items) keeps none.
func tailStart(items []event.Item, opts SoftOptions) int {
	if opts.TailTokens <= 0 {
		return len(items)
	}
	tokens := opts.Tokens
	if tokens == nil {
		tokens = textTokens
	}
	boundary := make([]bool, len(items))
	open := map[string]bool{}
	for i, item := range items {
		boundary[i] = len(open) == 0 && item.Type != event.ItemFunctionCallOutput
		switch item.Type {
		case event.ItemFunctionCall:
			open[item.CallID] = true
		case event.ItemFunctionCallOutput:
			delete(open, item.CallID)
		}
	}
	start, size := len(items), 0
	for i := len(items) - 1; i >= 0; i-- {
		if size += tokens(items[i]); size > opts.TailTokens {
			break
		}
		if boundary[i] {
			start = i
		}
	}
	return start
}

// textTokens estimates what a request carries of an item from its text alone.
func textTokens(item event.Item) int {
	return modelcall.TextTokens(text(item.Content)) + modelcall.TextTokens(item.Arguments) + modelcall.TextTokens(text(item.Output))
}

// summarize is the summary of conversation, updating previous, that sum writes: in one request, or,
// when the conversation does not fit maxInputTokens (zero for no bound), in requests that each take
// as much of it as fits, in order, and update the summary the one before wrote. An entry too large
// for a request of its own is sent with its middle left out. With no conversation it is previous.
func summarize(ctx context.Context, previous string, conversation []event.Item, maxInputTokens int, sum Summarizer) (string, error) {
	const prefix = "The conversation to summarize:\n\n"
	const omitted = "\n[… shortened to fit; the original remains in the session log …]\n"
	entries := make([]string, len(conversation))
	for i, item := range conversation {
		var b strings.Builder
		writeItem(&b, item)
		entries[i] = b.String()
	}
	summary := previous
	for len(entries) > 0 {
		var input strings.Builder
		input.WriteString(prefix)
		if summary != "" {
			input.WriteString("Previous summary:\n" + summary + "\n\n")
		}
		used := modelcall.TextTokens(summaryInstructions) + modelcall.TextTokens(input.String())
		n := 0
		for n < len(entries) && (maxInputTokens <= 0 || used+modelcall.TextTokens(entries[n]) <= maxInputTokens) {
			used += modelcall.TextTokens(entries[n])
			input.WriteString(entries[n])
			n++
		}
		if n == 0 {
			// The route estimate for ASCII: four bytes a token.
			budget := 4*(maxInputTokens-used) - len(omitted)
			if budget <= 0 {
				return "", errors.New("no route can fit the summary instructions and the previous summary")
			}
			input.WriteString(shorten(entries[0], budget, omitted))
			n = 1
		}
		entries = entries[n:]
		next, err := sum(ctx, modelcall.Request{
			System: summaryInstructions,
			Input:  []agentloop.Message{{Role: agentloop.User, Blocks: []agentloop.Block{{Kind: agentloop.TextBlock, Text: input.String()}}}},
		})
		if err != nil {
			return "", err
		}
		if strings.TrimSpace(next) == "" {
			return "", errors.New("the compaction model wrote no summary")
		}
		summary = next
	}
	return summary, nil
}

// shorten is s within budget bytes: its head and its tail, with omitted between them.
func shorten(s string, budget int, omitted string) string {
	if len(s) <= budget {
		return s
	}
	left, right := budget/2, len(s)-(budget-budget/2)
	for left > 0 && !utf8.RuneStart(s[left]) {
		left--
	}
	for right < len(s) && !utf8.RuneStart(s[right]) {
		right++
	}
	return s[:left] + omitted + s[right:]
}

func text(parts event.Parts) string {
	var b strings.Builder
	for _, p := range parts {
		b.WriteString(p.Text + p.Refusal)
	}
	return b.String()
}

func writeItem(b *strings.Builder, item event.Item) {
	switch item.Type {
	case event.ItemMessage:
		fmt.Fprintf(b, "%s: %s\n\n", item.Role, text(item.Content))
	case event.ItemFunctionCall:
		fmt.Fprintf(b, "assistant called %s(%s)\n\n", item.Name, item.Arguments)
	case event.ItemFunctionCallOutput:
		out := text(item.Output)
		if len(out) > toolOutputLimit {
			out = out[:toolOutputLimit/2] + "\n[…]\n" + out[len(out)-toolOutputLimit/2:]
		}
		fmt.Fprintf(b, "output of %s: %s\n\n", item.CallID, event.ValidText(out))
	}
}
