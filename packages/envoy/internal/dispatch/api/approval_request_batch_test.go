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
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// An approval request reads the document's approval twice inside its own transaction, once
// before and once after it opens or renews the ask, each a batch on that transaction
// (queueApprovals). Run in two concurrent waves, one on documents of their own
// and one on a single document, every request finishes, none fails, each document is left
// awaiting its one open request, and the transactions give every connection back. What one
// request answers in sequence - 201 for the first, 200 for a repeat - is reviews_test.go's
// (TestApprovalRequestOpensAnAskWhoseAnswerPinsAReviewToTheDocumentVersion).
func TestApprovalRequestsSentAtOnceReadTheirApprovalInTheirTransaction(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newInteractionServer(t, func(database *store.Store) docs.API {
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

	for index, code := range atOnce(documents) {
		if code != http.StatusCreated {
			t.Fatalf("request %d on its own document: status=%d, want 201", index, code)
		}
	}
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
	testwait.Returns(t, "the display-tree stores that the answers detached to end", served.detached.Wait)
	if use := database.Pool.Use(); use.InUse != 0 {
		t.Fatalf("connections still in use after every request answered: %d", use.InUse)
	}
}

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

// One approval request on a document with no request open costs at most twenty-five round trips,
// counted as the issue read's are (roundTrips): one for each statement it runs on its own and one
// for each batch, whatever that batch holds, beside the sight gate's one resolve of the caller's
// viewer before the handler, which the count requires once and leaves out (withoutViewerResolve),
// as it leaves out the sign-in lookup. The budget is a ceiling, and the enumeration below
// is where it goes today: the first eight read the coverage the answer reports, before the
// request's transaction opens (approvalCoverage); the ninth reads whether a session's credential
// must be asked for what it may receive; the fourteen after those are
// the transaction itself, and all but two of those are reads: this route's writes are queued and
// sent as one batch before the commit, which is what holds its transaction id to its database work
// (INFRA-636). The last two store the display trees of the texts it wrote, after the commit, as
// work the server detaches from the request (storeTreesDetached): no part of its answer, but run
// on a context of the request's, so they are its round trips too, and they are counted once that
// work has ended, as the ask reads count theirs (TestEachAskReadLooksItsCallerUpOnceARequest). In
// the order it sends them:
//
//  1. the artifact row the coverage is read for (loadArtifact);
//  2. a batch of 3: that artifact's versions, its latest review and its open approval request
//     (loadArtifactDetails, queueArtifactDetails);
//  3. the issue's spec and whether it has a plan (issueCoverage);
//  4. the spec's stamp - the version at its head and that row's transaction id - which its text
//     is read at (docs.Text, through requirementBlocksIn), from no cache, so the read loads it;
//  5. begin, that load's read-only snapshot;
//  6. the stamp again, with the count and the bytes of the stored updates up to it
//     (readStoredLog);
//  7. those updates, in order (eachUpdateThrough);
//  8. commit, which ends the text read; this spec marks no requirement, so the coverage asks
//     nothing further - no descendant walk and no count of what serves each requirement;
//  9. whether a project is private or a member limited (access.RecipientAccessRequired, through
//     prepareRecipientRequest), since the session that follows the new ask is then asked for its credential,
//     which no transaction may wait for;
//  10. begin, the request's own transaction;
//  11. the artifact row (loadArtifact);
//  12. a batch of 3: that artifact's versions, its latest review and its open approval request
//     (loadArtifactDetails, queueArtifactDetails);
//  13. a batch of 2: the owning issue's owner lock, and in the statement after it the row that
//     lock guards (requireOpenOwner, through store.LockOwnerAndRead). The lock assigns no
//     transaction id, and the read is a statement of its own because a statement's snapshot is
//     taken before it waits;
//  14. the document's settled version number (settledVersionNumber);
//  15. a batch of 3: the approval before the write - the latest review and the open request
//     (queueApprovals) - and, in one statement, the transaction's now(), which
//     dates the new ask's node and is the default its row's created_at takes, with the spec of the
//     document's issue, the question map its events name (requestApproval);
//  16. the open approval ask naming this document, which there is none of
//     (docs.OpenApprovalAskForDocuments);
//  17. the person this request reaches, which the answer names (askWaitingOnPerson, the one rule
//     every read of that person shares), read over the owner before the ask's row is queued;
//  18. the latest approved review the request carries (docs.LatestApprovedReview); the new ask's
//     id is drawn in the process (openApprovalAsk) and its time was read in 15, so neither costs
//     a round trip;
//  19. the question's references as they stand, which the replacement is planned against
//     (queueNewAskReferences, through refs.PlanReplace);
//  20. the ask's block state, read for its parts' plan (refs.PlanAskParts, through
//     refs.ReadItemIndex);
//  21. a batch of 22: the whole write phase, sent back to back - the ask's node, in its
//     document's project, which costs no read of its own since the document was read with its
//     project, and its author's (graphstore.AskFacts), in the four statements of the store's
//     node write (graphstore.QueueNodes: the read of the supertags the nodes are typed by, the
//     insert, the check that no node moves project, and the move); the ask row naming its node;
//     the references and the row the ask owes the grammar's re-index queue, deleted with them
//     (refs.Replacement.Queue); its block state, that state's row lock, and the part rows and part
//     texts of its question and options; the record of those parts as indexed, which deletes the
//     ask's row of the forms queue, and the clear of the queues that delete relays to
//     (refs.ItemIndexing.queueRecordIndexed); the ask.opened event in four statements - the
//     issue's owner lock, which this transaction holds already, the issue's row with the
//     transaction id (events.lockEventOwner), the insert, which moves the issue's last_seq, and
//     the event's own id written into its payload; the reference stamps of the references and of
//     the parts; the ask's authored_by and the base attributes the node write stated - its
//     visibility, its state and its project - appended under that event (graphstore.QueueCaused);
//     and the author's follow, its follower row marked for the ask's node in one statement, and
//     its followed_by stated under that ask.opened in the statement after it (asks.PlanFollowNewAsk,
//     which reads nothing for an ask this request creates);
//  22. the read of 9 again, beside the ask as the transaction stored it (refuseStoredRecipients): a
//     project can become private between the two, and the follow must not outlive that;
//  23. commit;
//  24. the display trees of the texts the ask.opened event carries - its question and both option
//     labels - stored in one statement by the publish path (storeEventDisplayTrees);
//  25. the display tree of the question the request wrote, stored by the route itself
//     (storeDisplayTrees): the route stores what it wrote whether or not the event it published
//     carried the same text, and the table keeps a tree it already holds (`on conflict do
//     nothing`). Each of these two stores is a goroutine of its own, so they reach the pool in
//     either order.
//
// What it does not send is the document the question's `#id`s would resolve against, which no
// read of the ask row this transaction has only queued can answer (refs.PendingAskDocument).
// The question is "Approve <document> (version N)?", with the requester's summary after it when
// there is one: it holds no `#` candidate, so neither the question nor the parts that carry it
// ever ask for that document, and the read is not made. A request whose summary writes a `#`
// pays it once for the two of them.
//
// The transaction takes its transaction id at the first write of 21, the insert of the ask's node,
// and gives it up at 23; the per-route window test measures that window, and this test bounds what
// the route sends around it. The one-phase route sent thirty-seven, its write statements each a
// round trip of its own between the reads.
func TestApprovalRequestsCostAtMostTwentyFiveRoundTrips(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	counter := &roundTrips{}
	traced := &store.Store{Pool: storetest.Traced(t, database.Pool, counter, nil)}
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{
		store:    traced,
		identity: headerIdentity(database),
		settle:   time.Hour,
	})
	first := createInteractionIssue(t, handler, "APPRC", "Warm the session record", "A spec")
	another := func(title string) model.Issue {
		t.Helper()
		created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
			"project": "APPRC", "title": title, "spec": "A spec",
		}, "alice")
		requireTaken(t, "create the issue "+title, created, http.StatusCreated)
		return decodeBody[model.Issue](t, created)
	}
	second, third := another("Count the request"), another("Repeat the request")
	if err := store.EnsureTextTreePartition(context.Background(), traced.Pool, pmdoc.DisplayTreeVersionNow()); err != nil {
		t.Fatalf("make the partition of display-tree version %d: %v", pmdoc.DisplayTreeVersionNow(), err)
	}
	measure := func(label, artifactID string) []string {
		t.Helper()
		counter.take()
		response := countedApprovalRequest(t, handler, artifactID)
		served.detached.Wait()
		counted := withoutViewerResolve(t, counter.take())
		if response.Code != http.StatusCreated {
			t.Fatalf("%s request approval: status=%d body=%s", label, response.Code, response.Body.String())
		}
		return counted
	}

	firstTrips := measure("first", first.PrimaryArtifactID)
	secondTrips := measure("second", second.PrimaryArtifactID)
	thirdTrips := measure("third", third.PrimaryArtifactID)
	const ceiling, firstUseBound = 25, 7
	if len(secondTrips) > ceiling {
		t.Fatalf("the second approval request made %d round trips, want at most %d:\n%s",
			len(secondTrips), ceiling, strings.Join(roundTripLines(secondTrips), "\n"))
	}
	if extra := len(firstTrips) - len(secondTrips); extra > firstUseBound {
		t.Fatalf("the session's first approval request made %d round trips (%d more than the second's %d), want at most %d more:\n%s",
			len(firstTrips), extra, len(secondTrips), firstUseBound, strings.Join(roundTripLines(firstTrips), "\n"))
	}
	if len(thirdTrips) != len(secondTrips) {
		t.Fatalf("the third approval request made %d round trips and the second %d; want the same once the session is remembered:\n%s",
			len(thirdTrips), len(secondTrips), strings.Join(roundTripLines(thirdTrips), "\n"))
	}
}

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
