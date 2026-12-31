package going_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/going/goingtest"
)

var (
	pageIssue = going.Hit{Kind: "issue", ID: "DEMO-1", Title: "Board redesign", Href: "/issues/DEMO-1"}
	firstHit  = going.Hit{Kind: "issue", ID: "DEMO-7", Title: "Board: drag to reorder columns", Href: "/issues/DEMO-7"}
)

// pageAsked runs the card for words asked on the page of DEMO-1, with DEMO-7 as the search's
// first hit, and gives back what the model was asked and the keys the run named.
func pageAsked(t *testing.T, words string, hits ...going.Hit) (string, [][]string) {
	t.Helper()
	search := &reads{hits: hits, named: map[string]going.Hit{pageIssue.ID: pageIssue}}
	model := goingtest.NewModel(t, answer("DEMO-1 has four open children."))
	answerer := testAnswerer(t, model, going.AnswererConfig{})
	stream := &answerStream{}
	request := search.request(words, stream)
	request.Page = pageIssue.ID
	if err := answerer.Run(t.Context(), request, stream.emit); err != nil {
		t.Fatalf("Run: %v", err)
	}
	stream.terminal(t)
	requests := model.Requests()
	if len(requests) == 0 {
		t.Fatal("the model was not asked")
	}
	var asked string
	for _, message := range requests[0].Messages {
		if message.Role == "user" {
			asked = message.Content
		}
	}
	return asked, search.asked
}

func TestThePagesIssueLeadsTheShortAnswerOverTheFirstSearchHit(t *testing.T) {
	for _, words := range []string{"What is the state of this issue's open children?", "what is still open"} {
		t.Run(words, func(t *testing.T) {
			asked, _ := pageAsked(t, words, firstHit)
			page, first := strings.Index(asked, "id: "+pageIssue.ID), strings.Index(asked, "id: "+firstHit.ID)
			if page < 0 || first < 0 || page > first {
				t.Fatalf("the model was given the page's issue %s at %d and the first hit %s at %d; want the page's issue first:\n%s",
					pageIssue.ID, page, firstHit.ID, first, asked)
			}
			if !strings.Contains(asked, "page of the issue "+pageIssue.ID) {
				t.Fatalf("the model was not told that the person asks on the page of %s, so \"this issue\" reads as the first hit:\n%s", pageIssue.ID, asked)
			}
		})
	}
}

func TestThePagesIssueLeadsOnceWhenTheSearchFoundItToo(t *testing.T) {
	asked, named := pageAsked(t, "what is still open", firstHit, pageIssue)
	if strings.Count(asked, "id: "+pageIssue.ID) != 1 || strings.Index(asked, "id: "+pageIssue.ID) > strings.Index(asked, "id: "+firstHit.ID) {
		t.Fatalf("want the page's issue once, before the first hit:\n%s", asked)
	}
	if len(named) != 0 {
		t.Fatalf("the run read %v by key, want no read: the search already held the page's issue", named)
	}
}

func TestWordsThatNameAnotherIssueKeepTheirOwnLead(t *testing.T) {
	asked, named := pageAsked(t, "what blocks DEMO-7", firstHit)
	for _, keys := range named {
		for _, key := range keys {
			if key == pageIssue.ID {
				t.Fatalf("the run read the page's issue %s for words that name DEMO-7", key)
			}
		}
	}
	if strings.Contains(asked, "id: "+pageIssue.ID) || strings.Contains(asked, "page of the issue") {
		t.Fatalf("the model was given the page's issue for words that name DEMO-7:\n%s", asked)
	}
}

func TestThePagesIssueAndAnIssueTheWordsNameAreReadWithTheirAsksAndSubIssues(t *testing.T) {
	other := going.Hit{Kind: "issue", ID: "DEMO-9", Title: "Search: highlight the matched words", Href: "/issues/DEMO-9"}
	for _, c := range []struct{ words, lead string }{
		{"which children are open", pageIssue.ID},
		{"what blocks DEMO-7", firstHit.ID},
	} {
		t.Run(c.words, func(t *testing.T) {
			search := &reads{hits: []going.Hit{firstHit, other}, named: map[string]going.Hit{pageIssue.ID: pageIssue}}
			model := goingtest.NewModel(t, answer("DEMO-1 has four open children."))
			stream := &answerStream{}
			request := search.request(c.words, stream)
			request.Page = pageIssue.ID
			if err := testAnswerer(t, model, going.AnswererConfig{}).Run(t.Context(), request, stream.emit); err != nil {
				t.Fatalf("Run: %v", err)
			}
			stream.terminal(t)
			var leads []string
			for _, hit := range search.bodied {
				if hit.Lead {
					leads = append(leads, hit.ID)
				}
			}
			if len(search.bodied) == 0 || !slices.Equal(leads, []string{c.lead}) {
				t.Fatalf("the bodies were read for %+v with leads %v, want %s alone read whole", search.bodied, leads, c.lead)
			}
		})
	}
}
