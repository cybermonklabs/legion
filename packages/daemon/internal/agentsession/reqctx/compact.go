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
// more replaced by a placeholder that names the event holding it.
func Shake(w Window, coversTo int64, opts ShakeOptions) ([]event.Item, error) {
	items, err := Items(covered(w, coversTo), Target{})
	if err != nil {
		return nil, err
	}
	out := make([]event.Item, 0, len(items))
	for _, item := range items {
		if item.Type == event.ItemFunctionCallOutput && outputSize(item) >= opts.MinBytes {
			item.Output = event.Parts{{Type: "input_text", Text: placeholder(item)}}
		}
		out = append(out, item)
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

func placeholder(item event.Item) string {
	size := outputSize(item)
	if seq, ok := resultSeq(item); ok {
		return fmt.Sprintf("[This output, %d bytes, was cleared at a compaction. The history tool reads it: seq %d.]", size, seq)
	}
	return fmt.Sprintf("[This output, %d bytes, was cleared at a compaction. The history tool reads the log it came from.]", size)
}

// SummaryItem is the message that opens a window with a summary of what came before.
func SummaryItem(summary string) event.Item {
	item := event.Text(event.RoleUser, event.HarnessNotice("summary of the earlier conversation")+"\n\n"+summary)
	item.ID = summaryID
	return item
}

// NotesItem is the message that carries the latest revision of the notes document into a window
// whose summary replaced the notes tool call that wrote it.
func NotesItem(text string) event.Item {
	item := event.Text(event.RoleUser, notesHeader+text)
	item.ID = notesID
	return item
}

var notesHeader = event.HarnessNotice("your notes document, as you last saved it") + "\n\n"

// The ids that mark the summary and notes messages a soft window opens with, so the next soft
// compaction finds them.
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

// toolOutputLimit is how much of one call's output the compaction model reads.
const toolOutputLimit = 2048

// Soft is the window items a soft compaction at coversTo opens the next window with: a summary
// that sum writes, from the previous summary and the covered range, and then the latest notes
// revision. The events after coversTo follow the checkpoint word for word.
// maxInputTokens is the budget for the summary input, including its instructions; zero leaves it unbounded.
func Soft(ctx context.Context, w Window, coversTo int64, maxInputTokens int, sum Summarizer) ([]event.Item, error) {
	part := covered(w, coversTo)
	items, err := Items(part, Target{})
	if err != nil {
		return nil, err
	}
	var transcript strings.Builder
	var notes string
	for _, item := range items {
		switch {
		case item.ID == summaryID:
			transcript.WriteString("Previous summary:\n" + text(item.Content) + "\n\n")
		case item.ID == notesID:
			notes = strings.TrimPrefix(text(item.Content), notesHeader)
		default:
			writeItem(&transcript, item)
		}
	}
	for _, ev := range part.Events {
		if ev.Kind != event.KindDocRevision {
			continue
		}
		doc, err := event.Decode[event.DocRevision](ev.Body)
		if err != nil {
			return nil, err
		}
		if doc.Doc == event.DocNotes {
			notes = doc.Text
		}
	}
	const prefix = "The conversation to summarize:\n\n"
	text := transcript.String()
	if maxInputTokens > 0 && modelcall.TextTokens(summaryInstructions)+modelcall.TextTokens(prefix)+modelcall.TextTokens(text) > maxInputTokens {
		// Match the route estimate for ASCII, and leave the original text in the log.
		const omitted = "\n[… transcript shortened to fit; original entries remain in the session log …]\n"
		budget := 4*(maxInputTokens-modelcall.TextTokens(summaryInstructions)) - len(prefix) - len(omitted)
		if budget < 0 {
			return nil, errors.New("soft compaction: no route can fit the summary instructions")
		}
		left, right := budget/2, len(text)-(budget-budget/2)
		for left > 0 && !utf8.RuneStart(text[left]) {
			left--
		}
		for right < len(text) && !utf8.RuneStart(text[right]) {
			right++
		}
		text = text[:left] + omitted + text[right:]
	}
	summary, err := sum(ctx, modelcall.Request{
		System: summaryInstructions,
		Input: []agentloop.Message{{Role: agentloop.User, Blocks: []agentloop.Block{{Kind: agentloop.TextBlock,
			Text: prefix + text}}}},
	})
	if err != nil {
		return nil, fmt.Errorf("soft compaction: %w", err)
	}
	if strings.TrimSpace(summary) == "" {
		return nil, errors.New("soft compaction: the compaction model wrote no summary")
	}
	out := []event.Item{SummaryItem(summary)}
	if notes != "" {
		out = append(out, NotesItem(notes))
	}
	return out, nil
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
