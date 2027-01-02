//go:build testhooks

package pmdoc

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
)

func TestTheRendererWritesTheMarkdownOfTheRecordedRulesTests(t *testing.T) {
	t.Parallel()
	for _, markdown := range []string{
		"The quick brown fox.\n",
		"A **XB**\n",
		"Intro, edited.\n\n[![x](i.png \"t\")](https://u.com \"lt\") tail\n",
		"Intro, edited.\n\n![x](i.png \"t\") tail\n",
		"![x](i.png) tail\n",
		"![x](i.png \"t\") and ![y](j.png) and [text](https://v.com \"vt\")\n\n> - ![](k.png)\n",
		"[![x](i.png \"t\")](https://u.com \"lt\") and ![y](j.png) and [text](https://v.com \"vt\")\n\n> - [![](k.png)](dispatch://KEY-1)\n",
		"| ax | b | c |\n| --- | :---: | ---: |\n| dy | e | f |\n\n```\ncodez\n```\n\n![alt2](src.png) [![x](i.png \"t\")](https://u.com \"lt\") tail\n",
		":::ask{#ask-1 urgency=\"med\" multiple=\"false\"}\nWhich one?\n:::\n",
		":::ask{#ask-1 urgency=\"med\" multiple=\"false\" state=\"answered\" selected=\"[&#x22;REST&#x22;]\"}\nQuestion?\n:::\n",
		":::ask{#ask-1 urgency=\"med\" multiple=\"false\" state=\"answered\" answered_by=\"alice\" answered_at=\"2026-09-12T13:20:00Z\" selected=\"[&#x22;Ship&#x22;]\" answer=\"Ship it.\"}\nQuestion?\n:::\n",
	} {
		if rendered, err := Render(recorded(t, markdown)); err != nil || rendered != markdown {
			t.Errorf("Render of the blocks of %q = %q, %v", markdown, rendered, err)
		}
	}
}

func TestACalloutWithoutKindAndTitleIsWrittenWithTheirDefaults(t *testing.T) {
	t.Parallel()
	const want = ":::callout{#callout-1 kind=\"note\" title=\"\"}\nBody.\n:::\n"
	if rendered, err := Render(calloutWithoutKindAndTitle()); err != nil || rendered != want {
		t.Fatalf("render a callout without kind and title = %q, %v; want %q", rendered, err, want)
	}
}

func TestTheRendererDrawsTheTablesThatShareOneSpanBudget(t *testing.T) {
	t.Parallel()
	for name, tables := range tablesSharingOneSpanBudget() {
		markdown, err := Render(tables.doc)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		spanned, wide, unspanned := strings.Index(markdown, "| Owner |  | Due | Notes |"), strings.Index(markdown, "| Wide |"), strings.Index(markdown, "| Owner | Due | Notes |")
		if spanned < 0 || wide < spanned || unspanned < wide {
			t.Errorf("%s: the renderer draws the tables at %d, %d and %d of %.300q, want the first with Owner's second column, then the spending table, then the last without it", name, spanned, wide, unspanned, markdown)
		}
	}
}

func TestAHeadingLevelTheEditorCannotHoldReadsBackAsAHeading(t *testing.T) {
	t.Parallel()
	for _, level := range levelsTheEditorCannotHold {
		tree, err := yjsTreeOf(t, "heading", map[string]any{"level": level})
		if err != nil {
			continue
		}
		markdown, err := Render(tree)
		if err != nil {
			t.Errorf("render a heading whose Yjs level is %v: %v", level, err)
			continue
		}
		if got := parsedDoc(t, markdown).Children[0].Type; got != "heading" {
			t.Errorf("a heading whose Yjs level is %v renders %q, which reads back as a %s", level, markdown, got)
		}
	}
}

func TestMarksCoveringGivesEachOfTwoMarksOfOneTypeOnOneRun(t *testing.T) {
	t.Parallel()
	for name, doc := range twoCommentsOnOneRun() {
		covering, spans := MarksCovering(doc, Range{From: 7, To: 12})
		if len(covering) != 2 || !containsSameMark(covering, bobsComment) || !containsSameMark(covering, alicesComment) || len(spans) != 0 {
			t.Errorf("%s: MarksCovering(brown) = %v, %v, want both comments and no span", name, covering, spans)
		}
	}
}

func TestTheReaderRefusesAnIssueAttributeThatNamesNoOneIssue(t *testing.T) {
	t.Parallel()
	for _, value := range valuesNamingNoOneIssue {
		if value, ok := value.(string); ok {
			if _, err := Parse(":::plan_task{#child issue=\"" + value + "\"}\nBuild.\n:::\n"); err == nil {
				t.Errorf("read invalid issue %q", value)
			}
		}
	}
}

func TestATreeAtTheDepthBoundRenders(t *testing.T) {
	t.Parallel()
	if _, err := Render(quotesAroundText(expectedMaxTreeDepth)); err != nil {
		t.Fatalf("render a tree %d deep: %v", expectedMaxTreeDepth, err)
	}
}

func TestAStoredRenderingNamesAnEnumValueThisBuildDoesNotListByItsAttribute(t *testing.T) {
	t.Parallel()
	const address = "person-7@example.com"
	_, err := ParseRendering(":::callout{#b1 kind=\"" + address + "\" title=\"T\"}\nBody.\n:::\n")
	if !errors.Is(err, ErrUnknownElement) || !strings.Contains(err.Error(), address) {
		t.Fatalf("read = %v, want ErrUnknownElement quoting the value", err)
	}
	if got, want := UnknownElements(err), []string{"callout kind value"}; !slices.Equal(got, want) {
		t.Fatalf("UnknownElements(%v) = %q, want %q", err, got, want)
	}
}

func TestTheReaderNamesATypedBlocksUndeclaredAttributesSorted(t *testing.T) {
	t.Parallel()
	const want = `outside Proof schema: typed block "callout" does not declare attributes "bar", "foo"`
	markdown := ":::callout{#block-1 kind=\"note\" title=\"T\" foo=\"x\" bar=\"y\"}\nBody.\n:::\n"
	for range 100 {
		if _, err := Parse(markdown); err == nil || err.Error() != want {
			t.Fatalf("Parse(%q) = %v, want %q", markdown, err, want)
		}
	}
}

func TestARenderedTaskWithoutTextCountsAsNoTask(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		doc  *Node
		want TaskProgress
	}{
		"empty items":                     {emptyTasks(), TaskProgress{Done: 0, Total: 1}},
		"an emptied item holding blocks": {emptiedTaskHoldingBlocks(), TaskProgress{Done: 1, Total: 3}},
	} {
		markdown, err := Render(test.doc)
		if err != nil {
			t.Fatalf("%s: render: %v", name, err)
		}
		if got := CountTasks(parsedDoc(t, markdown)); got != test.want {
			t.Errorf("%s: CountTasks of the rendering %q = %+v, want %+v", name, markdown, got, test.want)
		}
		if got, err := CountTasksMarkdown(markdown); err != nil || got != test.want {
			t.Errorf("%s: CountTasksMarkdown(%q) = %+v, %v, want %+v", name, markdown, got, err, test.want)
		}
	}
}

func TestTheReaderCountsTheTasksOfEachTaskForm(t *testing.T) {
	t.Parallel()
	for _, fx := range slices.Concat(loadFixtures(t), loadTaskFormNear(t)) {
		doc, err := Parse(fx.Markdown)
		if taskFormNearRefusesHTML(fx.Name) {
			if !errors.Is(err, ErrBlockHTML) {
				t.Errorf("%s: Parse = %v, want the near fixture's ErrBlockHTML", fx.Name, err)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", fx.Name, err)
			continue
		}
		fromTree := CountTasks(doc)
		if got, err := CountTasksMarkdown(fx.Markdown); err != nil || got != fromTree {
			t.Errorf("%s: CountTasksMarkdown = %+v, %v; CountTasks = %+v", fx.Name, got, err, fromTree)
		}
	}
}

func TestATreeWithAnchorMarksRendersAsTheTreeWithout(t *testing.T) {
	t.Parallel()
	tree := recorded(t, markdownForAnchorMarks)
	markdown, offsets, layout, err := RenderWithLayout(tree)
	if err != nil {
		t.Fatal(err)
	}
	for _, markType := range []string{"proofComment", "dispatchAsk", "proofSuggestion"} {
		gotMarkdown, gotOffsets, gotLayout, err := RenderWithLayout(withAnchorMarks(tree, markType))
		if err != nil {
			t.Fatal(err)
		}
		if gotMarkdown != markdown || !reflect.DeepEqual(gotOffsets, offsets) || !reflect.DeepEqual(gotLayout, layout) {
			t.Errorf("with a %s in each text, the tree renders as %q with the offsets %v and the layout %+v, want %q, %v and %+v", markType, gotMarkdown, gotOffsets, gotLayout, markdown, offsets, layout)
		}
	}
}

func TestStripAnchorMarksSharesNothingWithTheTreeThatARenderingReads(t *testing.T) {
	t.Parallel()
	doc := stripSampleDoc()
	doc.Children[0].Attrs.carried = carriedAttrs{"note": "node"}
	doc.Children[1].Children[3].Marks[0].Attrs.carried = carriedAttrs{"note": "mark"}
	if shared := sharedWith(StripAnchorMarks(doc), asWritten(doc)); shared != "" {
		t.Errorf("StripAnchorMarks' tree shares %s with the tree its rendering reads", shared)
	}
}

func TestAChangedTypedTextIsNoUnchangedUploadedBlock(t *testing.T) {
	t.Parallel()
	for _, row := range changedTypedUploads() {
		live := typedUploadTree(t, "X", row.nodes)
		written, _, _, err := ParseWritten("first\n\n"+row.upload+"\n\nlast\n", live)
		if err != nil {
			t.Fatalf("%s: %v", row.name, err)
		}
		if UnchangedUploadedBlock(written.Children[1], live.Children[1]) {
			t.Errorf("%s: UnchangedUploadedBlock = true for the changed paragraph, want false", row.name)
		}
	}
}

func rendered(t *testing.T, markdown string) string {
	t.Helper()
	return mustRender(t, parsedDoc(t, markdown))
}

func TestHoldsWaitingOpenerFindsAnOpenerInEachRendering(t *testing.T) {
	forEachWaitingSchema(t, func(t *testing.T, rows []waitingRow) {
		for _, test := range rows {
			if written := rendered(t, test.markdown); HoldsWaitingOpener(written) != test.holdsWaiting {
				t.Errorf("%s: HoldsWaitingOpener of the rendering %q = %t, want %t", test.name, written, !test.holdsWaiting, test.holdsWaiting)
			}
		}
	})
}

func TestWaitingOpenersFindTheBlockInItsRendering(t *testing.T) {
	requireWaitingOpenersFindTheBlock(t, rendered)
}

func TestMinutesAttributeIsWrittenInMarkdownAsAPlainCount(t *testing.T) {
	block := func(duration string) string {
		return ":::timed{#timed-1" + duration + "}\nBody.\n:::\n"
	}
	useTestBlockSchema(t, minutesTestSchema(nil))
	corpus := minutesTestCorpus(t)
	for _, row := range corpus.Valid {
		tree := parsedDoc(t, block(" duration=\""+row.Written+"\""))
		if got := tree.Children[0].Attrs.Block["duration"]; got != row.Minutes {
			t.Errorf("parsed duration = %v (%T), want %v", got, got, row.Minutes)
		}
		want := block(fmt.Sprintf(" duration=\"%.0f\"", row.Minutes))
		for _, stored := range []*Node{tree, timedBlock(row.Minutes)} {
			if written := mustRender(t, stored); written != want || !parsedDoc(t, written).Equal(tree) {
				t.Errorf("canonical minutes = %q, want %q, which reads as %v", written, want, row.Minutes)
			}
		}
	}
	for _, raw := range corpus.Invalid {
		if _, err := Parse(block(" duration=\"" + escapeDirectiveAttribute(raw) + "\"")); !errors.Is(err, ErrSchema) || !strings.Contains(err.Error(), "duration") {
			t.Errorf("markdown duration %q = %v; want ErrSchema naming duration", raw, err)
		}
	}
	omitted := parsedDoc(t, block(""))
	if got, held := omitted.Children[0].Attrs.Block["duration"]; held {
		t.Errorf("omitted duration with no default = %v (%T), want absent", got, got)
	}
	if written := mustRender(t, omitted); strings.Contains(written, "duration=") {
		t.Errorf("omitted duration rendered as %q", written)
	}
	for _, value := range []float64{1, 45, contracts.MinutesAttributeMax} {
		t.Run(fmt.Sprintf("default_%.0f", value), func(t *testing.T) {
			useTestBlockSchema(t, minutesTestSchema(value))
			tree := parsedDoc(t, block(""))
			if got := tree.Children[0].Attrs.Block["duration"]; got != value {
				t.Fatalf("numeric default = %v (%T), want %v", got, got, value)
			}
			if !parsedDoc(t, mustRender(t, tree)).Equal(tree) {
				t.Fatal("numeric default round trip lost the default")
			}
			explicit := block(" duration=\"1\"")
			if written := mustRender(t, parsedDoc(t, explicit)); written != explicit {
				t.Fatalf("explicit 1 rendered as %q, want %q", written, explicit)
			}
		})
	}
}

func TestABlockPointerAttributeIsWrittenInMarkdown(t *testing.T) {
	useTestBlockSchema(t, blockPointerTestSchema(nil))
	for _, pointers := range [][]string{{pointerToRequirement, pointerToHandbook}, {}} {
		markdown := ":::claim{#c1 serves=\"" + strings.Join(pointers, " ") + "\"}\nIt holds.\n:::\n"
		if tree := parsedDoc(t, markdown); !tree.Equal(claimServing(pointers...)) {
			t.Errorf("%q reads as %s, want %s", markdown, described(tree), described(claimServing(pointers...)))
		}
		if written := mustRender(t, claimServing(pointers...)); written != markdown {
			t.Errorf("render = %q, want %q", written, markdown)
		}
	}
	_, err := Parse(":::claim{#c1 serves=\"" + malformedPointer + "\"}\nIt holds.\n:::\n")
	if !errors.Is(err, ErrSchema) || !strings.Contains(err.Error(), `"serves"`) || !strings.Contains(err.Error(), malformedPointer) {
		t.Fatalf("parse a malformed pointer = %v, want a schema refusal naming serves and %s", err, malformedPointer)
	}
}

func TestTheDisplayReadsEncodingFillsBackAndDecodes(t *testing.T) {
	t.Parallel()
	for _, path := range displayEncodingCorpus(t) {
		markdown, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for name, mode := range map[string]DisplayMode{"latest": DisplayLatest, "version": DisplayVersion} {
			t.Run(filepath.Base(path)+"/"+name, func(t *testing.T) {
				t.Parallel()
				tree := ReadForDisplay(string(markdown), mode)
				requireDisplayEncodingFillsBack(t, tree)
				requireDecodesToItsDisplayTree(t, tree)
			})
		}
	}
}

func TestTheDisplayReadOfAnImageHasItsWire(t *testing.T) {
	t.Parallel()
	for _, test := range imageDisplayWires {
		for _, mode := range []DisplayMode{DisplayLatest, DisplayVersion} {
			encoded, err := json.Marshal(ReadForDisplay(test.markdown, mode).toDisplayJSON())
			if err != nil {
				t.Fatal(err)
			}
			if string(encoded) != test.want {
				t.Errorf("the display wire of %q in mode %d is\n\t%s\nwant\n\t%s", test.markdown, mode, encoded, test.want)
			}
		}
		if wire := DisplayJSONWithout(test.markdown, DisplayLatest, nil); string(wire) != test.want {
			t.Errorf("DisplayJSONWithout(%q) = %s, want %s", test.markdown, wire, test.want)
		}
	}
}

func TestTheRemovalOfAnEditIsTheOneWhoseUncoveredBlocksAreAsked(t *testing.T) {
	t.Parallel()
	for _, test := range uncoveredRows() {
		doc := recorded(t, test.markdown)
		valid := validOf(t, doc)
		var removed []int
		var err error
		if test.block != "" {
			removed, err = valid.BlockRemoval(blocksByName(doc)[test.block], nil)
		} else {
			var r Range
			if r, err = FindQuote(doc, test.find, nil); err != nil {
				t.Fatal(err)
			}
			removed, err = valid.TextblockRemoval(r)
		}
		if err != nil || !slices.Equal(removed, test.removed) {
			t.Errorf("%s: the edit removes %v (%v), want %v", test.name, removed, err, test.removed)
		}
	}
}

func TestAZeroValidDocumentRendersAsANilTree(t *testing.T) {
	t.Parallel()
	const want = "outside Proof schema: Render wants a doc, got nil"
	gotMarkdown, gotOffsets, gotErr := (ValidDocument{}).RenderWithBlockOffsets()
	markdown, offsets, err := RenderWithBlockOffsets(nil)
	if err == nil || err.Error() != want || !errors.Is(gotErr, ErrSchema) || errors.Is(gotErr, ErrPanic) || gotErr.Error() != want {
		t.Fatalf("RenderWithBlockOffsets of no tree = %v, and of the zero ValidDocument %v, want %q as ErrSchema alone", err, gotErr, want)
	}
	if gotMarkdown != markdown || !reflect.DeepEqual(gotOffsets, offsets) {
		t.Fatalf("the zero ValidDocument renders %q and %v, want %q and %v", gotMarkdown, gotOffsets, markdown, offsets)
	}
}

func TestAnEditOfTheZeroValidDocumentWantsADocument(t *testing.T) {
	t.Parallel()
	zero := ValidDocument{}
	for name, got := range map[string]func() error{
		"BlockIndexes":    func() error { _, _, err := zero.BlockIndexes(Range{}); return err },
		"BlockBoundary":   func() error { _, err := zero.BlockBoundary(Range{}, true); return err },
		"DeleteBlock":     func() error { _, err := zero.DeleteBlock("b"); return err },
		"DeleteTextblock": func() error { _, _, err := zero.DeleteTextblock(Range{}); return err },
		"InsertTableRows": func() error {
			_, _, err := zero.InsertTableRows(Range{}, "| a |", true, nil, NewWriteBudget())
			return err
		},
	} {
		if diff := sameAnswer(nil, nil, wantsDocument(name), got()); diff != "" {
			t.Errorf("the zero ValidDocument's %s %s", name, diff)
		}
	}
	if _, err := zero.Splice(Range{}, &Node{Type: "doc"}); err == nil || !isSchemaRefusal(err, "invalid splice") {
		t.Errorf("the zero ValidDocument's Splice = %v, want the invalid-splice refusal", err)
	}
	if out, cut, err := zero.SpliceCut(Range{}, &Node{Type: "doc"}); out != nil || cut != (CutRows{}) || !isSchemaRefusal(err, "invalid splice") {
		t.Errorf("the zero ValidDocument's SpliceCut = %v, %v, %v, want no tree or rows and the invalid-splice refusal", out, cut, err)
	}
}

func TestTheMatchOfRecordedBlocksIsTheReadersCarry(t *testing.T) {
	t.Parallel()
	for _, row := range standInRows {
		t.Run(row.name, func(t *testing.T) {
			for _, budget := range []int{alignBudget, 0} {
				live := recorded(t, row.live)
				next, read := recordedWithoutIDs(t, row.upload), recordedWithoutIDs(t, row.upload)
				got := matched(t, next, live, budget)
				want, err := carryBlockIDsWithin(read, live, writtenBlockIDs(read), budget)
				if err != nil {
					t.Fatal(err)
				}
				if !next.EqualWithBlockIDs(read) {
					t.Errorf("at budget %d, the match gives %s, and the reader's carry %s", budget, described(next), described(read))
				}
				if got, want := alignStandPaths(live, next, got.blocks), alignStandPaths(live, read, want.blocks); !reflect.DeepEqual(got, want) {
					t.Errorf("at budget %d, the blocks stand in at %v, and in the reader's carry at %v", budget, got, want)
				}
			}
		})
	}
}
