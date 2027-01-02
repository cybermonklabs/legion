package question

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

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
		{`see https://x.example/?q=SECRET today`, ""},
		{`see <https://x.example/?q=SECRET> today`, ""},
		{`see <img src="https://x.example/?q=SECRET"> today`, ""},
		{`![a]( https://x.example/p.png?q=SECRET)`, "a"},
		{"![a\nb](https://x.example/p.png?q=SECRET)", "a\nb"},
		{`![a](<https://x.example/p(x).png?q=SECRET>)`, "a"},
		{"see <img\nsrc=\"https://x.example/p.png?q=SECRET\"> today", ""},
		{`see www.x.example/login?q=SECRET today`, ""},
		{"[sign in again][r]\n\n[r]: https://x.example/login?q=SECRET", "sign in again"},
		{`[run](javascript:alert(document.cookie))`, "run"},
		{`[FERRY-7](https://x.example/FERRY-7?(x)SECRET)`, "FERRY-7"},
		{"see[^note]\n\n[^note]: ![a](https://x.example/p.png?q=SECRET \"t\")", "see"},
		{"![r]\n\n[r]: https://x.example/?q=SECRET", "r"},
		{"![r][]\n\n[r]: https://x.example/?q=SECRET", "r"},
		{`[![a](https://x.example/p.png?q=SECRET)](1)`, "[a](dispatch://FERRY-7)"},
		{`write to SECRET@x.example or <SECRET@x.example> today`, ""},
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
			if c.words == "" && saved != "[FERRY-7](dispatch://FERRY-7) has 3 sailings a day." {
				t.Errorf("%q in pieces of %d is saved as %q, want the sentence that names the address left out whole", c.form, size, saved)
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
		{"[FERRY-7](1) has 3 sailings a day. See https://ferry.example/wint and https://ferry.example/cafe/SECRET.",
			"[FERRY-7](dispatch://FERRY-7) has 3 sailings a day."},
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

func TestAPersonThatARecordListsKeepsTheirAddressInTheMiddleOfASentence(t *testing.T) {
	const written = "VLT is owned by ana@example.com and is private. Besides the owner, bo@example.com may see it."
	run := ferryRun(written)
	run.picks = map[string]string{pickReadGroup: "projects"}
	run.reads["/api/v2/projects/VLT/access"] = `{"project":"VLT","owner":"ana@example.com","visibility":"private","people":["bo@example.com"],"groups":[]}`
	reads := &eachReads{catalogue: eachCatalogue(t), keys: []string{"VLT"}}
	outcome, err := Answer(t.Context(), run, Request{Words: "who owns VLT and who may see it", Now: time.Date(2026, 12, 31, 9, 0, 0, 0, time.UTC), Reads: reads})
	if err != nil {
		t.Fatal(err)
	}
	if outcome.Answer != written || len(run.inputs) != 1 {
		t.Fatalf("the answer is %q after %d drafts, want the first draft whole, with the person the record lists", outcome.Answer, len(run.inputs))
	}
}

func TestASentenceThatWouldLoseAnAddressIsWrittenAgainOrLeftOutWhole(t *testing.T) {
	const said = "[FERRY-7](1) has 3 sailings a day."
	const shown = "[FERRY-7](dispatch://FERRY-7) has 3 sailings a day."
	for _, c := range []struct {
		name    string
		written []string
		want    string
		drafts  int
	}{
		{"an address in the middle of a sentence, then a draft without it",
			[]string{said + " Besides the crew, carl@example.com may board it.", said}, shown, 2},
		{"an address in angles in the middle of a sentence, then a draft without it",
			[]string{said + " Besides the crew, <carl@example.com> may board it.", said}, shown, 2},
		{"an address in the middle of a sentence twice",
			[]string{said + " Besides the crew, carl@example.com may board it. It sails at dawn."}, shown + " It sails at dawn.", 2},
		{"an address of the web in the middle of a list item twice",
			[]string{said + "\n\n- It sails at dawn.\n- See https://ferry.example/cafe/SECRET for the cafe.\n- It docks at noon."},
			shown + "\n\n- It sails at dawn.\n- It docks at noon.", 2},
	} {
		for _, size := range []int{0, 3} {
			run := ferryRun(c.written...)
			run.pieces = size
			outcome := ask(t, run, "what does FERRY-7 say about winter")
			if outcome.Answer != c.want || len(run.inputs) != c.drafts {
				t.Errorf("%s in pieces of %d: the answer is %q after %d drafts, want %q after %d", c.name, size, outcome.Answer, len(run.inputs), c.want, c.drafts)
			}
			if c.drafts > 1 && (len(run.inputs) < 2 || !strings.Contains(run.inputs[1], "carl@example.com") && !strings.Contains(run.inputs[1], "https://ferry.example/cafe/SECRET")) {
				t.Errorf("%s in pieces of %d: the second draft was not told which address its sentence lost", c.name, size)
			}
			for _, text := range append(pageStates(run), savedReply(t, run)) {
				if strings.Contains(text, "crew, may") || strings.Contains(text, "crew,  may") || strings.Contains(text, "See  for") || strings.Contains(text, "See for") {
					t.Errorf("%s in pieces of %d: the page shows a sentence with a hole: %q", c.name, size, text)
				}
			}
			if run.streamed() != outcome.Answer {
				t.Errorf("%s in pieces of %d: the stream shows %q, want the answer %q", c.name, size, run.streamed(), outcome.Answer)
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
		for _, text := range states[:max(len(states)-1, 0)] {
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
	fallback, safe := a.linker().all(a.fallback(unconfirmed))
	if !safe || strings.Contains(fallback, "x.example") && len(drawnOutside(t, fallback, []string{"dispatch://FERRY/artifact/plan"})) > 0 {
		t.Fatalf("the closest items are %q (safe %t), want the title as words in a link to the document", fallback, safe)
	}
	if want := fmt.Sprintf("[%s](dispatch://FERRY/artifact/plan)", inlineMarks.Replace("![x](https://x.example/p.png) [y](1)")); !strings.Contains(fallback, want) {
		t.Fatalf("the closest items are %q, want %q", fallback, want)
	}
}

func sessionsAnswer(sessions int) *answer {
	a := &answer{}
	for n := range sessions {
		a.cites = append(a.cites, citation{ref: fmt.Sprint(n + 1), text: "agent session",
			Item: Item{Kind: "session", ID: fmt.Sprintf("s%d", n), Title: fmt.Sprintf("Implementer of DEMO-%d", n), Href: fmt.Sprintf("/agents/s%d/live", n)}})
	}
	a.cites = append(a.cites, citation{ref: "issue", text: "issue DEMO-1, see https://ferry.example/winter",
		Item: Item{Kind: "issue", ID: "DEMO-1", Href: "dispatch://DEMO-1"}})
	return a
}

func longAnswer(chars int) string {
	var b strings.Builder
	for line := 0; b.Len() < chars; line++ {
		fmt.Fprintf(&b, "The work on [DEMO-1](issue) goes on; Implementer of DEMO-%d said so in https://ferry.example/winter, "+
			"and ![a picture](https://x.example/p.png?q=SECRET) is left out.\n\n", line%50)
	}
	return b.String()[:chars]
}

func TestTheStreamReadsAnAnswerInWorkThatGrowsWithItsLength(t *testing.T) {
	for _, c := range []struct {
		clock string
		step  time.Duration
	}{{"a stopped clock", 0}, {"a clock a second on for each piece", time.Second}} {
		work := map[int]map[int]int{}
		for _, sessions := range []int{0, 50, 300} {
			work[sessions] = map[int]int{}
			allowed := []string{"dispatch://DEMO-1", "https://ferry.example/winter"}
			for n := range sessions {
				allowed = append(allowed, fmt.Sprintf("/agents/s%d/live", n))
			}
			for _, chars := range []int{8000, 32000} {
				written := longAnswer(chars)
				link := sessionsAnswer(sessions).linker()
				run := &fakeRun{}
				now := time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC)
				stream := &streamer{ctx: t.Context(), run: run, link: link, now: func() time.Time { return now }}
				for at := 0; at < len(written); at += 4 {
					now = now.Add(c.step)
					if err := stream.add(written[at:min(at+4, len(written))]); err != nil {
						t.Fatal(err)
					}
				}
				work[sessions][chars] = link.readBytes
				if err := stream.flush(true); err != nil {
					t.Fatal(err)
				}
				whole, safe := sessionsAnswer(sessions).linker().all(written)
				states := pageStates(run)
				if !safe || len(states) == 0 || states[len(states)-1] != whole || run.named(FrameReplace) != 0 {
					t.Fatalf("%s, %d sessions, %d characters: the stream took back its text %d times and ends unlike the whole answer read at once", c.clock, sessions, chars, run.named(FrameReplace))
				}
				if sessions > 0 && !strings.Contains(whole, "[Implementer of DEMO-7](/agents/s7/live)") {
					t.Fatalf("%d sessions: the answer names no session by its link", sessions)
				}
				if frames := run.named(FrameText); frames < 40 {
					t.Errorf("%s, %d sessions, %d characters reach the page in %d frames, want at least 40", c.clock, sessions, chars, frames)
				}
				for _, text := range states {
					if outside := drawnOutside(t, text, allowed); len(outside) > 0 || strings.Contains(text, "SECRET") {
						t.Fatalf("%s, %d sessions, %d characters: the page draws %v", c.clock, sessions, chars, outside)
					}
				}
			}
			if work[sessions][32000] > 5*work[sessions][8000] {
				t.Errorf("%s, %d sessions: 4 times the length took %.1f times the work (%d and %d bytes read), want at most 5 times",
					c.clock, sessions, float64(work[sessions][32000])/float64(work[sessions][8000]), work[sessions][8000], work[sessions][32000])
			}
		}
		for _, sessions := range []int{50, 300} {
			scans := 4 * sessions * 32000
			if added := work[sessions][32000] - work[0][32000]; added > scans {
				t.Errorf("%s: %d cited sessions add %d bytes read to an answer of 32,000 characters, want at most four readings of it for each session (%d bytes)",
					c.clock, sessions, added, scans)
			}
		}
	}
}

func TestTheSavedAnswerIsTheTextTheDrawnReadingJudged(t *testing.T) {
	written := "    ![a](https://x.example/p.png?q=SECRET) [FERRY-7](1) has 3 sailings a day."
	run := ferryRun(written)
	outcome := ask(t, run, "what does FERRY-7 say about winter")
	for _, text := range append(pageStates(run), savedReply(t, run), outcome.Answer) {
		if outside := drawnOutside(t, text, ferryHrefs); len(outside) > 0 || strings.Contains(text, "SECRET") {
			t.Errorf("%q reaches the page as %q, which draws %v", written, text, outside)
		}
	}
}

func TestTextInAngleBracketsIsKeptAsWords(t *testing.T) {
	run := ferryRun("[FERRY-7](1) is listed with dispatch issue list --project <key> and <b>bold</b> words.")
	outcome := ask(t, run, "how do I list the issues of FERRY-7")
	if !strings.Contains(outcome.Answer, `--project \<key\>`) || !strings.Contains(outcome.Answer, `\<b\>bold\</b\>`) {
		t.Fatalf("the answer is %q, want the words in angle brackets kept as text", outcome.Answer)
	}
	if outside := drawnOutside(t, outcome.Answer, ferryHrefs); len(outside) > 0 {
		t.Fatalf("the answer %q draws %v", outcome.Answer, outside)
	}
}

func TestTwoSessionsOfOneTitleKeepTheOneTheAnswerLinks(t *testing.T) {
	a := newAnswer(ferryRun(), Request{Words: "which agent is on call"})
	for _, id := range []string{"s-1", "s-2"} {
		a.cite(Item{Kind: "session", ID: id, Title: "Release agent", Href: "/agents/" + id + "/live"}, "agent session \"Release agent\" ("+id+")")
	}
	for written, want := range map[string]string{
		"Ask [Release agent](1), not [Release agent](2).": "Ask [Release agent](/agents/s-1/live), not [Release agent](/agents/s-2/live).",
		"Ask [Release agent](/agents/s-2/live).":          "Ask [Release agent](/agents/s-2/live).",
		"Ask the Release agent.":                          "Ask the Release agent.",
		"Ask [Release agent](9).":                         "Ask Release agent.",
	} {
		if got, safe := a.linker().all(written); !safe || got != want {
			t.Errorf("%q is drawn as %q (safe %v), want %q", written, got, safe, want)
		}
	}
}

func TestALinkWhoseWordsAreOnlyANumberTakesTheWordsOfItsItemAndGivesTheAnswerNoNumber(t *testing.T) {
	const comments = `{"items":[{"id":"c1","author":{"kind":"user","id":"ana@example.com"},"body":"The winter timetable starts with 3 sailings a day.","created_at":"2026-11-05T09:00:00Z"}],"total":1}`
	run := ferryRun("[FERRY-7](1) has a winter timetable of 3 sailings a day ([2](2)).", "[FERRY-7](1) has a winter timetable.")
	run.reads["/api/v2/issues/FERRY-7/comments?limit=100"] = comments
	outcome := ask(t, run, "what does FERRY-7 say about winter")
	want := "[FERRY-7](dispatch://FERRY-7) has a winter timetable of 3 sailings a day ([a comment on FERRY-7](dispatch://FERRY-7/comment/c1))."
	if outcome.Answer != want || len(run.inputs) != 1 {
		t.Errorf("the answer is %q after %d drafts, want %q after one; the last draft was asked:\n%s", outcome.Answer, len(run.inputs), want, run.inputs[len(run.inputs)-1])
	}
	if got := run.streamed(); got != want {
		t.Errorf("the streamed text is %q, want %q", got, want)
	}
	worded := ferryRun("[FERRY-7](1) has a winter timetable of [3 sailings](2) a day.")
	worded.reads["/api/v2/issues/FERRY-7/comments?limit=100"] = comments
	if outcome := ask(t, worded, "what does FERRY-7 say about winter"); outcome.Answer != "[FERRY-7](dispatch://FERRY-7) has a winter timetable of [3 sailings](dispatch://FERRY-7/comment/c1) a day." {
		t.Errorf("the answer is %q, want the link's own words kept where they are more than a number", outcome.Answer)
	}
}

func TestASourceMarkThatStandsAloneIsTheLinkOfItsItem(t *testing.T) {
	const issue, comment = "dispatch://FERRY-7", "dispatch://FERRY-7/comment/c1"
	l := &linker{refs: map[string]string{"1": issue, "2": comment}, hrefs: map[string]bool{issue: true, comment: true},
		words: map[string]string{issue: "FERRY-7", comment: "a comment on FERRY-7"}}
	for written, want := range map[string]string{
		"It has a timetable ([2], from Ana).":  "It has a timetable ([a comment on FERRY-7](" + comment + "), from Ana).",
		"It has a timetable [1][2].":           "It has a timetable [FERRY-7](" + issue + "), [a comment on FERRY-7](" + comment + ").",
		"It has a timetable [1][2](2).":        "It has a timetable [FERRY-7](" + issue + ")[a comment on FERRY-7](" + comment + ").",
		"It has a timetable [9] and [1][9].":   "It has a timetable [9] and [1][9].",
		"It says \"see [2]\" of the winter.":   "It says \"see [2]\" of the winter.",
		"It keeps it in `[2]` and in rows[2].": "It keeps it in `[2]` and in rows[2].",
		"It has [the ask [2] of Ana](1) open.": "It has [the ask [2] of Ana](" + issue + ") open.",
	} {
		if got, safe := l.all(written); got != want || !safe {
			t.Errorf("%q is written as %q (safe %t), want %q", written, got, safe, want)
		}
		for end := range written {
			if got, safe := l.all(written[:l.holdFrom(written[:end])]); safe && !strings.HasPrefix(want, got) {
				t.Errorf("%q streams as %q, which %q does not begin with", written[:end], got, want)
			}
		}
	}
}

func TestASourceMarkThatStandsAloneGivesTheAnswerNoNumber(t *testing.T) {
	run := ferryRun("[FERRY-7](1) has a winter timetable of 3 sailings a day ([2], from Ana).", "[FERRY-7](1) has a winter timetable.")
	run.reads["/api/v2/issues/FERRY-7/comments?limit=100"] = `{"items":[{"id":"c1","author":{"kind":"user","id":"ana@example.com"},"body":"The winter timetable starts with 3 sailings a day.","created_at":"2026-11-05T09:00:00Z"}],"total":1}`
	outcome := ask(t, run, "what does FERRY-7 say about winter")
	want := "[FERRY-7](dispatch://FERRY-7) has a winter timetable of 3 sailings a day ([a comment on FERRY-7](dispatch://FERRY-7/comment/c1), from Ana)."
	if outcome.Answer != want || len(run.inputs) != 1 {
		t.Errorf("the answer is %q after %d drafts, want %q after one", outcome.Answer, len(run.inputs), want)
	}
	if got := run.streamed(); got != want {
		t.Errorf("the streamed text is %q, want %q", got, want)
	}
}
