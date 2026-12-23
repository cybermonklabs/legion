package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The results write takes the owner locks of the recording issue and of the check's issue
// (lockIssueOwners), and those locks serialise every writer of either issue. It also judges the
// result by the check's words, which live in the live Verification document: a read that for a
// document no room holds is a cold read bounded by a minute (docs/read_cache.go). This file holds
// the writer that must not wait behind that read.

// Every wait the test's own goroutine makes on the held request - a handshake, or the request's
// answer - is testwait.Receive, whose one bound is the test binary's deadline less testwait's
// margin: a route that stops taking a step - a comparison dropped, a read moved back under the
// locks - fails the test naming the step that never came, and a step that is merely slow is no
// failure. The held read's own waits run on the request's goroutine, which cannot fail the test,
// and end with the test (awaitCheckGate, offerCheckRead).

// heldCheckReadKey marks the one request whose document reads this file's service holds. Every
// other caller of the same service - the uploads that seed the fixture, the PATCH beside the held
// read - reads straight through, so only the marked route is held.
type heldCheckReadKey struct{}

// heldCheckReads is the document service with the marked request's reads of one document held
// until the test lets each go. The first such read is the route's own resolve of the check, which
// runs before the transaction opens: it is held there until the test has written the version that
// rewords the check, so the route reaches its locks carrying words a version has replaced. The
// read after it - the read the moved version or digest needs - says when it started and is held
// again, so the test can look at the issue's owner lock, and make a writer of the same issue,
// while that read is still under way.
type heldCheckReads struct {
	docs.API
	// artifactID is the Verification document; reads of anything else pass straight through.
	artifactID string
	// stop is closed when the test ends (t.Context), which ends a read the test never let go.
	stop <-chan struct{}
	// resolved is closed when the route's resolve reaches the document; release lets it go on.
	resolved chan struct{}
	release  chan struct{}
	// reading is closed when the read a moved version or digest needs starts; reread lets it go
	// on.
	reading     chan struct{}
	reread      chan struct{}
	resolveOnce sync.Once
	readingOnce sync.Once
}

func (d *heldCheckReads) Text(ctx context.Context, artifactID string) (string, error) {
	if artifactID != d.artifactID || ctx.Value(heldCheckReadKey{}) == nil {
		return d.API.Text(ctx, artifactID)
	}
	resolve := false
	d.resolveOnce.Do(func() { resolve = true })
	if resolve {
		close(d.resolved)
		if err := awaitCheckGate(d.release, d.stop); err != nil {
			return "", err
		}
		return d.API.Text(ctx, artifactID)
	}
	reading := false
	d.readingOnce.Do(func() { reading = true })
	if reading {
		close(d.reading)
		if err := awaitCheckGate(d.reread, d.stop); err != nil {
			return "", err
		}
	}
	return d.API.Text(ctx, artifactID)
}

// A results write whose check was reworded between its resolve and its locks reads the check's
// words again - and reads them with the two issues' owner locks given back, never while it holds
// them. While that read is held, no transaction holds the issue's owner lock, and a PATCH of the
// recording issue, which takes that lock, answers: the read cannot end until the test lets it go,
// so the PATCH did not wait it out. No clock decides either. Before the read moved out of the
// locked window, a PATCH waited the whole read out, which for a document no room holds is a cold
// read of up to a minute (docs/read_cache.go).
//
// The result recorded is still judged by the check as the transaction that writes it sees the
// check: the version the second upload wrote and the digest it left, not the ones the resolve
// read.
func TestAResultsWriteReadsTheChecksWordsWithBothIssuesOwnerLocksFree(t *testing.T) {
	t.Parallel()
	reads := &heldCheckReads{
		stop:     t.Context().Done(),
		resolved: make(chan struct{}),
		release:  make(chan struct{}),
		reading:  make(chan struct{}),
		reread:   make(chan struct{}),
	}
	handler, database := newInteractionHandler(t, func(database *store.Store) docs.API {
		service := docs.New(docs.Deps{Store: database, Settle: time.Hour})
		shutDownAtEnd(t, service)
		reads.API = service
		return reads
	})
	var releasing, rereading sync.Once
	release := func() { releasing.Do(func() { close(reads.release) }) }
	reread := func() { rereading.Do(func() { close(reads.reread) }) }
	// However this test ends, both held reads are let go at once, so the marked request ends.
	defer release()
	defer reread()

	issue := createInteractionIssue(t, handler, "RESL", "A check reworded under the write", "A spec\n")
	verification := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", siblingChecks)
	reads.artifactID = verification.Artifact.ID

	marked := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), heldCheckReadKey{}, true)))
	})
	recorded := make(chan *httptest.ResponseRecorder, 1)
	go func() { recorded <- recordResult(t, marked, issue.Key, resultBody("k1", "pass", headCommit, nil)) }()

	// The route has read the version and digest the index holds for k1 and is reading the
	// document for the words they name, holding no lock of its own. This version moves both, so
	// what it read is stale before it reaches its locks.
	testwait.Receive(t, "the route's resolve to reach the check's words", reads.resolved)
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", siblingChecksReworded)
	release()

	// The read the moved version or digest needs has started and is held. The results write takes
	// the owner locks of the issue it records on and of the check's issue, here one issue, so
	// while this read is held no transaction may hold that issue's owner lock.
	testwait.Receive(t, "the results write to read the check's words again", reads.reading)
	if holder := readIssueOwnerLockHolder(t, database, issue.Key); holder != nil {
		t.Fatalf("while the results write reads the check's words again, %s's owner lock is held by %s: the write holds its issues' owner locks across that read",
			issue.Key, holder)
	}
	// A PATCH of the same issue takes that issue's owner lock. It answers only if no one holds it
	// across the held read, which ends only once this test lets it go below.
	patched := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		patched <- dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key,
			map[string]any{"labels_add": []string{"waited"}}, "alice")
	}()
	patch := testwait.Receive(t, "a PATCH of "+issue.Key+" while the results write's read of the check's words is held", patched)
	reread()
	if patch.Code != http.StatusOK {
		t.Fatalf("PATCH the issue beside the results write: status=%d body=%s", patch.Code, patch.Body.String())
	}

	response := testwait.Receive(t, "the results write to answer", recorded)
	if response.Code != http.StatusCreated {
		t.Fatalf("record the result: status=%d body=%s", response.Code, response.Body.String())
	}
	result := decodeBody[recordedResult](t, response)
	if result.Result.CheckVersion != 2 {
		t.Errorf("the result records the check at version %d, want 2: the version the transaction that wrote it saw", result.Result.CheckVersion)
	}
	// The pull-request line carries the role's own reading and not the check's words
	// (checkResultLine), so the reading the result was judged by is read off the row: the digest
	// it records is the one the index holds for k1 now, which the second upload's version wrote.
	if digest := checkOf(t, readResults(t, handler, issue.Key), "k1").SHA256; result.Result.CheckSHA256 != digest {
		t.Errorf("the result records the digest %q, want %q: the check as the version this write saw left it",
			result.Result.CheckSHA256, digest)
	}
}

// contendedCheckReads holds the marked request at each of its first two reads of the
// Verification document and lets the test write a version while it waits, so the version and
// digest the route carries into its locks are stale at both of its attempts
// (resolutionAttempts). Only the marked request's reads of that one document are held; every
// other caller reads straight through, which is what lets the test write those versions. The
// read counter is touched by the marked request alone, whose reads run one after another.
type contendedCheckReads struct {
	docs.API
	// artifactID is the Verification document; reads of anything else pass straight through.
	artifactID string
	// stop is closed when the test ends (t.Context), which ends a read the test never let go.
	stop <-chan struct{}
	// held carries the ordinal of each held read, and let releases it: one send for each, which
	// its buffer takes without waiting for the read.
	held  chan int
	let   chan struct{}
	reads int
}

func (d *contendedCheckReads) Text(ctx context.Context, artifactID string) (string, error) {
	if artifactID != d.artifactID || ctx.Value(heldCheckReadKey{}) == nil {
		return d.API.Text(ctx, artifactID)
	}
	d.reads++
	if d.reads <= resolutionAttempts {
		if err := offerCheckRead(d.held, d.reads, d.stop); err != nil {
			return "", err
		}
		if err := awaitCheckGate(d.let, d.stop); err != nil {
			return "", err
		}
	}
	return d.API.Text(ctx, artifactID)
}

// A results write whose check a document version rewords at each of its two attempts records
// nothing and is refused 409 CHECK_CONTENDED. The refusal carries Retry-After: 1: what the
// caller waits for is the version that moved the check landing, which has landed by the time a
// retry a second later asks, and no budget of its own that a longer wait would refill
// (checkContendedRetryAfter).
func TestAResultsWriteRefusesACheckRewordedAtEveryAttempt(t *testing.T) {
	t.Parallel()
	reads := &contendedCheckReads{stop: t.Context().Done(), held: make(chan int), let: make(chan struct{}, resolutionAttempts)}
	handler, _ := newInteractionHandler(t, func(database *store.Store) docs.API {
		service := docs.New(docs.Deps{Store: database, Settle: time.Hour})
		shutDownAtEnd(t, service)
		reads.API = service
		return reads
	})

	issue := createInteractionIssue(t, handler, "RESC", "A check reworded at every attempt", "A spec\n")
	verification := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", siblingChecks)
	reads.artifactID = verification.Artifact.ID

	marked := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), heldCheckReadKey{}, true)))
	})
	recorded := make(chan *httptest.ResponseRecorder, 1)
	go func() { recorded <- recordResult(t, marked, issue.Key, resultBody("k1", "pass", headCommit, nil)) }()

	// Each held read is about to give the route the words of a version this upload replaces: the
	// first is the route's resolve, the second the re-read it makes once its locks found that
	// version and digest moved. So the route reaches its locks with stale words both times, and the
	// second time is its last attempt.
	for _, words := range []string{siblingChecksReworded, siblingChecksRewordedAgain} {
		testwait.Receive(t, "the route to reach its next read of the check's words", reads.held)
		uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", words)
		reads.let <- struct{}{}
	}

	response := testwait.Receive(t, "the contended results write to answer", recorded)
	code, text := refusalOf(t, response)
	if response.Code != http.StatusConflict || code != "CHECK_CONTENDED" {
		t.Fatalf("a check reworded at each attempt: status=%d body=%s, want 409 CHECK_CONTENDED",
			response.Code, response.Body.String())
	}
	if !strings.Contains(text, "k1") {
		t.Errorf("the refusal = %q, want the check nothing was recorded against", text)
	}
	if got := response.Header().Get("Retry-After"); got != "1" {
		t.Errorf("Retry-After = %q, want 1: the caller waits only for the version that moved the check to land", got)
	}
	if results := checkOf(t, readResults(t, handler, issue.Key), "k1").Results; len(results) != 0 {
		t.Errorf("k1 carries %d results, want none: the refusal recorded nothing", len(results))
	}
}

func TestResultRecordedDuringAVerificationDraftUsesTheApprovedCheck(t *testing.T) {
	t.Parallel()
	const (
		check      = "receipt"
		repo       = "acme/widgets"
		firstWords = "The command exits successfully."
		draftWords = "The command exits successfully and prints a receipt."
	)
	handler, database := resultsGitHub(t, map[string]bool{repo: true}, func(string, string) string { return "diverged" })
	issue := issueInRepository(t, handler, "RESW", repo, "Record a result during a draft")
	publishGatedSteps(t, handler, issue.Project, []string{model.GatedStepSpec})
	document := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
		checkStatesBlock(check, ciCheckOrdinary, firstWords)).Artifact.ID
	approveVersion(t, handler, document, "alice", 1)
	writeHead(t, database, repo, 7, headCommit, "open", issue.Key)

	approved := checkOf(t, readResults(t, handler, issue.Key), check)
	if approved.Version != 1 || approved.SHA256 == "" {
		t.Fatalf("check before the edit is at %d with digest %q, want its indexed first version", approved.Version, approved.SHA256)
	}
	reviseDocument(t, handler, document, firstWords, draftWords, 2)
	if reviews := listReviews(t, handler, document); len(reviews) != 1 || reviews[0].Version != 1 || reviews[0].State != "approved" {
		t.Fatalf("reviews after the edit = %+v, want only the approval of v1", reviews)
	}

	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			body := resultBody(check, "pass", headCommit, nil)
			delete(body, "role")
			path := "/api/" + version + "/issues/" + issue.Key + "/results"
			response := dispatchRequest(t, handler, http.MethodPost, path, body, "alice")
			if response.Code != http.StatusCreated {
				t.Fatalf("POST %s: status=%d body=%s, want 201", path, response.Code, response.Body.String())
			}
			written := decodeBody[recordedResult](t, response).Result
			kept := resultRead(t, readResults(t, handler, issue.Key), check, written.ID)
			if written.CheckVersion != 1 || written.CheckSHA256 != approved.SHA256 ||
				kept.CheckVersion != 1 || kept.CheckSHA256 != approved.SHA256 {
				t.Errorf("POST %s returned check version %d, digest %q, and stored version %d, digest %q; want approved v1, digest %q",
					path, written.CheckVersion, written.CheckSHA256, kept.CheckVersion, kept.CheckSHA256, approved.SHA256)
			}
		})
	}
}

func TestResultForDraftOnlyCheckIsRecordedBeforeApproval(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{})
	const project = "RESDA"
	issue := createInteractionIssue(t, handler, project, "Record against a draft-only check", "A spec\n")
	publishGatedSteps(t, handler, project, []string{model.GatedStepSpec})
	owner := "/api/v1/issues/" + issue.Key
	approved := checkStatesBlock("approved", ciCheckOrdinary, "The command runs.")
	document := uploadDocument(t, handler, owner, "verification.md", approved).Artifact.ID
	approveVersion(t, handler, document, "alice", 1)
	uploadDocument(t, handler, owner, "verification.md", approved+"\n"+
		checkStatesBlock("draft-only", ciCheckOrdinary, "The command prints a receipt."))

	recorded := recordStored(t, handler, issue.Key, "draft-only", headCommit)
	if recorded.CheckVersion != 2 {
		t.Fatalf("draft-only check recorded at version %d, want 2", recorded.CheckVersion)
	}
	if read := readResults(t, handler, issue.Key); len(read.Checks) != 1 || read.Checks[0].BlockID != "approved" {
		t.Fatalf("checks before approval = %+v, want only the approved check", read.Checks)
	}
	approveVersion(t, handler, document, "alice", 2)
	resultRead(t, readResults(t, handler, issue.Key), "draft-only", recorded.ID)
}

func TestResultForChildCheckSkipsUnindexedApprovedAncestor(t *testing.T) {
	t.Parallel()
	const (
		bound   = 20
		project = "RESPA"
	)
	handler, database, deps := newTestServer(t, testServerOptions{deferBlockIndexBlocks: bound})
	parent := createInteractionIssue(t, handler, project, "Parent with unindexed approval", "A spec\n")
	publishGatedSteps(t, handler, project, []string{model.GatedStepSpec})
	owner := "/api/v1/issues/" + parent.Key
	padding := "\n" + strings.Repeat("- item\n", bound)
	document := uploadDocument(t, handler, owner, "verification.md",
		checkStatesBlock("parent", ciCheckOrdinary, "The parent check runs.")+padding).Artifact.ID
	approveVersion(t, handler, document, "alice", 1)
	uploadDocument(t, handler, owner, "verification.md",
		checkStatesBlock("parent", ciCheckOrdinary, "The parent check prints a receipt.")+padding)
	reconcileBlockIndexPass(t, deps)
	requireIndexedAt(t, database, document, 2)
	var indexed bool
	if err := database.Pool.QueryRow(t.Context(), `
		select exists (select 1 from document_indexed_versions where artifact_id = $1 and version = 1)
	`, document).Scan(&indexed); err != nil || indexed {
		t.Fatalf("the parent's approved version was indexed = %t (%v), want only the draft indexed", indexed, err)
	}

	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": project, "title": "Child", "parent": parent.Key, "force": true}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("create child of %s: status=%d body=%s", parent.Key, response.Code, response.Body.String())
	}
	child := decodeBody[model.Issue](t, response)
	uploadDocument(t, handler, "/api/v1/issues/"+child.Key, "verification.md",
		checkStatesBlock("child", ciCheckOrdinary, "The child check runs."))
	recorded := recordStored(t, handler, child.Key, "child", headCommit)
	if recorded.CheckIssueKey != child.Key {
		t.Errorf("result attaches to %s, want the child's own check on %s", recorded.CheckIssueKey, child.Key)
	}

	for _, tc := range []struct {
		name     string
		markdown *string
		missing  bool
		code     int
		refusal  string
	}{
		{"newer content", new(tourNewerContentVersion), false, http.StatusConflict, apicode.DocNewerContent.V1Name()},
		{"missing Markdown", nil, false, http.StatusInternalServerError, ""},
		{"missing version", nil, true, http.StatusInternalServerError, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.markdown == nil {
				if _, err := database.Pool.Exec(t.Context(), `
					delete from artifact_version_forms f using artifact_versions v
					where f.version_id = v.id and v.artifact_id = $1 and v.number = 1
				`, document); err != nil {
					t.Fatal(err)
				}
			}
			if tc.missing {
				if _, err := database.Pool.Exec(t.Context(), `
					delete from artifact_versions where artifact_id = $1 and number = 1
				`, document); err != nil {
					t.Fatal(err)
				}
			} else if _, err := database.Pool.Exec(t.Context(), `
				update artifact_versions set markdown = $2 where artifact_id = $1 and number = 1
			`, document, tc.markdown); err != nil {
				t.Fatal(err)
			}
			body := resultBody("parent", "pass", headCommit, nil)
			for _, got := range []*httptest.ResponseRecorder{
				dispatchRequest(t, handler, http.MethodGet, owner+"/results", nil, "alice"),
				recordResult(t, handler, parent.Key, body),
			} {
				if got.Code != tc.code || !strings.Contains(got.Body.String(), tc.refusal) ||
					strings.Contains(got.Body.String(), apicode.BlockIndexOwed.V1Name()) {
					t.Errorf("unusable approval: status=%d body=%s, want %d %s, not block index owed",
						got.Code, got.Body.String(), tc.code, tc.refusal)
				}
			}
			written := recordStored(t, handler, child.Key, "child", headCommit)
			if written.CheckIssueKey != child.Key {
				t.Errorf("result attaches to %s, want child's own check on %s", written.CheckIssueKey, child.Key)
			}
		})
	}
}

func TestResultWriteRetriesAfterTheEffectiveApprovalChanges(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"approve the draft", "withdraw the only approval"} {
		t.Run(action, func(t *testing.T) {
			const repo = "acme/widgets"
			checked := make(chan struct{}, 1)
			proceed := make(chan struct{})
			unblock := sync.OnceFunc(func() { close(proceed) })
			defer unblock()
			handler, database, _ := resultsGitHubServed(t, map[string]bool{repo: true}, nil, "main",
				func(string, string) (int, string) { return http.StatusOK, "diverged" }, nil,
				gitHubRoute{"GET /repos/acme/widgets/commits/{sha}", func(w http.ResponseWriter, r *http.Request) {
					if offerCheckRead(checked, struct{}{}, t.Context().Done()) == nil &&
						awaitCheckGate(proceed, t.Context().Done()) == nil {
						fmt.Fprintf(w, `{"sha":%q}`, r.PathValue("sha"))
					}
				}})
			issue := issueInRepository(t, handler, "RESRA", repo, action)
			publishGatedSteps(t, handler, issue.Project, []string{model.GatedStepSpec})
			owner := "/api/v1/issues/" + issue.Key
			document := uploadDocument(t, handler, owner, "verification.md",
				checkStatesBlock("receipt", ciCheckOrdinary+` subject="code"`, "The command runs.")).Artifact.ID
			approveVersion(t, handler, document, "alice", 1)
			draft := func() {
				uploadDocument(t, handler, owner, "verification.md",
					checkStatesBlock("receipt", ciCheckOrdinary+` subject="graph"`, "The command prints a receipt."))
			}
			if action == "approve the draft" {
				draft()
			}
			recorded := make(chan *httptest.ResponseRecorder, 1)
			body := resultBody("receipt", "pass", headCommit, nil)
			delete(body, "role")
			go func() {
				recorded <- dispatchRequest(t, handler, http.MethodPost, owner+"/results", body, "alice")
			}()
			testwait.Receive(t, "the resolved result write to check the commit before locking the issue", checked)
			switch action {
			case "approve the draft":
				approveVersion(t, handler, document, "alice", 2)
			case "withdraw the only approval":
				response := dispatchRequest(t, handler, http.MethodPost, versionReviewPath(document, "1"),
					map[string]any{"state": "changes_requested", "reason": "Check the printed receipt."}, "alice")
				if response.Code != http.StatusCreated {
					t.Fatalf("withdraw approval of v1: status=%d body=%s", response.Code, response.Body.String())
				}
				draft()
			}
			unblock()
			response := testwait.Receive(t, "the result write to retry and answer", recorded)
			if response.Code != http.StatusCreated {
				t.Fatalf("record after %s: status=%d body=%s, want 201", action, response.Code, response.Body.String())
			}
			got := decodeBody[recordedResult](t, response).Result
			current := checkOf(t, readResults(t, handler, issue.Key), "receipt")
			var subject string
			if err := database.Pool.QueryRow(t.Context(), `select check_subject from check_results where id = $1`, got.ID).Scan(&subject); err != nil {
				t.Fatalf("read the subject of result %s: %v", got.ID, err)
			}
			if got.CheckVersion != 2 || got.CheckSHA256 != current.SHA256 || subject != "graph" {
				t.Errorf("result after %s has version %d, digest %s and subject %q, want v2's digest %s and subject graph",
					action, got.CheckVersion, got.CheckSHA256, subject, current.SHA256)
			}
		})
	}
}

func TestResultsAndSettlementUseApprovedVerificationSkippedByTheBlockIndex(t *testing.T) {
	t.Parallel()
	const (
		bound = 20
		check = "receipt"
		words = "The command exits successfully."
	)
	rig := newCheckStatesRigWith(t, "", checkStatesRigOptions{deferBlockIndexBlocks: bound})
	publishGatedSteps(t, rig.handler, ciJobProject, []string{model.GatedStepSpec})
	owner := "/api/v1/issues/" + rig.issue
	padding := "\n" + strings.Repeat("- item\n", bound)
	first := uploadDocument(t, rig.handler, owner, "verification.md", checkStatesBlock(check, ciCheckOrdinary, words)+padding)
	rig.verification = first.Artifact.ID
	approveVersion(t, rig.handler, rig.verification, "alice", 1)
	draft := uploadDocument(t, rig.handler, owner, "verification.md",
		checkStatesBlock(check, ciCheckOrdinary+` branches="legion/receipt"`, words)+"\n"+
			checkStatesBlock("draft-only", ciCheckOrdinary, "The receipt identifies the command.")+padding)
	if draft.Version.Number != 2 {
		t.Fatalf("the draft is version %d, want 2", draft.Version.Number)
	}
	if indexed := blockIndexVersion(t, rig.database, rig.verification); indexed != nil {
		t.Fatalf("the draft write indexed the document at version %d, want reconciliation to index it", *indexed)
	}
	reconcileBlockIndexPass(t, rig.served.deps)
	requireIndexedAt(t, rig.database, rig.verification, 2)
	var approvedIndexed bool
	if err := rig.database.Pool.QueryRow(t.Context(), `
		select exists (select 1 from document_indexed_versions where artifact_id = $1 and version = 1)
	`, rig.verification).Scan(&approvedIndexed); err != nil || approvedIndexed {
		t.Fatalf("the approved version was indexed = %t (%v), want only the draft indexed", approvedIndexed, err)
	}
	writeSettlerBranchHead(t, rig, ciJobRepository, 70, "legion/receipt", "", eachHeadH1, formerSecond(0))

	t.Run("read", func(t *testing.T) {
		read := readResults(t, rig.handler, rig.issue)
		if len(read.Checks) != 1 {
			t.Fatalf("results include %d checks, want only the approved check %s", len(read.Checks), check)
		}
		got := checkOf(t, read, check)
		if got.Text != words || got.When != docs.CheckWhenBeforeMerge || got.Version != 1 || got.SHA256 == "" {
			t.Errorf("result read = %+v, want the approved words, phase, version and digest", got)
		}
	})
	t.Run("settle", func(t *testing.T) {
		events := settleBy(t, rig, rig.settler)
		wantEvents(t, "the approved before-merge check", events, stateWant{check, eachHeadH1, "no", "no_result"})
		if version := events[0].Payload.CheckVersion; version == nil || *version != 1 {
			t.Errorf("settlement published %+v, want version 1", events[0].Payload)
		}
	})
	var fallbackDigest string
	t.Run("record", func(t *testing.T) {
		written := recordStored(t, rig.handler, rig.issue, check, eachHeadH1)
		if written.CheckVersion != 1 || written.CheckSHA256 == "" {
			t.Fatalf("recorded result = %+v, want the approved check's version and digest", written)
		}
		fallbackDigest = written.CheckSHA256
		events := settleBy(t, rig, rig.settler)
		wantEvents(t, "the result of the approved check", events, stateWant{check, eachHeadH1, "yes", ""})
	})
	t.Run("branch-only approval keeps the pass", func(t *testing.T) {
		approveVersion(t, rig.handler, rig.verification, "alice", 2)
		current := checkOf(t, readResults(t, rig.handler, rig.issue), check)
		if current.Version != 2 || len(current.Results) != 1 || current.Results[0].CheckWordsMoved == nil ||
			*current.Results[0].CheckWordsMoved {
			t.Errorf("v2 check = %+v, want the stored v1 pass with unchanged words", current)
		}
		events := settleOwed(t, rig)
		if row, held := publishedRow(t, rig.database, rig.issue, ciJobRepository, eachHeadH1, check); !held || row.state != "yes" {
			t.Errorf("branch-only edit left state %+v (found %t), want yes; events %v", row, held, eventLines(events))
		}
	})
	t.Run("a different digest cannot borrow the stored words", func(t *testing.T) {
		// Keep the version and block but give the result a stamp the stored bytes cannot prove.
		rig.exec(t, `update check_results set check_sha256 = repeat('a', 64) where check_artifact_id = $1`, rig.verification)
		defer func() {
			rig.exec(t, `update check_results set check_sha256 = $2 where check_artifact_id = $1`, rig.verification, fallbackDigest)
		}()
		current := checkOf(t, readResults(t, rig.handler, rig.issue), check)
		if len(current.Results) != 1 || current.Results[0].CheckWordsMoved == nil || !*current.Results[0].CheckWordsMoved {
			t.Errorf("check = %+v, want a mismatched digest to count as changed words", current)
		}
	})
	t.Run("reworded approval invalidates the pass", func(t *testing.T) {
		uploadDocument(t, rig.handler, owner, "verification.md",
			checkStatesBlock(check, ciCheckOrdinary+` branches="legion/receipt"`, "The command prints a receipt."))
		approveVersion(t, rig.handler, rig.verification, "alice", 3)
		current := checkOf(t, readResults(t, rig.handler, rig.issue), check)
		if current.Version != 3 || len(current.Results) != 1 || current.Results[0].CheckWordsMoved == nil ||
			!*current.Results[0].CheckWordsMoved {
			t.Fatalf("v3 check = %+v, want the stored v1 pass with changed words", current)
		}
		settleOwed(t, rig)
		if row, held := publishedRow(t, rig.database, rig.issue, ciJobRepository, eachHeadH1, check); !held || row.state != "no" || row.reason != "no_result" {
			t.Errorf("wording edit left state %+v (found %t), want no/no_result", row, held)
		}
	})
}

// restoredCheckReads gates the marked request's first read of the Verification document on both
// sides: before it reads, so the test can write the version whose words that read then takes,
// and after it holds them, so the test can write the version that restores the words that
// version replaced. Every later read of the marked request - the one a refused resolution needs
// - goes straight through, as does every other caller's, which is what lets the test write
// those versions.
type restoredCheckReads struct {
	docs.API
	// artifactID is the Verification document; reads of anything else pass straight through.
	artifactID string
	// stop is closed when the test ends (t.Context), which ends a read the test never let go.
	stop <-chan struct{}
	// resolving is closed when the route's resolve reaches the document; moved releases it once
	// the version whose words it is to read has landed.
	resolving chan struct{}
	moved     chan struct{}
	// read is closed once that read holds those words; restored releases it once the version
	// that brings the first digest back has landed.
	read        chan struct{}
	restored    chan struct{}
	resolveOnce sync.Once
}

func (d *restoredCheckReads) Text(ctx context.Context, artifactID string) (string, error) {
	if artifactID != d.artifactID || ctx.Value(heldCheckReadKey{}) == nil {
		return d.API.Text(ctx, artifactID)
	}
	resolve := false
	d.resolveOnce.Do(func() { resolve = true })
	if !resolve {
		return d.API.Text(ctx, artifactID)
	}
	close(d.resolving)
	if err := awaitCheckGate(d.moved, d.stop); err != nil {
		return "", err
	}
	markdown, err := d.API.Text(ctx, artifactID)
	close(d.read)
	if gate := awaitCheckGate(d.restored, d.stop); gate != nil {
		return "", gate
	}
	return markdown, err
}

// awaitCheckGate is a wait the held read itself makes: it runs on the request's goroutine, which
// cannot fail the test, so the test's end (stop) ends the read with an error rather than leaving it
// waiting.
func awaitCheckGate(gate, stop <-chan struct{}) error {
	select {
	case <-gate:
		return nil
	case <-stop:
		return fmt.Errorf("the test ended before it let the held read of the check's words go")
	}
}

// offerCheckRead is a handshake the held read itself makes, ended as awaitCheckGate's wait is: it
// runs on the request's goroutine, so a value the test never takes ends the read with an error
// once the test ends (stop).
func offerCheckRead[T any](to chan<- T, value T, stop <-chan struct{}) error {
	select {
	case to <- value:
		return nil
	case <-stop:
		return fmt.Errorf("the test ended before it took the handshake of the held read of the check's words")
	}
}

// A check whose words one version replaced and a later version restored is a resolution the
// locks contradict, even though the digest they find is the one it was read against. The index
// row is read at version 1 and its digest; version 2 rewords the check, and the words the route
// reads are version 2's; version 3 restores version 1's words, so under the locks the digest is
// version 1's again while changed_version is 3. Only the version says the words in hand are a
// version this transaction does not see, so the write compares both: it gives the locks back,
// reads the check again against the version and digest it found, and records the result against
// those. Comparing the digest alone takes the resolution the locks contradict, which records the
// check at version 1 under version 3's digest - the check as a version this transaction cannot
// see.
func TestAResultsWriteReadsTheCheckAgainWhenALaterVersionRestoredItsDigest(t *testing.T) {
	t.Parallel()
	reads := &restoredCheckReads{
		stop:      t.Context().Done(),
		resolving: make(chan struct{}),
		moved:     make(chan struct{}),
		read:      make(chan struct{}),
		restored:  make(chan struct{}),
	}
	handler, _ := newInteractionHandler(t, func(database *store.Store) docs.API {
		service := docs.New(docs.Deps{Store: database, Settle: time.Hour})
		shutDownAtEnd(t, service)
		reads.API = service
		return reads
	})

	issue := createInteractionIssue(t, handler, "RESA", "A check reworded and restored", "A spec\n")
	verification := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", siblingChecks)
	reads.artifactID = verification.Artifact.ID

	marked := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), heldCheckReadKey{}, true)))
	})
	recorded := make(chan *httptest.ResponseRecorder, 1)
	go func() { recorded <- recordResult(t, marked, issue.Key, resultBody("k1", "pass", headCommit, nil)) }()

	// The route holds the index row of k1 at version 1 and is about to read the document for
	// that row's words. This version rewords k1, so the words it reads are version 2's.
	testwait.Receive(t, "the route's resolve to reach the check's words", reads.resolving)
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", siblingChecksReworded)
	close(reads.moved)

	// Version 2's words are in hand. This version restores version 1's, so the digest the locks
	// read is the one the resolve was made against while changed_version has moved to 3.
	testwait.Receive(t, "the route to read the reworded check's words", reads.read)
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", siblingChecks)
	close(reads.restored)

	response := testwait.Receive(t, "the results write to answer", recorded)
	if response.Code != http.StatusCreated {
		t.Fatalf("record the result: status=%d body=%s", response.Code, response.Body.String())
	}
	result := decodeBody[recordedResult](t, response)
	if result.Result.CheckVersion != 3 {
		t.Errorf("the result records the check at version %d, want 3: the version the transaction that wrote it saw", result.Result.CheckVersion)
	}
	// The row names the check as this write saw it: version 3, and the digest version 3 restored,
	// which is the one the index holds for k1 now. The pull-request line says neither, since it
	// carries the role's reading rather than the check's words (checkResultLine).
	if digest := checkOf(t, readResults(t, handler, issue.Key), "k1").SHA256; result.Result.CheckSHA256 != digest {
		t.Errorf("the result records the digest %q, want %q: the check as the version this write saw left it",
			result.Result.CheckSHA256, digest)
	}
}
