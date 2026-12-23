package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// An approval request reads the document's versions and approval under its owner hold, with the
// approval read in the same batch as the versions (loadArtifactDetails). Run in
// two concurrent waves, one on documents of their own and one on a single document, every request
// finishes, none fails, each document is left awaiting its one open request, and the transactions
// give every connection back. What one
// request answers in sequence - 201 for the first, 200 for a repeat - is reviews_test.go's
// (TestApprovalRequestOpensAnAskWhoseAnswerPinsAReviewToTheDocumentVersion).
func TestApprovalRequestsSentAtOnceReadTheirApprovalInTheirTransaction(t *testing.T) {
	t.Parallel()
	handler, database := newInteractionHandler(t, func(database *store.Store) docs.API {
		documents := docs.New(docs.Deps{Store: database, Settle: time.Hour})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), documents) })
		return documents
	})
	first := createInteractionIssue(t, handler, "APPR", "Approve the first", "A spec")
	documents := []string{first.PrimaryArtifactID}
	for range 7 {
		response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": "APPR", "title": "Approve another", "spec": "A spec", "force": true,
		}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create issue: status=%d body=%s", response.Code, response.Body.String())
		}
		documents = append(documents, decodeBody[struct {
			PrimaryArtifactID string `json:"primary_artifact_id"`
		}](t, response).PrimaryArtifactID)
	}
	request := func(artifactID string) int {
		return sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/approval-requests",
			map[string]any{"actor": sessionActor()}).Code
	}
	// atOnce sends each of targets' requests at the same moment and answers their statuses, or
	// fails when one never answers: its one bound is the test binary's deadline (testwait.Receive).
	atOnce := func(targets []string) []int {
		t.Helper()
		statuses := make([]int, len(targets))
		var started, finished sync.WaitGroup
		started.Add(1)
		for index, artifactID := range targets {
			finished.Add(1)
			go func() {
				defer finished.Done()
				started.Wait()
				statuses[index] = request(artifactID)
			}()
		}
		done := make(chan struct{})
		go func() { finished.Wait(); close(done) }()
		started.Done()
		testwait.Receive(t, "every approval request sent at once to answer", done)
		return statuses
	}

	// At once, one each on eight documents: every one opens its document's ask.
	for index, code := range atOnce(documents) {
		if code != http.StatusCreated {
			t.Fatalf("request %d on its own document: status=%d, want 201", index, code)
		}
	}
	// At once, sixteen on one document that already has its request open. Each is 200: a request
	// that names no summary takes the open request's own, so the hand-back switch sees
	// summary == openSummary on a request waiting on the human (reviews.go, renewApprovalAsk),
	// which is neither the 409 a different summary would be refused with nor the hand-back that
	// would answer 201. Nothing in this test replies to the ask or writes a version, so the turn
	// every one of them reads is the human's.
	same := make([]string, 16)
	for index := range same {
		same[index] = documents[1]
	}
	for index, code := range atOnce(same) {
		if code != http.StatusOK {
			t.Fatalf("request %d on one document: status=%d, want 200", index, code)
		}
	}
	for _, artifactID := range documents {
		if got := readApproval(t, handler, artifactID); got.Approval == nil || got.Approval.State != "awaiting" || got.Approval.AskID == nil {
			t.Fatalf("document %s approval = %#v, want awaiting its open request", artifactID, got.Approval)
		}
	}
	if use := database.Pool.Use(); use.InUse != 0 {
		t.Fatalf("connections still in use after every request answered: %d", use.InUse)
	}
}

// countedApprovalRequest opens a document's approval request through the handler on a request a
// roundTrips counts (countedRead, issue_read_batch_test.go).
func countedApprovalRequest(t *testing.T, handler http.Handler, artifactID string) *httptest.ResponseRecorder {
	t.Helper()
	body, err := json.Marshal(map[string]any{"actor": sessionActor()})
	if err != nil {
		t.Fatalf("encode the approval request: %v", err)
	}
	ctx := context.WithValue(context.Background(), countedRead{}, true)
	request := httptest.NewRequestWithContext(ctx, http.MethodPost,
		"/api/v1/artifacts/"+artifactID+"/approval-requests", bytes.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer agent-token")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

// An approval request on a document with no request open costs at most twenty-three round trips,
// counted as the issue read's are (roundTrips): one for each standalone statement and one for
// each batch, beside the sight gate's one resolve of the caller's viewer before the handler, which
// the count requires once and leaves out (withoutViewerResolve), as it leaves out the sign-in
// lookup. Coverage is read before the owner hold, using only the artifact row. That row's
// immutable owner supplies the hold without another lookup. After BEGIN the document and its
// versions and approval are read under the held owner, so the latest version and approval need no
// second read. The writes still run in one batch before the commit; the two final statements store
// the display trees carried by the event and by the route, as work the server detaches from the
// request (storeTreesDetached), counted once that work has ended. They are included in the budget.
//
// The question has no #id candidate, so neither its references nor its parts read a pending
// document for resolution. A summary that names one pays for that read once for both.
//
// The transaction takes its transaction id at the first write and gives it up at commit.
// The per-route window test bounds that window; this test bounds the work around it too.
func TestApprovalRequestsCostAtMostTwentyThreeRoundTrips(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	counter := &roundTrips{}
	traced := &store.Store{Pool: storetest.Traced(t, database.Pool, counter, nil)}
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{
		store: traced,
		// The caller's identity is resolved on the untraced pool, so the count is the request's
		// own statements and not the sign-in lookup every request makes.
		identity: headerIdentity(database),
		// A settlement of the document is database work of its own on the same pool; a delay no
		// test run reaches keeps it out of the count.
		settle: time.Hour,
	})
	issue := createInteractionIssue(t, handler, "APPRC", "Count the request", "A spec")
	// A step-off boot has made the text_trees partition of its display-tree version before it
	// serves a request (cmd/dispatch's ensureTextTreePartitionAtBoot), so its display-tree stores
	// find that version in its pool's ensured set and send no catalog read; a step-on process, whose
	// partition migrate made, sends one at its first store. This server did not boot, so the test
	// makes the partition on the traced pool, before the count.
	if err := store.EnsureTextTreePartition(context.Background(), traced.Pool, pmdoc.DisplayTreeVersionNow()); err != nil {
		t.Fatalf("make the partition of display-tree version %d: %v", pmdoc.DisplayTreeVersionNow(), err)
	}
	counter.take()

	response := countedApprovalRequest(t, handler, issue.PrimaryArtifactID)
	// The display-tree stores run detached on a context of the request's, so a store is in the
	// count only once it has run, which the scheduler alone would otherwise decide: each is waited
	// for, and counted, before the count is taken.
	served.detached.Wait()
	counted := withoutViewerResolve(t, counter.take())
	if response.Code != http.StatusCreated {
		t.Fatalf("request approval: status=%d body=%s", response.Code, response.Body.String())
	}
	// A ceiling, not an equality: the round trips are counted through helpers several other
	// requests share, so an exact count reds this row for a change that sends one round trip
	// fewer and costs nothing. What the name states is the cost bound, including the pre-BEGIN hold
	// and the display trees stored after commit.
	const ceiling = 23
	if len(counted) > ceiling {
		t.Fatalf("the approval request made %d round trips, want at most %d:\n%s",
			len(counted), ceiling, strings.Join(roundTripLines(counted), "\n"))
	}
}

// roundTripLines is each counted round trip's first words, numbered, so a failure names what the
// request sent without printing whole statements.
func roundTripLines(counted []string) []string {
	lines := make([]string, len(counted))
	for index, statement := range counted {
		first := statement
		for _, line := range strings.Split(statement, "\n") {
			if first = strings.TrimSpace(line); first != "" {
				break
			}
		}
		lines[index] = strconv.Itoa(index+1) + ". " + first
	}
	return lines
}
