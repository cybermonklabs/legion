package question

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going"
)

var noon = time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC)

func berthRun(written ...string) *fakeRun {
	run := ferryRun(written...)
	run.reads["/api/v2/issues/FERRY-7/comments?limit=100"] = `{"items":[{"id":"c1","author":{"kind":"user","id":"ana@example.com"},"body":"The ferry sails 3 times a day. The dock opens at berth 5.","created_at":"2026-11-02T09:00:00Z"}],"total":1}`
	return run
}

func TestANumberThatAnItemGivesForSomethingElseIsRefused(t *testing.T) {
	run := berthRun("[FERRY-7](1) has 5 sailings a day.", "[FERRY-7](1) has 3 sailings a day.")
	run.denied = "5 sailings"
	outcome := ask(t, run, "how many sailings does FERRY-7 have")
	if outcome.Answer != "[FERRY-7](dispatch://FERRY-7) has 3 sailings a day." {
		t.Fatalf("the answer is %q, want the draft whose number the comment gives for the sailings", outcome.Answer)
	}
	if len(run.inputs) != 2 || !strings.Contains(run.inputs[1], `it says "FERRY-7 has 5 sailings a day."`) {
		t.Fatalf("the writer was asked %d times, and its last input does not name the claim", len(run.inputs))
	}
	if run.streamed() != outcome.Answer || run.named(FrameReplace) != 1 {
		t.Fatalf("the stream shows %q after %d replace frames", run.streamed(), run.named(FrameReplace))
	}
}

// TestATableThatTheWriterMakesHoldsOnlyNumbersThatDispatchComputed: a Markdown table that the
// writer makes itself gives no number that only an item states, or that nothing states, in any
// form: a whole number, a decimal, a number joined to its unit, a number in a later sentence of
// a cell, a number in a row with no bar, a number in the words of a link and a number in bold or
// italics. Each row is judged whole, before any judgment of a sentence: the table is refused and
// written again, here as a sentence that links the item.
func TestATableThatTheWriterMakesHoldsOnlyNumbersThatDispatchComputed(t *testing.T) {
	for name, table := range map[string]string{
		"a whole number":                   "| Sailings a day |\n| --- |\n| 3 |",
		"a decimal":                        "| Mean wait |\n| --- |\n| 7.5 days |",
		"a number joined to its unit":      "| Mean wait |\n| --- |\n| 9d |",
		"a number in a cell's second one":  "| Ferry | What it says |\n| --- | --- |\n| Harbour | It sails daily. It has 3 sailings a day. It is open. |",
		"a row with no bar":                "| Sailings a day |\n| --- |\n3",
		"a number in a link's words":       "| Sailings a day |\n| --- |\n| [3 sailings](1) |",
		"a number alone in a link's words": "| Sailings a day |\n| --- |\n| [3](1) |",
		"a decimal in a link's words":      "| Mean wait |\n| --- |\n| [7.5 days](1) |",
		"a number in bold":                 "| Sailings a day |\n| --- |\n| __3__ |",
		"a decimal in bold":                "| Mean wait |\n| --- |\n| __7.5 days__ |",
		"a number in italics":              "| Sailings a day |\n| --- |\n| _3_ |",
	} {
		t.Run(name, func(t *testing.T) {
			run := berthRun("What [FERRY-7](1) says:\n\n"+table, "[FERRY-7](1) has 3 sailings a day.")
			outcome := ask(t, run, "how many sailings does FERRY-7 have")
			if outcome.Answer != "[FERRY-7](dispatch://FERRY-7) has 3 sailings a day." || len(run.inputs) != 2 {
				t.Fatalf("the answer is %q after %d drafts, want the table refused and the sentence of the second draft", outcome.Answer, len(run.inputs))
			}
			row := markdownLink.ReplaceAllString(table[strings.LastIndex(table, "\n")+1:], "$2")
			if !strings.Contains(run.inputs[1], refusalOf([]claim{{Says: row, tabled: true}})) {
				t.Errorf("the second draft was not told that the row %q gives a number that nothing Dispatch computed gives:\n%s", row, run.inputs[1])
			}
		})
	}
}

// TestATableThatTheWriterMakesMayNameKeysLinksAndDays: a key, a link and a date in a row of the
// writer's own table give no number of it, so the table stays after one draft.
func TestATableThatTheWriterMakesMayNameKeysLinksAndDays(t *testing.T) {
	const written = "What [FERRY-7](1) says:\n\n| Issue | Where | Since |\n| --- | --- | --- |\n" +
		"| FERRY-7 | [the comment](1) | 3 December |\n| [FERRY-7](1) | the dock | 2026-12-03 |"
	run := berthRun(written)
	outcome := ask(t, run, "how many sailings does FERRY-7 have")
	if len(run.inputs) != 1 || !strings.Contains(outcome.Answer, "| FERRY-7 | [the comment](dispatch://FERRY-7) | 3 December |") {
		t.Errorf("the answer is %q after %d drafts, want the table of a key, links and dates kept in the first draft", outcome.Answer, len(run.inputs))
	}
}

// TestATableThatTheWriterMakesTakesNoNumberFromAnIDOrATime: the digits of a session's id in the
// facts and of a time in the rows that Dispatch drew give no number to a row of the writer's own
// table. A row that gives a date, or a time as the rows write it, or an id such as ses_01a2d1d8,
// or that links its item by its title, stays.
func TestATableThatTheWriterMakesTakesNoNumberFromAnIDOrATime(t *testing.T) {
	a := newAnswer(nil, Request{Words: "what does the lane session hold", Now: noon})
	a.facts = []string{`The agent session "lane" (0192e4f1-9a2b-7c3d-8e4f-5a6b7c8d9e0f) holds FERRY-7.`}
	a.blocks = []going.BlockData{{Kind: going.BlockTable, Title: "Issues", Rows: []map[string]any{
		{"key": "FERRY-7", "updated_at": "2026-11-18T09:35:00Z", "due_date": "2026-12-03"}}}}
	a.cites = []citation{{Item: Item{Kind: "issue", ID: "FERRY-7", Title: "Ferry 2 of the harbour", Href: issueHref("FERRY-7")}}}
	for row, refused := range map[string]bool{
		"| lane | 9 issues |":                                               true,
		"| FERRY-7 | 35 minutes since the update |":                         true,
		"| FERRY-7 | due 3 December |":                                      false,
		"| FERRY-7 | due 2026-12-03 |":                                      false,
		"| ses_01a2d1d8 | due 2026-12-03 |":                                 false,
		"| FERRY-7 | updated 18 November, 09:35 UTC |":                      false,
		"| [Ferry 2 of the harbour](dispatch://FERRY-7) | due 3 December |": false,
	} {
		if got := a.tabled("| Issue | What |\n| --- | --- |\n" + row); (len(got) > 0) != refused {
			t.Errorf("the row %q is refused as %+v, want refused: %v", row, got, refused)
		}
	}
}

func TestAClaimWhoseNumberNothingSupportsNeverReachesTheReply(t *testing.T) {
	run := berthRun("[FERRY-7](1) has 5 sailings a day.")
	run.denied = "5 sailings"
	if outcome := ask(t, run, "how many sailings does FERRY-7 have"); strings.Contains(outcome.Answer, "5 sailings") {
		t.Fatalf("two drafts gave a number for the wrong thing, and the reply is %q", outcome.Answer)
	}
}

func TestATrueSentenceThatIsRefusedCostsOneMoreDraftAndNeverTheAnswer(t *testing.T) {
	const (
		again = "A day has 3 sailings, says [FERRY-7](1)."
		wrong = "[FERRY-7](1) has 5 sailings a day."
		rest  = "The dock opens at a berth of its own."
	)
	for _, tc := range []struct {
		name, refused, want string
		drafts              []string
	}{
		{"it is worded anew", "FERRY-7 has 3 sailings", "A day has 3 sailings, says [FERRY-7](dispatch://FERRY-7).",
			[]string{"[FERRY-7](1) has 3 sailings a day.", again}},
		{"its second wording is refused too", "3 sailings", rest + "\n\nDispatch could not confirm a number about [FERRY-7](dispatch://FERRY-7), so it is left out.",
			[]string{"[FERRY-7](1) has 3 sailings a day. " + rest, again + " " + rest}},
		{"it stands in the middle of a paragraph", "3 sailings", "The ferry runs in winter.\n\n" + rest + "\n\nDispatch could not confirm a number of this answer, so it is left out.",
			[]string{"The ferry runs in winter. It has 3 sailings.\n\n" + rest}},
		{"it is an item of a list", "3 sailings", "What [FERRY-7](dispatch://FERRY-7) says:\n\n2. " + rest + "\n\nDispatch could not confirm a number of this answer, so it is left out.",
			[]string{"What [FERRY-7](1) says:\n\n1. It has 3 sailings.\n2. " + rest}},
		{"the second draft gives a number that nothing holds", "3 sailings", rest + "\n\nDispatch could not confirm a number about [FERRY-7](dispatch://FERRY-7), so it is left out.",
			[]string{"[FERRY-7](1) has 3 sailings a day. " + rest, "[FERRY-7](1) has 41 sailings a day."}},
		{"a list holds nothing but it", "3 sailings", rest + "\n\nDispatch could not confirm a number of this answer, so it is left out.",
			[]string{rest + "\n\nWhat [FERRY-7](1) says:\n- It has 3 sailings."}},
		{"a table holds nothing but it", "3", rest + "\n\nDispatch could not confirm a number of this answer, so it is left out.",
			[]string{rest + "\n\nWhat [FERRY-7](1) says:\n\n| Sailings a day |\n| --- |\n| 3 |"}},
		{"a false sentence stands beside another one", "sailings", rest + "\n\nDispatch could not confirm a number about [FERRY-7](dispatch://FERRY-7), so it is left out.",
			[]string{wrong + " " + rest + " " + again}},
	} {
		run := berthRun(tc.drafts...)
		run.denied, run.pieces = tc.refused, 4
		outcome := ask(t, run, "how many sailings does FERRY-7 have")
		if outcome.Answer != tc.want {
			t.Errorf("%s: the answer is %q, want %q", tc.name, outcome.Answer, tc.want)
		}
		if len(run.inputs) != 2 {
			t.Errorf("%s: the writer was asked %d times, want one draft more", tc.name, len(run.inputs))
		}
		if run.streamed() != outcome.Answer {
			t.Errorf("%s: the stream shows %q and the reply says %q", tc.name, run.streamed(), outcome.Answer)
		}
	}
}

func TestOnlyTheRefusedSentenceIsCutWhereverItsWordsStandInAnother(t *testing.T) {
	a := newAnswer(nil, Request{Words: "how many sailings are there", Now: noon})
	a.facts = []string{"There were 15 sailings in May, 5 in June and 25 in July."}
	const said = "\n\nDispatch could not confirm a number of this answer, so it is left out."
	long := "The ferry " + strings.Repeat("sails past the pier and ", 14) + "makes 5 stops."
	for _, tc := range []struct{ text, refused, want string }{
		{"15 were late. 5 were late.", "5 were late.", "15 were late." + said},
		{"1) 15 were late.\n2) 5 were late.\n3) 25 were late.", "5 were late.", "1) 15 were late.\n3) 25 were late." + said},
		{"5 were late. 15 were late. 5 were late.", "5 were late.", "15 were late." + said},
		{"- 15 were late\n- 5 were late\n- 25 were late", "- 5 were late", "- 15 were late\n- 25 were late" + said},
		{"15 were late. Of those in June:\n\n- 5 were late", "- 5 were late", "15 were late." + said},
		{"15 were late. 5 were late. Of those, 25 were ferries. It rains.", "5 were late.", "15 were late. It rains." + said},
		{"5 were late. These buses made 25 stops. Those are 15 of them. It rains.", "5 were late.", "These buses made 25 stops. Those are 15 of them. It rains." + said},
		{"- 5 were late\n- Most of them were ferries\n- 25 were early", "- 5 were late", "- 25 were early" + said},
		{"5 were late. These 25 were ferries. They sank. The dock is of those days.", "5 were late.", "The dock is of those days." + said},
		{"It is June. " + long + " It rains.", "makes 5 stops.", "It is June. It rains." + said},
	} {
		at := slices.IndexFunc(a.claims(tc.text), func(c claim) bool { return strings.HasSuffix(c.Says, tc.refused) && !strings.HasPrefix(c.Says, "15") })
		if at < 0 {
			t.Fatalf("%q holds no claim %q: %+v", tc.text, tc.refused, a.claims(tc.text))
		}
		if got := a.without([]claim{a.claims(tc.text)[at]}, tc.text); got != tc.want {
			t.Errorf("%q without %q is %q, want %q", tc.text, tc.refused, got, tc.want)
		}
	}
}

func TestAnAnswerOfOneSentenceThatIsRefusedTwiceNamesItsItemAndNeverSaysThereIsNone(t *testing.T) {
	run := berthRun("[FERRY-7](1) has 3 sailings a day.")
	run.denied = "3 sailings"
	const want = "Dispatch could not confirm the number of its answer, so it is left out. The closest items:\n\n- [FERRY-7](dispatch://FERRY-7)"
	if outcome := ask(t, run, "how many sailings does FERRY-7 have"); !strings.HasPrefix(outcome.Answer, want) {
		t.Errorf("the answer is %q, want it to start with %q", outcome.Answer, want)
	}
	run = berthRun("[FERRY-7](1) has 3 sailings a day.")
	run.denied, run.yes = "3 sailings", map[string]bool{answersAsk + "2": true}
	outcome := ask(t, run, "how many sailings does FERRY-7 have")
	if !strings.HasPrefix(outcome.Answer, "The answer is in these items:") || !strings.Contains(outcome.Answer, "dispatch://FERRY-7/comment/c1") {
		t.Errorf("the comment answers the question, and the answer is %q", outcome.Answer)
	}
}

func TestAClaimIsJudgedByTheSentencesThatHoldItsNumberTheLinkedItemFirst(t *testing.T) {
	a := newAnswer(nil, Request{Words: "how many sailings does FERRY-7 have", Now: noon})
	for n := range 40 {
		a.cite(Item{Kind: "comment", ID: fmt.Sprint("n", n), Href: fmt.Sprint("dispatch://DEMO-1/comment/n", n)}, fmt.Sprintf("comment on DEMO-1 by ben@example.com: Worker %d ran 3 jobs.", n+100))
	}
	a.cite(Item{Kind: "comment", ID: "c1", Href: "dispatch://FERRY-7/comment/c1"},
		"comment on FERRY-7 by ana@example.com: "+strings.Repeat("The pier is long. ", 60)+"The ferry has 3 sailings a day. The dock opens at berth 5.")
	claims := a.claims("The ferry makes [3 trips](dispatch://FERRY-7/comment/c1) a day. It is winter.\n\n1. It leaves on 17 November.")
	if len(claims) != 1 || claims[0].Says != "The ferry makes 3 trips a day." {
		t.Fatalf("the claims are %+v, want the one sentence that holds a number", claims)
	}
	held := claims[0].Held
	if len(held) != passagesHeld || !strings.HasPrefix(held[0], "comment on FERRY-7 by ana@example.com:") || !strings.Contains(held[0], "The ferry has 3 sailings a day. The dock opens at berth 5.") {
		t.Fatalf("the claim is judged by %d passages, the first %q, want the linked comment first and %d in all", len(held), held[0], passagesHeld)
	}
	if len(held[0]) > passageChars {
		t.Errorf("a passage holds %d characters, want at most %d", len(held[0]), passageChars)
	}
}

func TestARowOfABlockIsToldApartFromTheRowsBesideIt(t *testing.T) {
	a := newAnswer(nil, Request{Words: "issues by status", Now: noon})
	a.blocks = []going.BlockData{{Kind: going.BlockTable, Title: "Issues by status", Rows: []map[string]any{{"status": "todo", "issues": 8}, {"status": "done", "issues": 22}, {"status": "testing", "issues": 5}}}}
	const want = `A table titled "Issues by status": issues 8, status todo; issues 22, status done; issues 5, status testing`
	if claims := a.claims("22 issues are done."); len(claims) != 1 || len(claims[0].Held) != 1 || claims[0].Held[0] != want {
		t.Fatalf("the claim is judged by %+v, want %q", claims, want)
	}
}

func TestOnlyASureJudgmentRefusesAClaim(t *testing.T) {
	for _, c := range []struct {
		choice  string
		sure    float64
		refused bool
	}{{claimOther, 0.96, true}, {claimOther, 0.66, true}, {claimOther, 0.55, true}, {claimOther, 0.54, false}, {"unclear", 0.99, false}, {"same", 0.99, false}} {
		run := &fakeRun{picks: map[string]string{claimAsk: c.choice}, sure: c.sure}
		a := newAnswer(run, Request{Words: "how many sailings does FERRY-7 have", Now: noon})
		a.facts = []string{"FERRY-7 sails 3 times a day."}
		refused, err := a.unsupported(t.Context(), "FERRY-7 has 3 sailings a day.")
		if err != nil || (len(refused) != 0) != c.refused {
			t.Errorf("a claim judged %s, %.2f sure, gives the refusal %q, %v; want one: %v", c.choice, c.sure, refusalOf(refused), err, c.refused)
		}
	}
}

func TestAClaimThatTheModelDidNotJudgeIsNotTakenAsTrue(t *testing.T) {
	a := newAnswer(&fakeRun{picks: map[string]string{claimAsk: "no such choice"}}, Request{Words: "how many sailings does FERRY-7 have", Now: noon})
	a.facts = []string{"FERRY-7 sails 3 times a day."}
	if refused, err := a.unsupported(t.Context(), "FERRY-7 has 3 sailings a day."); err == nil {
		t.Errorf("a judgment outside the choices is taken as one: the refusal is %q", refusalOf(refused))
	}
}

func TestAnAnswerUnderATableThatTellsHowItIsWrittenIsRefused(t *testing.T) {
	a := newAnswer(nil, Request{Words: "sub-issues by status", Now: noon})
	leaks := []string{
		"A table is shown, so: one sentence describing it.\n\nThe table breaks the sub-issues down by status.",
		"Does anything in the table call for an action? Probably not by itself.\n\nThe table breaks the sub-issues down by status.",
	}
	for _, leaked := range leaks {
		if refusal := a.check(leaked); refusal != "" {
			t.Errorf("with no table shown the answer %q is refused: %q", leaked, refusal)
		}
	}
	a.blocks = []going.BlockData{{Kind: going.BlockTable, Title: "Sub-issues by status", Rows: []map[string]any{{"status": "todo", "issues": 8}}}}
	for _, leaked := range leaks {
		if refusal := a.check(leaked); !strings.Contains(refusal, "how the answer is written") {
			t.Errorf("the answer %q, which tells how it is written, is accepted: %q", leaked, refusal)
		}
	}
	if refusal := a.check("The table breaks the sub-issues down by status."); refusal != "" {
		t.Errorf("the answer alone is refused: %q", refusal)
	}
}

func TestTheNumberOfAnItemIsNoEvidenceForAClaim(t *testing.T) {
	a := newAnswer(nil, Request{Words: "how did the tests go", Now: noon})
	a.facts = []string{"Beside all else the answer needs, the items [3] and [7] say something that answers the question: leave none of them out."}
	if claims := a.claims("There are 3 failures."); len(claims) != 1 || len(claims[0].Held) != 0 {
		t.Errorf("the claim is judged by %+v, want nothing", claims)
	}
	if refusal := a.check("There are 7 failures."); !strings.Contains(refusal, "the number 7") {
		t.Errorf("a number that only an item's own number gives is accepted: %q", refusal)
	}
}

func TestANumberThatTheWriterWasNeverGivenIsRefused(t *testing.T) {
	a := newAnswer(berthRun(), Request{Words: "how many sailings does FERRY-7 have", Now: noon})
	if _, found, err := a.get(t.Context(), "Read the comments", "/api/v2/issues/FERRY-7/comments?limit=100", nil); err != nil || !found {
		t.Fatalf("the comments are not read: %v, %v", found, err)
	}
	if refusal := a.check("FERRY-7 has 3 sailings a day."); !strings.Contains(refusal, "the number 3") {
		t.Fatalf("a comment that the writer was not given holds the 3, and the check says %q", refusal)
	}
	a.cite(Item{Kind: "comment", ID: "c1", Href: "dispatch://FERRY-7/comment/c1"}, "comment on FERRY-7 by ana@example.com: The ferry has 3 sailings a day.")
	if refusal := a.check("FERRY-7 has 3 sailings a day."); refusal != "" {
		t.Fatalf("a comment that the writer was given holds the 3, and the check says %q", refusal)
	}
}

func TestASpanOfDaysIsADateAndNoCount(t *testing.T) {
	a := newAnswer(nil, Request{Words: "when did the backfill run", Now: noon})
	for _, days := range []string{"from 23 to 25 October", "between 23 and 25 October 2026", "on 23-25 October", "on 23–25 Oct"} {
		text := "The batches ran " + days + "."
		if refusal := a.check(text); refusal != "" || len(a.claims(text)) != 0 {
			t.Errorf("%q is read as a count: %q, %+v", text, refusal, a.claims(text))
		}
	}
	for _, count := range []string{"There were 23 to 25 runs.", "It made 23 runs before 25 October."} {
		if refusal := a.check(count); !strings.Contains(refusal, "the number 23") {
			t.Errorf("%q gives a number that nothing holds, and the check says %q", count, refusal)
		}
	}
}

func TestAYearOfADateTheWriterWasGivenIsNoCount(t *testing.T) {
	a := newAnswer(nil, Request{Words: "how many issues were made this year", Now: noon})
	a.facts = []string{"Number of issues created this year: 42."}
	a.cite(Item{Kind: "issue", ID: "OPS-1", Href: "dispatch://OPS-1"}, "issue OPS-1: Backups; closed 3 December 2024, 09:00 UTC")
	if claims := a.claims("42 issues were made in 2026. OPS-1 was closed in 2024."); len(claims) != 1 || claims[0].Says != "42 issues were made in 2026." || !strings.Contains(strings.Join(claims[0].Held, " "), "42") {
		t.Errorf("the claims are %+v, want the one with the count", claims)
	}
	for text, refused := range map[string]bool{"42 issues were made in 2026.": false, "OPS-1 was closed in 2024.": false, "OPS-1 was closed in 2023.": true} {
		if refusal := a.check(text); (refusal != "") != refused {
			t.Errorf("%q: the check says %q, want a refusal: %v", text, refusal, refused)
		}
	}
}

func TestEachClaimIsJudgedAloneAndTheRefusalNamesEachUnsupportedOne(t *testing.T) {
	run := &fakeRun{denied: "1 jobs"}
	a := newAnswer(run, Request{Words: "how did the workers do", Now: noon})
	var text []string
	for n := range 12 {
		a.facts = append(a.facts, fmt.Sprintf("Worker finished %d tasks.", n+1))
		text = append(text, fmt.Sprintf("- it ran %d jobs", n+1))
	}
	refused, err := a.unsupported(t.Context(), strings.Join(text, "\n"))
	if err != nil {
		t.Fatal(err)
	}
	if refusal := refusalOf(refused); !strings.HasPrefix(refusal, `it says "- it ran 1 jobs" and "- it ran 11 jobs", and no fact`) {
		t.Fatalf("the refusal is %q, want the first and the eleventh claim named", refusal)
	}
	if len(run.judged) != 12 || slices.Max(run.judged) != 1 {
		t.Fatalf("the claims went to the decision model in groups of %v, want each alone", run.judged)
	}
	a.run = &fakeRun{}
	if refused, err := a.unsupported(t.Context(), strings.Join(text, "\n")); err != nil || len(refused) != 0 {
		t.Fatalf("supported claims are refused: %+v, %v", refused, err)
	}
}

func TestAClaimPastTheThirtySecondIsJudgedOrRefusedToo(t *testing.T) {
	const claims = 40
	var facts, text []string
	for n := range claims {
		facts = append(facts, fmt.Sprintf("Worker finished %d tasks.", n+1))
		text = append(text, fmt.Sprintf("- it ran %d jobs", n+1))
	}
	for _, c := range []struct {
		name    string
		limit   int
		refused int
		judged  []int
	}{
		{"with calls to spare", 0, 1, []int{32, 1, 1, 1, 1, 1, 1, 1, 1}},
		{"in the last call", 1, claims - claimsAsked, []int{32}},
	} {
		run := &fakeRun{denied: "40 jobs", limit: c.limit}
		a := newAnswer(run, Request{Words: "how did the workers do", Now: noon})
		a.facts = facts
		refused, err := a.unsupported(t.Context(), strings.Join(text, "\n"))
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if len(refused) != c.refused || refused[len(refused)-1].Says != "- it ran 40 jobs" {
			t.Errorf("%s: %d claims are refused: %s; want %d, the fortieth among them", c.name, len(refused), refusalOf(refused), c.refused)
		}
		if !slices.Equal(run.judged, c.judged) {
			t.Errorf("%s: the claims went to the decision model in groups of %v, want %v", c.name, run.judged, c.judged)
		}
	}
}

func TestAnAnswerCutOffBeforeItsEndIsNeverTheReply(t *testing.T) {
	cut := going.ProseFault{Fault: agentloop.FaultLength, Status: 200}
	run := ferryRun("The deployment is safe", "[FERRY-7](1) is about winter.")
	run.pieces, run.faults = 4, []error{cut}
	outcome := ask(t, run, "what does FERRY-7 say")
	if outcome.Answer != "[FERRY-7](dispatch://FERRY-7) is about winter." || run.streamed() != outcome.Answer {
		t.Fatalf("the answer is %q and the stream shows %q, want the second draft alone", outcome.Answer, run.streamed())
	}
	if !strings.Contains(run.inputs[1], "cut off before its end") {
		t.Errorf("the second draft is not asked to be shorter")
	}
	run = ferryRun("The deployment is safe")
	run.pieces, run.faults = 4, []error{cut, cut}
	outcome, err := Answer(t.Context(), run, Request{Words: "what does FERRY-7 say", Now: noon})
	var said going.ProseFault
	if !errors.As(err, &said) || said.Fault != agentloop.FaultLength {
		t.Fatalf("two drafts were cut off, and the answer is %q with %v; want the cut, which stops the run at its output tokens", outcome.Answer, err)
	}
	if strings.Contains(run.streamed(), "deployment") || slices.ContainsFunc(run.frames, func(f shownFrame) bool { return f.name == FrameReply }) {
		t.Fatalf("two drafts were cut off, and the stream shows %q", run.streamed())
	}
	run = ferryRun("The deployment is safe")
	run.faults = []error{going.ProseFault{Fault: agentloop.FaultProviderError, Status: 429}}
	if _, err := Answer(t.Context(), run, Request{Words: "what does FERRY-7 say", Now: noon}); err == nil {
		t.Fatal("a writer that failed gave an answer")
	}
	if slices.ContainsFunc(run.frames, func(f shownFrame) bool { return f.name == FrameReply }) {
		t.Fatal("a writer that failed gave a reply")
	}
}

func TestANumberThatAReadItemHoldsWithItsUnitInASentenceOfTheSameThingIsSettledByCode(t *testing.T) {
	const (
		postmortem = "A deploy at 14:10 UTC doubled the retry rate. The queue held 2 million messages at 15:00 and drained by 18:30. " +
			"The worker image shipped with a retry delay of 0 seconds."
		delay = "The backlog was caused by a deploy at 14:10 UTC that shipped the worker image with a **retry delay of 0 seconds**, which doubled the retry rate."
	)
	for _, c := range []struct {
		name, words, fact, says string
		asked                   bool
	}{
		{"the unit and the thing of a postmortem", "what caused the queue backlog", postmortem, delay, false},
		{"a sentence the postmortem holds whole", "what caused the queue backlog", postmortem, "The queue held 2 million messages at 15:00 and drained by 18:30.", false},
		{"the number with another unit", "what caused the queue backlog", "The worker image shipped with a retry delay of 0 minutes.", delay, true},
		{"the number and its unit in a sentence of another thing", "what caused the queue backlog", "The kettle boils in 0 seconds.", delay, true},
		{"the number and its unit in the question alone", "was the retry delay of the worker image 0 seconds", "The worker image shipped.", delay, true},
		{"the number with the same adjective and another noun", "how many issues are closed", "FERRY has 11 closed asks.", "FERRY has 11 closed issues.", true},
		{"the number with the same noun and another adjective", "how many issues are open", "FERRY has 3 open issues.", "FERRY has 3 closed issues.", true},
		{"the number with the same noun and another word after it", "how many issues are open", "FERRY has 3 issues open.", "FERRY has 3 issues closed.", true},
		{"control: the same phrase in another word order", "how many issues are open", "In FERRY, 3 issues are open.", "FERRY has 3 open issues.", false},
		{"control: the same phrase in the plural", "how many issues are open", "FERRY has 1 open issues.", "FERRY has 1 open issue.", false},
	} {
		run := &fakeRun{picks: map[string]string{claimAsk: claimOther}, sure: 1}
		a := newAnswer(run, Request{Words: c.words, Now: noon})
		a.facts = []string{c.fact}
		refused, err := a.unsupported(t.Context(), c.says)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if asked := len(run.judged) > 0; asked != c.asked || (len(refused) > 0) != c.asked {
			t.Errorf("%s: the model was asked %v and the refusal is %q, want it asked and the claim refused: %v", c.name, asked, refusalOf(refused), c.asked)
		}
	}
}
