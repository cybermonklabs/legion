package api

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// The read of a run's own address answers the frames its answer stored. Once the reader can no
// longer read an item the answer cited, a post whose text the run gave its model, or a search hit
// the run gave its model without its text, the read answers the withdrawal alone: none of the
// stored text or citations.
func TestTheGraphReadOfARunWithdrawsItWhenItsReaderLosesASource(t *testing.T) {
	t.Parallel()
	f := seedProjectAccess(t, true)
	setVaultVisibility(t, f, model.ProjectPublic)
	ctx := t.Context()
	vaultIssue := strings.TrimPrefix(f.items["VAULT"][0], "issue ")
	vaultComment := strings.TrimPrefix(f.items["VAULT"][4], "comment ")
	openIssue := strings.TrimPrefix(f.items["OPEN"][0], "issue ")
	type run struct{ id, marker, source string }
	answer := func(marker, source string, given []going.Hit, read bool, cited *going.Hit) run {
		t.Helper()
		asked, err := f.served.recordGoingRequest(ctx, model.Actor{Kind: "user", ID: "bob"}, "", "Where is it?")
		if err != nil {
			t.Fatal(err)
		}
		texts := map[string]going.Body{}
		if read {
			for _, hit := range given {
				texts[hit.Key()] = going.Body{Passage: "The passage the model read."}
			}
		}
		if err := f.served.recordGoingSources(ctx, asked.ID, given, texts); err != nil {
			t.Fatalf("record the sources run %s gave its model: %v", asked.ID, err)
		}
		if read {
			if _, err := f.database.Pool.Exec(ctx, `delete from going_request_sources where request_id = $1::uuid`, asked.ID); err != nil {
				t.Fatalf("leave run %s with its read posts alone, as a run asked before the sources table: %v", asked.ID, err)
			}
		}
		events := []going.Event{going.Text(marker)}
		if cited != nil {
			events = append(events, going.Item(*cited))
		}
		for _, event := range events {
			if _, err := appendGoingEvent(ctx, f.database.Pool, asked.ID, event); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := endGoingRun(ctx, f.database.Pool, asked.ID, going.End(3, len(events)-1)); err != nil {
			t.Fatal(err)
		}
		return run{id: asked.ID, marker: marker, source: source}
	}
	cites := answer("The vault issue's answer marker.", "the vault issue it cited", nil, false,
		&going.Hit{Kind: "issue", ID: vaultIssue, Title: "vault title marker", Href: "/issues/" + vaultIssue})
	reads := answer("The vault comment's answer marker.", "the vault comment it read", []going.Hit{{Kind: "comment", ID: vaultComment}}, true, nil)
	gave := answer("The vault hit's answer marker.", "the vault issue it was given as a search hit", []going.Hit{{Kind: "issue", ID: vaultIssue}}, false, nil)
	open := answer("The open issue's answer marker.", "the open issue it cited", nil, false,
		&going.Hit{Kind: "issue", ID: openIssue, Title: "open title marker", Href: "/issues/" + openIssue})
	read := func(r run) string {
		t.Helper()
		address := "dispatch://" + graphstore.KindInteraction + "/" + r.id
		response := wantStatus(t, "bob's read of "+address, dispatchRequest(t, f.handler, http.MethodGet,
			"/api/v1/references?"+url.Values{"from": {address}}.Encode(), nil, "bob"), http.StatusOK)
		node := decodeBody[model.GraphReferences](t, response).Node
		if node.Ref != address {
			t.Fatalf("bob's read of %s answers the node %+v, want his run", address, node)
		}
		frames, err := json.Marshal(node.Frames)
		if err != nil {
			t.Fatal(err)
		}
		return string(frames)
	}
	for _, r := range []run{cites, reads, gave, open} {
		if frames := read(r); !strings.Contains(frames, r.marker) {
			t.Fatalf("before any access changed, the run that used %s answers %s, want its text", r.source, frames)
		}
	}
	setVaultVisibility(t, f, model.ProjectPrivate)
	wantStatus(t, "the vault's issue after revocation", dispatchRequest(t, f.handler, http.MethodGet, "/api/v1/issues/"+vaultIssue, nil, "bob"), http.StatusNotFound)
	for _, r := range []run{cites, reads, gave} {
		frames := read(r)
		if strings.Contains(frames, r.marker) || strings.Contains(frames, "vault title marker") || strings.Contains(frames, vaultIssue) ||
			!strings.Contains(frames, contracts.GoingErrorAnswerWithdrawn) {
			t.Errorf("after bob lost %s, the read of its run's address answers %s, want the withdrawal alone", r.source, frames)
		}
	}
	if frames := read(open); !strings.Contains(frames, open.marker) || strings.Contains(frames, contracts.GoingErrorAnswerWithdrawn) {
		t.Errorf("the run that used %s, which bob can still read, answers %s, want its text", open.source, frames)
	}
}
