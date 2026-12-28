package api

import (
	"bufio"
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// TestShortCardWithdrawsAnItemLostBetweenItsSearchAndItsText: the search of a card found an item while its project was
// public, and the reader loses the project before the card reads the item's text. The model gets no text of it, but it can
// name the title that the search gave. The card keeps every found item as a source, so its open stream gives the
// withdrawal and not that title. The control is a card whose item stays public.
func TestShortCardWithdrawsAnItemLostBetweenItsSearchAndItsText(t *testing.T) {
	t.Parallel()
	f := seedProjectAccess(t, true)
	setVaultVisibility(t, f, model.ProjectPublic)
	host := httptest.NewServer(f.handler)
	defer host.Close()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	const opening = "Dispatch holds one item for this."
	reader := model.Actor{Kind: "user", ID: "bob"}
	type card struct {
		found  going.Hit
		run    string
		stream *bufio.Reader
	}
	start := func(item string) card {
		t.Helper()
		kind, id, _ := strings.Cut(item, " ")
		asked, err := f.served.recordGoingRequest(store.WithSystemWork(ctx), reader, "", "What does Dispatch hold?")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := appendGoingEvent(ctx, f.database.Pool, asked.ID, going.Text(opening)); err != nil {
			t.Fatal(err)
		}
		read, err := http.NewRequestWithContext(ctx, http.MethodGet, host.URL+"/api/v2/going-requests/"+asked.ID+"/stream", nil)
		if err != nil {
			t.Fatal(err)
		}
		read.Header.Set("X-Dispatch-User", reader.ID)
		response, err := host.Client().Do(read)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = response.Body.Close() })
		opened := card{found: going.Hit{Kind: kind, ID: id, Title: "title-of-" + kind + "-" + id}, run: asked.ID, stream: bufio.NewReader(response.Body)}
		if frame := nextShortCardFrame(t, opened.stream); response.StatusCode != http.StatusOK || !strings.Contains(frame, opening) {
			t.Fatalf("the card of %s opens with %d %q, want its first words", item, response.StatusCode, frame)
		}
		return opened
	}
	var cards []card
	for _, item := range append(slices.Clone(f.items["VAULT"]), f.items["OPEN"][0]) {
		cards = append(cards, start(item))
	}

	setVaultVisibility(t, f, model.ProjectPrivate)
	for index, each := range cards {
		lost := index < len(f.items["VAULT"])
		texts, err := f.served.goingBodies(each.run, reader)(store.WithSystemWork(ctx), []going.Hit{each.found})
		if err != nil {
			t.Fatalf("read the text of %s: %v", each.found.Title, err)
		}
		if _, given := texts[each.found.Key()]; given == lost {
			t.Errorf("the model is given a text of %s: %t, want %t", each.found.Title, given, !lost)
		}
		if _, err := appendGoingEvent(ctx, f.database.Pool, each.run, going.Text("It is "+each.found.Title+".")); err != nil {
			t.Fatal(err)
		}
		frame := nextShortCardFrame(t, each.stream)
		if named := strings.Contains(frame, each.found.Title); named == lost || strings.Contains(frame, contracts.GoingErrorAnswerWithdrawn) != lost {
			t.Errorf("the card of %s, lost: %t, streams %q; want the withdrawal alone where it is lost, and its words otherwise", each.found.Title, lost, frame)
		}
	}
}
