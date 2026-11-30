package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// questionMapAnswer is the body of GET /api/v1/references/questions as a client reads it.
type questionMapAnswer struct {
	Document  string             `json:"document"`
	Questions []questionMapEntry `json:"questions"`
}

// questionMapEntry is one question block of a question map answer.
type questionMapEntry struct {
	BlockID   string `json:"block_id"`
	Ask       string `json:"ask"`
	Reference string `json:"reference"`
}

// threeQuestionBlocks are the three question blocks the cost test's spec declares, by block id,
// each as a person writes it: a copy of one of them, uploaded as another document of the same
// issue, asks exactly what its source asks, so settlement makes it a copy of that source's ask
// (copied_from) rather than an ask of its own.
var threeQuestionBlocks = []struct{ id, question string }{
	{"q1", "Which region goes first?"},
	{"q2", "Which owner holds the rollout?"},
	{"q3", "Ship on Monday?"},
}

// questionBlockText is the question block id asking question, as threeQuestionBlocks writes it.
func questionBlockText(id, question string) string {
	return ":::ask{#" + id + " urgency=\"med\" multiple=\"false\"}\n" + question + "\n:::\n"
}

// GET /api/v1/references/questions reads the question map of a document with one statement to
// Postgres: whether the reader may see the document, its latest version and the asks of its
// blocks the reader may see. It sends a second statement only for a block copied from another
// document, whose ask it reads there, and the read of a comment's map adds the one statement that
// finds the comment's document. Each read answers the questions of its document the reader may
// see: alice may see every ask, and q2's ask is reserved for its author, so bob's map holds no q2,
// nor the copy of it.
func TestAQuestionMapOfADocumentCostsOneStatement(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	counter := &roundTrips{}
	traced := &store.Store{Pool: storetest.Traced(t, database.Pool, counter, nil)}
	handler, _, _ := newTestServer(t, testServerOptions{
		store: traced,
		// The caller's identity is resolved on the untraced pool, so the count is the read's own
		// statements and not the sign-in lookup every request makes on the request's context.
		identity: headerIdentity(database),
	})

	spec := "# Spec\n\nThe rollout plan.\n\n"
	for _, block := range threeQuestionBlocks {
		spec += "\n" + questionBlockText(block.id, block.question)
	}
	issue := createInteractionIssue(t, handler, "QMAP", "Three questions", spec)
	asks := map[string]string{}
	for _, block := range threeQuestionBlocks {
		awaitIndexedAskBlock(t, handler, issue.PrimaryArtifactID, block.id, block.question)
		asks[block.id] = blockAskID(t, handler, issue.Key, block.id)
	}

	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "QMAP", "title": "No question", "spec": "# Spec\n\nNo question block here, though it names #q1.\n",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create the issue with no question block: status=%d body=%s", created.Code, created.Body.String())
	}
	plain := decodeBody[struct {
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}](t, created).PrimaryArtifactID

	uploaded := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{
		"actor": sessionActor(), "name": "rollout-record.md", "content": questionBlockText("q2", threeQuestionBlocks[1].question),
	})
	if uploaded.Code != http.StatusCreated {
		t.Fatalf("upload the copy of q2: status=%d body=%s", uploaded.Code, uploaded.Body.String())
	}
	copied := decodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, uploaded).Artifact.ID
	awaitDocumentText(t, handler, copied, "the copy of q2", contains(`copied_from="`+asks["q2"]+`"`), nil)

	commented := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "Settle #q2 before #6224 lands.",
	}, "alice")
	if commented.Code != http.StatusCreated {
		t.Fatalf("comment on the issue: status=%d body=%s", commented.Code, commented.Body.String())
	}
	comment := decodeBody[struct {
		ID string `json:"id"`
	}](t, commented).ID

	reserveAskForItsAuthor(t, database, asks["q2"], privateNodeAuthor())
	awaitSettled(t, database, issue.PrimaryArtifactID, plain, copied)

	ask := func(block string) questionMapEntry {
		return questionMapEntry{BlockID: block, Ask: asks[block], Reference: "dispatch://" + issue.Key + "/ask/" + asks[block]}
	}
	everyAsk := []questionMapEntry{ask("q1"), ask("q2"), ask("q3")}
	withoutQ2 := []questionMapEntry{ask("q1"), ask("q3")}
	counter.take()
	for _, read := range []struct {
		name, kind, id string
		statements     int
		document       string
		alice, bob     []questionMapEntry
	}{
		{"a document with no question block", "artifact", plain, 1, plain, nil, nil},
		{"a document with three settled question blocks", "artifact", issue.PrimaryArtifactID, 1, issue.PrimaryArtifactID, everyAsk, withoutQ2},
		{"a document with a copied block", "artifact", copied, 2, copied, []questionMapEntry{ask("q2")}, nil},
		{"a comment that names its document", "comment", comment, 2, issue.PrimaryArtifactID, everyAsk, withoutQ2},
	} {
		t.Run(read.name, func(t *testing.T) {
			for _, reader := range []struct {
				login string
				want  []questionMapEntry
			}{{"alice", read.alice}, {"bob", read.bob}} {
				response := countedQuestionMapRead(handler, reader.login, read.kind, read.id)
				// The request layer's own statements (the viewer's resolution on the system
				// store, and the request store's begin with the viewer's settings) are the same
				// for every read and none of the read's, so they are left out, as the priorities
				// harness leaves them out (requestLayerStatement).
				statements := slices.DeleteFunc(counter.take(), requestLayerStatement)
				if response.Code != http.StatusOK {
					t.Fatalf("%s reads the question map of %s %s: status=%d body=%s", reader.login, read.kind, read.id, response.Code, response.Body.String())
				}
				if len(statements) != read.statements {
					t.Errorf("%s's read of the question map of %s %s sent %d statements, want %d: %q",
						reader.login, read.kind, read.id, len(statements), read.statements, statements)
				}
				answer := decodeBody[questionMapAnswer](t, response)
				want := reader.want
				if want == nil {
					want = []questionMapEntry{}
				}
				if answer.Document != read.document || !slices.Equal(answer.Questions, want) {
					t.Errorf("%s reads the question map of %s %s as %+v, want document %s with questions %+v",
						reader.login, read.kind, read.id, answer, read.document, want)
				}
			}
		})
	}
}

// countedQuestionMapRead reads the question map of source kind id as login, on a request a
// roundTrips counts.
func countedQuestionMapRead(handler http.Handler, login, kind, id string) *httptest.ResponseRecorder {
	ctx := context.WithValue(context.Background(), countedRead{}, true)
	request := httptest.NewRequestWithContext(ctx, http.MethodGet,
		"/api/v1/references/questions?kind="+url.QueryEscape(kind)+"&id="+url.QueryEscape(id), nil)
	request.Header.Set("X-Dispatch-User", login)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

// reserveAskForItsAuthor moves the store's node of ask to visibility author, through the store's
// own writer, as TestAPersonPageDecidesAndListsInOneSnapshot reserves a comment: no route writes
// such an ask yet. The node must be author's own, or no reader would see the ask and the read of
// the reader who may see it would prove nothing.
func reserveAskForItsAuthor(t *testing.T, database *store.Store, ask string, author model.Actor) {
	t.Helper()
	ctx := context.Background()
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		node, found, err := graphstore.ReadNode(ctx, tx, graphstore.KindAsk, ask)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("the store holds no node of ask %s", ask)
		}
		if node.MadeBy.Kind != author.Kind || node.MadeBy.ID != author.ID {
			return fmt.Errorf("the node of ask %s was made by %+v, not by %+v", ask, node.MadeBy, author)
		}
		node.Visibility = graphstore.VisibilityAuthor
		return graphstore.Write(ctx, tx, []graphstore.Node{node}, nil)
	}); err != nil {
		t.Fatalf("reserve ask %s for its author: %v", ask, err)
	}
}
