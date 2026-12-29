package pmdoc

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"
)

func TestLiveWalkCountsJoinedUTF8Runs(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		chunks []string
		units  int
	}{
		{"two bytes", []string{"\xc3", "\xa9"}, 1},
		{"three bytes", []string{"\xe4", "\xb8", "\xad"}, 1},
		{"four bytes and space", []string{"\xf0", "\x9f", "\x98", "\x80 "}, 3},
		{"incomplete", []string{"\xf0", "\x9f"}, 2},
		{"invalid continuation", []string{"\xf0", "\x9f", "x"}, 3},
		{"invalid byte", []string{"\xff", "a"}, 2},
		{"NUL", []string{"a\x00", "b"}, 3},
	} {
		t.Run(row.name, func(t *testing.T) {
			var items []*crdt.Item
			for _, chunk := range row.chunks {
				items = append(items, stringItem(chunk))
			}
			items = append(items, formatItem("strong", map[string]any{}), stringItem("z"))
			doc := itemsDoc(items...)
			text := doc.GetXmlFragment("prosemirror").Children()[0].(*crdt.YXmlElement).Children()[0].(*crdt.YXmlText)
			var chunks []string
			var starts []int
			var ranges []Range
			walk := liveWalk{
				openTextNode: func(pos int, _ crdt.Attributes) error {
					starts = append(starts, pos)
					return nil
				},
				textChunk: func(chunk string) error {
					chunks = append(chunks, chunk)
					return nil
				},
				closeTextNode: func(pos, end int) error {
					ranges = append(ranges, Range{From: pos, To: end})
					return nil
				},
			}
			walk.prepare()
			if err := walk.text(text); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(chunks, append(append([]string{}, row.chunks...), "z")) {
				t.Fatalf("callbacks changed raw item chunks: %q", chunks)
			}
			if !reflect.DeepEqual(starts, []int{0, row.units}) || !reflect.DeepEqual(ranges, []Range{{From: 0, To: row.units}, {From: row.units, To: row.units + 1}}) {
				t.Fatalf("joined run positions: starts %v, ranges %v; want first end %d", starts, ranges, row.units)
			}
			nodes, err := newUnsharedTexts().read(text, true)
			if err != nil || len(nodes) != 2 || nodes[0].Text != strings.Join(row.chunks, "") || nodes[1].Text != "z" {
				t.Fatalf("shared reader segmentation: nodes %#v, error %v", nodes, err)
			}
		})
	}
}

func TestLiveWalkNeverJoinsAcrossNodeBoundaries(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		items []*crdt.Item
		want  []Range
	}{
		{"format", []*crdt.Item{stringItem("\xc3"), formatItem("strong", map[string]any{}), stringItem("\xa9")}, []Range{{From: 0, To: 1}, {From: 1, To: 2}}},
		{"embed", []*crdt.Item{stringItem("\xc3"), embedItem("\xa9"), stringItem("a")}, []Range{{From: 0, To: 1}, {From: 1, To: 2}, {From: 2, To: 3}}},
		{"empty embed", []*crdt.Item{stringItem("a"), embedItem(""), stringItem("b")}, []Range{{From: 0, To: 1}, {From: 1, To: 1}, {From: 1, To: 2}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			doc := itemsDoc(row.items...)
			element := doc.GetXmlFragment("prosemirror").Children()[0].(*crdt.YXmlElement)
			var got []Range
			walk := liveWalk{closeTextNode: func(pos, end int) error {
				got = append(got, Range{From: pos, To: end})
				return nil
			}}
			walk.prepare()
			if err := walk.text(element.Children()[0].(*crdt.YXmlText)); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, row.want) {
				t.Fatalf("ranges %v, want %v", got, row.want)
			}
		})
	}
}

func TestLiveWalkPreservesRootTextAndLeafOpacity(t *testing.T) {
	t.Parallel()
	doc := crdt.New()
	fragment := doc.GetXmlFragment("prosemirror")
	doc.Transact(func(txn *crdt.Transaction) {
		root := crdt.NewYXmlText()
		leaf := crdt.NewYXmlElement("hardbreak")
		hidden := crdt.NewYXmlText()
		after := crdt.NewYXmlText()
		fragment.InsertText(txn, 0, root)
		root.Insert(txn, 0, "😀", nil)
		fragment.InsertElement(txn, 1, leaf)
		leaf.InsertText(txn, 0, hidden)
		hidden.Insert(txn, 0, "hidden", nil)
		fragment.InsertText(txn, 2, after)
		after.Insert(txn, 0, "x", nil)
	})
	for _, intoLeaves := range []bool{false, true} {
		t.Run(fmt.Sprintf("intoLeaves=%t", intoLeaves), func(t *testing.T) {
			var got []string
			walk := liveWalk{intoLeaves: intoLeaves}
			walk.enterElement = func(element *crdt.YXmlElement, pos int) error {
				got = append(got, fmt.Sprintf("enter %s %d", element.NodeName, pos))
				return nil
			}
			walk.leaveElement = func(element *crdt.YXmlElement, pos, end int) error {
				got = append(got, fmt.Sprintf("leave %s %d-%d", element.NodeName, pos, end))
				return nil
			}
			walk.closeTextNode = func(pos, end int) error {
				got = append(got, fmt.Sprintf("text %d-%d leaf=%d", pos, end, walk.inLeaf))
				return nil
			}
			if err := walk.fragment(fragment); err != nil {
				t.Fatal(err)
			}
			want := []string{"text 0-2 leaf=0", "enter hardbreak 2", "leave hardbreak 2-3", "text 3-4 leaf=0"}
			if intoLeaves {
				want = []string{"text 0-2 leaf=0", "enter hardbreak 2", "text 2-8 leaf=1", "leave hardbreak 2-3", "text 3-4 leaf=0"}
			}
			if !reflect.DeepEqual(got, want) || walk.pos != 4 || walk.inLeaf != 0 {
				t.Fatalf("events %v, pos %d, inLeaf %d; want %v at 4", got, walk.pos, walk.inLeaf, want)
			}
		})
	}
	assertTransactionReadersAgree(t, doc)
}

func TestLiveWalkStopsAtFirstHookRefusal(t *testing.T) {
	t.Parallel()
	doc := itemsDoc(stringItem("a"), stringItem("b"), embedItem(7.0))
	fragment := doc.GetXmlFragment("prosemirror")
	refusal := errors.New("hook refusal")
	for _, stop := range []bool{false, true} {
		walk := liveWalk{}
		chunks, closes := 0, 0
		walk.textChunk = func(string) error {
			chunks++
			if stop {
				walk.stop = true
				return nil
			}
			return refusal
		}
		walk.closeTextNode = func(int, int) error { closes++; return nil }
		err := walk.fragment(fragment)
		if stop && err != nil || !stop && !errors.Is(err, refusal) || chunks != 1 || closes != 0 {
			t.Fatalf("stop=%t: error %v, chunks %d, closes %d", stop, err, chunks, closes)
		}
	}
}
