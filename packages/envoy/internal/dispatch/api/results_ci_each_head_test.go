package api

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	ciEachHeadH1 = "c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1"
	ciEachHeadH2 = "c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2"
	ciEachHeadH3 = "c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3"
)

func TestCIReadBoundHasDeadline(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC))
	deadline := fake.Now().Add(10 * time.Second)
	bound, cancel := directServer(Deps{Clock: fake}).ciReadBound(context.Background())
	defer cancel()
	if armed := fake.Armed(); len(armed) != 1 || !armed[0].Equal(deadline) {
		t.Fatalf("ciReadBound armed %v on the server's clock at %s, want the one deadline %s",
			armed, fake.Now(), deadline)
	}
	fake.Set(deadline.Add(-time.Nanosecond))
	if err := bound.Err(); err != nil {
		t.Fatalf("ciReadBound ended with %v at %s, a nanosecond before its deadline %s", err, fake.Now(), deadline)
	}
	fake.Set(deadline)
	testwait.Receive(t, "ciReadBound to end once the server's clock reaches its deadline", bound.Done())
	if err := bound.Err(); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("ciReadBound ended at its deadline with %v, want %v", err, context.DeadlineExceeded)
	}
}

const ciEachHeadVerification = ":::check{#c1 negative_control=\"A build whose server does not build.\" ci_check=\"go-checks\"}\n" +
	"The server builds at the head.\n" +
	":::\n"

type ciEachHeadGitHub struct {
	record  *ciRecordRig
	counter *githubtest.Counter
}

func newCIEachHeadGitHub() *ciEachHeadGitHub {
	return &ciEachHeadGitHub{}
}

// deliver writes runs, check runs as GitHub's REST answer gives them, into Dispatch's CI record of
// repo at sha, as the CI-lane intake writes their check_run deliveries, each suite completed
// (deliverCIRuns): each GitHub Actions suite as a pull request's run of ciWorkflowPath.
func (g *ciEachHeadGitHub) deliver(t *testing.T, repo, sha string, runs ...map[string]any) {
	t.Helper()
	deliverCIRuns(t, g.record, repo, sha, runs)
}

// requireNoCIRead fails t where the server asked its GitHub for any CI (requireNoCIReadOfGitHub).
func (g *ciEachHeadGitHub) requireNoCIRead(t *testing.T, what string) {
	t.Helper()
	requireNoCIReadOfGitHub(t, g.counter, what)
}

// resultsGitHubOfHeads is resultsGitHubServed over repos, whose CI record github.record writes and
// whose GitHub github.counter keeps the requests of, which the server's client has reached
// (probeGitHubOf); it makes both.
func resultsGitHubOfHeads(t *testing.T, repos map[string]bool, github *ciEachHeadGitHub) (http.Handler, *store.Store, *server) {
	t.Helper()
	options, counter := resultsGitHubCountedOptions(t, repos, nil, "main", func(string, string) (int, string) { return http.StatusOK, "diverged" })
	github.record, github.counter = newCIRecordRig(t), counter
	options.ciRecord = github.record
	handler, database, _, served := newRegisteredTestServer(t, options)
	probeGitHubOf(t, served, slices.Sorted(maps.Keys(repos))[0])
	return handler, database, served
}

type ciEachHeadSubject struct {
	Basis struct {
		Commit string `json:"commit"`
	} `json:"basis"`
	Answer string `json:"answer"`
	Reason string `json:"reason"`
}

func ciEachHeadRead(t *testing.T, handler http.Handler, issue string) map[string]ciEachHeadSubject {
	t.Helper()
	return ciEachHeadSubjectsOf(t, issue, dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue+"/results", nil, "alice"))
}

func ciEachHeadSubjectsOf(t *testing.T, issue string, response *httptest.ResponseRecorder) map[string]ciEachHeadSubject {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("read the results of %s: status=%d body=%s", issue, response.Code, response.Body.String())
	}
	var read struct {
		Checks []struct {
			BlockID    string `json:"block_id"`
			PassStands struct {
				Subjects []ciEachHeadSubject `json:"subjects"`
			} `json:"pass_stands"`
		} `json:"checks"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &read); err != nil {
		t.Fatalf("decode the results of %s: %v", issue, err)
	}
	for _, check := range read.Checks {
		if check.BlockID == "c1" {
			subjects := map[string]ciEachHeadSubject{}
			for _, subject := range check.PassStands.Subjects {
				subjects[subject.Basis.Commit] = subject
			}
			return subjects
		}
	}
	t.Fatalf("the read of %s holds no check c1: %s", issue, response.Body.String())
	return nil
}

func ciEachHeadWants(t *testing.T, what string, subjects map[string]ciEachHeadSubject, head, answer, reason string) {
	t.Helper()
	subject, named := subjects[head]
	if !named {
		t.Fatalf("%s: c1 names no subject at %s, only %+v", what, head, subjects)
	}
	if subject.Answer != answer || subject.Reason != reason {
		t.Fatalf("%s: the head at %s reads %q (reason %q), want %q (reason %q)", what, head, subject.Answer, subject.Reason, answer, reason)
	}
}

func TestACheckCIProvesDerivesAResultAtEachOpenHead(t *testing.T) {
	t.Parallel()
	github := newCIEachHeadGitHub()
	handler, database, _ := resultsGitHubOfHeads(t, map[string]bool{"acme/widgets": true, "acme/infra": true}, github)
	issue := issueInRepository(t, handler, "RESEH", "acme/widgets", "A check CI proves at each head")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", ciEachHeadVerification)
	writeHead(t, database, "acme/widgets", 70, ciEachHeadH1, "open", issue.Key)
	writeHead(t, database, "acme/widgets", 71, ciEachHeadH2, "open", issue.Key)

	github.deliver(t, "acme/widgets", ciEachHeadH1, completedRun(51, "go-checks", "success"))
	github.deliver(t, "acme/widgets", ciEachHeadH2, completedRun(52, "go-checks", "success"))
	subjects := ciEachHeadRead(t, handler, issue.Key)
	ciEachHeadWants(t, "a success at H1", subjects, ciEachHeadH1, "yes", "")
	ciEachHeadWants(t, "a success at H2", subjects, ciEachHeadH2, "yes", "")
	github.requireNoCIRead(t, "a read of H1 and H2")

	github.deliver(t, "acme/widgets", ciEachHeadH1, completedRun(53, "go-checks", "failure"))
	ciEachHeadWants(t, "a failure at H1", ciEachHeadRead(t, handler, issue.Key), ciEachHeadH1, "no", "fail")

	github.deliver(t, "acme/widgets", ciEachHeadH2, completedRun(54, "go-checks", "failure"), completedRun(55, "go-checks", "success"))
	ciEachHeadWants(t, "the newer run's success at H2", ciEachHeadRead(t, handler, issue.Key), ciEachHeadH2, "yes", "")

	t.Run("each head in its own repository", func(t *testing.T) {
		writeHead(t, database, "acme/infra", 9, ciEachHeadH3, "open", issue.Key)
		github.deliver(t, "acme/infra", ciEachHeadH3, completedRun(56, "go-checks", "success"))
		github.deliver(t, "acme/widgets", ciEachHeadH3, completedRun(57, "go-checks", "failure"))
		ciEachHeadWants(t, "a success at H3 in acme/infra", ciEachHeadRead(t, handler, issue.Key), ciEachHeadH3, "yes", "")
		github.requireNoCIRead(t, "a read of H3 in acme/infra")
	})
}

func TestLegacyCIReadDeadlineLeavesOtherHeadsDecided(t *testing.T) {
	t.Parallel()
	held := newCIHeldRead(t)
	handler, issue, served := legacyResultsWithCheckRuns(t, func(w http.ResponseWriter, r *http.Request) {
		var run map[string]any
		switch r.PathValue("sha") {
		case ciEachHeadH2:
			held.wait(r)
			return
		case headCommit:
			run = completedRun(53, ciCheckRun, "failure")
		case ciEachHeadH3:
			run = completedRun(56, ciCheckRun, "success")
		default:
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"total_count": 1, "check_runs": []map[string]any{run}})
	})
	writeHead(t, served.deps.Store, "acme/widgets", 71, ciEachHeadH2, "open", issue)
	writeHead(t, served.deps.Store, "acme/widgets", 9, ciEachHeadH3, "open", issue)
	bounds := holdCIReadBounds(t, served)
	answered := make(chan *httptest.ResponseRecorder, 1)
	request := newDispatchRequest(t, http.MethodGet, "/api/v1/issues/"+issue+"/results", nil, "alice")
	go func() {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		answered <- response
	}()
	testwait.Receive(t, "the held head's read to reach GitHub", held.entered)
	for range 2 {
		testwait.Receive(t, "a sibling head's read to return", bounds.ended)
	}
	bounds.expire(t)
	testwait.Receive(t, "the held GitHub request to see cancellation", held.cancelled)
	subjects := ciEachHeadSubjectsOf(t, issue, testwait.Receive(t, "the results read to answer", answered))
	ciEachHeadWants(t, "the held head", subjects, ciEachHeadH2, "unknown", "read_failed")
	ciEachHeadWants(t, "the failed sibling", subjects, headCommit, "no", "fail")
	ciEachHeadWants(t, "the passing sibling", subjects, ciEachHeadH3, "yes", "")
}

type ciHeldRead struct {
	entered, cancelled, release chan struct{}
	enter, cancel               sync.Once
}

func newCIHeldRead(t *testing.T) *ciHeldRead {
	t.Helper()
	held := &ciHeldRead{entered: make(chan struct{}), cancelled: make(chan struct{}), release: make(chan struct{})}
	testcleanup.Add(t, func() { close(held.release) })
	return held
}

func (h *ciHeldRead) wait(r *http.Request) {
	h.enter.Do(func() { close(h.entered) })
	select {
	case <-r.Context().Done():
		h.cancel.Do(func() { close(h.cancelled) })
	case <-h.release:
	}
}

type ciReadBounds struct {
	mu    sync.Mutex
	outer *ciEndedBound
	ended chan struct{}
}

func holdCIReadBounds(t *testing.T, served *server) *ciReadBounds {
	t.Helper()
	bounds := &ciReadBounds{ended: make(chan struct{}, 64)}
	before := served.ciReadHold
	served.ciReadHold = bounds.bound
	testcleanup.Add(t, func() { served.ciReadHold = before })
	return bounds
}

func (b *ciReadBounds) bound(ctx context.Context) (context.Context, context.CancelFunc) {
	inner := ctx.Value(ciEndedBoundKey{}) != nil
	bound := &ciEndedBound{parent: ctx, done: make(chan struct{})}
	stop := context.AfterFunc(ctx, func() { bound.end(ctx.Err()) })
	b.mu.Lock()
	if !inner && b.outer == nil {
		b.outer = bound
	}
	b.mu.Unlock()
	return bound, func() {
		stop()
		bound.end(context.Canceled)
		if inner {
			b.ended <- struct{}{}
		}
	}
}

func (b *ciReadBounds) expire(t *testing.T) {
	t.Helper()
	b.mu.Lock()
	outer := b.outer
	b.mu.Unlock()
	if outer == nil {
		t.Fatal("no read of check runs has begun, so no bound is there to end")
	}
	outer.end(context.DeadlineExceeded)
}

type ciEndedBoundKey struct{}

type ciEndedBound struct {
	parent context.Context
	done   chan struct{}
	once   sync.Once
	mu     sync.Mutex
	err    error
}

func (c *ciEndedBound) end(err error) {
	c.once.Do(func() {
		c.mu.Lock()
		c.err = err
		c.mu.Unlock()
		close(c.done)
	})
}

func (c *ciEndedBound) Deadline() (time.Time, bool) { return time.Time{}, false }

func (c *ciEndedBound) Done() <-chan struct{} { return c.done }

func (c *ciEndedBound) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

func (c *ciEndedBound) Value(key any) any {
	if key == (ciEndedBoundKey{}) {
		return c
	}
	return c.parent.Value(key)
}
