package daemon

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type boundedPostingDispatch struct {
	*postingDispatch
	mu                      sync.Mutex
	running, maximum, bound int
	release, exceeded       chan struct{}
	once                    sync.Once
}

func (d *boundedPostingDispatch) hold(record.OutboxRow) bool {
	d.mu.Lock()
	d.running++
	if d.running > d.maximum {
		d.maximum = d.running
		if d.running > d.bound {
			d.once.Do(func() { close(d.exceeded) })
		}
	}
	d.mu.Unlock()
	<-d.release
	d.mu.Lock()
	d.running--
	d.mu.Unlock()
	return false
}

// Every lane of every issue runs within laneBound, the backlog lane's among them: each of 1000
// issues has a message, a start and a backlog stop due, on three lanes, and the hold keeps each row
// that runs until the bound is reached. The fault it catches is a permit pool of the backlog lane's
// own beside laneBound's (agents-b-red-revq-backlog-lane-bound.patch), under which twice the bound
// run together.
func TestRunningLanesStayWithinTheirBound(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	clock := microClock()
	_, err := pool.Exec(context.Background(), `insert into issues
		(key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		select 'LEGION-' || i, 'LEGION-' || i, 'LEGION', 'fixture', 'implementing', 1, 'in_progress', 'a', 0
		from generate_series(1, 1000) i`)
	if err != nil {
		t.Fatal(err)
	}
	supervisor, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	bound := max(1, int(pool.Config().MaxConns)/2)
	client := &boundedPostingDispatch{postingDispatch: &postingDispatch{}, release: make(chan struct{}), exceeded: make(chan struct{}), bound: bound}
	var once sync.Once
	open := func() { once.Do(func() { close(client.release) }) }
	runner := &outbox{pool: pool, dispatchProject: "LEGION", project: "legion", records: record.NewStore(), dispatch: client, supervisor: supervisor, hold: client.hold, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
	runLanes(t, runner, clock, open)
	rows := make([]record.OutboxRow, 0, 3000)
	for i := 1; i <= 1000; i++ {
		issue := fmt.Sprintf("LEGION-%d", i)
		rows = append(rows, mustOutboxRow(t, issue, record.MessagePost{Body: "a message"}, clock.Now()))
		rows = append(rows, mustOutboxRow(t, issue, record.SuperviseRequest{Op: "start", Tree: issue, Role: claim.RoleArchitect, Generation: 2}, clock.Now()))
		rows = append(rows, mustOutboxRow(t, issue, record.BacklogStop{Tree: issue, Generation: 1, At: clock.Now()}, clock.Now()))
	}
	commitRows(t, pool, wakingRecords(runner), "bound", rows...)
	testwait.Eventually(t, "lanes reached the bound", func() bool {
		client.mu.Lock()
		defer client.mu.Unlock()
		return client.running >= bound
	})
	select {
	case <-client.exceeded:
	case <-time.After(2 * time.Second):
	}
	open()
	testwait.Eventually(t, "all messages completed", func() bool { return outboxRows(t, pool) == 0 })
	client.mu.Lock()
	defer client.mu.Unlock()
	if client.maximum > bound {
		t.Fatalf("%d lanes ran together, bound %d", client.maximum, bound)
	}
}

func TestEachLaneKeepsItsOrderUnderTheBound(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	clock := microClock()
	client := &postingDispatch{}
	runner := &outbox{pool: pool, dispatchProject: "LEGION", records: record.NewStore(), dispatch: client, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
	runLanes(t, runner, clock)
	var rows []record.OutboxRow
	for i := 1; i <= 50; i++ {
		issue := fmt.Sprintf("LEGION-%d", i)
		for _, item := range []struct {
			body  string
			delay time.Duration
		}{
			{"second", -time.Minute}, {"first", -2 * time.Minute}, {"third", 0},
		} {
			rows = append(rows, mustOutboxRow(t, issue, record.MessagePost{Body: item.body}, clock.Now().Add(item.delay)))
		}
	}
	commitRows(t, pool, wakingRecords(runner), "order", rows...)
	testwait.Eventually(t, "all ordered rows completed", func() bool { return outboxRows(t, pool) == 0 })
	client.mu.Lock()
	defer client.mu.Unlock()
	for i := 1; i <= 50; i++ {
		issue := fmt.Sprintf("LEGION-%d", i)
		posts := client.posted[issue]
		if len(posts) != 3 || !strings.Contains(posts[0], "first") || !strings.Contains(posts[1], "second") || !strings.Contains(posts[2], "third") {
			t.Errorf("%s posts = %v, want first, second, third", issue, posts)
		}
	}
}

type retryPostingDispatch struct {
	*postingDispatch
	mu     sync.Mutex
	failed bool
}

func (d *retryPostingDispatch) PostMessage(ctx context.Context, issue, body, idempotencyKey string) error {
	d.mu.Lock()
	if issue == "LEGION-1" && !d.failed {
		d.failed = true
		d.mu.Unlock()
		return errors.New("temporary failure")
	}
	d.mu.Unlock()
	return d.postingDispatch.PostMessage(ctx, issue, body, idempotencyKey)
}

func TestALaneThatWaitsHoldsNoPermit(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	clock := microClock()
	client := &retryPostingDispatch{postingDispatch: &postingDispatch{}}
	runner := &outbox{pool: pool, permits: newLanePermits(1, 0), dispatchProject: "LEGION", records: record.NewStore(), dispatch: client, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
	runLanes(t, runner, clock)
	commitRows(t, pool, wakingRecords(runner), "retry", mustOutboxRow(t, "LEGION-1", record.MessagePost{Body: "retry"}, clock.Now()))
	testwait.Eventually(t, "retry timer armed", func() bool {
		live, _ := clock.armed(time.Second)
		return live == 1
	})
	commitRows(t, pool, wakingRecords(runner), "other", mustOutboxRow(t, "LEGION-2", record.MessagePost{Body: "other"}, clock.Now()))
	testwait.Eventually(t, "other lane ran during backoff", func() bool { return client.postsTo("LEGION-2") == 1 })
	if client.postsTo("LEGION-1") != 0 {
		t.Fatal("the retry ran before its clock was advanced")
	}

	permits := newLanePermits(4, 0)
	held := make([]<-chan struct{}, 4)
	for i := range held {
		held[i] = permits.ask()
	}
	waiting := make([]<-chan struct{}, 50)
	for i := range waiting {
		waiting[i] = permits.ask()
	}
	for i := range waiting {
		permits.release()
		select {
		case <-waiting[i]:
		default:
			t.Fatalf("request %d was not granted in order", i)
		}
		if i+1 < len(waiting) {
			select {
			case <-waiting[i+1]:
				t.Fatalf("request %d was granted early", i+1)
			default:
			}
		}
	}
	for range held {
		permits.release()
	}
	if got := permits.running(); got != 0 {
		t.Fatalf("permits held = %d, want 0", got)
	}
}

func TestRunReturnsWhileLanesWaitForAPermit(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	clock := microClock()
	client := &boundedPostingDispatch{postingDispatch: &postingDispatch{}, release: make(chan struct{}), exceeded: make(chan struct{}), bound: 1}
	var once sync.Once
	open := func() { once.Do(func() { close(client.release) }) }
	runner := &outbox{pool: pool, permits: newLanePermits(1, 0), dispatchProject: "LEGION", records: record.NewStore(), dispatch: client, hold: client.hold, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
	stop := runLanes(t, runner, clock, open)
	rows := make([]record.OutboxRow, 21)
	for i := range rows {
		rows[i] = mustOutboxRow(t, fmt.Sprintf("LEGION-%d", i+1), record.MessagePost{Body: "held"}, clock.Now())
	}
	commitRows(t, pool, wakingRecords(runner), "stop", rows...)
	testwait.Eventually(t, "all lanes started and one reached the gate", func() bool {
		client.mu.Lock()
		defer client.mu.Unlock()
		return liveLanes(runner) == 21 && client.running == 1
	})
	done := make(chan struct{})
	go func() { stop(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not join lanes waiting for permits")
	}
	if got := runner.permits.running(); got != 0 {
		t.Fatalf("permits after stop = %d, want 0", got)
	}
}

func TestLanePermitCancellationHandsOffTheGrant(t *testing.T) {
	t.Parallel()
	permits := newLanePermits(1, 0)
	first := permits.ask()
	cancelled := permits.ask()
	next := permits.ask()
	permits.cancel(cancelled)
	permits.cancel(first)
	select {
	case <-next:
	default:
		t.Fatal("cancelling the granted permit did not hand it to the next request")
	}
	select {
	case <-cancelled:
		t.Fatal("a cancelled queued request received a grant")
	default:
	}
	permits.cancel(next)
	if got := permits.running(); got != 0 {
		t.Fatalf("held permits = %d, want zero", got)
	}
}

// A backlog lane's request (askFirst) goes ahead of every plain one, and plain requests leave the
// reserved permit to it: of a bound of 3 with 1 reserved, two plain requests are granted and a third
// waits, a first request takes the third permit, a second first request waits ahead of the plain
// one, and a release grants it before the plain one. The plain one is granted only once fewer than
// 2 permits are held, so it never takes the reserved one. At no time are more than 3 held.
func TestABacklogLanesRequestTakesTheReservedPermitFirst(t *testing.T) {
	t.Parallel()
	permits := newLanePermits(3, 1)
	granted := func(ask <-chan struct{}) bool {
		select {
		case <-ask:
			return true
		default:
			return false
		}
	}
	plain := []<-chan struct{}{permits.ask(), permits.ask(), permits.ask()}
	if !granted(plain[0]) || !granted(plain[1]) || granted(plain[2]) {
		t.Fatal("of three plain requests at a bound of 3 with 1 reserved, want the first two granted and the third waiting")
	}
	first := permits.askFirst()
	if !granted(first) {
		t.Fatal("the backlog lane's request did not take the reserved permit")
	}
	second := permits.askFirst()
	if granted(second) || permits.running() != 3 {
		t.Fatalf("a second backlog request at the bound was granted, or %d permits are held, want 3", permits.running())
	}
	permits.release()
	if !granted(second) || granted(plain[2]) {
		t.Fatal("a release granted the plain request ahead of the waiting backlog request")
	}
	permits.release()
	if granted(plain[2]) {
		t.Fatal("with 2 permits held at a bound of 3 with 1 reserved, a plain request took the reserved permit")
	}
	permits.release()
	if !granted(plain[2]) || permits.running() != 2 {
		t.Fatalf("with 1 permit held the plain request was not granted, or %d permits are held, want 2", permits.running())
	}
	for range 2 {
		permits.release()
	}
	if got := permits.running(); got != 0 {
		t.Fatalf("held permits = %d, want zero", got)
	}
}

func TestParkedLanesQueueInWakeOrder(t *testing.T) {
	t.Parallel()
	permits := newLanePermits(1, 0)
	first := permits.ask()
	runner := &outbox{running: true, permits: permits, lanes: make(map[record.LaneKey]*outboxLane), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
	lanes := make([]*outboxLane, 50)
	for i := range lanes {
		key := record.LaneKey{Issue: fmt.Sprintf("LEGION-%d", i+1), Lane: record.LaneBoard}
		lanes[i] = &outboxLane{key: key, wake: make(chan struct{}, 1), waiting: true}
		runner.lanes[key] = lanes[i]
	}
	for _, lane := range lanes {
		runner.wakeLane(lane.key)
	}
	permits.cancel(first)
	for i, lane := range lanes {
		select {
		case <-lane.permit:
		default:
			t.Fatalf("parked lane %d was not granted in wake order", i)
		}
		if i+1 < len(lanes) {
			select {
			case <-lanes[i+1].permit:
				t.Fatalf("parked lane %d was granted early", i+1)
			default:
			}
		}
		permits.release()
	}
	if got := permits.running(); got != 0 {
		t.Fatalf("held permits = %d, want zero", got)
	}
}

// TestRunGrantedReleasesItsPermitOnEveryExit drives the granted segment's early exit (ctx ended
// before the drain) and checks the permit returns. runGranted releases through one deferred owner,
// so this covers the path a hand-written release is most likely to miss; the Postgres lane suite
// (TestRunningLanesStayWithinTheirBound, TestRunReturnsWhileLanesWaitForAPermit) covers the normal
// and waiting exits.
func TestRunGrantedReleasesItsPermitOnEveryExit(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	permits := newLanePermits(1, 0)
	r := &outbox{permits: permits, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
	lane := &outboxLane{key: record.LaneKey{Issue: "LEGION-1", Lane: record.LaneBoard}, wake: make(chan struct{}, 1), permit: permits.ask()}
	<-lane.permit
	var next supervise.Cancel
	_, _, stop := r.runGranted(ctx, lane, record.LaneKinds(lane.key.Lane), r.timers(), &next)
	if !stop {
		t.Fatal("runGranted on an ended context must tell the lane to stop")
	}
	if got := permits.running(); got != 0 {
		t.Fatalf("permit held after a ctx-ended exit = %d, want 0", got)
	}
}
