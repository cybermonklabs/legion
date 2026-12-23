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

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

type heldCheckReadKey struct{}

type heldCheckReads struct {
	docs.API
	artifactID  string
	stop        <-chan struct{}
	resolved    chan struct{}
	release     chan struct{}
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

func TestAResultsWriteReadsTheChecksWordsWithBothIssuesOwnerLocksFree(t *testing.T) {
	t.Parallel()
	reads := &heldCheckReads{
		stop:     t.Context().Done(),
		resolved: make(chan struct{}),
		release:  make(chan struct{}),
		reading:  make(chan struct{}),
		reread:   make(chan struct{}),
	}
	handler, database, _ := newDaemonInteractionServer(t, func(database *store.Store) docs.API {
		service := docs.New(docs.Deps{Store: database, Settle: time.Hour})
		shutDownAtEnd(t, service)
		reads.API = service
		return reads
	})
	var releasing, rereading sync.Once
	release := func() { releasing.Do(func() { close(reads.release) }) }
	reread := func() { rereading.Do(func() { close(reads.reread) }) }
	defer release()
	defer reread()

	issue := createInteractionIssue(t, handler, "RESL", "A check reworded under the write", "A spec\n")
	verification := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", siblingChecks)
	reads.artifactID = verification.Artifact.ID
	holdRole(t, handler, issue.Key, "implementer", "ses-implementer")

	marked := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), heldCheckReadKey{}, true)))
	})
	recorded := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		recorded <- recordResultFromHolder(t, marked, issue.Key, resultBody("k1", "pass", headCommit, nil))
	}()

	testwait.Receive(t, "the route's resolve to reach the check's words", reads.resolved)
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", siblingChecksReworded)
	release()

	testwait.Receive(t, "the results write to read the check's words again", reads.reading)
	if holder := readIssueOwnerLockHolder(t, database, issue.Key); holder != nil {
		t.Fatalf("while the results write reads the check's words again, %s's owner lock is held by %s: the write holds its issues' owner locks across that read",
			issue.Key, holder)
	}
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
	if digest := checkOf(t, readResults(t, handler, issue.Key), "k1").SHA256; result.Result.CheckSHA256 != digest {
		t.Errorf("the result records the digest %q, want %q: the check as the version this write saw left it",
			result.Result.CheckSHA256, digest)
	}
}

type contendedCheckReads struct {
	docs.API
	artifactID string
	stop       <-chan struct{}
	held       chan int
	let        chan struct{}
	reads      int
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

func TestAResultsWriteRefusesACheckRewordedAtEveryAttempt(t *testing.T) {
	t.Parallel()
	reads := &contendedCheckReads{stop: t.Context().Done(), held: make(chan int), let: make(chan struct{}, resolutionAttempts)}
	handler, _, _ := newDaemonInteractionServer(t, func(database *store.Store) docs.API {
		service := docs.New(docs.Deps{Store: database, Settle: time.Hour})
		shutDownAtEnd(t, service)
		reads.API = service
		return reads
	})

	issue := createInteractionIssue(t, handler, "RESC", "A check reworded at every attempt", "A spec\n")
	verification := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", siblingChecks)
	reads.artifactID = verification.Artifact.ID
	holdRole(t, handler, issue.Key, "implementer", "ses-implementer")

	marked := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), heldCheckReadKey{}, true)))
	})
	recorded := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		recorded <- recordResultFromHolder(t, marked, issue.Key, resultBody("k1", "pass", headCommit, nil))
	}()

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

type restoredCheckReads struct {
	docs.API
	artifactID  string
	stop        <-chan struct{}
	resolving   chan struct{}
	moved       chan struct{}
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

func awaitCheckGate(gate, stop <-chan struct{}) error {
	select {
	case <-gate:
		return nil
	case <-stop:
		return fmt.Errorf("the test ended before it let the held read of the check's words go")
	}
}

func offerCheckRead[T any](to chan<- T, value T, stop <-chan struct{}) error {
	select {
	case to <- value:
		return nil
	case <-stop:
		return fmt.Errorf("the test ended before it took the handshake of the held read of the check's words")
	}
}

func TestAResultsWriteReadsTheCheckAgainWhenALaterVersionRestoredItsDigest(t *testing.T) {
	t.Parallel()
	reads := &restoredCheckReads{
		stop:      t.Context().Done(),
		resolving: make(chan struct{}),
		moved:     make(chan struct{}),
		read:      make(chan struct{}),
		restored:  make(chan struct{}),
	}
	handler, _, _ := newDaemonInteractionServer(t, func(database *store.Store) docs.API {
		service := docs.New(docs.Deps{Store: database, Settle: time.Hour})
		shutDownAtEnd(t, service)
		reads.API = service
		return reads
	})

	issue := createInteractionIssue(t, handler, "RESA", "A check reworded and restored", "A spec\n")
	verification := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", siblingChecks)
	reads.artifactID = verification.Artifact.ID
	holdRole(t, handler, issue.Key, "implementer", "ses-implementer")

	marked := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), heldCheckReadKey{}, true)))
	})
	recorded := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		recorded <- recordResultFromHolder(t, marked, issue.Key, resultBody("k1", "pass", headCommit, nil))
	}()

	testwait.Receive(t, "the route's resolve to reach the check's words", reads.resolving)
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", siblingChecksReworded)
	close(reads.moved)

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
	if digest := checkOf(t, readResults(t, handler, issue.Key), "k1").SHA256; result.Result.CheckSHA256 != digest {
		t.Errorf("the result records the digest %q, want %q: the check as the version this write saw left it",
			result.Result.CheckSHA256, digest)
	}
}
