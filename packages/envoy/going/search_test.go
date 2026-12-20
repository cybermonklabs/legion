package going_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/going/goingtest"
	"github.com/sjawhar/envoy/internal/contracts"
)

// TestTheSeedSpendsAtMost12000Characters: the seed's passages are spent in the seeding search's
// rank order against one budget for the whole request, 12,000 characters: of the seed's 15 hits
// each with a passage of 2,000 characters, the first passages are given whole until the next would
// pass the budget, and every hit after it is given no passage, so the first call's prompt carries
// at most 12,000 characters of passages.
func TestTheSeedSpendsAtMost12000Characters(t *testing.T) {
	t.Parallel()
	search := &reads{bodies: map[string]string{}}
	for i := range 20 {
		hit := going.Hit{Kind: "issue", ID: fmt.Sprintf("SEED-%d", i+1), Title: fmt.Sprintf("Seed %d", i+1), Href: fmt.Sprintf("/issues/SEED-%d", i+1)}
		search.hits = append(search.hits, hit)
		search.bodies[hit.Key()] = strings.Repeat(string(rune('a'+i%26)), 2000)
	}
	model := goingtest.NewModel(t, answer("The seed's first issue holds it: [SEED-1](1)."))
	stream := &answerStream{}
	if err := testAnswerer(t, model, going.AnswererConfig{}).Run(t.Context(), search.request("what do the seed issues hold", stream), stream.emit); err != nil {
		t.Fatalf("Run: %v", err)
	}
	stream.ended(t)
	sizes := stream.reported(t).SeedBodyChars
	if len(sizes) != 15 {
		t.Fatalf("the seed's body sizes are %v, want one for each of the seed's 15 hits", sizes)
	}
	total, ended := 0, false
	for rank, size := range sizes {
		total += size
		if size == 0 {
			ended = true
		} else if ended {
			t.Fatalf("the hit of rank %d has a body after a hit before it had none: %v, want the bodies spent in rank order", rank+1, sizes)
		}
	}
	if total > 12000 || total == 0 {
		t.Fatalf("the seed's passages come to %d characters (%v), want some and at most 12,000", total, sizes)
	}
}

// TestAnIssuesFieldsStandApartFromItsPassageAndTheBudget: an issue hit's fields line is given
// beside its passage and counts against neither the passage's cap nor the run's budget: of 15 issue
// hits, each with a passage at the cap (contracts.GoingHitRuneMax) and a fields line that names its
// pull requests, each recorded size is its passage alone, at most the cap; the passages stop at the
// budget (contracts.GoingRequestRuneMax); and every hit, past the budget too, reaches the call
// with its fields. Counted with its fields, a body at the cap would pass it whenever the hit has a
// field, and the pull-request field made one 638 characters at a cap of 600 (INFRA-1588 S3, the
// parent's ruling of 09:4xZ).
func TestAnIssuesFieldsStandApartFromItsPassageAndTheBudget(t *testing.T) {
	t.Parallel()
	search := &reads{bodies: map[string]string{}, fields: map[string]string{}}
	for i := range 15 {
		hit := going.Hit{Kind: "issue", ID: fmt.Sprintf("SEED-%d", i+1), Title: fmt.Sprintf("Seed %d", i+1), Href: fmt.Sprintf("/issues/SEED-%d", i+1)}
		search.hits = append(search.hits, hit)
		search.bodies[hit.Key()] = strings.Repeat(string(rune('a'+i%26)), contracts.GoingHitRuneMax)
		search.fields[hit.Key()] = fmt.Sprintf("status: done; assignee: none; open children: 0; claimed by: nobody; pull requests: #%d (merged)", 9000+i)
	}
	model := goingtest.NewModel(t, answer("The seed's first issue holds it: [SEED-1](1)."))
	stream := &answerStream{}
	if err := testAnswerer(t, model, going.AnswererConfig{}).Run(t.Context(), search.request("which pull request did the seed issues", stream), stream.emit); err != nil {
		t.Fatalf("Run: %v", err)
	}
	stream.ended(t)
	sizes := stream.reported(t).SeedBodyChars
	total := 0
	for rank, size := range sizes {
		total += size
		if size > contracts.GoingHitRuneMax {
			t.Errorf("the hit of rank %d is recorded at %d characters, past the cap of %d: its fields were counted (%v)", rank+1, size, contracts.GoingHitRuneMax, sizes)
		}
	}
	if total > contracts.GoingRequestRuneMax {
		t.Errorf("the seed's passages come to %d characters (%v), past the budget of %d", total, sizes, contracts.GoingRequestRuneMax)
	}
	if want := contracts.GoingRequestRuneMax / contracts.GoingHitRuneMax; len(sizes) != 15 || sizes[want-1] != contracts.GoingHitRuneMax || sizes[want] != 0 {
		t.Errorf("the seed's sizes are %v, want the first %d passages whole and none after: fields spend no budget", sizes, want)
	}
	var asked string
	for _, message := range model.Requests()[0].Messages {
		if message.Role == "user" {
			asked += message.Content
		}
	}
	for i := range 15 {
		if !strings.Contains(asked, fmt.Sprintf("pull requests: #%d (merged)\n", 9000+i)) {
			t.Errorf("the call does not carry the fields of SEED-%d, though each issue's fields stand apart from the budget", i+1)
		}
	}
}

// TestTheSeedNamesFifteenHitsByReference: the seed takes the seeding search's first 15 hits, and the
// call names each by a short reference number, its rank in the seed, in place of its href, which
// the server maps back: a search of 20 hits gives the call 15 items, each with a ref line and no
// href, and an id line on the issue hits alone; an answer that links reference 3 reaches the reader
// with hit 3's own href, and its link to reference 16, which names no hit of the seed, is dropped
// to its words. Every href carries the question again (?q=), and a document's id is a UUID, so
// each was most of an item's frame (INFRA-1588 plan v43, the seed's size).
func TestTheSeedNamesFifteenHitsByReference(t *testing.T) {
	t.Parallel()
	search := &reads{bodies: map[string]string{}}
	for i := range 20 {
		hit := going.Hit{Kind: "issue", ID: fmt.Sprintf("SEED-%d", i+1), Title: fmt.Sprintf("Seed %d", i+1),
			Href: fmt.Sprintf("/issues/SEED-%d?q=what+do+the+seed+items+hold", i+1)}
		if i%2 == 1 {
			id := fmt.Sprintf("00000000-0000-4000-8000-%012d", i+1)
			hit = going.Hit{Kind: "document", ID: id, Title: fmt.Sprintf("Seed note %d", i+1),
				Href: fmt.Sprintf("/issues/SEED-1/artifacts/%s?q=what+do+the+seed+items+hold#b-%d", id, i+1)}
		}
		search.hits = append(search.hits, hit)
		search.bodies[hit.Key()] = fmt.Sprintf("The body of seed item %d.", i+1)
	}
	model := goingtest.NewModel(t, answer("The third seed item holds it: [SEED-3](3), not [SEED-17](16)."))
	stream := &answerStream{}
	if err := testAnswerer(t, model, going.AnswererConfig{}).Run(t.Context(), search.request("what do the seed items hold", stream), stream.emit); err != nil {
		t.Fatalf("Run: %v", err)
	}
	stream.ended(t)
	requests := model.Requests()
	if len(requests) != 1 {
		t.Fatalf("the model served %d calls, want 1", len(requests))
	}
	var asked string
	for _, message := range requests[0].Messages {
		if message.Role == "user" {
			asked += message.Content
		}
	}
	if got := strings.Count(asked, "\n--- item\n"); got != 15 {
		t.Fatalf("the call was given %d items, want the seed's first 15:\n%s", got, asked)
	}
	for n := 1; n <= 15; n++ {
		if !strings.Contains(asked, fmt.Sprintf("\nref: %d\n", n)) {
			t.Errorf("the call names no item by the reference %d:\n%s", n, asked)
		}
	}
	if strings.Contains(asked, "\nref: 16\n") || strings.Contains(asked, "Seed 17") {
		t.Errorf("the call was given a hit past the seed's first 15:\n%s", asked)
	}
	if strings.Contains(asked, "href") || strings.Contains(asked, "?q=") || strings.Contains(asked, "/artifacts/") {
		t.Errorf("the call carries an href:\n%s", asked)
	}
	if got := strings.Count(asked, "\nid: "); got != 8 || !strings.Contains(asked, "\nid: SEED-3\n") || strings.Contains(asked, "\nid: 00000000-") {
		t.Errorf("the call carries %d id lines, want one on each of the 8 issue hits and none on a document:\n%s", got, asked)
	}
	if sizes := stream.reported(t).SeedBodyChars; len(sizes) != 15 {
		t.Errorf("the seed's body sizes are %v, want one for each of its 15 hits", sizes)
	}
	if got := stream.count(contracts.GoingEventItem); got != 1 {
		t.Fatalf("the stream holds %d item frames, want the one the answer linked: %v", got, stream.names())
	}
	if item, ok := stream.first(t, contracts.GoingEventItem).Data.(going.ItemData); !ok || item.Href != search.hits[2].Href || item.ID != "SEED-3" {
		t.Errorf("the item frame is %+v, want hit 3's own href %s", item, search.hits[2].Href)
	}
	if got, want := stream.answer(), shownAs("The third seed item holds it: SEED-3, not SEED-17."); got != want {
		t.Errorf("the reader was shown %q, want %q, each link reduced to its words", got, want)
	}
}

// TestTheIssueTheQuestionNamesJoinsTheSeed: an issue key the question names joins the seed as an
// issue hit, with its body, where the seeding search's first 15 hits do not hold it: it is the
// seed's first item, reference 1, and the search's 15th hit is the one it replaces, so the seed
// stays at 15 hits. Production's search for "How many open issues does INFRA-6 have as children?"
// returned 20 hits and not INFRA-6 (INFRA-1588 S3, the parent's ruling of 08:3xZ). A key the
// first 15 hits already hold is not asked for again, and a key the run's author may not read
// (Named answers nothing for it) leaves the seed as search gave it.
func TestTheIssueTheQuestionNamesJoinsTheSeed(t *testing.T) {
	t.Parallel()
	const words = "How many open issues does DEMO-6 have as children, and what does DEMO-3 hold?"
	named := going.Hit{Kind: "issue", ID: "DEMO-6", Title: "The flock", Href: "/issues/DEMO-6"}
	for _, c := range []struct {
		name     string
		readable map[string]going.Hit
		reply    string
		first    string
		last     string
	}{
		{name: "a key the author may read", readable: map[string]going.Hit{"DEMO-6": named},
			reply: "[DEMO-6](1) has 24 open children.", first: "DEMO-6", last: "DEMO-14"},
		{name: "a key the author may not read", readable: nil,
			reply: "The closest is [DEMO-1](1).", first: "DEMO-1", last: "DEMO-15"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			search := &reads{fields: map[string]string{named.Key(): "status: in_progress; open children: 24"}, named: c.readable}
			for i := range 20 {
				hit := going.Hit{Kind: "issue", ID: fmt.Sprintf("DEMO-%d", i+1), Title: fmt.Sprintf("Hit %d", i+1), Href: fmt.Sprintf("/issues/DEMO-%d", i+1)}
				if hit.ID == "DEMO-6" {
					hit = going.Hit{Kind: "document", ID: "doc-6", Title: "A note", Href: "/issues/DEMO-2/spec"}
				}
				search.hits = append(search.hits, hit)
			}
			model := goingtest.NewModel(t, answer(c.reply))
			stream := &answerStream{}
			if err := testAnswerer(t, model, going.AnswererConfig{}).Run(t.Context(), search.request(words, stream), stream.emit); err != nil {
				t.Fatalf("Run: %v", err)
			}
			stream.ended(t)
			if len(search.asked) != 1 || len(search.asked[0]) != 1 || search.asked[0][0] != "DEMO-6" {
				t.Fatalf("the run asked for the named issues %v, want [[DEMO-6]]: DEMO-3 is among the first 15 hits", search.asked)
			}
			var asked string
			for _, message := range model.Requests()[0].Messages {
				if message.Role == "user" {
					asked += message.Content
				}
			}
			if got := strings.Count(asked, "\n--- item\n"); got != 15 {
				t.Fatalf("the call was given %d items, want 15", got)
			}
			if first := "\n--- item\nkind: issue\nid: " + c.first + "\n"; strings.Index(asked, first) != strings.Index(asked, "\n--- item\n") {
				t.Errorf("the seed's first item is not %s:\n%s", c.first, asked)
			}
			if !strings.Contains(asked, "\nid: "+c.last+"\n") || strings.Contains(asked, fmt.Sprintf("\nid: DEMO-%d\n", lastNumber(c.last)+1)) {
				t.Errorf("the seed's last hit is not %s, the search's rank-15 hit replaced by the named issue:\n%s", c.last, asked)
			}
		})
	}
}

// lastNumber is the number of an issue key such as DEMO-14.
func lastNumber(key string) int {
	var number int
	fmt.Sscanf(key[strings.LastIndex(key, "-")+1:], "%d", &number)
	return number
}

// TestTheRulesStateAnIssuesPullRequestAsTheAnswer: an issue hit's fields list its pull requests
// (api's goingItemText), and the rules the call carries tell the model that a pull request an
// issue lists answers a question of which pull request did that issue's work, stated as the
// answer. Without that rule the card, given INFRA-5534 with "pull requests: #5283 (merged)",
// answered "The items do not name the pull request outright. The closest is INFRA-5534, which is
// done with pull request #5283 merged", which the grader counted useful 1 time in 3 (INFRA-1588 S3,
// the parent's ruling of 08:3xZ). The rules before this one are the control: they hold no such
// sentence.
func TestTheRulesStateAnIssuesPullRequestAsTheAnswer(t *testing.T) {
	t.Parallel()
	model := goingtest.NewModel(t, answer("[DEMO-12](1) is the route."))
	stream := &answerStream{}
	if err := testAnswerer(t, model, going.AnswererConfig{}).Run(t.Context(), testReads().request("which pull request made the route", stream), stream.emit); err != nil {
		t.Fatalf("Run: %v", err)
	}
	stream.ended(t)
	var rules string
	for _, message := range model.Requests()[0].Messages {
		if message.Role == "system" {
			rules += message.Content
		}
	}
	for _, want := range []string{"pull requests", "state that pull request as the answer"} {
		if !strings.Contains(rules, want) {
			t.Errorf("the call's rules do not say %q:\n%s", want, rules)
		}
	}
}
