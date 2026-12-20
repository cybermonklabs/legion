package going_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/going/goingtest"
	"github.com/sjawhar/envoy/internal/contracts"
)

// TestTheSeedSpendsAtMost8000Characters: the seed's bodies are spent in the seeding search's rank
// order against one budget for the whole request, 8,000 characters: of the seed's 15 hits each
// with a body of 2,000 characters, the first bodies are given whole until the next would pass the
// budget, and every hit after it is given no body, so the first call's prompt carries at most
// 8,000 characters of bodies.
func TestTheSeedSpendsAtMost8000Characters(t *testing.T) {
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
	if total > 8000 || total == 0 {
		t.Fatalf("the seed's bodies come to %d characters (%v), want some and at most 8,000", total, sizes)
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
