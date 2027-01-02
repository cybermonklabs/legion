package agentrun

import (
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/cybermonklabs/legion/packages/daemon/internal/agentrun/journal"
)

func TestPartOfARowThatAMessageIs(t *testing.T) {
	t.Parallel()
	kept, err := journal.Open(t.TempDir(), time.Now)
	if err != nil {
		t.Fatal(err)
	}
	if err := kept.SetConversation(journal.Conversation{ID: "c-1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := kept.BeginTurn(journal.KindWork, "", "", 0, false, true); err != nil {
		t.Fatal(err)
	}
	two, err := kept.Steer("m-2", "person:ana@example.com", 2, nil)
	if err != nil {
		t.Fatal(err)
	}
	three, err := kept.Steer("m-3", "person:ben@example.com", 3, nil)
	if err != nil {
		t.Fatal(err)
	}
	r := &runner{journal: kept, program: empty{}}
	of := func(block, blocks int) written {
		return written{part: part{Message: "row", Block: block}, Blocks: blocks}
	}
	for name, tc := range map[string]struct {
		shown  Shown
		blocks int
		want   written
	}{
		"a message alone in its row":          {Shown{ID: two, Blocks: 2}, 0, of(0, 0)},
		"after a text of the launcher":        {Shown{ID: two, Blocks: 3}, 0, of(1, 0)},
		"before another message":              {Shown{ID: two, Blocks: 5, After: []string{three}}, 0, of(0, 2)},
		"between a text and two messages":     {Shown{ID: two, Blocks: 9, After: []string{three, three}}, 0, of(1, 2)},
		"before a message that nobody knows":  {Shown{ID: two, Blocks: 5, After: []string{"unknown"}}, 0, written{}},
		"in a row that is too short for it":   {Shown{ID: two, Blocks: 1}, 0, written{}},
		"in a row that is too short for both": {Shown{ID: two, Blocks: 4, After: []string{three}}, 0, written{}},
		"a prompt of the launcher":            {Shown{ID: "turn", Blocks: 4}, 1, of(3, 0)},
		"one of unknown size":                 {Shown{ID: "turn", Blocks: 4}, 0, written{}},
		"one of unknown size before another":  {Shown{ID: "turn", Blocks: 4, After: []string{two}}, 0, written{}},
	} {
		tc.shown.Message = "row"
		if got := r.partOf(tc.shown, make([]acp.ContentBlock, tc.blocks)); got != tc.want {
			t.Errorf("%s: %+v, want %+v", name, got, tc.want)
		}
	}
}

func TestABlockAfterAMessageIsNotOfIt(t *testing.T) {
	t.Parallel()
	r := &runner{writers: make(map[part]written), saved: make(map[string]bool)}
	r.remember(written{part: part{Message: "row", Block: 1}, Blocks: 2, Delivery: "m-2"})
	for block, want := range []string{"", "m-2", "m-2", ""} {
		if got := r.wrote(part{Message: "row", Block: block}).Delivery; got != want {
			t.Errorf("the block %d is of the message %q, want %q", block, got, want)
		}
	}
}
