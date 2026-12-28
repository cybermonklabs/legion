package cistore

import (
	"bytes"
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

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bodybudget"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/internal/webhook"
)

func connectOwnNATS(t *testing.T) *natsgo.Conn {
	t.Helper()
	_, url := testnats.Start(t)
	conn := bustest.Connect(t, url)
	t.Cleanup(conn.Close)
	return conn
}

type copyGate struct {
	ciCache
	held    sync.RWMutex
	reached chan string
	read    chan struct{}
}

func (g *copyGate) Apply(entry kvwatch.Entry, read kvwatch.Read) {
	select {
	case g.reached <- entry.Key:
	default:
	}
	g.held.RLock()
	defer g.held.RUnlock()
	g.ciCache.Apply(entry, read)
}

func gateCopy(t *testing.T, s *Store) *copyGate {
	t.Helper()
	base := s.watcher.KV()
	s.watcher.Stop()
	gate := &copyGate{ciCache: ciCache{s}, reached: make(chan string, 1), read: make(chan struct{}, 1)}
	s.watcher = kvwatch.New("cistore", bus.NewKeyValue(base.Legacy(), base.WatchHandle(), askedStreams{base.Streams(), gate.read}), gate)
	s.watcher.Start()
	if err := s.WaitForCacheReady(testwait.Context(t)); err != nil {
		t.Fatalf("wait for the gated copy's first read: %v", err)
	}
	return gate
}

func (g *copyGate) hold(t *testing.T) (release func()) {
	t.Helper()
	g.held.Lock()
	select {
	case <-g.reached:
	default:
	}
	release = sync.OnceFunc(g.held.Unlock)
	t.Cleanup(release)
	return release
}

func (g *copyGate) awaitUnapplied(t *testing.T, h head) {
	t.Helper()
	if key := testwait.Receive(t, "the held copy to be given the record", g.reached); key != h.key() {
		t.Fatalf("the held copy was given %s first, want the record %s", key, h.key())
	}
	if heads := g.s.heldHeads(h.owner, h.repo, h.sha); len(heads) != 0 {
		t.Fatalf("the held copy names %v, want no record: the test needs a copy that has not seen it", heads)
	}
	progress, err := g.s.watcher.WaitCaughtUp(testwait.Context(t), 0)
	if err != nil || progress.CaughtUp {
		t.Fatalf("the copy reads %+v, %v before its commit index holds the record, want it behind: a wait for it would end too early", progress, err)
	}
}

type askingKey struct{}

func asking(ctx context.Context) context.Context {
	return context.WithValue(ctx, askingKey{}, true)
}

type askedStreams struct {
	jetstream.JetStream
	read chan struct{}
}

func (a askedStreams) Stream(ctx context.Context, name string) (jetstream.Stream, error) {
	stream, err := a.JetStream.Stream(ctx, name)
	if ctx.Value(askingKey{}) != nil {
		select {
		case a.read <- struct{}{}:
		default:
		}
	}
	return stream, err
}

func awaitWaiting[T any](t *testing.T, g *copyGate, answered <-chan T) {
	t.Helper()
	select {
	case <-g.read:
	case got := <-answered:
		t.Fatalf("answered %v at once while the copy lacked the commit's record, want it to wait for the copy: the answer is lost", got)
	case <-testwait.Context(t).Done():
		t.Fatal("neither waited for the copy nor answered")
	}
}

func TestAnAnswerThatComesBeforeTheCopyHoldsItsRecordIsWritten(t *testing.T) {
	t.Parallel()
	const suite = "23001"
	h := head{"example-org", "example-repo", "71", fmt.Sprintf("%040x", 0x71)}
	for _, tc := range []struct {
		name  string
		write func(context.Context, *Store) error
		holds func(State) bool
	}{
		{"a check run", func(ctx context.Context, s *Store) error {
			_, err := s.RecordHeld(ctx, heldRun(h.owner, h.repo, h.sha))
			return err
		}, func(st State) bool { return st.Checks["lint"].CheckRunID == 500 }},
		{"a check suite", func(ctx context.Context, s *Store) error {
			observation := completedSuite(h, suite, 1, "2026-11-19T16:00:00Z")
			observation.Number = ""
			_, err := s.RecordHeld(ctx, observation)
			return err
		}, func(st State) bool { return st.Suites[suite].Status == "completed" }},
		{"a commit status", func(ctx context.Context, s *Store) error {
			_, err := s.RecordStatusHeld(ctx, contracts.StatusObservation{
				Owner: h.owner, Repo: h.repo, SHA: h.sha, ID: "9001", Context: "deploy", State: "success", CreatedAt: "2026-11-19T16:00:00Z",
			})
			return err
		}, func(st State) bool { return len(st.Statuses) == 1 }},
		{"a workflow run", func(ctx context.Context, s *Store) error {
			_, err := s.RecordSuiteEventHeld(ctx, contracts.SuiteEventObservation{
				Owner: h.owner, Repo: h.repo, SHA: h.sha, SuiteID: suite, Event: "pull_request",
				Path: ".github/workflows/ci.yaml", RunID: "4866812923001", Attempt: 1, RunStartedAt: "2026-11-19T15:30:00Z",
			})
			return err
		}, func(st State) bool { return st.SuiteFacts[suite].Event == "pull_request" }},
		{"a dropped check run", func(ctx context.Context, s *Store) error {
			return s.NoteDroppedRun(ctx, contracts.CIObservation{
				Owner: h.owner, Repo: h.repo, SHA: h.sha, AppID: contracts.GithubActionsAppID, CheckName: "review", CheckRunID: 700, SuiteID: suite,
			})
		}, func(st State) bool { return len(st.DroppedRuns[suite]) == 1 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn := connectOwnNATS(t)
			s := openStore(t, conn, WithClock(standingFake()))
			gate := gateCopy(t, s)
			release := gate.hold(t)
			if err := s.Record(t.Context(), actionsRun(h, "build", 100, suite, "2026-11-19T15:31:00Z", "2026-11-19T15:35:00Z")); err != nil {
				t.Fatalf("make the commit's record: %v", err)
			}
			gate.awaitUnapplied(t, h)
			answered := make(chan error, 1)
			go func() { answered <- tc.write(asking(t.Context()), s) }()
			awaitWaiting(t, gate, answered)
			release()
			if err := testwait.Receive(t, "the answer to be written once the copy holds the record", answered); err != nil {
				t.Fatalf("the answer came back with %v, want it written once the copy holds the record", err)
			}
			if st := getState(t, s, h.owner, h.repo, h.number, h.sha); !tc.holds(st) {
				t.Fatalf("the record is %+v, want it holding the answer that came before the copy held it", st)
			}
		})
	}
}

func TestAHeadWhoseRunningCheckComesBeforeTheCopyHoldsItsRecordIsNotSettled(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Date(2026, 11, 19, 17, 0, 0, 0, time.UTC))
	store, logs := openStore(t, connectOwnNATS(t), WithClock(fake), WithVerify(false)), &logtest.Buffer{}
	r := &missedRig{fake: fake, heldRig: &heldRig{
		t: t, store: store, z: testSummarizer(store, heldDebounce), pub: &recPub{}, logs: logs, logger: logging.NewWithWriter("test", logs),
	}}
	h := missedHead(24)
	gate := gateCopy(t, r.store)
	release := gate.hold(t)
	r.record(actionsRun(h, "build", 2401, "", "2026-11-19T15:31:00Z", "2026-11-19T15:35:00Z"))
	gate.awaitUnapplied(t, h)

	running := actionsRun(h, "deploy", 2402, "", "2026-11-19T15:36:00Z", "")
	running.Number = ""
	type answer struct {
		heads []contracts.CIHead
		err   error
	}
	answered := make(chan answer, 1)
	go func() {
		heads, err := r.store.RecordHeld(asking(t.Context()), running)
		answered <- answer{heads, err}
	}()
	select {
	case <-gate.read:
		release()
	case got := <-answered:
		answered <- got
		release()
	case <-testwait.Context(t).Done():
		t.Fatal("RecordHeld neither waited for the copy nor answered")
	}
	got := testwait.Receive(t, "the running check's answer", answered)
	if settlements := r.settle(h); settlements != 0 {
		t.Fatalf("RecordHeld answered %+v and the head was published settled %d times while its check deploy runs, want none", got, settlements)
	}
	if got.err != nil || len(got.heads) != 1 {
		t.Fatalf("RecordHeld answered %+v, want the one record of its commit written", got)
	}
	r.answer(actionsRun(h, "deploy", 2402, "", "2026-11-19T15:36:00Z", "2026-11-19T15:40:00Z"))
	if settlements := r.settle(h); settlements != 1 {
		t.Fatalf("%d settlements once deploy ended, want 1", settlements)
	}
}

func TestADeliveryIsRefusedWhileTheCopyStaysBehindAndWrittenWhenItIsSentAgain(t *testing.T) {
	t.Parallel()
	conn := connectOwnNATS(t)
	fake := standingFake()
	s := openStore(t, conn, WithClock(fake))
	h := head{"example-org", "example-repo", "72", fmt.Sprintf("%040x", 0x72)}
	gate := gateCopy(t, s)
	release := gate.hold(t)
	if err := s.Record(t.Context(), actionsRun(h, "build", 100, "", "2026-11-19T15:31:00Z", "2026-11-19T15:35:00Z")); err != nil {
		t.Fatalf("make the commit's record: %v", err)
	}
	gate.awaitUnapplied(t, h)

	answered := make(chan error, 1)
	go func() {
		_, err := s.RecordHeld(asking(t.Context()), heldRun(h.owner, h.repo, h.sha))
		answered <- err
	}()
	awaitWaiting(t, gate, answered)
	fake.Advance(heldCopyWait)
	if err := testwait.Receive(t, "RecordHeld to give up", answered); !errors.Is(err, kvwatch.ErrRefilling) {
		t.Fatalf("RecordHeld at a copy that stays behind answered %v, want kvwatch.ErrRefilling", err)
	}

	publisher := &heldRoutePublisher{}
	posted := make(chan int, 1)
	go func() {
		posted <- postHeldRun(asking(t.Context()), t, s, publisher, h.owner, h.repo, h.sha, "lint", "main")
	}()
	awaitWaiting(t, gate, posted)
	fake.Advance(heldCopyWait)
	if status := testwait.Receive(t, "the webhook to refuse the delivery", posted); status != http.StatusServiceUnavailable || publisher.count() != 0 {
		t.Fatalf("the webhook answered %d and published %d envelopes while the copy stayed behind, want 503 and none", status, publisher.count())
	}
	if st := getState(t, s, h.owner, h.repo, h.number, h.sha); len(st.Checks) != 1 {
		t.Fatalf("the record holds %+v after the refused delivery, want build alone", st.Checks)
	}

	release()
	awaitRowAtStored(t, s, h)
	if status := postHeldRun(t.Context(), t, s, publisher, h.owner, h.repo, h.sha, "lint", "main"); status != http.StatusOK || publisher.count() == 0 {
		t.Fatalf("the delivery sent again answered %d and published %d envelopes, want 200 and its job envelope", status, publisher.count())
	}
	if run := getState(t, s, h.owner, h.repo, h.number, h.sha).Checks["lint"]; run.CheckRunID != 5000 {
		t.Fatalf("the record holds lint %+v after the delivery was sent again, want run 5000", run)
	}
}

func TestADeliveryIsRefusedWhenTheStreamsLeaderDoesNotSayHowFarTheBucketIs(t *testing.T) {
	t.Parallel()
	conn := connectOwnNATS(t)
	s := openStore(t, conn)
	if err := s.WaitForCacheReady(testwait.Context(t)); err != nil {
		t.Fatalf("cache: %v", err)
	}
	publisher := &heldRoutePublisher{}
	if status := postHeldRun(t.Context(), t, s, publisher, "example-org", "example-repo", fmt.Sprintf("%040x", 0x73), "lint", "main"); status != http.StatusOK || publisher.count() == 0 {
		t.Fatalf("control: a delivery at a commit with no record answered %d and published %d envelopes, want 200 and its job envelope", status, publisher.count())
	}
	published := publisher.count()
	conn.Close()
	if status := postHeldRun(t.Context(), t, s, publisher, "example-org", "example-repo", fmt.Sprintf("%040x", 0x74), "lint", "main"); status != http.StatusServiceUnavailable || publisher.count() != published {
		t.Fatalf("with no connection to the bus the webhook answered %d and published %d more envelopes, want 503 and none", status, publisher.count()-published)
	}
}

func TestEachLookForACommitTheCopyDoesNotNameIsCountedByItsResult(t *testing.T) {
	t.Parallel()
	conn := connectOwnNATS(t)
	fake := standingFake()
	registry := metrics.New()
	s := openStore(t, conn, WithClock(fake), WithCopyWaits(registry.NewHistogram("waits", "waits", []float64{1})))
	gate := gateCopy(t, s)
	requireCounted := func(what, line string) {
		t.Helper()
		if text := metricsText(registry); !strings.Contains(text, line+"\n") {
			t.Fatalf("after %s the numbers lack %q:\n%s", what, line, text)
		}
	}
	look := func(h head) error {
		_, err := s.RecordHeld(asking(t.Context()), heldRun(h.owner, h.repo, h.sha))
		return err
	}
	commit := func(n int) head {
		return head{"example-org", "example-repo", fmt.Sprint(100 + n), fmt.Sprintf("%040x", 0x7700+n)}
	}
	behindOn := func(h head, then func(release func())) error {
		t.Helper()
		release := gate.hold(t)
		defer release()
		if err := s.Record(t.Context(), actionsRun(h, "build", 100, "", "2026-11-19T15:31:00Z", "2026-11-19T15:35:00Z")); err != nil {
			t.Fatalf("make the commit's record: %v", err)
		}
		gate.awaitUnapplied(t, h)
		answered := make(chan error, 1)
		go func() { answered <- look(h) }()
		awaitWaiting(t, gate, answered)
		then(release)
		return testwait.Receive(t, "the look to end", answered)
	}

	if err := look(commit(0)); err != nil {
		t.Fatalf("a look at a level copy: %v", err)
	}
	<-gate.read
	requireCounted("a look at a level copy", `waits_count{result="level"} 1`)

	h := commit(1)
	if err := behindOn(h, func(func()) { fake.Advance(heldCopyWait) }); !errors.Is(err, kvwatch.ErrRefilling) {
		t.Fatalf("a look at a copy that stays behind answered %v, want kvwatch.ErrRefilling", err)
	}
	requireCounted("a look that gave up", `waits_count{result="behind"} 1`)
	requireCounted("a look that gave up", `waits_sum{result="behind"} 2`)
	awaitRowAtStored(t, s, h)
	before := metricsText(registry)
	if err := look(h); err != nil {
		t.Fatalf("an answer at a commit the copy names: %v", err)
	}
	if after := metricsText(registry); after != before {
		t.Fatalf("an answer at a commit the copy names was counted:\n%s\nwant\n%s", after, before)
	}
	awaitRowAtStored(t, s, h)

	// The copy can become level between the leader's answer and the look, and is then no wait.
	for n := 2; !strings.Contains(metricsText(registry), `waits_count{result="waited"} 1`); n++ {
		if n == 40 {
			t.Fatalf("no look at a copy that caught up was counted as one that waited:\n%s", metricsText(registry))
		}
		h := commit(n)
		if err := behindOn(h, func(release func()) { release() }); err != nil {
			t.Fatalf("a look at a copy that caught up: %v", err)
		}
		awaitRowAtStored(t, s, h)
	}

	conn.Close()
	if err := look(commit(50)); err == nil {
		t.Fatal("a look with no connection to the bus answered no error")
	}
	requireCounted("a look that the leader did not answer", `waits_count{result="unread"} 1`)
}

func metricsText(registry *metrics.Registry) string {
	answer := httptest.NewRecorder()
	registry.Handler().ServeHTTP(answer, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	return answer.Body.String()
}

func postCheckRun(ctx context.Context, t *testing.T, handler http.Handler, h head, id int, text string) int {
	t.Helper()
	pulls := []any{}
	if h.number != "" {
		number, err := strconv.Atoi(h.number)
		if err != nil {
			t.Fatalf("pull request number %q: %v", h.number, err)
		}
		pulls = append(pulls, map[string]any{"number": number, "head": map[string]any{"sha": h.sha}})
	}
	body, err := json.Marshal(map[string]any{
		"action": "completed",
		"check_run": map[string]any{
			"id": id, "name": "lint", "status": "completed", "conclusion": "success",
			"completed_at": "2026-12-17T03:10:00Z", "head_sha": h.sha, "html_url": fmt.Sprintf("https://example-host/runs/%d", id),
			"app": map[string]any{"id": 15368, "slug": "github-actions"}, "check_suite": map[string]any{"id": 901, "head_branch": "feature/x"},
			"pull_requests": pulls, "output": map[string]any{"text": text},
		},
		"sender":     map[string]any{"login": "github-actions[bot]", "type": "Bot"},
		"repository": map[string]any{"name": h.repo, "owner": map[string]any{"login": h.owner}, "full_name": h.owner + "/" + h.repo, "default_branch": "main"},
	})
	if err != nil {
		t.Fatalf("encode the delivery: %v", err)
	}
	mac := hmac.New(sha256.New, []byte("s"))
	mac.Write(body)
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/webhook/github", bytes.NewReader(body))
	req.Header.Set("X-GitHub-Delivery", fmt.Sprintf("d-%s-%d", h.sha, id))
	req.Header.Set("X-GitHub-Event", "check_run")
	req.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	answer := httptest.NewRecorder()
	handler.ServeHTTP(answer, req)
	return answer.Code
}

// The busiest minute of 21 to 27 December 2026 had 36 jobs a second, about two deliveries each. The
// deliveries here are ten times that for the whole of heldCopyWait, each of twice the size of a usual
// check run delivery, in the body room a listener has by default.
func TestDeliveriesThatWaitForTheCopyLeaveRoomForOneThatNamesItsPullRequest(t *testing.T) {
	t.Parallel()
	const (
		waiting = 10 * 72 * int(heldCopyWait/time.Second)
		size    = 32 << 10
	)
	conn := connectOwnNATS(t)
	fake := standingFake()
	s := openStore(t, conn, WithClock(fake))
	gate := gateCopy(t, s)
	release := gate.hold(t)
	first := head{"example-org", "example-repo", "75", fmt.Sprintf("%040x", 0x75)}
	if err := s.Record(t.Context(), actionsRun(first, "build", 100, "", "2026-11-19T15:31:00Z", "2026-11-19T15:35:00Z")); err != nil {
		t.Fatalf("store a record that the held copy lacks: %v", err)
	}
	gate.awaitUnapplied(t, first)

	bodies := bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil)
	handler := webhook.GitHubHandler("s", "@legion", "", &heldRoutePublisher{}, s, bodies)
	text := strings.Repeat("x", size)
	statuses := make(chan int, waiting)
	for i := range waiting {
		go func() {
			h := head{"example-org", "example-repo", "", fmt.Sprintf("%040x", 0x7500000+i)}
			statuses <- postCheckRun(t.Context(), t, handler, h, 7000+i, text)
		}()
	}
	fake.AwaitArmedCountAt(t, "every delivery to wait for the copy", fake.Now().Add(heldCopyWait), waiting)
	held, _, over := bodies.Stats()
	if over || held < int64(waiting)*size {
		t.Fatalf("%d waiting deliveries hold %d bytes of the room (over it: %t), want each to hold its body and the room not full", waiting, held, over)
	}
	named := head{"example-org", "example-repo", "76", fmt.Sprintf("%040x", 0x76)}
	if status := postCheckRun(t.Context(), t, handler, named, 6000, text); status != http.StatusOK {
		t.Fatalf("a delivery that names its pull request answered %d beside %d that wait for the copy, want 200", status, waiting)
	}
	if run := getState(t, s, named.owner, named.repo, named.number, named.sha).Checks["lint"]; run.CheckRunID != 6000 {
		t.Fatalf("the record holds lint %+v, want run 6000", run)
	}
	release()
	for range waiting {
		if status := testwait.Receive(t, "a waiting delivery to be answered once the copy is level", statuses); status != http.StatusOK {
			t.Fatalf("a delivery that waited for the copy answered %d, want 200", status)
		}
	}
}
