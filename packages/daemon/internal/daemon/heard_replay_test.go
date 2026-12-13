package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestAHeardRepositorysEventSkippedWhileItsFilterUpdateIsHeldIsAppliedOnceLive(t *testing.T) {
	t.Parallel()
	r := newHeardRig(t)
	r.skipE1()
	updated := time.Now()
	close(r.release)
	r.recorded()
	testwait.Eventually(t, r.b.String()+" in the GitHub durable's filter once its update is let through", func() bool {
		return slices.Contains(githubFilterSubjects(t, r.stream), intake.GitHubRepositoryPrefix(r.b)+".>")
	})
	r.appliedOnce(updated, "the filter update")
}

func TestAHeardRepositorysEventSkippedBeforeARestartIsAppliedOnceAfterTheBoot(t *testing.T) {
	t.Parallel()
	r := newHeardRig(t)
	r.skipE1()
	r.stop()
	if filters := githubFilterSubjects(t, r.stream); slices.Contains(filters, intake.GitHubRepositoryPrefix(r.b)+".>") {
		t.Fatalf("GitHub filters = %v at the stop, want %s unheard: its update is still held", filters, r.b)
	}
	ready := r.boot()
	if filters := githubFilterSubjects(t, r.stream); !slices.Contains(filters, intake.GitHubRepositoryPrefix(r.b)+".>") {
		t.Fatalf("GitHub filters = %v after the boot, want %s heard from its record", filters, r.b)
	}
	r.appliedOnce(ready, "Ready")
}

// heardRig is a workflow runtime over the repository rig (bootingRepositoryRig), its consumers run
// with a counter before the daemon's handlers, and its subscription updates held
// (eachHeldSubscription): repository A, acme/widgets, heard, and B, orbit/gadgets, not.
type heardRig struct {
	t       *testing.T
	w       *workflowRuntime
	client  *repositoryDispatch
	stream  jetstream.Stream
	js      jetstream.JetStream
	held    *eachHeldSubscription
	counted *heardCount
	stop    func()
	a, b    ghrepo.Repository
	key     string
	// release lets the held update of B's filter through; applied is the end of the hand-over that
	// records B, which waits on it.
	release chan struct{}
	applied chan error
	pushes  []heardPush
}

func newHeardRig(t *testing.T) *heardRig {
	t.Helper()
	held := &eachHeldSubscription{calls: make(chan chan struct{})}
	w, client, _, stream, js := bootingRepositoryRig(t, &installations{}, held.install)
	r := &heardRig{t: t, w: w, client: client, stream: stream, js: js, held: held, counted: &heardCount{},
		a: ghrepo.MustParse("acme/widgets"), b: ghrepo.MustParse("orbit/gadgets"), key: "LEGION-1480"}
	version, from := heardServerVersion(t, js)
	t.Logf("NATS server %s (read from %s)", version, from)
	r.run()
	return r
}

// run runs w's consumers with the counter before w's handlers until stop or the test's end.
func (r *heardRig) run() {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- r.w.consumers.Run(ctx, append([]intake.Handler{r.counted}, r.w.handlers...)...)
	}()
	var once sync.Once
	r.stop = func() {
		once.Do(func() {
			cancel()
			if err := testwait.Receive(r.t, "the consumers to stop", done); err != nil {
				r.t.Errorf("Run: %v", err)
			}
		})
	}
	r.t.Cleanup(r.stop)
}

// skipE1 records B while its filter update is held, publishes E1 of B and then two events of A,
// and returns once the GitHub durable has acknowledged both, past E1.
func (r *heardRig) skipE1() {
	t := r.t
	t.Helper()
	prepared := prepareEvent(t, r.w, r.client, issue(r.key, r.b.String(), "todo", true, "", 1))
	r.applied = make(chan error, 1)
	go func() {
		ctx := context.Background()
		_, err := intake.ApplyFact(ctx, r.w.pool, "test", r.key+"-todo-1", prepared, r.w.handlers...)
		if err == nil {
			err = payOwedPasses(ctx, r.w.pool, r.w.handlers...)
		}
		r.applied <- err
	}()
	r.release = testwait.Receive(t, "the update of "+r.b.String()+"'s filter, held", r.held.calls)
	t.Cleanup(func() {
		select {
		case <-r.release:
		default:
			close(r.release)
		}
		r.recorded()
	})
	if got := recordedIssue(t, r.w, r.key); got == nil || got.GitHubRepo != r.b.String() {
		t.Fatalf("%s = %+v, want it recorded on %s while its filter update is held", r.key, got, r.b)
	}
	r.pushes = []heardPush{r.push(r.b, r.key, "E1"), r.push(r.a, anchorWidgets, "A1"), r.push(r.a, anchorWidgets, "A2")}
	r.processed(r.pushes[1], r.pushes[2])
	info := heardConsumer(t, r.stream)
	if info.Delivered.Stream < r.pushes[2].sequence {
		t.Fatalf("the GitHub durable delivered through %d, want past A2 at %d", info.Delivered.Stream, r.pushes[2].sequence)
	}
	if r.marks(r.pushes[0]) != 0 {
		t.Fatalf("E1 is marked before %s is in the filter", r.b)
	}
	t.Logf("%s recorded with its filter update held; E1 at %d unmarked; A1 at %d and A2 at %d applied; the GitHub durable delivered through %d",
		r.b, r.pushes[0].sequence, r.pushes[1].sequence, r.pushes[2].sequence, info.Delivered.Stream)
}

// recorded waits for the hand-over that recorded B to end, once its held update ended.
func (r *heardRig) recorded() {
	r.t.Helper()
	if err := testwait.Receive(r.t, "the hand-over that recorded "+r.b.String(), r.applied); err != nil {
		r.t.Fatalf("the hand-over that recorded %s: %v", r.b, err)
	}
}

// boot opens the consumers again as the boot does, on a connection of its own, over the same
// database and stream, with no stand-in for the update, and runs them; it answers when they run.
func (r *heardRig) boot() time.Time {
	t := r.t
	t.Helper()
	ctx := context.Background()
	js, err := jetstream.New(testnats.Connect(t, workflowNATS(t)))
	if err != nil {
		t.Fatal(err)
	}
	r.w.setRepositories = nil
	heard, err := r.w.heardAtBoot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if r.w.consumers, err = intake.OpenConsumers(ctx, js, r.w.pool, intake.ConsumerSpec{Project: "LEGION", Repositories: heard, Logger: quietLogger(),
		AckWait: hangGuardAckWait(t), NakDelay: 10 * time.Millisecond, PrepareRepository: r.w.prepareRepository,
		ReadDispatchEvent: r.w.dispatch.IssueEvent, ReadDispatchProjectEvent: r.w.dispatch.ProjectEvent}); err != nil {
		t.Fatal(err)
	}
	ready := time.Now()
	r.run()
	return ready
}

// appliedOnce publishes E2 of B, and requires E1 applied within 60 s of since, before E2, and each
// event's mark and application once, a delivery of each again included.
func (r *heardRig) appliedOnce(since time.Time, what string) {
	t := r.t
	t.Helper()
	e1 := r.pushes[0]
	r.pushes = append(r.pushes, r.push(r.b, r.key, "E2"))
	r.processed(r.pushes[3])
	if !testwait.Holds(max(0, time.Minute-time.Since(since)), testwait.Poll, func() bool { return r.marks(e1) == 1 }) {
		info := heardConsumer(t, r.stream)
		t.Fatalf("E1 at %d has no processed mark 60s after %s: E2 at %d marked %d; the GitHub durable delivered through %d, filters %v",
			e1.sequence, what, r.pushes[3].sequence, r.marks(r.pushes[3]), info.Delivered.Stream, info.Config.FilterSubjects)
	}
	t.Logf("E1 marked within %s of %s", time.Since(since).Round(time.Millisecond), what)
	if order := r.counted.order(); slices.Index(order, e1.after) > slices.Index(order, r.pushes[3].after) {
		t.Fatalf("applied in the order %v, want E1 before E2", order)
	}
	for _, push := range r.pushes {
		r.processed(heardPush{id: push.id, sequence: r.publish(push.subject, push.envelope)})
	}
	for _, push := range r.pushes {
		if marks, applied := r.marks(push), r.counted.of(push.after); marks != 1 || applied != 1 {
			t.Fatalf("%s: %d processed marks and %d applications after a second delivery, want one of each", push.id, marks, applied)
		}
	}
}

type heardPush struct {
	id, after, subject string
	envelope           map[string]any
	sequence           uint64
}

// push publishes a push of branch legion/<key> on repo, named name, as Envoy publishes GitHub's.
func (r *heardRig) push(repo ghrepo.Repository, key, name string) heardPush {
	t := r.t
	t.Helper()
	raw, err := os.ReadFile("../intake/testdata/github/push.json")
	if err != nil {
		t.Fatal(err)
	}
	var envelope map[string]any
	if err := json.Unmarshal(raw, &envelope); err != nil {
		t.Fatal(err)
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(envelope["payload"].(string)), &payload); err != nil {
		t.Fatal(err)
	}
	delivery := "heard-" + name + "-" + t.Name()
	payload["repo"], payload["ref"], payload["after"] = repo.String(), "refs/heads/legion/"+key, delivery
	encoded, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	subject := intake.GitHubRepositoryPrefix(repo) + ".push.branch.legion/" + key
	envelope["event_id"], envelope["source_event_id"], envelope["trace_id"] = delivery, delivery, delivery
	envelope["dedupe_key"], envelope["topic"], envelope["payload"] = "github."+delivery, subject, string(encoded)
	return heardPush{id: "github." + delivery, after: delivery, subject: subject, envelope: envelope, sequence: r.publish(subject, envelope)}
}

func (r *heardRig) publish(subject string, envelope map[string]any) uint64 {
	r.t.Helper()
	raw, err := json.Marshal(envelope)
	if err != nil {
		r.t.Fatal(err)
	}
	ack, err := r.js.Publish(testwait.Context(r.t), subject, raw)
	if err != nil {
		r.t.Fatalf("publish on %s: %v", subject, err)
	}
	return ack.Sequence
}

// processed waits for each push's processed mark and for the GitHub durable to acknowledge
// through its sequence.
func (r *heardRig) processed(pushes ...heardPush) {
	t := r.t
	t.Helper()
	for _, push := range pushes {
		testwait.Eventually(t, fmt.Sprintf("%s at %d marked and acknowledged", push.id, push.sequence), func() bool {
			info := heardConsumer(t, r.stream)
			return r.marks(push) == 1 && info.AckFloor.Stream >= push.sequence && info.NumAckPending == 0
		})
	}
}

func (r *heardRig) marks(push heardPush) int {
	r.t.Helper()
	var marks int
	if err := r.w.pool.QueryRow(context.Background(), "select count(*) from processed_events where source = 'github' and event_id = $1", push.id).Scan(&marks); err != nil {
		r.t.Fatal(err)
	}
	return marks
}

func heardConsumer(t *testing.T, stream jetstream.Stream) *jetstream.ConsumerInfo {
	t.Helper()
	consumer, err := stream.Consumer(testwait.Context(t), "legion-go-LEGION-github")
	if err != nil {
		t.Fatal(err)
	}
	return consumer.CachedInfo()
}

// heardServerVersion is the NATS server's version from its monitoring endpoint, where the run
// names one (LEGION_TEST_NATS_MONITOR_URL), and otherwise from the server's INFO on js's
// connection, with where it was read.
func heardServerVersion(t *testing.T, js jetstream.JetStream) (string, string) {
	t.Helper()
	monitor := os.Getenv("LEGION_TEST_NATS_MONITOR_URL")
	if monitor == "" {
		return js.Conn().ConnectedServerVersion(), "the server's INFO on the test's connection"
	}
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, monitor+"/varz", nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := (&http.Client{Transport: &http.Transport{DisableKeepAlives: true}}).Do(request)
	if err != nil {
		t.Fatalf("read %s/varz: %v", monitor, err)
	}
	defer response.Body.Close()
	var varz struct {
		Version string `json:"version"`
	}
	if err := json.NewDecoder(response.Body).Decode(&varz); err != nil {
		t.Fatalf("decode %s/varz: %v", monitor, err)
	}
	return varz.Version, monitor + "/varz"
}

// heardCount counts the pushes each committed application reached the handlers with, by the head
// each names, in the order they came.
type heardCount struct {
	mu      sync.Mutex
	applied []string
}

func (c *heardCount) Apply(ctx context.Context, _ pgx.Tx, fact intake.Fact) (intake.Result, error) {
	if push, ok := fact.(intake.Push); ok {
		c.mu.Lock()
		c.applied = append(c.applied, push.After)
		c.mu.Unlock()
	}
	return intake.Result{}, nil
}

func (c *heardCount) order() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.applied)
}

func (c *heardCount) of(after string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	count := 0
	for _, applied := range c.applied {
		if applied == after {
			count++
		}
	}
	return count
}
