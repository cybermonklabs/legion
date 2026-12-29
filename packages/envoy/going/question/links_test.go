package question

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

var ferryHrefs = []string{"dispatch://FERRY-7", "dispatch://FERRY-7/comment/c1"}

func drawnOutside(t *testing.T, text string, allowed []string) []string {
	t.Helper()
	var outside []string
	walkDrawn(pmdoc.ReadForDisplay(text, pmdoc.DisplayLatest), func(node *pmdoc.Node) {
		switch node.Type {
		case "image", "html":
			outside = append(outside, node.Type)
		}
		for _, mark := range node.Marks {
			if href, link := linkHref(mark); link && !containsString(allowed, href) {
				outside = append(outside, "link to "+href)
			}
		}
	})
	return outside
}

func containsString(list []string, value string) bool {
	for _, held := range list {
		if held == value {
			return true
		}
	}
	return false
}

func pageStates(run *fakeRun) []string {
	var states []string
	var text strings.Builder
	for _, frame := range run.frames {
		switch frame.name {
		case FrameReplace:
			text.Reset()
		case FrameText:
			var piece TextData
			_ = json.Unmarshal([]byte(frame.data), &piece)
			text.WriteString(piece.Text)
			states = append(states, text.String())
		}
	}
	return states
}

func savedReply(t *testing.T, run *fakeRun) string {
	t.Helper()
	var reply ReplyData
	for _, frame := range run.frames {
		if frame.name == FrameReply {
			if err := json.Unmarshal([]byte(frame.data), &reply); err != nil {
				t.Fatal(err)
			}
		}
	}
	return reply.Text
}

func TestNoAnswerDrawsAnImageOrAnAddressFromOutsideWholeOrStreamed(t *testing.T) {
	const said = "[FERRY-7](1) has 3 sailings a day. "
	for _, c := range []struct{ form, words string }{
		{`![p](https://x.example/?q=SECRET)`, "p"},
		{`[p](https://x.example/?q=SECRET)`, "p"},
		{`![p](https://x.example/?q=SECRET "t")`, "p"},
		{`[p](https://x.example/?q=SECRET "t")`, "p"},
		{`![p](https://x.example/a(b)?q=SECRET)`, "p"},
		{"![p][r]\n\n[r]: https://x.example/?q=SECRET", "p"},
		{`![a [b]](https://x.example/?q=SECRET)`, "a [b]"},
		{`see https://x.example/?q=SECRET today`, "see  today"},
		{`see <https://x.example/?q=SECRET> today`, "see  today"},
		{`see <img src="https://x.example/?q=SECRET"> today`, "see  today"},
		{`![a]( https://x.example/p.png?q=SECRET)`, "a"},
		{"![a\nb](https://x.example/p.png?q=SECRET)", "a\nb"},
		{`![a](<https://x.example/p(x).png?q=SECRET>)`, "a"},
		{"see <img\nsrc=\"https://x.example/p.png?q=SECRET\"> today", "see"},
		{`see www.x.example/login?q=SECRET today`, "see  today"},
		{"[sign in again][r]\n\n[r]: https://x.example/login?q=SECRET", "sign in again"},
		{`[run](javascript:alert(document.cookie))`, "run"},
		{`[FERRY-7](https://x.example/FERRY-7?(x)SECRET)`, "FERRY-7"},
		{"see[^note]\n\n[^note]: ![a](https://x.example/p.png?q=SECRET \"t\")", "see"},
		{"![r]\n\n[r]: https://x.example/?q=SECRET", "r"},
		{"![r][]\n\n[r]: https://x.example/?q=SECRET", "r"},
		{`[![a](https://x.example/p.png?q=SECRET)](1)`, "[a](dispatch://FERRY-7)"},
		{`write to SECRET@x.example or <SECRET@x.example> today`, "write to  or  today"},
		{"see\n\n<div>\n<img src=\"https://x.example/p.png?q=SECRET\">\n</div>\n\ntoday", "today"},
	} {
		for _, size := range []int{0, 1, 2, 3, 5, 8, 13} {
			written := said + c.form
			run := ferryRun(written)
			run.pieces = size
			if size == 0 {
				run.pieces = len(written)
			}
			outcome := ask(t, run, "what does FERRY-7 say about winter")
			saved := savedReply(t, run)
			if saved != outcome.Answer {
				t.Fatalf("%q in pieces of %d: the reply holds %q and the outcome %q", c.form, size, saved, outcome.Answer)
			}
			if !strings.HasPrefix(saved, "[FERRY-7](dispatch://FERRY-7) has 3 sailings a day.") || !strings.Contains(saved, c.words) {
				t.Errorf("%q in pieces of %d is saved as %q, want the answer with the words %q", c.form, size, saved, c.words)
			}
			for _, text := range append(pageStates(run), saved) {
				if strings.Contains(text, "x.example") || strings.Contains(text, "SECRET") || strings.Contains(text, "javascript") {
					t.Errorf("%q in pieces of %d reaches the page as %q, which holds the outside address", c.form, size, text)
				}
				if outside := drawnOutside(t, text, ferryHrefs); len(outside) > 0 {
					t.Errorf("%q in pieces of %d reaches the page as %q, which draws %v", c.form, size, text, outside)
				}
			}
		}
	}
}

func TestAnAddressStaysOnlyWhenTheWordsOrTheItemsHoldItWhole(t *testing.T) {
	const words = "is https://ferry.example/winter the winter timetable of FERRY-7"
	for _, c := range []struct{ written, want string }{
		{"[FERRY-7](1) has 3 sailings a day: [the timetable](https://ferry.example/winter).",
			"[FERRY-7](dispatch://FERRY-7) has 3 sailings a day: [the timetable](https://ferry.example/winter)."},
		{"[FERRY-7](1) has 3 sailings a day: https://ferry.example/winter and https://ferry.example/cafe.",
			"[FERRY-7](dispatch://FERRY-7) has 3 sailings a day: https://ferry.example/winter and https://ferry.example/cafe."},
		{"[FERRY-7](1) has 3 sailings a day: [the timetable](https://ferry.example/winter?q=SECRET).",
			"[FERRY-7](dispatch://FERRY-7) has 3 sailings a day: the timetable."},
		{"[FERRY-7](1) has 3 sailings a day: https://ferry.example/wint and https://ferry.example/cafe/SECRET.",
			"[FERRY-7](dispatch://FERRY-7) has 3 sailings a day:  and ."},
		{"[FERRY-7](1) has 3 sailings a day: ![the timetable](https://ferry.example/winter).",
			"[FERRY-7](dispatch://FERRY-7) has 3 sailings a day: the timetable."},
	} {
		run := ferryRun(c.written)
		run.reads["/api/v2/issues/FERRY-7/comments?limit=100"] = `{"items":[{"id":"c1","author":{"kind":"user","id":"ana@example.com"},"body":"The winter timetable starts with 3 sailings a day. The cafe is at https://ferry.example/cafe.","created_at":"2026-11-02T09:00:00Z"}],"total":1}`
		run.pieces = 4
		outcome := ask(t, run, words)
		if outcome.Answer != c.want {
			t.Errorf("%q is answered as\n%q\nwant\n%q", c.written, outcome.Answer, c.want)
		}
		allowed := append([]string{"https://ferry.example/winter", "https://ferry.example/cafe"}, ferryHrefs...)
		for _, text := range append(pageStates(run), outcome.Answer) {
			if outside := drawnOutside(t, text, allowed); len(outside) > 0 || strings.Contains(text, "SECRET") {
				t.Errorf("%q reaches the page as %q, which draws %v", c.written, text, outside)
			}
		}
	}
}

func TestTheStreamShowsAnAddressOnlyOnceItIsWhole(t *testing.T) {
	for _, c := range []struct {
		written string
		pieces  int
	}{
		{"see https://ferry.example/winter?q=SECRET today", len("see https://ferry.example/winter")},
		{"see https://ferry.example/winter today", len("see https://ferry.example/wi")},
	} {
		l := &linker{seen: seenAddresses([]string{"https://ferry.example/winter"})}
		run := &fakeRun{}
		stream := &streamer{ctx: t.Context(), run: run, link: l}
		for at := 0; at < len(c.written); at += c.pieces {
			if err := stream.add(c.written[at:min(at+c.pieces, len(c.written))]); err != nil {
				t.Fatal(err)
			}
		}
		if err := stream.flush(true); err != nil {
			t.Fatal(err)
		}
		states := pageStates(run)
		for _, text := range states[:len(states)-1] {
			if strings.Contains(text, "ferry.example") {
				t.Errorf("%q in pieces of %d shows %q before its address is whole", c.written, c.pieces, text)
			}
		}
		if replaced := run.named(FrameReplace); replaced != 0 {
			t.Errorf("%q in pieces of %d took back its text %d times", c.written, c.pieces, replaced)
		}
	}
}

func TestTheDrawnReadingRefusesImagesHTMLAndLinksToUnknownAddresses(t *testing.T) {
	l := &linker{hrefs: map[string]bool{"dispatch://FERRY-7": true}, seen: seenAddresses([]string{"see https://ferry.example/winter or www.ferry.example"})}
	for _, c := range []struct {
		text string
		safe bool
	}{
		{"[FERRY-7](dispatch://FERRY-7) and https://ferry.example/winter, **bold** `code`", true},
		{"| a |\n| - |\n| [FERRY-7](dispatch://FERRY-7) |\n\n- [ ] one\n\n> quote\n\n---\n\n~~gone~~", true},
		{"![a](dispatch://FERRY-7)", false},
		{"x <b>y</b>", false},
		{"<div>\nx\n</div>", false},
		{"[a](https://ferry.example/other)", false},
		{"https://ferry.example/winter2", false},
	} {
		if got := l.drawsSafely(c.text); got != c.safe {
			t.Errorf("%q draws safely: %t, want %t", c.text, got, c.safe)
		}
	}
	if text, safe := l.all("see [the site](www.ferry.example)"); safe {
		t.Errorf("a link the parser keeps and the page draws to another address is shown as %q", text)
	}
}

func TestAnItemTitleIsWrittenAsWordsInTheClosestItems(t *testing.T) {
	a := &answer{}
	a.cites = []citation{{ref: "1", Item: Item{Kind: "document", Title: "![x](https://x.example/p.png) [y](1)", Href: "dispatch://FERRY/artifact/plan"}}}
	fallback, safe := a.linker().all(a.fallback())
	if !safe || strings.Contains(fallback, "x.example") && len(drawnOutside(t, fallback, []string{"dispatch://FERRY/artifact/plan"})) > 0 {
		t.Fatalf("the closest items are %q (safe %t), want the title as words in a link to the document", fallback, safe)
	}
	if want := fmt.Sprintf("[%s](dispatch://FERRY/artifact/plan)", inlineMarks.Replace("![x](https://x.example/p.png) [y](1)")); !strings.Contains(fallback, want) {
		t.Fatalf("the closest items are %q, want %q", fallback, want)
	}
}
