package reqctx

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"runtime/metrics"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/modelcall"
)

// windowAfter is the window a checkpoint at coversTo with items opens, over the script's events.
func windowAfter(s *script, coversTo int64, items []event.Item) Window {
	w := Window{Checkpoint: &event.Checkpoint{CoversToSeq: coversTo, WindowItems: items}}
	for _, ev := range s.events {
		if ev.Seq > coversTo {
			w.Append(ev)
		}
	}
	return w
}

func noteSaved(s *script, id, text string) {
	c := call(id, "notes", map[string]string{"text": text})
	s.reply(model, "Saving my notes.", c)
	s.planned(c)
	s.notes(text)
	s.result(id, "notes saved")
}

// A soft compaction, a notes save, a shake and a soft compaction again: the last window opens with
// the notes as last saved, never the revision the first soft compaction carried.
func TestNotesSavedBeforeAShakeSurviveTheNextSoftCompaction(t *testing.T) {
	t.Parallel()
	s := &script{t: t}
	s.input("Plan the work.")
	noteSaved(s, "n1", "plan A")
	s.reply(model, "Planned.")
	summarise := func(context.Context, modelcall.Request) (string, error) { return "The plan exists.", nil }
	first := int64(len(s.events))
	softItems, err := Soft(context.Background(), Window{Events: s.events}, first, SoftOptions{}, summarise)
	if err != nil {
		t.Fatal(err)
	}
	s.input("Change the plan.")
	noteSaved(s, "n2", "plan B")
	s.reply(model, "Changed.")
	second := int64(len(s.events))
	shakeItems, err := Shake(windowAfter(s, first, softItems), second, ShakeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	s.input("Go on.")
	s.reply(model, "Going on.")
	items, err := Soft(context.Background(), windowAfter(s, second, shakeItems), int64(len(s.events)), SoftOptions{}, summarise)
	if err != nil {
		t.Fatal(err)
	}
	var notes []string
	for _, item := range items {
		if item.ID == notesID {
			notes = append(notes, text(item.Content))
		}
	}
	if len(notes) != 1 || !strings.HasSuffix(notes[0], "plan B") {
		t.Fatalf("the last soft compaction opens with the notes %q; want one notes message holding plan B", notes)
	}
}

// shakeScript is a window of three reads, the second a history read, the last image-bearing, each
// output about 900 tokens, then a reply after coversTo, the seq it returns.
func shakeScript(t *testing.T) (*script, int64) {
	s := &script{t: t}
	s.input("Read the old file.")
	c1 := call("c1", "read", map[string]string{"path": "old.go"})
	s.reply(model, "Reading.", c1)
	s.planned(c1)
	s.result("c1", strings.Repeat("old line\n", 400))
	h1 := call("h1", "history", map[string]string{"from": "1"})
	s.reply(model, "Reading the log.", h1)
	s.planned(h1)
	s.result("h1", strings.Repeat("log line\n", 400))
	s.input("Read the new file.")
	c2 := call("c2", "read", map[string]string{"path": "new.png"})
	s.reply(model, "Reading.", c2)
	s.planned(c2)
	s.add(event.KindToolResult, event.AuthorDriver, event.ToolResult{CallID: "c2", Status: event.StatusOK,
		Result: event.CallToolResult{Content: []event.Content{{Type: "text", Text: strings.Repeat("new line\n", 400)},
			{Type: "image", Data: "iVBORw0KGgo=", MimeType: "image/png"}}}})
	coversTo := int64(len(s.events))
	s.reply(model, "Both read.")
	return s, coversTo
}

func outputs(items []event.Item) map[string]event.Item {
	out := map[string]event.Item{}
	for _, item := range items {
		if item.Type == event.ItemFunctionCallOutput {
			out[item.CallID] = item
		}
	}
	return out
}

// A shake keeps intact each output with fewer than ProtectTokens tokens after it, up to the window's
// end (the reply after coversTo included), and each output of a protected tool, as Oh My Pi's shake
// does; it clears the rest, keeping an output's images. The newest output has about 3 tokens after
// it (the reply after coversTo): outside a 1-token protected part it is cleared but for its image;
// inside a 1000-token one it stays, while the old read, about 1800 tokens back, is cleared. The
// history read stays either way.
func TestShakeClearsOnlyOutsideItsProtectedNewestPart(t *testing.T) {
	t.Parallel()
	s, coversTo := shakeScript(t)
	w := Window{Events: s.events}
	for _, c := range []struct {
		protect    int
		newCleared bool
	}{{1, true}, {1000, false}} {
		items, err := Shake(w, coversTo, ShakeOptions{ProtectTokens: c.protect, Protected: []string{"history"}})
		if err != nil {
			t.Fatal(err)
		}
		out := outputs(items)
		cleared := func(id string) bool { return strings.Contains(text(out[id].Output), "was cleared at a compaction") }
		if !cleared("c1") || cleared("h1") || cleared("c2") != c.newCleared {
			t.Errorf("protect %d: cleared c1 %v, h1 %v, c2 %v; want c1 cleared, the history read kept, c2 cleared %v",
				c.protect, cleared("c1"), cleared("h1"), cleared("c2"), c.newCleared)
		}
		if n := len(out["c2"].Output); n != 2 || out["c2"].Output[1].ImageURL == "" {
			t.Errorf("protect %d: the newest output holds %+v; want its text part and its image", c.protect, out["c2"].Output)
		}
	}
}

// A shake that would free fewer than MinSavings tokens clears nothing and fails, so the next method
// runs, as Oh My Pi's shake drops nothing below its savings threshold. Clearing the old read frees
// about 884 tokens.
func TestShakeBelowItsSavingsThresholdFails(t *testing.T) {
	t.Parallel()
	s, coversTo := shakeScript(t)
	opts := ShakeOptions{ProtectTokens: 1000, Protected: []string{"history"}}
	opts.MinSavings = 800
	if _, err := Shake(Window{Events: s.events}, coversTo, opts); err != nil {
		t.Fatalf("a shake freeing about 884 tokens against a threshold of 800 failed: %v", err)
	}
	opts.MinSavings = 1000
	if _, err := Shake(Window{Events: s.events}, coversTo, opts); err == nil || !strings.Contains(err.Error(), "nothing eligible") {
		t.Fatalf("a shake freeing about 884 tokens against a threshold of 1000 answered %v; want it to fail", err)
	}
}

// A shake leaves an output an earlier shake cleared as it is, as Oh My Pi's shake skips a result it
// already pruned: its placeholder still gives the original size, and placeholders count for nothing
// toward MinSavings, so a window holding only placeholders has nothing eligible to drop.
func TestAShakeLeavesAnEarlierShakesPlaceholders(t *testing.T) {
	t.Parallel()
	s := &script{t: t}
	s.input("Read the old file.")
	c := call("c1", "read", map[string]string{"path": "old.go"})
	s.reply(model, "Reading.", c)
	s.planned(c)
	s.result("c1", strings.Repeat("old line\n", 400))
	s.reply(model, "Read.")
	first := int64(len(s.events))
	items, err := Shake(Window{Events: s.events}, first, ShakeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	s.input("Go on.")
	s.reply(model, "Going on.")
	second := int64(len(s.events))
	again, err := Shake(windowAfter(s, first, items), second, ShakeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if out := text(outputs(again)["c1"].Output); !strings.Contains(out, "3600 bytes") {
		t.Errorf("after a second shake the placeholder reads %q; want the original 3600 bytes", out)
	}
	if _, err := Shake(windowAfter(s, first, items), second, ShakeOptions{MinSavings: 1}); err == nil || !strings.Contains(err.Error(), "nothing eligible") {
		t.Errorf("a shake of a window holding only a placeholder answered %v; want nothing eligible to drop", err)
	}
}

// A shake keeps a read of a protected path (a skill's file) intact wherever it is, and clears a read
// of another path beside it, as Oh My Pi's shake keeps skill reads.
func TestAShakeKeepsAProtectedPathsRead(t *testing.T) {
	t.Parallel()
	s := &script{t: t}
	s.input("Read the skill and the file.")
	skill := call("c1", "read", map[string]string{"path": "/skills/review/SKILL.md"})
	other := call("c2", "read", map[string]string{"path": "main.go"})
	s.reply(model, "Reading both.", skill, other)
	s.planned(skill)
	s.planned(other)
	s.result("c1", strings.Repeat("skill line\n", 300))
	s.result("c2", strings.Repeat("code line\n", 300))
	s.reply(model, "Read both.")
	items, err := Shake(Window{Events: s.events}, int64(len(s.events)), ShakeOptions{ProtectedPaths: []string{"/skills/review/SKILL.md"}})
	if err != nil {
		t.Fatal(err)
	}
	out := outputs(items)
	if strings.Contains(text(out["c1"].Output), "cleared") || !strings.Contains(text(out["c2"].Output), "cleared") {
		t.Fatalf("the skill read reads %.40q and the other read %.40q; want the skill read kept and the other cleared",
			text(out["c1"].Output), text(out["c2"].Output))
	}
}

// A summary request the model rejects as too long for its context is split at half its size and
// sent again, down to a floor, as Oh My Pi halves a rejected summary window: every entry still
// reaches the model. Below the floor the soft compaction fails with the rejection.
func TestASummaryRequestTooLongForTheModelIsSplit(t *testing.T) {
	t.Parallel()
	s := &script{t: t}
	for i := range 6 {
		s.input(fmt.Sprintf("Step %d: %s", i, strings.Repeat("detail ", 560)))
	}
	s.reply(model, "Done.")
	var asked []string
	rejected := 0
	summarise := func(limit int) Summarizer {
		return func(_ context.Context, req modelcall.Request) (string, error) {
			in := render(req.Input)
			if modelcall.TextTokens(in) > limit {
				rejected++
				return "", fmt.Errorf("the summary model: %w", ErrContextOverflow)
			}
			asked = append(asked, in)
			return fmt.Sprintf("summary %d", len(asked)), nil
		}
	}
	if _, err := Soft(context.Background(), Window{Events: s.events}, int64(len(s.events)), SoftOptions{}, summarise(4000)); err != nil {
		t.Fatal(err)
	}
	all := strings.Join(asked, "\n")
	for i := range 6 {
		if !strings.Contains(all, fmt.Sprintf("Step %d:", i)) {
			t.Errorf("no summary request held step %d", i)
		}
	}
	if rejected == 0 || len(asked) < 2 {
		t.Errorf("%d rejected and %d accepted summary requests; want the rejected one split into several", rejected, len(asked))
	}
	if _, err := Soft(context.Background(), Window{Events: s.events}, int64(len(s.events)), SoftOptions{}, summarise(500)); !errors.Is(err, ErrContextOverflow) {
		t.Errorf("with every request above the floor rejected, the soft compaction answered %v; want the rejection", err)
	}
}

// Every part of a refused summary request goes out at the halved budget, as Oh My Pi plans the
// refused window's parts at half (compaction.ts:1026-1033): after one part is accepted, the rest
// is not packed to the full budget again and refused again. Four entries of about 3,000 tokens,
// a 20,000-token budget, and a model that refuses a request above 8,000: the first request (all
// four) is refused, and each part at the halved budget is accepted.
func TestThePartsOfARefusedSummaryRequestKeepTheHalvedBudget(t *testing.T) {
	t.Parallel()
	var conversation []event.Item
	for i := range 4 {
		conversation = append(conversation, event.Text(event.RoleUser, fmt.Sprintf("Step %d: %s", i, strings.Repeat("x", 12000))))
	}
	var sizes []int
	refused := 0
	summary, err := summarize(context.Background(), "", conversation, 20000, func(_ context.Context, req modelcall.Request) (string, error) {
		n := modelcall.TextTokens(req.System) + modelcall.TextTokens(render(req.Input))
		sizes = append(sizes, n)
		if n > 8000 {
			refused++
			return "", fmt.Errorf("the summary model: %w", ErrContextOverflow)
		}
		return fmt.Sprintf("summary of %d requests", len(sizes)), nil
	})
	if err != nil || summary == "" || refused != 1 {
		t.Fatalf("summarize answered %q, %v, after requests of %v tokens, %d refused; want one refused request and a summary", summary, err, sizes, refused)
	}
}

// A soft compaction whose covered conversation fits its KeepRecentTokens has nothing to summarize
// and fails, so the next method runs, as Oh My Pi's prepareCompaction makes no compaction when
// nothing is left to summarize: it writes no checkpoint that only copies the window. SoftSummarizes
// answers the same with no call, so the driver can skip a compaction no method can carry out.
func TestASoftCompactionWithNothingToSummarizeFails(t *testing.T) {
	t.Parallel()
	s := &script{t: t}
	s.input("Read a.go.")
	s.reply(model, "Read.")
	called := false
	summarise := func(context.Context, modelcall.Request) (string, error) { called = true; return "summary", nil }
	w, coversTo := Window{Events: s.events}, int64(len(s.events))
	_, err := Soft(context.Background(), w, coversTo, SoftOptions{KeepRecentTokens: 20000}, summarise)
	if !errors.Is(err, ErrNothingToSummarize) || called {
		t.Fatalf("a soft compaction of a conversation that fits the kept tail answered %v, summary called %v; want nothing to summarize, no call", err, called)
	}
	for _, c := range []struct {
		keep int
		want bool
	}{{20000, false}, {1, true}, {0, true}} {
		if got, err := SoftSummarizes(w, coversTo, SoftOptions{KeepRecentTokens: c.keep}); got != c.want || err != nil {
			t.Errorf("SoftSummarizes keeping %d tokens = %t, %v; want %t", c.keep, got, err, c.want)
		}
	}
	if called {
		t.Error("SoftSummarizes called the summarizer")
	}
}

// A soft compaction keeps the newest exchanges word for word after its summary, as long as they and
// the events after coversTo fit its KeepRecentTokens, and asks the summary only of the conversation
// before them. Events after coversTo that fill the budget alone leave no covered tail, as Oh My
// Pi's findCutPoint counts the newest group first.
func TestSoftKeepsTheRecentTailWordForWord(t *testing.T) {
	t.Parallel()
	s := &script{t: t}
	s.input("Read a.go.")
	c1 := call("c1", "read", map[string]string{"path": "a.go"})
	s.reply(model, "Reading a.go.", c1)
	s.planned(c1)
	s.result("c1", strings.Repeat("old line\n", 200))
	s.reply(model, "Read a.go.")
	s.input("Read b.go.")
	c2 := call("c2", "read", map[string]string{"path": "b.go"})
	s.reply(model, "Reading b.go.", c2)
	s.planned(c2)
	s.result("c2", "package b\n")
	s.reply(model, "b.go is package b.")
	var asked []string
	summarise := func(_ context.Context, req modelcall.Request) (string, error) {
		asked = append(asked, render(req.Input))
		return "a.go was read.", nil
	}
	items, err := Soft(context.Background(), Window{Events: s.events}, int64(len(s.events)), SoftOptions{KeepRecentTokens: 100}, summarise)
	if err != nil {
		t.Fatal(err)
	}
	if len(asked) != 1 || !strings.Contains(asked[0], "old line") || strings.Contains(asked[0], "package b") {
		t.Fatalf("the summary requests were %q; want one, of the a.go exchange and not of the b.go one", asked)
	}
	msgs, err := modelcall.Messages(items)
	if err != nil {
		t.Fatal(err)
	}
	opened := render(msgs)
	for _, want := range []string{"a.go was read.", "Read b.go.", "Reading b.go.", "package b", "b.go is package b."} {
		if !strings.Contains(opened, want) {
			t.Errorf("the next window opens with\n%s\nwant %q in it word for word", opened, want)
		}
	}
	if strings.Contains(opened, "old line") {
		t.Errorf("the next window opens with\n%s\nwant the a.go exchange summarized, not kept", opened)
	}
	coversTo := int64(len(s.events))
	s.reply(model, strings.Repeat("A long answer. ", 40))
	asked = nil
	if _, err := Soft(context.Background(), Window{Events: s.events}, coversTo, SoftOptions{KeepRecentTokens: 100}, summarise); err != nil {
		t.Fatal(err)
	}
	if len(asked) != 1 || !strings.Contains(asked[0], "package b") {
		t.Fatalf("with 150 tokens after the checkpoint, the summary requests were %q; want one holding the b.go exchange too", asked)
	}
}

// A call output the compaction model reads is cut to its first 2,000 characters, and an entry too
// large for a summary request of its own to its share of the budget, each with Oh My Pi's mark of
// how many characters were cut.
func TestSoftCutsLongEntriesAsOhMyPiDoes(t *testing.T) {
	t.Parallel()
	s := &script{t: t}
	s.input("Read the log.")
	c := call("c1", "read", map[string]string{"path": "log.txt"})
	s.reply(model, "Reading.", c)
	s.planned(c)
	s.result("c1", strings.Repeat("x", 5000))
	s.input(strings.Repeat("y", 40000))
	s.reply(model, "Read.")
	var asked []string
	summarise := func(_ context.Context, req modelcall.Request) (string, error) {
		asked = append(asked, render(req.Input))
		return "summary", nil
	}
	if _, err := Soft(context.Background(), Window{Events: s.events}, int64(len(s.events)), SoftOptions{MaxInputTokens: 4000}, summarise); err != nil {
		t.Fatal(err)
	}
	all := strings.Join(asked, "\n")
	if !strings.Contains(all, strings.Repeat("x", 2000)+"\n\n[... 3000 more characters truncated]") || strings.Contains(all, strings.Repeat("x", 2001)) {
		t.Errorf("the summary requests do not hold the output's first 2,000 characters and the mark of 3,000 cut")
	}
	if strings.Contains(all, strings.Repeat("y", 40000)) || !strings.Contains(all, "more characters truncated]") ||
		!strings.Contains(all, strings.Repeat("y", 1024)) {
		t.Errorf("the summary requests hold the 40,000-character input whole, or none of it; want its head and the mark")
	}
}

// A covered conversation larger than one summary request is summarized in parts: every entry
// reaches the compaction model, and each later request updates the summary the one before wrote.
func TestSoftSummarizesAConversationTooLargeForOneRequestInParts(t *testing.T) {
	t.Parallel()
	s := &script{t: t}
	for i := range 6 {
		s.input(fmt.Sprintf("Step %d: %s", i, strings.Repeat("detail ", 60)))
		s.reply(model, fmt.Sprintf("Done with step %d.", i))
	}
	var asked []string
	summarise := func(_ context.Context, req modelcall.Request) (string, error) {
		asked = append(asked, render(req.Input))
		return fmt.Sprintf("summary %d", len(asked)), nil
	}
	items, err := Soft(context.Background(), Window{Events: s.events}, int64(len(s.events)), SoftOptions{MaxInputTokens: 400}, summarise)
	if err != nil {
		t.Fatal(err)
	}
	all := strings.Join(asked, "\n")
	if len(asked) < 2 {
		t.Fatalf("%d summary requests; want the conversation split over several", len(asked))
	}
	for i := range 6 {
		if !strings.Contains(all, fmt.Sprintf("Step %d:", i)) || !strings.Contains(all, fmt.Sprintf("Done with step %d.", i)) {
			t.Errorf("no summary request held step %d", i)
		}
	}
	for i := 1; i < len(asked); i++ {
		if !strings.Contains(asked[i], fmt.Sprintf("summary %d", i)) {
			t.Errorf("summary request %d does not update summary %d:\n%s", i+1, i, asked[i])
		}
	}
	if len(items) == 0 || !strings.HasSuffix(text(items[0].Content), fmt.Sprintf("summary %d", len(asked))) {
		t.Errorf("the window opens with %+v; want the last summary", items)
	}
}

// While the compaction model writes the summary, the request holds its transcript as pieces: the
// window's own strings, and one small buffer of the labels between them. No written-out copy of
// the conversation is held beside the window, and the pieces, one after another, are the
// transcript writeItem writes. Not parallel: it reads the process's live heap.
func TestASummaryRequestHoldsNoCopyOfItsTranscript(t *testing.T) {
	const entries, size = 16, 1 << 20
	conversation := make([]event.Item, entries)
	var want strings.Builder
	want.WriteString("The conversation to summarize:\n\n")
	for i := range conversation {
		conversation[i] = event.Text(event.RoleUser, strings.Repeat(string(rune('a'+i)), size))
		writeItem(&want, conversation[i])
	}
	before := liveHeap()
	var held int64
	var pieces []string
	_, err := summarize(t.Context(), "", conversation, 0, func(_ context.Context, req modelcall.Request) (string, error) {
		held = liveHeap() - before
		pieces = req.Input[0].Blocks[0].Pieces
		return "summary", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	runtime.KeepAlive(conversation)
	if sent := strings.Join(pieces, ""); sent != want.String() {
		t.Fatalf("the request's %d pieces are %d bytes, not the %d-byte transcript", len(pieces), len(sent), want.Len())
	}
	if held > size/8 {
		t.Fatalf("a summary request of %d pieces held %d bytes beside its %d-byte window", len(pieces), held, entries*size)
	}
	t.Logf("a summary request of %d pieces held %d bytes beside its %d-byte window", len(pieces), held, entries*size)
}

func liveHeap() int64 {
	runtime.GC()
	sample := []metrics.Sample{{Name: "/gc/heap/live:bytes"}}
	metrics.Read(sample)
	return int64(sample[0].Value.Uint64())
}

// A window's Bytes is the encoded size of the events it holds, kept as events arrive, through a
// checkpoint that keeps part of the tail and a resume, without decoding anything again.
func TestAWindowCountsTheBytesItHolds(t *testing.T) {
	t.Parallel()
	var w Window
	var sizes []int
	var logged []event.Event
	for i := range 4 {
		ev, err := event.New(event.KindInput, event.AuthorGateway, event.Input{Items: []event.Item{event.Text(event.RoleUser, strings.Repeat("x", 1000*(i+1)))}})
		if err != nil {
			t.Fatal(err)
		}
		ev.Seq = int64(i + 1)
		sizes, logged = append(sizes, len(ev.Body)), append(logged, ev)
		w.Append(ev)
		if want := sum(sizes); w.Bytes() != want {
			t.Fatalf("after %d inputs the window counts %d bytes, want %d", i+1, w.Bytes(), want)
		}
	}
	cp := event.Event{Kind: event.KindCheckpoint, Seq: 5, Body: []byte(`{"method":"soft","covers_to_seq":2,"core_state_version":1,"core_state":null}`)}
	if err := w.Rebase(cp); err != nil {
		t.Fatal(err)
	}
	if want := sum(sizes[2:]); w.Bytes() != want {
		t.Fatalf("after a checkpoint keeping two inputs the window counts %d bytes, want %d", w.Bytes(), want)
	}
	resumed, err := Resume(nil, logged)
	if err != nil {
		t.Fatal(err)
	}
	if want := sum(sizes); resumed.Bytes() != want {
		t.Fatalf("a resumed window counts %d bytes, want %d", resumed.Bytes(), want)
	}
}

func sum(values []int) int {
	n := 0
	for _, v := range values {
		n += v
	}
	return n
}
