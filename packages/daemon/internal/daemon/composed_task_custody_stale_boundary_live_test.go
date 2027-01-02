//go:build e2e

package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestComposedTaskCustodyStaleBoundaryLive proves, on real Dispatch with two project daemons whose runtimes
// start real processes, that a daemon held at the real start boundary of a confirmed launch while its task
// is released and taken by another team starts nothing when it goes on: Dispatch refuses the daemon's last
// confirmation of that launch, and no process starts. A late confirmation of the released launch and a
// repeat of the original take leave the new holder in place.
//
// The first team's agent exits voluntarily and its daemon confirms the next launch, which the rig holds just
// before its process would start. The daemon cannot record an end of a launch it is about to start, so a
// person who verified that the team stopped releases the task with verified_team_stop, naming that launch.
//
//nolint:paralleltest // The case owns its Dispatch, NATS server and evidence directory.
func TestComposedTaskCustodyStaleBoundaryLive(t *testing.T) {
	liveCustodySelected(t)
	boundary := newLiveCustodyBoundary(t)
	c := newLiveCustodyRigWith(t, "custody-stale-boundary", boundary.install)
	source, work := c.openTask("Original task whose former holder reaches its start boundary late")
	boundary.watch(source.Key, work.ID)
	taken := testwait.Receive(t, "the first team's take", c.daemonTake(c.first, source.Key, work.Key))
	if taken.status != http.StatusOK || taken.taken.Attempt == "" {
		t.Fatalf("stale-boundary: the first team's take of %s = HTTP %d %s (%v), want its grant", work.Key, taken.status, taken.body, taken.err)
	}
	holder := taken.taken.Attempt
	agent := c.requireOneStart("stale-boundary: the original task", c.first, c.second, source.Key, holder, 0)

	boundary.arm()
	agent.exit()
	testwait.Receive(t, "the original task's agent to exit", agent.exited)
	c.other.bootRuntime.Emit(runtime.Observation{Locator: agent.Locator, Kind: runtime.Gone})
	testwait.Receive(t, "the first team's daemon to hold its next confirmed launch at the start boundary", boundary.arrived)
	confirmed := c.await("the confirmation of the next launch", func(x liveCustodyExchange) bool {
		return liveCustodyConfirmationOf(source.Key)(x) && x.Attempt == holder && x.Launch == 2 && x.Done && x.Received && x.Status == http.StatusOK
	}, 1)[0]
	var waiting liveCustodyLaunch
	testwait.WithinPolling(t, liveCustodyStartBound, testwait.Poll, "the recorded end of launch 1 to reach Dispatch", func() bool {
		state, _ := c.custody(source.Key, work.Key).attemptOf(holder)
		if len(state.Launches) != 2 || !state.Launches[0].Retired || !state.Launches[0].ScopeEnded {
			return false
		}
		waiting = state.Launches[1]
		return true
	})
	if waiting.Retired || waiting.Ended || waiting.ScopeEnded {
		t.Fatalf("stale-boundary: the launch held at the start boundary is %+v, want it confirmed with no end", waiting)
	}

	release := uuid.NewString()
	taskPath := "/api/v2/issues/" + source.Key + "/tasks/" + url.PathEscape(work.Key)
	if closed, answer, _ := c.send(c.clients[c.other], "release-close", http.MethodPost, taskPath+"/release/close", "",
		dispatch.TaskReleaseClose{TeamRun: c.first.run, Attempt: holder, ReleaseID: release}); closed != http.StatusOK {
		t.Fatalf("stale-boundary: the holder's close of %s answered HTTP %d %s, want it closed", work.Key, closed, answer)
	}
	verified := map[string]any{"team_run": c.first.run, "release_id": release, "verified_team_stop": true,
		"ended": []dispatch.TaskLaunchEnd{{Attempt: holder, Number: uint64(waiting.Number), BindingID: waiting.BindingID}}}
	opened, openAnswer, _ := c.send(nil, "release-open-verified", http.MethodPost, taskPath+"/release/open", uuid.NewString(), verified)
	if open := c.custody(source.Key, work.Key); opened/100 != 2 || open.Attempt != "" || open.Closed {
		t.Fatalf("stale-boundary: the verified release of %s answered HTTP %d %s and left %+v, want the task open", work.Key, opened, openAnswer, open)
	}
	next := testwait.Receive(t, "the other team's take", c.daemonTake(c.second, source.Key, work.Key))
	current := next.taken.Attempt
	if handed := c.custody(source.Key, work.Key); next.status != http.StatusOK || current == "" || handed.Attempt != current {
		t.Fatalf("stale-boundary: the other team's take of %s answered HTTP %d %s with custody %+v, want a new holder", work.Key, next.status, next.body, handed)
	}

	late, lateAnswer, _ := c.send(c.clients[c.other], "late-confirmation", http.MethodPut, confirmed.URI, "", json.RawMessage(confirmed.Body))
	if after := c.custody(source.Key, work.Key); after.Attempt != current || after.Closed {
		t.Fatalf("stale-boundary: the late confirmation of launch 2 answered HTTP %d %s and left %s as %+v, want the new holder %s",
			late, lateAnswer, work.Key, after, current)
	}
	t.Logf("the late confirmation of launch 2 answered HTTP %d %s", late, lateAnswer)

	last := func(x liveCustodyExchange) bool {
		return liveCustodyConfirmationOf(source.Key)(x) && x.Attempt == holder && x.Launch == 2 && x.Seq > confirmed.Seq && x.Done
	}
	before := len(c.gate.seen(last))
	boundary.releaseStart()
	final := c.await("the former holder's daemon to confirm launch 2 again at its start boundary", last, before+1)[before]
	if !final.Received || final.Status != http.StatusConflict || liveCustodyProblem([]byte(final.Answer)).Code != "RUN_REPORT_CONFLICT" {
		t.Fatalf("stale-boundary: the former holder's daemon's confirmation of launch 2 at its start boundary was %+v, want HTTP 409 RUN_REPORT_CONFLICT", final)
	}
	testwait.Receive(t, "the former holder's daemon to end its start attempt", boundary.ended)
	c.settle("stale-boundary: after the start boundary", source.Key)
	if started := c.newExecs(c.first.rig, source.Key); len(started) != 0 {
		t.Fatalf("stale-boundary: the former holder's daemon started %d task processes after the release (%s)", len(started), liveCustodyTrace(started))
	}
	t.Logf("the former holder's daemon ended its start attempt after Dispatch answered its confirmation of launch 2 with HTTP %d %s", final.Status, final.Answer)

	c.retryOriginalTake("stale-boundary", source.Key, work.Key, holder, current)
	c.requireOneStart("stale-boundary: the new holder", c.second, c.first, source.Key, current, 0)
}

type liveCustodyBoundary struct {
	mu      sync.Mutex
	source  string
	task    string
	armed   atomic.Bool
	arrived chan struct{}
	reached sync.Once
	open    chan struct{}
	opened  sync.Once
	ended   chan struct{}
	over    sync.Once
}

func newLiveCustodyBoundary(t *testing.T) *liveCustodyBoundary {
	b := &liveCustodyBoundary{arrived: make(chan struct{}), open: make(chan struct{}), ended: make(chan struct{})}
	t.Cleanup(b.releaseStart)
	return b
}

func (b *liveCustodyBoundary) install(f *composedOutside) {
	tune := f.other.tune
	f.other.tune = func(o *overrides) {
		tune(o)
		before := o.beforeProcessStart
		o.beforeProcessStart = func(ctx context.Context, held supervise.Claim) {
			if before != nil {
				before(ctx, held)
			}
			b.beforeStart(ctx)
		}
	}
}

func (b *liveCustodyBoundary) watch(source, task string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.source, b.task = source, task
}

func (b *liveCustodyBoundary) arm() {
	b.armed.Store(true)
}

func (b *liveCustodyBoundary) beforeStart(ctx context.Context) {
	task, ok := taskLaunchFrom(ctx)
	b.mu.Lock()
	ours := ok && b.source != "" && task.Snapshot.Issue == b.source && task.Definition.ID == b.task
	b.mu.Unlock()
	if !b.armed.Load() || !ours {
		return
	}
	first := false
	b.reached.Do(func() {
		first = true
		close(b.arrived)
	})
	select {
	case <-b.open:
	case <-ctx.Done():
	}
	if first {
		go func() {
			<-ctx.Done()
			b.over.Do(func() { close(b.ended) })
		}()
	}
}

func (b *liveCustodyBoundary) releaseStart() {
	b.opened.Do(func() { close(b.open) })
}
