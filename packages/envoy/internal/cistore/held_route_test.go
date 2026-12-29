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

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/testwait"
)

// GitHubRoute builds the listener's GitHub webhook route on the CI store ci, publishing to
// publisher (webhook.GitHubHandler). held_route_webhook_test.go sets it: package webhook imports
// this one, so only the external test package can name the route.
var GitHubRoute func(secret string, publisher RoutePublisher, ci *Store) http.Handler

// RoutePublisher is the bus as the webhook route sees it (webhook.Publisher).
type RoutePublisher interface {
	PublishEachWithin(ctx context.Context, item contracts.Envelope, published func(topic string, duplicate, resent bool)) error
	MaxPayload(ctx context.Context) (int64, bool)
}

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

func (*heldRoutePublisher) MaxPayload(context.Context) (int64, bool) { return 0, false }

func (p *heldRoutePublisher) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.published)
}

func postHeldRun(ctx context.Context, t *testing.T, s *Store, publisher RoutePublisher, owner, repo, sha, name, branch string) int {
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
	GitHubRoute(secret, publisher, s).ServeHTTP(rr, req)
	return rr.Code
}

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

func TestRecordHeldRefusesUntilTheCopyHasReadTheBucket(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	fake := standingFake()
	s := openStore(t, conn, WithClock(fake))
	h := head{"acme", "widgets", "7", heldCommit}
	before := settledRecord(t, s, h, fake)
	unread(t, s)

	expire := func(what string) {
		end := fake.Now().Add(RecordWait)
		fake.AwaitArmedAt(t, what, end)
		fake.Set(end)
	}
	type answer struct {
		heads []HeldRecord
		err   error
	}
	recorded := make(chan answer, 1)
	go func() {
		heads, err := s.RecordHeld(t.Context(), heldRun(h.owner, h.repo, h.sha))
		recorded <- answer{heads, err}
	}()
	expire("RecordHeld's wait for the first read")
	got := testwait.Receive(t, "RecordHeld to refuse the unread copy", recorded)
	if !errors.Is(got.err, kvwatch.ErrRefilling) || len(got.heads) != 0 {
		t.Fatalf("RecordHeld before the copy's first read answered %+v, %v, want no head and kvwatch.ErrRefilling", got.heads, got.err)
	}
	posted := make(chan int, 1)
	go func() {
		posted <- postHeldRun(t.Context(), t, s, &heldRoutePublisher{}, h.owner, h.repo, h.sha, "lint", "feature/x")
	}()
	expire("the webhook's wait for the first read")
	if status := testwait.Receive(t, "the webhook to refuse the unread copy", posted); status < 300 {
		t.Fatalf("the webhook answered %d to a held delivery before the copy's first read, want it refused for a redelivery", status)
	}
	if st := getState(t, s, h.owner, h.repo, h.number, h.sha); st.Generation != before.Generation || len(st.Checks) != len(before.Checks) {
		t.Fatalf("the record changed to generation %d with %d checks before the copy's first read, want it as it was", st.Generation, len(st.Checks))
	}
}

type heldWaitKey struct{}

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

func TestRecordHeldWaitsForTheCopysFirstRead(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	fake := standingFake()
	arm := &heldWaitArm{Clock: stampsOn(t, fake), armed: make(chan struct{})}
	s := openStore(t, conn, WithClock(arm))
	h := head{"acme", "widgets", "7", heldCommit}
	before := settledRecord(t, s, h, fake)
	unread(t, s)
	fake.Advance(time.Second)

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

func TestRecordHeldGoesOnPastARecordPastItsBounds(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	fake := standingFake()
	s := openStore(t, conn, WithClock(stampsOn(t, fake)))
	full := head{"acme", "widgets", "7", heldCommit}
	other := head{"acme", "widgets", "8", heldCommit}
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
