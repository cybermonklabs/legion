package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestProjectReleaseStopsTheArchitectLaunchedBeforeBacklogDelivery(t *testing.T) {
	t.Parallel()
	const name = "released acceptance"
	commits := make(chan releaseWindowStop, 1)
	window := &releaseStartWindow{launched: make(chan time.Time, 1)}
	rig := newIdleRigWith(t, idleRigOptions{
		Clock: supervise.RealClock{}, podLoadSettle: idleRigFastPodLoadSettle, refreshClock: clocktest.New(time.Now()),
		reviewedPulls: []string{name},
		BeforeBoot: func(r *idleWakeRig) {
			ctx := t.Context()
			seed := r.issue(name)
			window.token = r.token(seed)
			issue := readIssue(t, r.pool, seed.key)
			issue.Phase = phase.Held
			issue.Hold = &record.Hold{From: phase.Accepting, Reason: record.HoldTaskStopped}
			issue.LastDispatchSeq = 1
			if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
				held, err := seedIssueAt(ctx, tx, r.records, *issue, phase.Held)
				if err != nil {
					return err
				}
				return r.records.BindSlot(ctx, tx, held.Key, record.SlotBinding{
					Tree: held.Tree, Generation: held.Generation, Task: "default", PullRequest: idleRigPullNumber(held.Key),
					ReviewEntry: 1, Head: idleRigHead(held.Key), ApprovedAt: r.clock.Now(),
				})
			}); err != nil {
				t.Fatalf("seed a stopped acceptance that keeps its admission slot: %v", err)
			}
			r.board.sequence(seed.key, issue.Rank, issue.LastDispatchSeq)
			r.board.feed(seed.key, issue.LastDispatchSeq)
			st, err := testpg.OpenStore(ctx, r.cfg.PostgresDSN)
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			claims, err := testpg.ClaimSnapshot(ctx, st, r.project)
			if err != nil || len(claims) != 1 || claims[0].Token != window.token {
				t.Fatalf("claims before release boot = %+v, %v, want %s alone", claims, err, window.token)
			}
			claims[0].ProjectReleaseStopped = true
			if _, err := st.PutClaim(ctx, claims[0]); err != nil {
				t.Fatalf("store the released architect: %v", err)
			}
			window.settle = func(ctx context.Context) error {
				return releaseWindowBootPass(ctx, r)
			}
			window.commitStop = func() error {
				r.board.refuseWorkflowReads(seed.key, true)
				r.board.refuseProjectListings(true)
				stop, err := commitReleaseWindowBacklog(r.board, seed.key)
				if err == nil {
					commits <- stop
				}
				return err
			}
		},
		wrapRuntime: func(rt *sandbox.Runtime) runtime.Runtime {
			window.runtime = rt
			return &releaseWindowRuntime{Runtime: rt, window: window}
		},
	}, idleRigSeed{name: name, roles: []claim.Role{claim.RoleArchitect}, pull: true})
	defer func() {
		if t.Failed() {
			t.Log(rig.diagnose())
		}
	}()
	issue := rig.issue(name)
	stop := testwait.ReceiveWithin(t, time.Minute, "the Backlog commit", "boot should reach the architect's authorized launch", commits)
	launched := testwait.ReceiveWithin(t, time.Minute, "the launcher acknowledgment", "the sandbox should start the architect before Backlog delivery", window.launched)
	rig.launch(issue)
	loc := rig.api.claim(window.token).Locator
	if loc == nil {
		t.Fatal("the registered architect has no process locator")
	}
	if seen, err := window.runtime.Probe(t.Context(), *loc); err != nil || seen.Kind != runtime.Alive {
		t.Fatalf("the architect's process before Backlog delivery: %+v, %v, want alive", seen, err)
	}
	if got := readIssue(t, rig.pool, issue.key); got.Status != "in_progress" || got.StoppedBy != "" {
		t.Fatalf("the stop was applied before the delayed notification: status %s, stopped by %q", got.Status, got.StoppedBy)
	}
	interval := launched.Sub(stop.committed)
	if interval < 0 {
		t.Fatalf("the launcher returned before the Backlog commit: %v", interval)
	}
	t.Logf("from Dispatch's Backlog commit to the sandbox returning its successful start: %v", interval)

	dispatchAPI := dispatch.New(rig.board.url, api.DaemonAPIVersion(), nil, dispatch.Logs(quietLogger()))
	page, err := dispatchAPI.EventsPage(t.Context(), issue.key, stop.seq-1)
	if err != nil || len(page.Events) != 1 || string(page.Events[0]) != string(stop.raw) {
		t.Fatalf("Dispatch history at revision %d: %+v, %v, want the committed Backlog event", stop.seq, page, err)
	}
	delivered := rig.publish("notifications.dispatch.issue."+issue.key+".issue.updated", "dispatch", stop.id, string(stop.raw))
	rig.board.refuseWorkflowReads(issue.key, false)
	dispatchHandled(t, rig.js, rig.cfg.Project, delivered)
	testwait.WithinPolling(t, time.Minute, idleRigPoll, "the Backlog commit, once the daemon can read it, to stop the architect's actual process", func() bool {
		stored := readIssue(t, rig.pool, issue.key)
		if stored.Status != "backlog" || stored.LastDispatchSeq != stop.seq || stored.StoppedBy != issue.key || rig.api.claim(window.token).Locator != nil {
			return false
		}
		seen, err := window.runtime.Probe(t.Context(), *loc)
		return err == nil && (seen.Kind == runtime.Gone || seen.Kind == runtime.NotRecordedProcess)
	})
	rig.board.refuseProjectListings(false)
	t.Logf("Backlog at revision %d stopped the architect's process", stop.seq)

	rig.stopDaemon()
	stored := readIssue(t, rig.pool, issue.key)
	enqueueOutbox(t, rig.pool, rig.records, mustOutboxRow(t, issue.key,
		record.ReleaseStoppedStart(issue.tree, claim.RoleArchitect, "", stored.GenerationOf("start", claim.RoleArchitect)), time.Now()))
	if starts := startRequestsOf(t, rig.pool, issue.key); len(starts) != 1 {
		t.Fatalf("before reboot queued starts for %s = %+v, want one", issue.key, starts)
	}
	rig.boot()
	testwait.WithinPolling(t, time.Minute, idleRigPoll, "the reboot to drain the queued architect restart", func() bool {
		return len(startRequestsOf(t, rig.pool, issue.key)) == 0
	})
	if held, launches := rig.api.claim(window.token), window.launches.Load(); held.Locator != nil || launches != 1 {
		t.Fatalf("after Backlog and reboot %s has locator %v and %d successful starts, want no process and one start before the stop", window.token, held.Locator, launches)
	}
	t.Log("the queued retry finished after reboot without a second process start")
}

type releaseWindowStop struct {
	id        string
	seq       int64
	raw       json.RawMessage
	committed time.Time
}

func commitReleaseWindowBacklog(board *liveDispatch, key string) (releaseWindowStop, error) {
	board.mu.Lock()
	defer board.mu.Unlock()
	issue := board.issues[key]
	if issue.status != "in_progress" {
		return releaseWindowStop{}, fmt.Errorf("Dispatch shows %s as %s before the Backlog move", key, issue.status)
	}
	seq := board.lastSeq(key) + 1
	id := board.nextEventIDLocked()
	event := issueUpdatedEvent(board.project, key, int(seq), map[string]any{
		"key": key, "title": "The released architect's issue", "status": "backlog", "rank": issue.rank,
		"labels": []string{"legion"}, "changed": []string{"status"}, "resolved_repo": liveRepo,
	}, time.Now().UTC().Format(time.RFC3339Nano))
	event["id"] = id
	raw, err := json.Marshal(event)
	if err != nil {
		return releaseWindowStop{}, err
	}
	issue.status, issue.seq = "backlog", seq
	board.issues[key] = issue
	board.putEvent(key, id, raw)
	return releaseWindowStop{id: fmt.Sprintf("dispatch-%d", id), seq: seq, raw: raw, committed: time.Now()}, nil
}

type releaseStartWindow struct {
	token      claim.Token
	once       sync.Once
	settle     func(context.Context) error
	commitStop func() error
	commitErr  error
	launched   chan time.Time
	launches   atomic.Int32
	runtime    *sandbox.Runtime
}

func releaseWindowBootPass(ctx context.Context, rig *idleWakeRig) error {
	bound := time.After(time.Minute)
	for rig.logged(bootPassLine, nil) == 0 {
		select {
		case <-ctx.Done():
			return fmt.Errorf("the launch ended before the daemon logged %q: %w", bootPassLine, ctx.Err())
		case <-bound:
			return fmt.Errorf("the daemon did not log %q within a minute of the architect's launch", bootPassLine)
		case <-time.After(idleRigPoll):
		}
	}
	return nil
}

type releaseWindowRuntime struct {
	*sandbox.Runtime
	window *releaseStartWindow
}

func (r *releaseWindowRuntime) Spawn(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
	loc, err := r.Runtime.Spawn(ctx, r.orderStop(spec))
	r.recordStart(spec, err)
	return loc, err
}

func (r *releaseWindowRuntime) Resume(ctx context.Context, previous *runtime.Locator, spec runtime.SpawnSpec) (runtime.Locator, error) {
	loc, err := r.Runtime.Resume(ctx, previous, r.orderStop(spec))
	r.recordStart(spec, err)
	return loc, err
}

func (r *releaseWindowRuntime) orderStop(spec runtime.SpawnSpec) runtime.SpawnSpec {
	if spec.Claim != r.window.token {
		return spec
	}
	check, order := spec.CheckProcessStart, spec.OrderProcessStart
	checked := false
	if check != nil {
		spec.CheckProcessStart = func(ctx context.Context) error {
			err := check(ctx)
			checked = err == nil
			return err
		}
	}
	spec.OrderProcessStart = func(ctx context.Context, issue string, revoke func(context.Context) (bool, error)) (runtime.FinishProcessStart, error) {
		if !checked || order == nil {
			return nil, fmt.Errorf("the released architect of %s reached the launcher without process authorization", issue)
		}
		if err := r.window.settle(ctx); err != nil {
			return nil, err
		}
		finish, err := order(ctx, issue, revoke)
		if err != nil {
			return nil, err
		}
		r.window.once.Do(func() { r.window.commitErr = r.window.commitStop() })
		if r.window.commitErr != nil {
			finish(nil)
			return nil, r.window.commitErr
		}
		return finish, nil
	}
	return spec
}

func (r *releaseWindowRuntime) recordStart(spec runtime.SpawnSpec, err error) {
	if spec.Claim == r.window.token && err == nil && r.window.launches.Add(1) == 1 {
		r.window.launched <- time.Now()
	}
}
