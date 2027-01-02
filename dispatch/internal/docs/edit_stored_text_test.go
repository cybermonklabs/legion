package docs

import (
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/pmdoc"
	"github.com/cybermonklabs/legion/internal/testkit/logtest"
)

const misreadSpelled = "*(***&#120;*y***"

var misreadReplace = model.EditOp{Op: "replace", Find: "Before.", With: misreadSpelled}

func TestAnEditOfARunTheWriterOnceMisspelledIsStoredAsAnUploadOfItIs(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "Before.\n")
	if _, err := joinedApplyOps(service, artifactID, []model.EditOp{misreadReplace}, editingSession, nil); err != nil {
		t.Fatalf("the edit was refused: %v", err)
	}
	stored := documentText(t, service, artifactID)
	if _, _, _, err := pmdoc.ParseWritten(stored, nil); err != nil {
		t.Fatalf("an upload of the stored text %q is refused: %v", stored, err)
	}
	if !strings.Contains(stored, misreadSpelled) {
		t.Errorf("stored %q, want the spelling %q", stored, misreadSpelled)
	}
}

// If this test fails because it is brittle, delete it.
func TestAnEditWhoseTextWouldReadBackOtherwiseIsRefusedAsAnUploadOfItIs(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, markdown, field, reason string
		op                            model.EditOp
	}{
		{"block HTML", "Intro.\n\nfoo <div>x</div> bar\n", "find", "cannot be read back", model.EditOp{Op: "delete", Find: "foo "}},
		{"emptied task", "- [ ] Done\n\nBody.\n", "with", "a task item reads back as a plain list item", model.EditOp{Op: "replace", Find: "Done", With: ""}},
	} {
		for _, conditional := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/conditional=%v", test.name, conditional), func(t *testing.T) {
				service, artifactID := newTestService(t)
				service.settle = time.Hour
				seedServiceText(t, service, artifactID, test.markdown)
				before := documentText(t, service, artifactID)
				if _, _, _, err := pmdoc.ParseWritten(before, nil); err != nil {
					t.Fatalf("the initial text %q is refused as an upload: %v", before, err)
				}
				storedBefore := latestVersionMarkdown(t, service, artifactID)
				var precondition *model.EditPrecondition
				if conditional {
					precondition = liveDocumentToken(t, service, artifactID)
				}
				_, err := joinedApplyOps(service, artifactID, []model.EditOp{test.op}, editingSession, precondition)
				var invalid *ErrInvalidOp
				if !errors.As(err, &invalid) || invalid.Field != test.field || !strings.HasPrefix(err.Error(), "operation 0: ") || !strings.Contains(err.Error(), test.reason) {
					t.Fatalf("the edit returned %v, want operation 0's %s refused with %q", err, test.field, test.reason)
				}
				if after := documentText(t, service, artifactID); after != before {
					t.Fatalf("the refused edit left %q, want %q", after, before)
				}
				if stored := latestVersionMarkdown(t, service, artifactID); stored != storedBefore {
					t.Fatalf("the refused edit stored a version %q, want the version before it, %q", stored, storedBefore)
				}
			})
		}
	}
}

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it swaps the process-wide default logger with logtest.SetDefault.
func TestStoredTextRefusalWarningsMatchTheEditVerdict(t *testing.T) {
	for _, test := range []struct {
		name, reason string
		op           model.EditOp
		damaged      bool
		warnings     int
	}{
		{"accepted beside old HTML", "", model.EditOp{Op: "replace", Find: "Body.", With: "Changed."}, true, 0},
		{"direct refusal", "cannot be read back", model.EditOp{Op: "delete", Find: "foo "}, false, 1},
		{"recursive refusal", "a task item reads back as a plain list item", model.EditOp{Op: "replace", Find: "Done", With: ""}, true, 1},
	} {
		for _, conditional := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/conditional=%v", test.name, conditional), func(t *testing.T) {
				_, serviceLogger := testLogger(slog.LevelWarn)
				service, artifactID := newTestServiceTo(t, serviceLogger)
				service.settle = time.Hour
				seedServiceText(t, service, artifactID, "Intro.\n\nfoo <div>x</div> bar\n\nBody.\n\n- [ ] Done\n")
				if test.damaged {
					editLiveTree(t, service, artifactID, deleteRun("foo "))
				}
				before := documentText(t, service, artifactID)
				var precondition *model.EditPrecondition
				if conditional {
					precondition = liveDocumentToken(t, service, artifactID)
				}
				defaults, logger := testLogger(slog.LevelWarn)
				logtest.SetDefault(t, logger.Handler())
				outcome, err := joinedApplyOps(service, artifactID, []model.EditOp{test.op}, editingSession, precondition)
				if test.warnings == 0 {
					if err != nil || !outcome.Changed {
						t.Fatalf("the accepted edit returned outcome=%+v error=%v", outcome, err)
					}
					if got := documentText(t, service, artifactID); got != strings.Replace(before, "Body.", "Changed.", 1) {
						t.Fatalf("the accepted edit stored %q, want only Body. changed", got)
					}
				} else {
					var invalid *ErrInvalidOp
					if !errors.As(err, &invalid) || !strings.Contains(err.Error(), test.reason) {
						t.Fatalf("the refused edit returned %v, want INVALID_OP with %q", err, test.reason)
					}
					if got := documentText(t, service, artifactID); got != before {
						t.Fatalf("the refused edit left %q, want %q", got, before)
					}
				}
				lines := defaults.Lines("pmdoc: refused a write whose markdown")
				if got := strings.Count(lines, "\n"); got != test.warnings {
					t.Fatalf("the pmdoc logger emitted %d refusal warnings, want %d: %s", got, test.warnings, lines)
				}
			})
		}
	}
}

const excusedBlockMessage = "dispatch: the stored-text check excused a block that already read back otherwise before the write"

// If this test fails because it is brittle, delete it.
func TestAnEditBesideABlockThatAlreadyReadsBackOtherwiseIsStoredAndLogsTheBlock(t *testing.T) {
	t.Parallel()
	logs, logger := testLogger(slog.LevelWarn)
	service, artifactID := newTestServiceTo(t, logger)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "- Body.\n- two\n")
	misread := browserSpreadsSecondItem(t, service, artifactID)
	if _, err := joinedApplyOps(service, artifactID, []model.EditOp{{Op: "replace", Find: "Body.", With: "Changed."}}, editingSession, nil); err != nil {
		t.Fatalf("the edit beside the old misread was refused: %v", err)
	}
	lines := logs.Lines(excusedBlockMessage)
	want := fmt.Sprintf("room=%s block=%s difference=\"list_item spread\"", artifactID, misread)
	if strings.Count(lines, excusedBlockMessage) != 1 || !strings.Contains(lines, want) || strings.Contains(lines, "Body.") || strings.Contains(lines, "Changed.") || strings.Contains(lines, "two") {
		t.Fatalf("the stale block's warning = %q, want one text-free warning with %s", lines, want)
	}
	if got := documentText(t, service, artifactID); got != "- Changed.\n- two\n" {
		t.Fatalf("the stored edit = %q, want the changed first item and unchanged second item", got)
	}
	if spread := liveTree(t, service, artifactID).Children[0].Children[1].Attrs.Core.(pmdoc.ListItemAttrs).Spread; spread != pmdoc.Some(true) {
		t.Fatalf("the untouched sibling's spread = %v, want true", spread)
	}
}

func TestAnEditThatRemovesAnOldUnreadableBlockBesideAStaleSpreadIsStored(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name   string
		damage []func(*pmdoc.Node) *pmdoc.Node
	}{
		{"the only refused block", []func(*pmdoc.Node) *pmdoc.Node{deleteRun("foo ")}},
		{"one of two refused blocks", []func(*pmdoc.Node) *pmdoc.Node{deleteRun("foo "), deleteRun("qux ")}},
	} {
		for _, conditional := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/conditional=%v", test.name, conditional), func(t *testing.T) {
				service, artifactID := newTestService(t)
				service.settle = time.Hour
				seedServiceText(t, service, artifactID, "- Body.\n- two\n\nfoo <div>x</div> bar\n\nqux <p>y</p> end\n")
				browserSpreadsSecondItem(t, service, artifactID)
				for _, damage := range test.damage {
					editLiveTree(t, service, artifactID, damage)
				}
				before := documentText(t, service, artifactID)
				if _, _, _, err := pmdoc.ParseWritten(before, nil); err == nil {
					t.Fatalf("the browser's text %q has no refused block", before)
				}
				tree := liveTree(t, service, artifactID)
				var precondition *model.EditPrecondition
				if conditional {
					token, err := nodeToken(tree)
					if err != nil {
						t.Fatal(err)
					}
					precondition = &model.EditPrecondition{Document: token}
				}
				if _, err := joinedApplyOps(service, artifactID, []model.EditOp{{Op: "delete", Block: tree.Children[1].ID()}}, editingSession, precondition); err != nil {
					t.Fatalf("the delete of the old unreadable block returned %v, want it stored", err)
				}
				want := strings.Replace(before, "<div>x</div> bar\n\n", "", 1)
				if got := documentText(t, service, artifactID); want == before || got != want {
					t.Fatalf("the delete stored %q, want %q", got, want)
				}
			})
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestARefusedEditLogsNoBlockItsCheckExcused(t *testing.T) {
	t.Parallel()
	logs, logger := testLogger(slog.LevelWarn)
	service, artifactID := newTestServiceTo(t, logger)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "- Body.\n- two\n\nBetween.\n\n- [ ] Done\n")
	browserSpreadsSecondItem(t, service, artifactID)
	if _, err := joinedApplyOps(service, artifactID, []model.EditOp{{Op: "replace", Find: "Body.", With: "Changed."}}, editingSession, nil); err != nil {
		t.Fatal(err)
	}
	before := logs.Lines(excusedBlockMessage)
	if strings.Count(before, excusedBlockMessage) != 1 {
		t.Fatalf("the accepted edit's excused-block log = %q, want one line", before)
	}
	_, err := joinedApplyOps(service, artifactID, []model.EditOp{{Op: "replace", Find: "Done", With: ""}}, editingSession, nil)
	var invalid *ErrInvalidOp
	if !errors.As(err, &invalid) || !strings.Contains(err.Error(), "a task item reads back as a plain list item") {
		t.Fatalf("the emptied task returned %v, want its stored-text refusal", err)
	}
	if after := logs.Lines(excusedBlockMessage); after != before {
		t.Fatalf("a refused batch logged an excused block: before %q, after %q", before, after)
	}
}

// If this test fails because it is brittle, delete it.
func TestExcusedBlockWarningsStayWithinEightLines(t *testing.T) {
	t.Parallel()
	for _, count := range []int{0, 1, 8, 9, 32} {
		t.Run(fmt.Sprintf("blocks=%d", count), func(t *testing.T) {
			logs, logger := testLogger(slog.LevelWarn)
			service := &Service{logger: logger}
			excused := make([]pmdoc.StoredMisread, count)
			for index := range excused {
				excused[index] = pmdoc.StoredMisread{Block: fmt.Sprintf("block-%d", index), Kind: "list_item spread"}
			}
			service.logExcusedBlocks("room-for-log-test", excused)
			output := logs.String()
			if got, want := strings.Count(output, "\n"), min(count, 8); got != want {
				t.Fatalf("%d excused blocks logged %d lines, want %d: %s", count, got, want, output)
			}
			if count > 8 && !strings.Contains(output, fmt.Sprintf("room=room-for-log-test excused=%d logged=7", count)) {
				t.Fatalf("the bounded warning lacks the total and logged counts: %s", output)
			}
		})
	}
}

func browserSpreadsSecondItem(t *testing.T, service *Service, artifactID string) string {
	t.Helper()
	var id string
	editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
		item := tree.Children[0].Children[1]
		id = item.ID()
		attrs := item.Attrs.Core.(pmdoc.ListItemAttrs)
		attrs.Spread = pmdoc.Some(true)
		item.Attrs.Core = attrs
		return tree
	})
	return id
}

func parsedWithIDs(t *testing.T, markdown string) *pmdoc.Node {
	t.Helper()
	tree, err := parseInput(markdown)
	if err != nil {
		t.Fatal(err)
	}
	pmdoc.EnsureBlockIDs(tree)
	return tree
}

func TestABatchBehindParagraphsWithNothingToWriteStoresWhatTheReadOfTheWholeTextDoes(t *testing.T) {
	t.Parallel()
	lineBreak := func() *pmdoc.Node {
		return &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{{Type: "hardbreak"}}}
	}
	emptyText := func() *pmdoc.Node {
		return &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text"}, {Type: "hardbreak"}}}
	}
	type blockNamed func(kind, text string) string
	move := func(block, after string) model.EditOp {
		return model.EditOp{Op: "move", Block: block, After: "block:" + after}
	}
	insertAfterOne := func(blockNamed) []model.EditOp {
		return []model.EditOp{{Op: "insert", After: "one", Markdown: "Added."}}
	}
	outOfAListAndBack := func(named blockNamed) []model.EditOp {
		return []model.EditOp{move(named("list_item", "b"), named("list_item", "c")), move(named("list_item", "b"), named("list_item", "a"))}
	}
	const between, spaced = "Before.\n\nBetween.\n\n- one\n- two\n\n", "Before.\n\nBetween.\n\n- a\n\n- b\n\nMid.\n\n- c\n- d\n\n"
	for _, test := range []struct {
		name, markdown string
		count          int
		unwritten      func() *pmdoc.Node
		ops            func(blockNamed) []model.EditOp
		want           string
	}{
		{"an insert into an item", between, 0, lineBreak, insertAfterOne, "\n- one\n\n  Added.\n"},
		{"the same behind one", between, 1, lineBreak, insertAfterOne, "\n- one\n\n  Added.\n"},
		{"the same behind nine", between, 9, lineBreak, insertAfterOne, ""},
		{"the same behind nine of an empty text and a line break", between, 9, emptyText, insertAfterOne, ""},
		{"the same with nothing between them and the list", "Before.\n\n- one\n- two\n\n", 9, lineBreak, insertAfterOne, ""},
		{"an item moved out of a list and back", spaced, 0, lineBreak, outOfAListAndBack, "\n- a\n- b\n"},
		{"the same behind nine", spaced, 9, lineBreak, outOfAListAndBack, "\n- a\n\n- b\n"},
		{"the same behind nine of an empty text and a line break", spaced, 9, emptyText, outOfAListAndBack, "\n- a\n\n- b\n"},
		{
			"an item moved out of a list, then an insert into another", "Before.\n\n- x\n- y\n\nBetween.\n\n- a\n\n- b\n\nMid.\n\n- c\n\n", 9, lineBreak,
			func(named blockNamed) []model.EditOp {
				return []model.EditOp{move(named("list_item", "b"), named("list_item", "c")), {Op: "insert", After: "x", Markdown: "Added."}}
			},
			"\n- x\n\n  Added.\n",
		},
		{
			"a paragraph moved into an item and out, then a list into it", "Before.\n\nM\n\n- a\n\nX\n\nMid.\n\n- s\n\n", 9, lineBreak,
			func(named blockNamed) []model.EditOp {
				x, item := named("paragraph", "X"), named("paragraph", "a")
				return []model.EditOp{move(x, item), {Op: "move", Block: x, Before: "block:" + named("paragraph", "M")}, move(named("bullet_list", "s"), item)}
			},
			"\n- a\n  - s\n",
		},
		{
			"a paragraph moved into an item that holds a list and out", "Before.\n\nM\n\n- a\n  - s\n\nX\n\nMid.\n\n", 9, lineBreak,
			func(named blockNamed) []model.EditOp {
				x := named("paragraph", "X")
				return []model.EditOp{move(x, named("paragraph", "a")), {Op: "move", Block: x, Before: "block:" + named("paragraph", "Mid.")}}
			},
			"\n- a\n  - s\n\nX\n",
		},
		{
			"a paragraph added to an item after another item has lost one", "Before.\n\n- One.\n\n  Two.\n- Three.\n\n", 0, lineBreak,
			func(named blockNamed) []model.EditOp {
				return []model.EditOp{{Op: "delete", Block: named("paragraph", "Two.")}, {Op: "insert", After: "Three.", Markdown: "Added."}}
			},
			"\n- Three.\n\n  Added.\n",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			tree := parsedWithIDs(t, test.markdown+strings.Repeat("A paragraph that no operation names.\n\n", 20))
			for range test.count {
				tree.Children = slices.Insert(tree.Children, 1, test.unwritten())
			}
			pmdoc.EnsureBlockIDs(tree)
			valid, err := pmdoc.ValidateDocument(tree, "test")
			if err != nil {
				t.Fatal(err)
			}
			start := validatedBatchTree(valid)
			if start.rendered = renderingThatReadsBack(t, valid); start.rendered == nil || !start.rendered.Layout.Reading().Known() {
				t.Fatal("the document does not read back as itself")
			}
			ops := test.ops(func(kind, text string) string {
				id := ""
				pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
					if node.Type == kind && pmdoc.TextContent(node) == text {
						id = node.ID()
					}
					return true
				})
				if id == "" {
					t.Fatalf("the document has no %s %q", kind, text)
				}
				return id
			})
			stored := func(start *batchTree) (string, error) {
				batch, err := runBatch(start, ops, nil, blockReadBacks{}, notInTransaction)
				if err != nil {
					return "", err
				}
				if batch, err = settleBatchTree(batch); err != nil {
					t.Fatal(err)
				}
				text, err := pmdoc.Render(batch.tree)
				if err != nil {
					t.Fatal(err)
				}
				return text, nil
			}

			byBlocks, blocksErr := stored(start)
			whole, wholeErr := stored(validatedBatchTree(valid))

			if fmt.Sprint(blocksErr) != fmt.Sprint(wholeErr) || byBlocks != whole {
				t.Errorf("read by its blocks, the batch answers %v and stores\n%s\nread whole, it answers %v and stores\n%s", blocksErr, byBlocks, wholeErr, whole)
			}
			if test.want == "" && (wholeErr == nil || !strings.Contains(wholeErr.Error(), pmdoc.ErrMisreadRendering.Error())) {
				t.Errorf("the batch answers %v, want that the text reads back otherwise", wholeErr)
			}
			if test.want != "" && (wholeErr != nil || !strings.Contains(whole, test.want)) {
				t.Errorf("the batch answers %v and stores\n%s\nwant in it\n%s", wholeErr, whole, test.want)
			}
		})
	}
}
