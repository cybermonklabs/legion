package api

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestShortCardDoesNotReplayRevokedCitations(t *testing.T) {
	t.Parallel()
	f := seedProjectAccess(t, true)
	setVaultVisibility(t, f, model.ProjectPublic)
	key := strings.TrimPrefix(f.items["VAULT"][0], "issue ")
	publicKey := strings.TrimPrefix(f.items["OPEN"][0], "issue ")
	ctx := store.WithSystemWork(t.Context())
	put := func(key, marker string) string {
		t.Helper()
		asked, err := f.served.recordGoingRequest(store.WithSystemWork(ctx), model.Actor{Kind: "user", ID: "bob"}, "", "Where is it?")
		if err != nil {
			t.Fatal(err)
		}
		for _, event := range []going.Event{going.Text(marker), going.Item(going.Hit{Kind: "issue", ID: key, Title: marker, Href: "/issues/" + key})} {
			if _, err := appendGoingEvent(ctx, f.database.Pool, asked.ID, event); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := endGoingRun(ctx, f.database.Pool, asked.ID, going.End(3, 1)); err != nil {
			t.Fatal(err)
		}
		return asked.ID
	}
	private := put(key, "vault answer marker")
	public := put(publicKey, "public answer marker")
	read := func(id string) string {
		t.Helper()
		return wantStatus(t, "read a completed card", dispatchRequest(t, f.handler, http.MethodGet,
			"/api/v2/going-requests/"+id+"/stream", nil, "bob"), http.StatusOK).Body.String()
	}
	wantStatus(t, "source before revocation", dispatchRequest(t, f.handler, http.MethodGet, "/api/v1/issues/"+key, nil, "bob"), http.StatusOK)
	if body := read(private); !strings.Contains(body, key) || !strings.Contains(body, "vault answer marker") {
		t.Fatalf("original public card did not contain its citation: %s", body)
	}
	setVaultVisibility(t, f, model.ProjectPrivate)
	wantStatus(t, "source after revocation", dispatchRequest(t, f.handler, http.MethodGet, "/api/v1/issues/"+key, nil, "bob"), http.StatusNotFound)
	if body := read(private); strings.Contains(body, key) || strings.Contains(body, "vault answer marker") || !strings.Contains(body, "ANSWER_WITHDRAWN") {
		t.Fatalf("card replay did not withdraw its newly private citation and answer: %s", body)
	}
	if body := read(public); !strings.Contains(body, publicKey) || !strings.Contains(body, "public answer marker") {
		t.Fatalf("unrelated public card was also withdrawn: %s", body)
	}
}

func nextShortCardFrame(t *testing.T, stream *bufio.Reader) string {
	t.Helper()
	var frame strings.Builder
	for {
		line, err := stream.ReadString('\n')
		frame.WriteString(line)
		if err != nil && !errors.Is(err, io.EOF) {
			t.Fatalf("read the card's stream after %q: %v", frame.String(), err)
		}
		if line == "\n" || err != nil {
			return frame.String()
		}
	}
}

// The model reads the kind, id and title of every item the seed gives it, and its words can name
// one before the answer cites it, or without citing it at all. A reader who loses one of those
// items partway through the answer gets the withdrawal on the next read, not the next words.
func TestShortCardWithdrawsMidAnswerAnItemItsModelWasGivenAndItsReaderLost(t *testing.T) {
	t.Parallel()
	f := seedProjectAccess(t, true)
	setVaultVisibility(t, f, model.ProjectPublic)
	host := httptest.NewServer(f.handler)
	defer host.Close()
	ctx, cancel := context.WithTimeout(store.WithSystemWork(t.Context()), time.Minute)
	defer cancel()
	caller, human, err := f.served.optionalActor(newDispatchRequest(t, http.MethodGet, "/api/v2/going-requests", nil, "bob"))
	if err != nil || !human {
		t.Fatalf("resolve bob: human=%t err=%v", human, err)
	}
	const opening = "Dispatch holds one item for this."
	type card struct {
		item, title string
		run         string
		stream      *bufio.Reader
	}
	start := func(item string) card {
		t.Helper()
		kind, id, _ := strings.Cut(item, " ")
		asked, err := f.served.recordGoingRequest(store.WithSystemWork(ctx), model.Actor{Kind: "user", ID: "bob"}, "", "What does Dispatch hold?")
		if err != nil {
			t.Fatal(err)
		}
		c := card{item: item, title: "title-of-" + kind + "-" + id, run: asked.ID}
<<<<<<< 05a4f6ee
		if _, err := f.served.goingBodies(c.run, caller)(store.WithSystemWork(ctx), []going.Hit{{Kind: kind, ID: id, Title: c.title}}); err != nil {
||||||| d853902591c6066fe414bd7f2036c97f2a665487
		if _, err := f.served.goingBodies(c.run)(store.WithSystemWork(ctx), []going.Hit{{Kind: kind, ID: id, Title: c.title}}); err != nil {
=======
		if _, err := f.served.goingBodies(c.run, model.Actor{Kind: "user", ID: "bob"})(store.WithSystemWork(ctx), []going.Hit{{Kind: kind, ID: id, Title: c.title}}); err != nil {
>>>>>>> origin/legion/i19-e812
			t.Fatalf("give %s to the model of run %s: %v", item, c.run, err)
		}
		if _, err := appendGoingEvent(ctx, f.database.Pool, c.run, going.Text(opening)); err != nil {
			t.Fatal(err)
		}
		read, err := http.NewRequestWithContext(ctx, http.MethodGet, host.URL+"/api/v2/going-requests/"+c.run+"/stream", nil)
		if err != nil {
			t.Fatal(err)
		}
		read.Header.Set("X-Dispatch-User", "bob")
		res, err := host.Client().Do(read)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = res.Body.Close() })
		if res.StatusCode != http.StatusOK {
			t.Fatalf("open the card of %s: status %d", item, res.StatusCode)
		}
		c.stream = bufio.NewReader(res.Body)
		if frame := nextShortCardFrame(t, c.stream); !strings.Contains(frame, opening) {
			t.Fatalf("the card of %s, which bob can read, opened with %q, want its first words", item, frame)
		}
		return c
	}
	var vault []card
	for _, item := range f.items["VAULT"] {
		vault = append(vault, start(item))
	}
	open := start(f.items["OPEN"][0])
	setVaultVisibility(t, f, model.ProjectPrivate)
	vaultIssue := strings.TrimPrefix(f.items["VAULT"][0], "issue ")
	wantStatus(t, "the vault's issue after revocation", dispatchRequest(t, f.handler, http.MethodGet, "/api/v1/issues/"+vaultIssue, nil, "bob"), http.StatusNotFound)
	for _, c := range append(vault, open) {
		if _, err := appendGoingEvent(ctx, f.database.Pool, c.run, going.Text("It is "+c.title+".")); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range vault {
		if frame := nextShortCardFrame(t, c.stream); strings.Contains(frame, c.title) || !strings.Contains(frame, contracts.GoingErrorAnswerWithdrawn) {
			t.Errorf("after bob lost %s, given to the model and not yet cited, its card streamed %q, want the withdrawal and not the item's title", c.item, frame)
		}
	}
	if frame := nextShortCardFrame(t, open.stream); !strings.Contains(frame, open.title) {
		t.Errorf("the card of %s, which bob can still read, streamed %q, want its next words", open.item, frame)
	}
}

func TestShortCardRefusesUnknownSourceKinds(t *testing.T) {
	t.Parallel()
	_, database, deps, served := newRegisteredTestServer(t, testServerOptions{})
	asked, err := directServer(deps).recordGoingRequest(t.Context(), model.Actor{Kind: "user", ID: "alice"}, "", "What does Dispatch hold?")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(t.Context(), `insert into going_request_sources (request_id, kind, item_id) values ($1::uuid, 'unknown', 'not-an-item')`, asked.ID); err != nil {
		t.Fatal(err)
	}
	reader := model.BrowserActor("alice")
	request := served.requestContext(withRequestViewer(t.Context(), reader))
	if visible, err := served.canReplayShortCard(request, asked.ID, reader); err != nil || visible {
		t.Fatalf("unknown source kind replayable=%t (%v), want false", visible, err)
	}
}
