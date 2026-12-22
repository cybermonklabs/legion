package cistore

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bodybudget"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/webhook"
)

// heldRoutePublisher is the bus as the webhook route sees it, keeping each envelope it publishes.
type heldRoutePublisher struct {
	mu        sync.Mutex
	published []contracts.Envelope
}

func (p *heldRoutePublisher) PublishEachWithin(_ context.Context, item contracts.Envelope, published func(topic string, duplicate, resent bool)) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.published = append(p.published, item)
	if published != nil {
		published(item.Topic, false, false)
	}
	return nil
}

func (*heldRoutePublisher) MaxPayload(context.Context) (int64, bool) {
	return 0, false
}

func (p *heldRoutePublisher) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.published)
}

// postHeldRun posts within ctx, through the listener's real webhook route on s, the completed check
// run 5000 named name of owner/repo at sha that names no pull request, on the head branch branch of
// a repository whose default branch is main, as GitHub Actions sends one: a run on main is a
// finished job of the default branch, which the route publishes. It answers the route's status.
func postHeldRun(ctx context.Context, t *testing.T, s *Store, publisher webhook.Publisher, owner, repo, sha, name, branch string) int {
	t.Helper()
	const secret = "s"
	body, err := json.Marshal(map[string]any{
		"action": "completed",
		"check_run": map[string]any{
			"id": 5000, "name": name, "status": "completed", "conclusion": "success",
			"completed_at": "2026-12-17T03:10:00Z", "head_sha": sha,
			"html_url":      "https://example-host/runs/5000",
			"details_url":   "https://github.com/" + owner + "/" + repo + "/actions/runs/70/job/5000",
			"app":           map[string]any{"id": 15368, "slug": "github-actions"},
			"check_suite":   map[string]any{"id": 901, "head_branch": branch},
			"pull_requests": []any{},
		},
		"sender":     map[string]any{"login": "github-actions[bot]", "type": "Bot"},
		"repository": map[string]any{"name": repo, "owner": map[string]any{"login": owner}, "full_name": owner + "/" + repo, "default_branch": "main"},
	})
	if err != nil {
		t.Fatalf("encode the delivery: %v", err)
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/webhook/github", strings.NewReader(string(body)))
	req.Header.Set("X-GitHub-Delivery", "d-held-"+strconv.FormatInt(time.Now().UnixNano(), 36))
	req.Header.Set("X-GitHub-Event", "check_run")
	req.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	rr := httptest.NewRecorder()
	webhook.GitHubHandler(secret, "@legion", "", publisher, s, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil)).ServeHTTP(rr, req)
	return rr.Code
}

func TestATaskBranchCheckUpdatesOnlyTheHeldPullRequest(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	fake := standingFake()
	s := openStore(t, conn, WithClock(stampsOn(t, fake)))
	h := head{"acme", "widgets", "7", heldCommit}
	settledRecord(t, s, h, fake)

	publisher := &heldRoutePublisher{}
	if status := postHeldRun(t.Context(), t, s, publisher, h.owner, h.repo, h.sha, "lint", "legion/ACME-7.repair"); status != http.StatusOK {
		t.Fatalf("the task branch check run answered %d, want 200", status)
	}
	st := getState(t, s, h.owner, h.repo, h.number, h.sha)
	if run := st.Checks["lint"]; st.Owner != h.owner || st.Repo != h.repo || st.Number != "7" || st.SHA != heldCommit ||
		run.CheckRunID != 5000 || run.Status != "completed" || run.Conclusion != "success" {
		t.Fatalf("stored %s/%s#%s at %s with lint %+v, want acme/widgets#7 at %s with successful run 5000",
			st.Owner, st.Repo, st.Number, st.SHA, run, heldCommit)
	}
	if keys := bucketKeys(t, s); len(keys) != 1 || keys[0] != h.key() {
		t.Errorf("the task branch check run left CI records %v, want only the held pull request record %s", keys, h.key())
	}
	if count := publisher.count(); count != 0 {
		t.Errorf("the task branch check run published %d envelopes, want none with CI copies off", count)
	}
}

// unread makes s the store a listener holds from Open until its copy's first read of the bucket
// completes: a watcher that has not read the bucket, and a copy and commit index that hold nothing
// of it yet.
func unread(t *testing.T, s *Store) {
	t.Helper()
	base := s.watcher.KV()
	s.watcher.Stop()
	s.mu.Lock()
	s.watcher = kvwatch.New("cistore", base, ciCache{s})
	s.cache = newCICopy(s)
	s.commits = map[string]map[string]struct{}{}
	s.mu.Unlock()
}

// A CI delivery that names no pull request, arriving before the listener's copy of the bucket has
// read it whole, is refused, so the webhook answers it 503 and the delivery is asked for again,
// rather than answered 200 for finding no record of its commit while the copy that would name them
// is still filling. The record of its commit stands as it was.
func TestRecordHeldRefusesUntilTheCopyHasReadTheBucket(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	fake := standingFake()
	s := openStore(t, conn, WithClock(stampsOn(t, fake)))
	h := head{"acme", "widgets", "7", heldCommit}
	before := settledRecord(t, s, h, fake)
	unread(t, s)

	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	heads, err := s.RecordHeld(ctx, heldRun(h.owner, h.repo, h.sha))
	if !errors.Is(err, kvwatch.ErrRefilling) || len(heads) != 0 {
		t.Fatalf("RecordHeld before the copy's first read answered %+v, %v, want no head and kvwatch.ErrRefilling", heads, err)
	}
	// The store's test clock does not end RecordWait, so the route's request is bounded as the
	// direct call is; without a bound the route waits out its own 75 s answer deadline.
	route, cancelRoute := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancelRoute()
	if status := postHeldRun(route, t, s, &heldRoutePublisher{}, h.owner, h.repo, h.sha, "lint", "feature/x"); status < 300 {
		t.Fatalf("the webhook answered %d to a held delivery before the copy's first read, want it refused for a redelivery", status)
	}
	if st := getState(t, s, h.owner, h.repo, h.number, h.sha); st.Generation != before.Generation || len(st.Checks) != len(before.Checks) {
		t.Fatalf("the record changed to generation %d with %d checks before the copy's first read, want it as it was", st.Generation, len(st.Checks))
	}
}

// heldWaitKey marks the context a row passes RecordHeld, so heldWaitArm tells RecordHeld's own
// wait apart from the waits the store's loops bound with the same clock.
type heldWaitKey struct{}

// heldWaitArm is a store clock that closes armed at the first wait bounded under a context marked
// heldWaitKey: the moment RecordHeld starts waiting for the copy's first read.
type heldWaitArm struct {
	clock.Clock
	once  sync.Once
	armed chan struct{}
}

func (c *heldWaitArm) WithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	if ctx.Value(heldWaitKey{}) != nil {
		c.once.Do(func() { close(c.armed) })
	}
	return c.Clock.WithTimeout(ctx, d)
}

// A CI delivery that names no pull request, arriving after the listener's start while its copy of
// the bucket is on its first read, waits for that read (RecordWait) and goes onto the record of its
// commit: a copy is read whole in milliseconds after a start, and a refusal there would send every
// such delivery of the start's first moments through Dispatch's redelivery sweep.
func TestRecordHeldWaitsForTheCopysFirstRead(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	fake := standingFake()
	arm := &heldWaitArm{Clock: stampsOn(t, fake), armed: make(chan struct{})}
	s := openStore(t, conn, WithClock(arm))
	h := head{"acme", "widgets", "7", heldCommit}
	before := settledRecord(t, s, h, fake)
	unread(t, s)
	fake.Advance(time.Second)

	// The copy's first read starts only once RecordHeld waits for it, so a RecordHeld that does not
	// wait meets a copy that cannot be served yet.
	reading := s.watcher
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-arm.armed:
			reading.Start()
		case <-done:
		}
	}()
	heads, err := s.RecordHeld(context.WithValue(t.Context(), heldWaitKey{}, true), heldRun(h.owner, h.repo, h.sha))
	if err != nil || len(heads) != 1 || heads[0].Number != h.number {
		t.Fatalf("RecordHeld while the copy was on its first read answered %+v, %v, want #%s written once the read completed", heads, err, h.number)
	}
	st := getState(t, s, h.owner, h.repo, h.number, h.sha)
	if run, held := st.Checks["lint"]; !held || run.CheckRunID != 500 || st.Generation <= before.Generation {
		t.Fatalf("the record holds lint %+v at generation %d, want the run 500 past generation %d", run, st.Generation, before.Generation)
	}
}

// A record of the commit past its bounds refuses the held run (bus.ErrTooLarge), which is that
// record's own outcome, as it is on every delivery that record meets: the write goes on to the
// commit's other records and answers the refusal beside the heads it wrote, which the route logs
// on the line the webhook-refused alarm counts, and a finished job of the default branch is still
// published. A redelivery would meet the same refusal, so failing the delivery on it would cost
// the other records the run, and the job its envelope, for good.
func TestRecordHeldGoesOnPastARecordPastItsBounds(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	fake := standingFake()
	s := openStore(t, conn, WithClock(stampsOn(t, fake)))
	full := head{"acme", "widgets", "7", heldCommit}
	other := head{"acme", "widgets", "8", heldCommit}
	// Checks named at the envelope text cap fill #7's record until a check past its bound is
	// refused, as one past the record's bound always is (record_bound_test.go); a held run of the
	// same size is then refused there too, and fits #8's record.
	name := func(i int) string { return fmt.Sprintf("%s%04d", strings.Repeat("<", 2044), i) }
	var refused error
	for i := range 200 {
		if refused = recordCheck(s, full.owner, full.repo, full.number, full.sha, name(i), strconv.Itoa(1000+i),
			"https://example-host/runs/"+strconv.Itoa(1000+i), "completed", "success", "2026-12-17T03:00:00Z"); refused != nil {
			break
		}
	}
	if !errors.Is(refused, bus.ErrTooLarge) {
		t.Fatalf("filling #7's record answered %v, want a check past its bound refused with bus.ErrTooLarge", refused)
	}
	settledRecord(t, s, other, fake)
	waitCached(t, s, full.key(), func(st State) bool { return st.Overflowed })
	fake.Advance(time.Second)

	big := heldRun(full.owner, full.repo, full.sha)
	big.CheckName, big.CheckRunID = name(900), 4000
	heads, err := s.RecordHeld(t.Context(), big)
	if !errors.Is(err, bus.ErrTooLarge) || len(heads) != 1 || heads[0].Number != other.number {
		t.Fatalf("RecordHeld past #7's full record answered %+v, %v, want #8 written and #7's refusal answered as bus.ErrTooLarge, which the route counts", heads, err)
	}
	if run, held := getState(t, s, other.owner, other.repo, other.number, other.sha).Checks[contracts.CheckNameKey(big.CheckName)]; !held || run.CheckRunID != 4000 {
		t.Fatalf("#8's record holds the held run as %+v, want run 4000 past #7's full record", run)
	}

	publisher := &heldRoutePublisher{}
	if status := postHeldRun(t.Context(), t, s, publisher, full.owner, full.repo, full.sha, name(901), "main"); status != http.StatusOK || publisher.count() == 0 {
		t.Fatalf("a finished job of the default branch at the commit of a full record answered %d and published %d envelopes, want 200 and its job envelope", status, publisher.count())
	}
}
