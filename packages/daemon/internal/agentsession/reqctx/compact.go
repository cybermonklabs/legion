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
			out.addBody(w.body(i))
		}
	}
	return out
}

// ShakeOptions bound what a shake clears, as Oh My Pi's shake config does (packages/agent/src/
// compaction/shake.ts, ShakeConfig).
type ShakeOptions struct {
	// ProtectTokens keeps intact each output with fewer than this many tokens of the window after
	// it, up to the window's end: the outputs the model works from now. Zero protects none.
	ProtectTokens int
	// MinSavings is the fewest tokens a shake frees: a shake that would free fewer clears nothing
	// and fails, so a later method runs. Zero takes any saving.
	MinSavings int
	// Protected names the tools whose outputs a shake keeps intact: a history read, cleared, would
	// only be read again. ProtectedPaths are the files whose read a shake keeps intact: the skills,
	// as Oh My Pi's shake keeps skill reads.
	Protected, ProtectedPaths []string
	// Tokens estimates what a request carries of an item; nil counts its text.
	Tokens func(event.Item) int
}

// Shake is the window items a shake at coversTo opens the next window with, calling no model: the
// covered items as they stand, less the replies' reasoning, with the text of each call output
// outside the protected newest part replaced by a placeholder that names the event holding it; an
// output's images stay. When the covered events revise the notes document, the latest revision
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
				// As Oh My Pi counts savings against the placeholder's own token count
				// (session-maintenance.ts:1384-1395).
				placed := item
				placed.Output = shaken(item)
				savings += max(0, tokens(item)-tokens(placed))
			}
		}
		after += tokens(item)
	}
	if savings < opts.MinSavings {
		return nil, fmt.Errorf("found nothing eligible to drop: clearing would free about %d tokens, fewer than %d", savings, opts.MinSavings)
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

// tokensAfter is the size of the window's items after coversTo, which follow a compaction at
// coversTo word for word.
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

// shaken is item's output with its text replaced by one placeholder, where its first text part was,
// and its other parts, images, kept.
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

// placeholderText matches the text placeholder writes.
var placeholderText = regexp.MustCompile(`^\[This output, \d+ bytes, was cleared at a compaction\. The history tool reads (it: seq \d+|the log it came from)\.\]$`)

// cleared says whether an earlier shake cleared item: its one text part is a placeholder. A shake
// leaves it as it is, as Oh My Pi's shake skips a result it already pruned, so the placeholder keeps
// the original size and frees nothing more.
func cleared(item event.Item) bool {
	var texts []string
	for _, part := range item.Output {
		if part.Text != "" {
			texts = append(texts, part.Text)
		}
	}
	return len(texts) == 1 && placeholderText.MatchString(texts[0])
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

// The lead-ins a summary and notes message held before harness notices were labelled: a checkpoint
// written then still opens its window with them.
const (
	legacySummaryLead = "Summary of the conversation before this point:\n\n"
	legacyNotesLead   = "Your notes document, as you last saved it:\n\n"
)

// unlabel is text without its header, the labelled one or the legacy one.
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

// The labelled headers of the summary and notes messages a compaction opens a window with.
var (
	summaryHeader = event.HarnessNotice("summary of the earlier conversation") + "\n\n"
	notesHeader   = event.HarnessNotice("your notes document, as you last saved it") + "\n\n"
)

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

// toolOutputLimit is how many characters of one call's output the compaction model reads: its
// head, as Oh My Pi's TOOL_RESULT_MAX_CHARS.
const toolOutputLimit = 2000

// SoftOptions bound a soft compaction.
type SoftOptions struct {
	// MaxInputTokens bounds each summary request, its instructions included; zero leaves it
	// unbounded.
	MaxInputTokens int
	// KeepRecentTokens is how much of the window's newest part the next window keeps word for
	// word, as Oh My Pi's keepRecentTokens: the items after coversTo count first, and the newest
	// covered conversation fills what they leave. Zero keeps none of the covered conversation.
	KeepRecentTokens int
	// Tokens estimates what a request carries of an item; nil counts its text.
	Tokens func(event.Item) int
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

// softPlan is what a soft compaction works from: the previous summary, the notes it carries, the
// covered conversation, and cut, where in that conversation the kept tail starts.
type softPlan struct {
	previous, notes string
	conversation    []event.Item
	cut             int
}

func planSoft(w Window, coversTo int64, opts SoftOptions) (softPlan, error) {
	var p softPlan
	part := covered(w, coversTo)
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

// tailStart is where the tail a soft compaction keeps word for word starts in items, as Oh My Pi's
// findCutPoint finds it: walking back from the newest item, with after, the size of what follows
// items, counted first, the oldest cut point at which everything from it on still fits keep. A cut
// point is where a message starts, never a call's output nor inside a reply's calls, with no call
// before it waiting for its output. len(items) keeps none.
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
			// A reply's calls follow its text, if any: only the first item of a reply starts it.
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

// textTokens estimates what a request carries of an item from its text alone.
func textTokens(item event.Item) int {
	return modelcall.TextTokens(text(item.Content)) + modelcall.TextTokens(item.Arguments) + modelcall.TextTokens(text(item.Output))
}

// summarize is the summary of conversation, updating previous, that sum writes: in one request, or,
// when the conversation does not fit maxInputTokens (zero for no bound), in requests that each take
// as much of it as fits, in order, and update the summary the one before wrote. An entry too large
// for a request of its own is cut as Oh My Pi's clampConversationToBudget cuts it. With no
// conversation it is previous.
func summarize(ctx context.Context, previous string, conversation []event.Item, maxInputTokens int, sum Summarizer) (string, error) {
	const prefix = "The conversation to summarize:\n\n"
	// Each entry is given to the request that takes it as pieces, the window's own strings with
	// the labels between them (transcript), and never written out: the window already holds its
	// text, so a written-out copy of the conversation beside the request would double what a
	// compaction holds.
	sizes := make([]entrySize, len(conversation))
	for i, item := range conversation {
		writeItem(&sizes[i], item)
	}
	summary := previous
	// held counts the entries of a request the model refused that are not sent yet: Oh My Pi plans
	// every part of a refused request at the halved budget (compaction.ts:1026-1033), so the budget
	// returns to maxInputTokens only once they are all sent.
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
			// Oh My Pi keeps max(1024, chars × budget × 0.95 / tokens) characters of the entry.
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
			// A request prefix of its own: on Anthropic the summary's input, the whole conversation
			// as one text given as pieces, then reaches the wire without passing through each level
			// of the SDK's encoding, each piece encoded as the request is sent (agentloop's
			// spliceNewest). Every other protocol's SDK is given the text written out.
			Prefix: new(agentloop.RequestPrefix),
		})
		if errors.Is(err, ErrContextOverflow) {
			// As Oh My Pi does: halve what was sent and send this part again, down to a floor.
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

// longPiece is the shortest string a transcript gives as a piece of its own. A shorter one, a
// label or a short message, it copies into its buffer of short strings, so a conversation of
// short entries holds about its text, not a string header of 16 bytes for each few bytes of it.
const longPiece = 1 << 10

// transcript writes a summary request's text as pieces (agentloop.Block.Pieces): each string of
// at least longPiece bytes as it is, a string the window already holds, and the short strings
// between two of them as one piece, a part of the one buffer that holds every short string.
type transcript struct {
	pieces []string
	short  strings.Builder
	from   int // where in short the strings written since the last piece start
}

// grow makes room for head and the entries of sizes, so short holds every short string in one
// buffer it never moves.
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

// endShort makes the short strings written since the last piece a piece. A string of a
// strings.Builder stays as it was however much more is written to it.
func (t *transcript) endShort() {
	if t.short.Len() > t.from {
		t.pieces = append(t.pieces, t.short.String()[t.from:])
		t.from = t.short.Len()
	}
}

// done is the transcript's pieces.
func (t *transcript) done() []string {
	t.endShort()
	return t.pieces
}

// entrySize is the size of an entry writeItem writes, which it counts without keeping the text:
// its characters, and the bytes of its short strings and the number of its long ones, as a
// transcript gives them.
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

// tokens is modelcall.TextTokens of the entry.
func (s entrySize) tokens() int { return (s.runes + 3) / 4 }

// ErrContextOverflow is what a Summarizer's error wraps when the model rejected the request as too
// long for its context window.
var ErrContextOverflow = errors.New("the request is too long for the model's context window")

// minSummaryInputTokens is the smallest summary request a rejected one is split down to: Oh My
// Pi's floor for one summarization window (minSummaryInputTokens, at least 1,024 tokens).
const minSummaryInputTokens = 1024

// truncate is s cut to its first keep characters, with Oh My Pi's mark of how many it cut.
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
