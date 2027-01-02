package reqctx

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/sjawhar/envoy/agentloop"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/filetool"
	"github.com/sjawhar/legion/daemon/internal/agentsession/modelcall"
	core "github.com/sjawhar/legion/daemon/internal/core/agentsession"
)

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

// Through restricts the visible tail without changing the checkpoint or its frame bindings.
func (w Window) Through(seq int64) Window {
	end := len(w.Events)
	for end > 0 && w.Events[end-1].Seq > seq {
		end--
	}
	if end == len(w.Events) {
		w.projections = nil
		return w
	}
	w.Events = w.Events[:end:end]
	n := min(len(w.bodies), end)
	for _, b := range w.bodies[n:] {
		w.held -= b.size
	}
	w.bodies = w.bodies[:n:n]
	w.projections = nil
	w.refusals, w.refusalsRead, w.failedRepair = nil, 0, 0
	w.workspaceNotice = false
	for _, ev := range w.Events {
		w.workspaceNotice = w.workspaceNotice || ev.Kind == event.KindWorkspaceSet
	}
	return w
}

// ShakeOptions bound what a shake clears, as Oh My Pi's shake config does (packages/agent/src/
// compaction/shake.ts, ShakeConfig).
type ShakeOptions struct {
	ProtectTokens             int
	MinSavings                int
	Protected, ProtectedPaths []string
	Tokens                    func(event.Item) int
}

// ErrShakeSavings means the eligible tool output would save less than ShakeOptions.MinSavings.
var ErrShakeSavings = errors.New("found nothing eligible to drop")

// Shake is the window items a shake at coversTo opens the next window with, calling no model: the
// covered items as they stand, less the replies' reasoning, with the text of each call output
// outside the protected newest part replaced by a placeholder that names the event holding it; an
// output's images stay. When the covered events revise the notes document, the latest revision
// replaces the notes message an earlier soft compaction left and closes the items, so no later
// compaction reads an older revision than the one the model last saved.
func Shake(w Window, coversTo int64, opts ShakeOptions) ([]event.Item, error) {
	part := w.Through(coversTo)
	items, err := Items(part, Target{})
	if err != nil {
		return nil, err
	}
	notes, revised, err := notesRevision(part)
	if err != nil {
		return nil, err
	}
	tokens := opts.Tokens
	if tokens == nil {
		tokens = textTokens
	}
	after, err := tokensAfter(w, coversTo, tokens)
	if err != nil {
		return nil, err
	}
	names, reads := map[string]string{}, map[string]string{}
	for _, item := range items {
		if item.Type == event.ItemFunctionCall {
			names[item.CallID] = item.Name
			var args struct {
				Path string `json:"path"`
			}
			if item.Name == filetool.Read && json.Unmarshal([]byte(item.Arguments), &args) == nil {
				reads[item.CallID] = args.Path
			}
		}
	}
	protected := func(id string) bool {
		return slices.Contains(opts.Protected, names[id]) || (reads[id] != "" && slices.Contains(opts.ProtectedPaths, reads[id]))
	}
	clear := make([]bool, len(items))
	savings := 0
	for i := len(items) - 1; i >= 0; i-- {
		item := items[i]
		if item.Type == event.ItemFunctionCallOutput && after >= opts.ProtectTokens && !protected(item.CallID) && !cleared(item) {
			if n := outputTextBytes(item); n > 0 {
				clear[i] = true
				placed := item
				placed.Output = shaken(item)
				savings += max(0, tokens(item)-tokens(placed))
			}
		}
		after += tokens(item)
	}
	if savings < opts.MinSavings {
		return nil, fmt.Errorf("%w: clearing would free about %d tokens, fewer than %d", ErrShakeSavings, savings, opts.MinSavings)
	}
	out := make([]event.Item, 0, len(items)+1)
	for i, item := range items {
		if revised && item.ID == notesID {
			continue
		}
		if clear[i] {
			item.Output = shaken(item)
		}
		out = append(out, item)
	}
	if revised && notes != "" {
		out = append(out, NotesItem(notes))
	}
	return out, nil
}

func tokensAfter(w Window, coversTo int64, tokens func(event.Item) int) (int, error) {
	var rest Window
	for i, ev := range w.Events {
		if ev.Seq > coversTo {
			rest.Events = append(rest.Events, ev)
			rest.addBody(w.body(i))
		}
	}
	items, err := Items(rest, Target{})
	if err != nil {
		return 0, err
	}
	n := 0
	for _, item := range items {
		n += tokens(item)
	}
	return n, nil
}

func outputTextBytes(item event.Item) int {
	n := 0
	for _, part := range item.Output {
		n += len(part.Text)
	}
	return n
}

func shaken(item event.Item) event.Parts {
	out := make(event.Parts, 0, len(item.Output))
	placed := false
	for _, part := range item.Output {
		switch {
		case part.Text == "":
			out = append(out, part)
		case !placed:
			out = append(out, event.Part{Type: "input_text", Text: placeholder(item)})
			placed = true
		}
	}
	return out
}

func placeholder(item event.Item) string {
	size := outputTextBytes(item)
	if seq, ok := resultSeq(item); ok {
		return fmt.Sprintf("[This output, %d bytes, was cleared at a compaction. The history tool reads it: seq %d.]", size, seq)
	}
	return fmt.Sprintf("[This output, %d bytes, was cleared at a compaction. The history tool reads the log it came from.]", size)
}

var placeholderText = regexp.MustCompile(`^\[This output, \d+ bytes, was cleared at a compaction\. The history tool reads (it: seq \d+|the log it came from)\.\]$`)

func cleared(item event.Item) bool {
	var texts []string
	for _, part := range item.Output {
		if part.Text != "" {
			texts = append(texts, part.Text)
		}
	}
	return len(texts) == 1 && placeholderText.MatchString(texts[0])
}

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

const (
	legacySummaryLead = "Summary of the conversation before this point:\n\n"
	legacyNotesLead   = "Your notes document, as you last saved it:\n\n"
)

func unlabel(text, header, legacy string) string {
	if rest, ok := strings.CutPrefix(text, header); ok {
		return rest
	}
	return strings.TrimPrefix(text, legacy)
}

// SummaryItem is the message that opens a window with a summary of what came before.
func SummaryItem(summary string) event.Item {
	item := event.Text(event.RoleUser, summaryHeader+summary)
	item.ID = summaryID
	return item
}

// NotesItem is the message that carries the latest revision of the notes document into a window
// whose summary or shake replaced the notes tool call that wrote it.
func NotesItem(text string) event.Item {
	item := event.Text(event.RoleUser, notesHeader+text)
	item.ID = notesID
	return item
}

var (
	summaryHeader = event.HarnessNotice("summary of the earlier conversation") + "\n\n"
	notesHeader   = event.HarnessNotice("your notes document, as you last saved it") + "\n\n"
)

const (
	summaryID = "legion-summary"
	notesID   = "legion-notes"
)

// Summarizer asks a compaction model for a summary; its request offers no tools.
type Summarizer func(ctx context.Context, req modelcall.Request) (string, error)

const summaryInstructions = `You write the summary that replaces the earlier part of an agent's conversation. ` +
	`The agent continues from your summary alone, with its role and tools unchanged. ` +
	`Update the previous summary, if one is given, with what the conversation after it adds. ` +
	`Keep the task, the person's instructions and decisions, what was done and found, the files and commands that matter, ` +
	`and what is left to do. Drop what no longer matters. Write the summary only.`

const toolOutputLimit = 2000

// SoftOptions bound a soft compaction.
type SoftOptions struct {
	MaxInputTokens   int
	KeepRecentTokens int
	Tokens           func(event.Item) int
}

// ErrNothingToSummarize is Soft's answer when the whole covered conversation fits the kept tail:
// Oh My Pi's prepareCompaction makes no compaction when nothing is left to summarize.
var ErrNothingToSummarize = errors.New("nothing to summarize: the covered conversation fits the kept tail")

// Soft is the window items a soft compaction at coversTo opens the next window with: a summary
// that sum writes of the covered conversation, updating the previous summary, then the latest
// notes revision, then the newest covered conversation that fits opts.KeepRecentTokens, word for
// word. The events after coversTo follow the checkpoint word for word too. A covered conversation
// too large for one summary request is summarized in requests that each fit opts.MaxInputTokens,
// each updating the summary the one before wrote, as Oh My Pi folds an oversized summary input.
func Soft(ctx context.Context, w Window, coversTo int64, opts SoftOptions, sum Summarizer) ([]event.Item, error) {
	p, err := planSoft(w, coversTo, opts)
	if err != nil {
		return nil, err
	}
	if p.cut == 0 {
		return nil, ErrNothingToSummarize
	}
	summary, err := summarize(ctx, p.previous, p.conversation[:p.cut], opts.MaxInputTokens, sum)
	if err != nil {
		return nil, fmt.Errorf("soft compaction: %w", err)
	}
	out := make([]event.Item, 0, 2+len(p.conversation)-p.cut)
	if summary != "" {
		out = append(out, SummaryItem(summary))
	}
	if p.notes != "" {
		out = append(out, NotesItem(p.notes))
	}
	return append(out, p.conversation[p.cut:]...), nil
}

// SoftSummarizes says whether Soft at coversTo with opts has covered conversation to summarize,
// with no summary call: false where Soft answers ErrNothingToSummarize.
func SoftSummarizes(w Window, coversTo int64, opts SoftOptions) (bool, error) {
	p, err := planSoft(w, coversTo, opts)
	return p.cut > 0, err
}

type softPlan struct {
	previous, notes string
	conversation    []event.Item
	cut             int
}

func planSoft(w Window, coversTo int64, opts SoftOptions) (softPlan, error) {
	var p softPlan
	part := w.Through(coversTo)
	items, err := Items(part, Target{})
	if err != nil {
		return p, err
	}
	for _, item := range items {
		switch item.ID {
		case summaryID:
			p.previous = unlabel(text(item.Content), summaryHeader, legacySummaryLead)
		case notesID:
			p.notes = unlabel(text(item.Content), notesHeader, legacyNotesLead)
		default:
			p.conversation = append(p.conversation, item)
		}
	}
	revision, revised, err := notesRevision(part)
	if err != nil {
		return p, err
	}
	if revised {
		p.notes = revision
	}
	tokens := opts.Tokens
	if tokens == nil {
		tokens = textTokens
	}
	after, err := tokensAfter(w, coversTo, tokens)
	if err != nil {
		return p, err
	}
	p.cut = tailStart(p.conversation, after, opts.KeepRecentTokens, tokens)
	return p, nil
}

func tailStart(items []event.Item, after, keep int, tokens func(event.Item) int) int {
	if keep <= 0 {
		return len(items)
	}
	cut := make([]bool, len(items))
	open := map[string]bool{}
	for i, item := range items {
		switch item.Type {
		case event.ItemMessage:
			cut[i] = len(open) == 0
		case event.ItemFunctionCall:
			startsReply := i == 0 || !(items[i-1].Type == event.ItemFunctionCall ||
				(items[i-1].Type == event.ItemMessage && items[i-1].Role == event.RoleAssistant))
			cut[i] = len(open) == 0 && startsReply
			open[item.CallID] = true
		case event.ItemFunctionCallOutput:
			delete(open, item.CallID)
		}
	}
	start, size := len(items), after
	for i := len(items) - 1; i >= 0; i-- {
		size += tokens(items[i])
		if !cut[i] {
			continue
		}
		if size > keep {
			break
		}
		start = i
	}
	return start
}

func textTokens(item event.Item) int {
	return modelcall.TextTokens(text(item.Content)) + modelcall.TextTokens(item.Arguments) + modelcall.TextTokens(text(item.Output))
}

func summarize(ctx context.Context, previous string, conversation []event.Item, maxInputTokens int, sum Summarizer) (string, error) {
	const prefix = "The conversation to summarize:\n\n"
	sizes := make([]entrySize, len(conversation))
	for i, item := range conversation {
		writeItem(&sizes[i], item)
	}
	summary := previous
	budget, held := maxInputTokens, 0
	for len(conversation) > 0 {
		head := prefix
		if summary != "" {
			head += "Previous summary:\n" + summary + "\n\n"
		}
		used := modelcall.TextTokens(summaryInstructions) + modelcall.TextTokens(head)
		n := 0
		for n < len(sizes) && (budget <= 0 || used+sizes[n].tokens() <= budget) {
			used += sizes[n].tokens()
			n++
		}
		var input transcript
		if n == 0 {
			room := budget - used
			if room <= 0 {
				return "", errors.New("no route can fit the summary instructions and the previous summary")
			}
			var entry strings.Builder
			writeItem(&entry, conversation[0])
			chars, tokens := sizes[0].runes, sizes[0].tokens()
			cut := truncate(entry.String(), max(1024, chars*room*95/(100*tokens)))
			used += modelcall.TextTokens(cut)
			_, _ = input.WriteString(head)
			_, _ = input.WriteString(cut)
			n = 1
		} else {
			input.grow(head, sizes[:n])
			_, _ = input.WriteString(head)
			for _, item := range conversation[:n] {
				writeItem(&input, item)
			}
		}
		next, err := sum(ctx, modelcall.Request{
			System: summaryInstructions,
			Input:  []agentloop.Message{{Role: agentloop.User, Blocks: []agentloop.Block{{Kind: agentloop.TextBlock, Pieces: input.done()}}}},
			Prefix: new(agentloop.RequestPrefix),
		})
		if errors.Is(err, ErrContextOverflow) {
			halved := used / 2
			if budget > 0 {
				halved = min(budget, used) / 2
			}
			if halved < minSummaryInputTokens {
				return "", err
			}
			budget, held = halved, max(held, n)
			continue
		}
		if err != nil {
			return "", err
		}
		if strings.TrimSpace(next) == "" {
			return "", errors.New("the compaction model wrote no summary")
		}
		summary, conversation, sizes, held = next, conversation[n:], sizes[n:], held-n
		if held <= 0 {
			budget, held = maxInputTokens, 0
		}
	}
	return summary, nil
}

const longPiece = 1 << 10

type transcript struct {
	pieces []string
	short  strings.Builder
	from   int
}

func (t *transcript) grow(head string, sizes []entrySize) {
	var size entrySize
	_, _ = size.WriteString(head)
	for _, s := range sizes {
		size.short, size.long = size.short+s.short, size.long+s.long
	}
	t.pieces = slices.Grow(t.pieces, 2*size.long+1)
	t.short.Grow(size.short)
}

func (t *transcript) WriteString(s string) (int, error) {
	if len(s) < longPiece {
		return t.short.WriteString(s)
	}
	t.endShort()
	t.pieces = append(t.pieces, s)
	return len(s), nil
}

func (t *transcript) endShort() {
	if t.short.Len() > t.from {
		t.pieces = append(t.pieces, t.short.String()[t.from:])
		t.from = t.short.Len()
	}
}

func (t *transcript) done() []string {
	t.endShort()
	return t.pieces
}

type entrySize struct{ runes, short, long int }

func (s *entrySize) WriteString(text string) (int, error) {
	s.runes += utf8.RuneCountInString(text)
	if len(text) < longPiece {
		s.short += len(text)
	} else {
		s.long++
	}
	return len(text), nil
}

func (s entrySize) tokens() int { return (s.runes + 3) / 4 }

// ErrContextOverflow is what a Summarizer's error wraps when the model rejected the request as too
// long for its context window.
var ErrContextOverflow = errors.New("the request is too long for the model's context window")

const minSummaryInputTokens = 1024

func truncate(s string, keep int) string {
	i := 0
	for n := 0; i < len(s) && n < keep; n++ {
		_, size := utf8.DecodeRuneInString(s[i:])
		i += size
	}
	if i >= len(s) {
		return s
	}
	return s[:i] + fmt.Sprintf("\n\n[... %d more characters truncated]", utf8.RuneCountInString(s[i:]))
}

func text(parts event.Parts) string {
	var b strings.Builder
	for _, p := range parts {
		b.WriteString(p.Text + p.Refusal)
	}
	return b.String()
}

func writeItem(w io.StringWriter, item event.Item) {
	write := func(parts ...string) {
		for _, part := range parts {
			_, _ = w.WriteString(part)
		}
	}
	switch item.Type {
	case event.ItemMessage:
		write(string(item.Role), ": ")
		for _, p := range item.Content {
			write(p.Text, p.Refusal)
		}
		write("\n\n")
	case event.ItemFunctionCall:
		write("assistant called ", item.Name, "(", item.Arguments, ")\n\n")
	case event.ItemFunctionCallOutput:
		write("output of ", item.CallID, ": ", event.ValidText(truncate(text(item.Output), toolOutputLimit)), "\n\n")
	}
}
