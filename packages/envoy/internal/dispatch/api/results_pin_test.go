package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAResultPinMustNameTheChecksCurrentWords(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "RESP", "Pinned result", "A spec\n")
	owner := "/api/v1/issues/" + issue.Key
	uploadDocument(t, handler, owner, "verification.md", siblingChecks)
	uploadDocument(t, handler, owner, "verification.md", siblingChecksReworded)
	uploadDocument(t, handler, owner, "verification.md", siblingChecksReworded+"\nOnly the document changed here.\n")
	ref := "dispatch://" + issue.Key + "/artifact/verification-md#b-k1"

	readRows := func(t *testing.T) (count, version int) {
		t.Helper()
		if err := database.Pool.QueryRow(t.Context(), `
			select count(*), coalesce(max(check_version), 0) from check_results where issue_key = $1
		`, issue.Key).Scan(&count, &version); err != nil {
			t.Fatalf("read result rows: %v", err)
		}
		return count, version
	}
	for _, row := range []struct {
		name, suffix string
		accepted     bool
	}{
		{"old words", "@v1", false},
		{"missing version", "@v2147483647", false},
		{"unpinned", "", true},
		{"version that wrote current words", "@v2", true},
		{"current version with unchanged words", "@v3", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			check := ref + row.suffix
			body := resultBody(check, "pass", headCommit, nil)
			before, _ := readRows(t)
			preview := dispatchRequest(t, handler, http.MethodPost, owner+"/results/dry-run", body, "alice")
			if row.accepted {
				if preview.Code != http.StatusOK {
					t.Errorf("preview %s: status=%d body=%s, want 200", check, preview.Code, preview.Body)
				}
			} else if code, message := refusalOf(t, preview); preview.Code != http.StatusBadRequest ||
				code != "UNKNOWN_CHECK" || !strings.Contains(message, "the current document version is v3") {
				t.Errorf("preview %s: status=%d body=%s, want 400 UNKNOWN_CHECK naming current version v3", check, preview.Code, preview.Body)
			}
			if count, _ := readRows(t); count != before {
				t.Errorf("preview %s changed the row count from %d to %d", check, before, count)
			}

			written := dispatchRequest(t, handler, http.MethodPost, owner+"/results", body, "alice")
			count, version := readRows(t)
			if !row.accepted {
				if code, message := refusalOf(t, written); written.Code != http.StatusBadRequest ||
					code != "UNKNOWN_CHECK" || !strings.Contains(message, "the current document version is v3") || count != before {
					t.Errorf("write %s: status=%d code=%q text=%q, added %d rows (highest check_version=%d), want 400 UNKNOWN_CHECK naming v3 and no new rows",
						check, written.Code, code, message, count-before, version)
				}
				return
			}
			if written.Code != http.StatusCreated || count != before+1 || version != 2 {
				t.Fatalf("write %s: status=%d body=%s, added %d result rows (highest check_version=%d), want 201 and one new row at v2",
					check, written.Code, written.Body, count-before, version)
			}
			if got := decodeBody[recordedResult](t, written).Result.CheckVersion; got != 2 {
				t.Errorf("result of %s: check_version=%d, want 2", check, got)
			}
		})
	}
}

func TestAResultPinRetryRefusesAProjectThatBecamePrivate(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, route string
		restore     bool
		personScope bool
	}{
		{name: "preview of stale pin", route: "/results/dry-run"},
		{name: "write with stale pin", route: "/results"},
		{name: "write with restored words", route: "/results", restore: true},
		{name: "write loses person sight during refresh", route: "/results", personScope: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const repo = "acme/widgets"
			held := make(chan struct{})
			release := make(chan struct{})
			stop := t.Context().Done()
			options := resultsGitHubOptions(t, map[string]bool{repo: true}, nil, "main",
				nil, nil, gitHubRoute{
					pattern: "GET /repos/" + repo + "/commits/" + headCommit,
					handler: func(w http.ResponseWriter, _ *http.Request) {
						select {
						case <-release:
						default:
							if offerCheckRead(held, struct{}{}, stop) != nil || awaitCheckGate(release, stop) != nil {
								return
							}
						}
						fmt.Fprintf(w, `{"sha":%q}`, headCommit)
					},
				})
			var read *heldResultVersionRead
			if tc.personScope {
				read = &heldResultVersionRead{held: make(chan struct{}), release: make(chan struct{})}
				options.tracer = read
			}
			rig := newPrivateProjectRig(t, options)
			token := scopedToken
			if tc.personScope {
				token = "person-scoped-token"
				rig.broker.Says(token, personScopedTokenAnswer(rig.caller.jkt))
			}
			setDefaultRepository(t, rig.handler, privateTestProject, repo)
			parent := rig.issue(t, privateTestProject, "Holds the pinned check", map[string]any{"spec": "# Spec"})
			child := rig.issue(t, brokerTestProject, "Records a result on its parent's check", map[string]any{"parent": parent})
			owner := "/api/v1/issues/" + parent
			document := uploadDocument(t, rig.handler, owner, "verification.md", siblingChecks).Artifact.ID
			path := "/api/v1/issues/" + child + tc.route
			ref := "dispatch://" + parent + "/artifact/verification-md#b-k1@v1"
			body := resultBody(ref, "pass", headCommit, nil)
			request := rig.caller.presenting(t, http.MethodPost, path, token, body).
				WithContext(context.WithValue(t.Context(), heldCheckReadKey{}, true))
			done := startResultRequest(rig.handler, request)

			select {
			case <-held:
			case response := <-done:
				t.Fatalf("result answered before looking up the commit: status=%d body=%s", response.Code, response.Body)
			case <-testwait.Context(t).Done():
				t.Fatal("the result neither looked up the commit nor answered")
			}
			uploadDocument(t, rig.handler, owner, "verification.md", siblingChecksReworded)
			requireIndexedAt(t, rig.database, document, 2)
			if tc.restore {
				uploadDocument(t, rig.handler, owner, "verification.md", siblingChecks)
				requireIndexedAt(t, rig.database, document, 3)
			}
			if read != nil {
				read.armed.Store(true)
				close(release)
				testwait.Receive(t, "the result retry to read the newer document version", read.held)
			}
			rig.makePrivate(t)
			before := rig.written(t, parent, child)
			if read != nil {
				close(read.release)
			} else {
				close(release)
			}

			response := testwait.Receive(t, "the result after the project became private", done)
			if after := rig.written(t, parent, child); after != before {
				t.Errorf("the retry changed %s to %s, want nothing written", before, after)
			}
			fresh := rig.send(t, token, http.MethodPost, path, body)
			if code, message := refusalOf(t, fresh); fresh.Code != http.StatusBadRequest ||
				code != "UNKNOWN_CHECK" || strings.Contains(message, "current document version") {
				t.Fatalf("fresh request: status=%d body=%s, want the missing-check refusal without a version", fresh.Code, fresh.Body)
			}
			if response.Code != fresh.Code || response.Body.String() != fresh.Body.String() {
				t.Errorf("retry: status=%d body=%s, want the fresh refusal: status=%d body=%s",
					response.Code, response.Body, fresh.Code, fresh.Body)
			}
		})
	}
}

func TestAResultPinWritesAfterTheBlockIndexCatchesUp(t *testing.T) {
	t.Parallel()
	t.Run("reworded check", func(t *testing.T) { resultPinWaitsForIndex(t, "k1", false) })
	t.Run("new check", func(t *testing.T) { resultPinWaitsForIndex(t, "k9", false) })
	t.Run("save races with the post-wait read", func(t *testing.T) { resultPinWaitsForIndex(t, "k1", true) })
}

func resultPinWaitsForIndex(t *testing.T, blockID string, saveDuringRead bool) {
	t.Helper()
	const blockBound = 20
	clock := newResultRetryClock()
	options := testServerOptions{clock: clock, deferBlockIndexBlocks: blockBound}
	var read *heldResultVersionRead
	if saveDuringRead {
		read = &heldResultVersionRead{held: make(chan struct{}), release: make(chan struct{})}
		options.tracer = read
	}
	handler, database, deps := newTestServer(t, options)
	issue := createInteractionIssue(t, handler, "RESP", "Pinned result waits for the index", "A spec\n")
	owner := "/api/v1/issues/" + issue.Key
	document := uploadDocument(t, handler, owner, "verification.md", siblingChecks).Artifact.ID
	uploadDocument(t, handler, owner, "verification.md",
		siblingChecksReworded+"\n:::check{#k9}\nThe new check runs.\n:::\n\n"+strings.Repeat("- A list item.\n", blockBound))
	if indexed := blockIndexVersion(t, database, document); indexed != nil {
		t.Fatalf("block index stands at v%d, want it owed", *indexed)
	}
	ref := "dispatch://" + issue.Key + "/artifact/verification-md#b-" + blockID + "@v2"
	request := newDispatchRequest(t, http.MethodPost, owner+"/results", resultBody(ref, "pass", headCommit, nil), "alice").
		WithContext(context.WithValue(t.Context(), heldCheckReadKey{}, true))
	recorded := startResultRequest(handler, request)
	retryAt := clock.awaitWait(t, recorded)
	wantVersion := 2
	if read == nil {
		reconcileBlockIndexPass(t, deps)
		requireIndexedAt(t, database, document, 2)
		clock.Set(retryAt)
	} else {
		// V3 indexes different words. The save of v4 must not be combined with v3's index stamp.
		uploadDocument(t, handler, owner, "verification.md", siblingChecks)
		requireIndexedAt(t, database, document, 3)
		read.armed.Store(true)
		clock.Set(retryAt)
		testwait.Receive(t, "the retry to read the current document version", read.held)
		uploadDocument(t, handler, owner, "verification.md", siblingChecksReworded)
		requireIndexedAt(t, database, document, 4)
		wantVersion = 4
		close(read.release)
	}
	response := testwait.Receive(t, "the result after reconciliation", recorded)
	if response.Code != http.StatusCreated {
		t.Fatalf("write %s after the index caught up: status=%d body=%s, want 201", ref, response.Code, response.Body)
	}
	if got := decodeBody[recordedResult](t, response).Result.CheckVersion; got != wantVersion {
		t.Errorf("result of %s: check_version=%d, want %d", ref, got, wantVersion)
	}
}

func startResultRequest(handler http.Handler, request *http.Request) <-chan *httptest.ResponseRecorder {
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		done <- response
	}()
	return done
}

// Observe the marked request's wait separately from background timers on the same clock.
type resultRetryClock struct {
	*clocktest.Fake
	waits chan time.Duration
}

func newResultRetryClock() *resultRetryClock {
	return &resultRetryClock{Fake: clocktest.New(time.Time{}), waits: make(chan time.Duration)}
}

func (c *resultRetryClock) Sleep(ctx context.Context, delay time.Duration) error {
	if ctx.Value(heldCheckReadKey{}) != nil {
		select {
		case c.waits <- delay:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return c.Fake.Sleep(ctx, delay)
}

func (c *resultRetryClock) awaitWait(t *testing.T, done <-chan *httptest.ResponseRecorder) time.Time {
	t.Helper()
	select {
	case duration := <-c.waits:
		if duration != time.Second {
			t.Fatalf("the request waited %s, want one second", duration)
		}
		at := c.Now().Add(time.Second)
		c.AwaitArmedAt(t, "the result's index retry", at)
		return at
	case response := <-done:
		t.Fatalf("the result answered without waiting for its index: status=%d body=%s", response.Code, response.Body)
	case <-testwait.Context(t).Done():
		t.Fatal("the result neither waited for its index nor answered")
	}
	return time.Time{}
}

type heldResultVersionRead struct {
	armed   atomic.Bool
	held    chan struct{}
	release chan struct{}
}

func (h *heldResultVersionRead) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if ctx.Value(heldCheckReadKey{}) != nil &&
		strings.Contains(data.SQL, "from artifact_versions") && strings.Contains(data.SQL, "max(") &&
		h.armed.CompareAndSwap(true, false) {
		close(h.held)
		_ = awaitCheckGate(h.release, ctx.Done())
	}
	return ctx
}

func (*heldResultVersionRead) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestAResultPinCanNameCurrentWordsAcrossADeferredIndexPass(t *testing.T) {
	t.Parallel()
	const blockBound = 20
	clock := newResultRetryClock()
	handler, database, deps := newTestServer(t, testServerOptions{clock: clock, deferBlockIndexBlocks: blockBound})
	issue := createInteractionIssue(t, handler, "RESP", "Check words indexed in one pass", "A spec\n")
	owner := "/api/v1/issues/" + issue.Key
	document := uploadDocument(t, handler, owner, "verification.md", siblingChecks).Artifact.ID
	large := siblingChecksReworded + "\n" + strings.Repeat("- A list item.\n", blockBound)
	uploadDocument(t, handler, owner, "verification.md", large)
	uploadDocument(t, handler, owner, "verification.md", large+"\nOnly the document changed here.\n")
	uploadDocument(t, handler, owner, "verification.md", large+"\nAnother edit outside the check.\n")
	if indexed := blockIndexVersion(t, database, document); indexed != nil {
		t.Fatalf("block index stands at v%d, want it owed", *indexed)
	}
	stale := "dispatch://" + issue.Key + "/artifact/verification-md#b-k1@v1"
	for _, path := range []string{owner + "/results/dry-run", owner + "/results"} {
		response := dispatchRequest(t, handler, http.MethodPost, path, resultBody(stale, "pass", headCommit, nil), "alice")
		if code, _ := refusalOf(t, response); response.Code != http.StatusBadRequest || code != "UNKNOWN_CHECK" {
			t.Errorf("%s before reconciliation: status=%d body=%s, want 400 UNKNOWN_CHECK", path, response.Code, response.Body)
		}
	}
	current := "dispatch://" + issue.Key + "/artifact/verification-md#b-k1@v4"
	for _, path := range []string{owner + "/results/dry-run", owner + "/results"} {
		request := newDispatchRequest(t, http.MethodPost, path, resultBody(current, "pass", headCommit, nil), "alice").
			WithContext(context.WithValue(t.Context(), heldCheckReadKey{}, true))
		done := startResultRequest(handler, request)
		clock.Set(clock.awaitWait(t, done))
		response := testwait.Receive(t, "the refused result with an owed index", done)
		if code, _ := refusalOf(t, response); response.Code != http.StatusConflict || code != "BLOCK_INDEX_OWED" {
			t.Errorf("%s with the current pin before reconciliation: status=%d body=%s, want 409 BLOCK_INDEX_OWED", path, response.Code, response.Body)
		}
	}
	var rows int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from check_results where issue_key = $1`, issue.Key).Scan(&rows); err != nil || rows != 0 {
		t.Errorf("pins before reconciliation: %d result rows (%v), want none", rows, err)
	}
	reconcileBlockIndexPass(t, deps)
	requireIndexedAt(t, database, document, 4)

	for _, pin := range []int{2, 3, 4} {
		ref := fmt.Sprintf("dispatch://%s/artifact/verification-md#b-k1@v%d", issue.Key, pin)
		response := dispatchRequest(t, handler, http.MethodPost, owner+"/results", resultBody(ref, "pass", headCommit, nil), "alice")
		if response.Code != http.StatusCreated {
			t.Errorf("write %s: status=%d body=%s, want 201", ref, response.Code, response.Body)
			continue
		}
		if got := decodeBody[recordedResult](t, response).Result.CheckVersion; got != 2 {
			t.Errorf("result of %s: check_version=%d, want 2", ref, got)
		}
	}
	retyped := ":::requirement{#k1}\nA requirement now holds this ID.\n:::\n\n" + strings.Repeat("- A list item.\n", blockBound)
	uploadDocument(t, handler, owner, "verification.md", retyped)
	ref := "dispatch://" + issue.Key + "/artifact/verification-md#b-k1@v5"
	response := dispatchRequest(t, handler, http.MethodPost, owner+"/results/dry-run", resultBody(ref, "pass", headCommit, nil), "alice")
	if code, _ := refusalOf(t, response); response.Code != http.StatusBadRequest || code != "UNKNOWN_CHECK" {
		t.Errorf("preview a requirement before the index catches up: status=%d body=%s, want 400 UNKNOWN_CHECK", response.Code, response.Body)
	}
}

func TestAResultPinStillMatchesAfterOnlyTheChecksBranchesChange(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "RESP", "Branches changed", "A spec\n")
	owner := "/api/v1/issues/" + issue.Key
	uploadDocument(t, handler, owner, "verification.md", siblingChecks)
	uploadDocument(t, handler, owner, "verification.md",
		strings.Replace(siblingChecks, `surface="cli"`, `surface="cli"`+wordsMovedBranch, 1))
	ref := "dispatch://" + issue.Key + "/artifact/verification-md#b-k1@v1"
	response := dispatchRequest(t, handler, http.MethodPost, owner+"/results", resultBody(ref, "pass", headCommit, nil), "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("write %s after a branch-only edit: status=%d body=%s, want 201", ref, response.Code, response.Body)
	}
}
