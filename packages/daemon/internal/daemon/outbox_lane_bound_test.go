package daemon

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type boundedPostingDispatch struct {
	*postingDispatch
	mu                      sync.Mutex
	running, maximum, bound int
	release, exceeded       chan struct{}
	once                    sync.Once
}

func (d *boundedPostingDispatch) PostMessage(ctx context.Context, issue, body string) error {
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
	defer func() { d.mu.Lock(); d.running--; d.mu.Unlock() }()
	return d.postingDispatch.PostMessage(ctx, issue, body)
}

func TestRunningLanesStayWithinTheirBound(t *testing.T) {
	pool := isolatedOutboxPool(t)
	clock := microClock()
	bound := max(1, int(pool.Config().MaxConns)/2)
	client := &boundedPostingDispatch{postingDispatch: &postingDispatch{}, release: make(chan struct{}), exceeded: make(chan struct{}), bound: bound}
	var once sync.Once
	open := func() { once.Do(func() { close(client.release) }) }
	runner := &outbox{pool: pool, dispatchProject: "LEGION", records: record.NewStore(), dispatch: client, log: quietLogger()}
	runLanes(t, runner, clock, open)
	rows := make([]record.OutboxRow, 1000)
	for i := range rows {
		rows[i] = mustOutboxRow(t, fmt.Sprintf("LEGION-%d", i+1), record.MessagePost{Body: "a message"}, clock.Now())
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
	pool := isolatedOutboxPool(t)
	clock := microClock()
	client := &postingDispatch{}
	runner := &outbox{pool: pool, dispatchProject: "LEGION", records: record.NewStore(), dispatch: client, log: quietLogger()}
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

func (d *retryPostingDispatch) PostMessage(ctx context.Context, issue, body string) error {
	d.mu.Lock()
	if issue == "LEGION-1" && !d.failed {
		d.failed = true
		d.mu.Unlock()
		return errors.New("temporary failure")
	}
	d.mu.Unlock()
	return d.postingDispatch.PostMessage(ctx, issue, body)
}

func TestALaneThatWaitsHoldsNoPermit(t *testing.T) {
	pool := isolatedOutboxPool(t)
	clock := microClock()
	client := &retryPostingDispatch{postingDispatch: &postingDispatch{}}
	runner := &outbox{pool: pool, permits: newLanePermits(1), dispatchProject: "LEGION", records: record.NewStore(), dispatch: client, log: quietLogger()}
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

	permits := newLanePermits(4)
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
	pool := isolatedOutboxPool(t)
	clock := microClock()
	client := &boundedPostingDispatch{postingDispatch: &postingDispatch{}, release: make(chan struct{}), exceeded: make(chan struct{}), bound: 1}
	var once sync.Once
	open := func() { once.Do(func() { close(client.release) }) }
	runner := &outbox{pool: pool, permits: newLanePermits(1), dispatchProject: "LEGION", records: record.NewStore(), dispatch: client, log: quietLogger()}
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
