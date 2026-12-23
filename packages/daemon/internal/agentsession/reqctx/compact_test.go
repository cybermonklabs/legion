package reqctx

import (
	"context"
	"fmt"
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

// A shake that clears a may_have_run warning keeps its outcome in the placeholder: the model still
// reads that the call may have run.
func TestShakeKeepsAClearedResultsOutcome(t *testing.T) {
	t.Parallel()
	s := &script{t: t}
	s.input("Deploy.")
	c := call("c1", "bash", map[string]string{"command": "deploy"})
	s.reply(model, "Deploying.", c)
	s.planned(c)
	s.add(event.KindToolResult, event.AuthorDriver, event.ToolResult{CallID: "c1", Status: event.StatusMayHaveRun,
		Result: event.TextResult("This call may have run: check its effects before you run it again.", true)})
	s.reply(model, "It may have run.")
	items, err := Shake(Window{Events: s.events}, int64(len(s.events)), ShakeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range items {
		if item.Type == event.ItemFunctionCallOutput {
			if out := text(item.Output); !strings.Contains(out, "cleared") || !strings.Contains(out, string(event.StatusMayHaveRun)) {
				t.Fatalf("the cleared output reads %q; want a placeholder naming %s", out, event.StatusMayHaveRun)
			}
			return
		}
	}
	t.Fatal("the shake's items hold no call output")
}

// A soft compaction keeps the newest exchanges word for word after its summary, up to its tail
// size, and asks the summary only of the conversation before them.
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
	items, err := Soft(context.Background(), Window{Events: s.events}, int64(len(s.events)), SoftOptions{TailTokens: 100}, summarise)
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
