package store

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workerevent"
)

func TestEndingAProcessQueuesItsEventWithTheClaimWrite(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := migratedStore(t)
	c := stateClaim(t, "LEGION-301", claim.RoleImplementer, supervise.StateReady)
	c.Session = "session-1"
	c.Locator = &runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: c.Token, Incarnation: "12:34", Tmux: &runtime.TmuxLocator{Window: "w", Pane: "p"}}
	if err := s.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	fail := true
	s.PublishWorkerEvents(func(ctx context.Context, tx pgx.Tx, item workerevent.Event) error {
		if fail {
			return errors.New("outbox unavailable")
		}
		payload := record.WorkerEvent{Project: stateProject, Run: stateRun, At: time.Now(), Events: []workerevent.Event{{Kind: item.Kind, Issue: item.Issue, Role: item.Role, Session: item.Session}}}
		row, err := record.NewOutboxRow(stateProject, payload, time.Now())
		if err != nil {
			return err
		}
		return record.NewStore().Enqueue(ctx, tx, row)
	})
	c.State, c.Locator = supervise.StateSuspended, nil
	if err := s.PutClaim(ctx, c); err == nil {
		t.Fatal("claim write succeeded although its end event could not be queued")
	}
	got, found, err := s.ReadClaim(ctx, c.Token)
	if err != nil || !found || got.Locator == nil {
		t.Fatalf("after failed queue, claim = %+v, found %v, error %v", got, found, err)
	}
	fail = false
	if err := s.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	if err := s.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := s.pool.QueryRow(ctx, `select count(*) from outbox where kind = 'worker_event'`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("end events = %d, want one after retry and duplicate write", count)
	}
}

func TestRegisteringAProcessQueuesOneLaunchEvent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := migratedStore(t)
	c := stateClaim(t, "LEGION-302", claim.RoleImplementer, supervise.StateShimConnected)
	c.SessionRun.WorkerRelease = "v1"
	c.SessionRun.WorkerModel = "@default"
	c.Locator = &runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: c.Token, Incarnation: "12:35", Tmux: &runtime.TmuxLocator{Window: "w", Pane: "p"}}
	if err := s.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	var events []workerevent.Event
	s.PublishWorkerEvents(func(_ context.Context, _ pgx.Tx, item workerevent.Event) error {
		events = append(events, item)
		return nil
	})
	c.State, c.Session = supervise.StateRegistered, "session-2"
	if err := s.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	if err := s.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || events[0].Kind != "launch" || events[0].Session != c.Session ||
		events[0].Start != "fresh" || events[0].Model != "@default" || events[0].Release != "v1" {
		t.Fatalf("launch events = %+v, want one fresh launch with its metadata for %s", events, c.Session)
	}
	c.State = supervise.StateShimConnected
	c.Generation++
	c.SessionRun.WorkerRelease, c.SessionRun.WorkerImage = "v2", "worker:v2"
	if err := s.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	c.State = supervise.StateRegistered
	if err := s.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	if len(events) != 2 || events[1].Start != "resume" || events[1].Resumes != c.Session ||
		events[1].Image != "worker:v2" || events[1].Release != "v2" {
		t.Fatalf("launch events = %+v, want the resumed session and its pod image", events)
	}
}

func TestAProcessStartedBeforeTheUpgradeCanRegisterWithoutInventingALaunch(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := migratedStore(t)
	c := stateClaim(t, "LEGION-303", claim.RoleImplementer, supervise.StateShimConnected)
	c.Locator = &runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: c.Token, Incarnation: "12:36", Tmux: &runtime.TmuxLocator{Window: "w", Pane: "p"}}
	if err := s.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	events := 0
	s.PublishWorkerEvents(func(context.Context, pgx.Tx, workerevent.Event) error {
		events++
		return errors.New("a prior release has no launch metadata")
	})
	c.State, c.Session = supervise.StateRegistered, "session-3"
	if err := s.PutClaim(ctx, c); err != nil {
		t.Fatalf("register the earlier process: %v", err)
	}
	if events != 0 {
		t.Fatalf("queued %d launches for a process started before capture", events)
	}
}

func TestRegistrationBeforeHelloStillQueuesItsLaunch(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := migratedStore(t)
	c := stateClaim(t, "LEGION-304", claim.RoleImplementer, supervise.StateLaunching)
	c.Locator = &runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: c.Token, Incarnation: "12:37", Tmux: &runtime.TmuxLocator{Window: "w", Pane: "p"}}
	c.SessionRun.WorkerModel, c.SessionRun.WorkerRelease = "@default", "v1"
	if err := s.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	var events []workerevent.Event
	s.PublishWorkerEvents(func(_ context.Context, _ pgx.Tx, item workerevent.Event) error {
		events = append(events, item)
		return nil
	})
	c.State, c.Session = supervise.StateRegistered, "session-4"
	if err := s.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	if err := s.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || events[0].Kind != "launch" || events[0].Session != c.Session {
		t.Fatalf("launch events = %+v, want exactly one for registration before hello", events)
	}
}

// The daemon keys every worker row by its own project and runs a claim of another project's issue
// that the operator spawned, so that claim's launch and end are queued as its own issue's are.
func TestAClaimOfAnotherProjectsIssueQueuesItsLaunchAndEnd(t *testing.T) {
	t.Parallel()
	for _, issue := range []string{"LEGION-901", "INFRA-901"} {
		t.Run(issue, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			s := migratedStore(t)
			c := stateClaim(t, issue, claim.RoleImplementer, supervise.StateShimConnected)
			c.SessionRun.WorkerModel, c.SessionRun.WorkerRelease = "@default", "v1"
			c.Locator = &runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: c.Token, Incarnation: "12:38", Tmux: &runtime.TmuxLocator{Window: "w", Pane: "p"}}
			if err := s.PutClaim(ctx, c); err != nil {
				t.Fatal(err)
			}
			var events []string
			s.PublishWorkerEvents(func(_ context.Context, _ pgx.Tx, event workerevent.Event) error {
				events = append(events, event.Kind+":"+event.Issue)
				return nil
			})
			c.State, c.Session = supervise.StateRegistered, "session-901"
			if err := s.PutClaim(ctx, c); err != nil {
				t.Fatal(err)
			}
			c.State, c.Locator = supervise.StateSuspended, nil
			if err := s.PutClaim(ctx, c); err != nil {
				t.Fatal(err)
			}
			if want := []string{"launch:" + issue, "end:" + issue}; !slices.Equal(events, want) {
				t.Fatalf("worker events = %v, want %v", events, want)
			}
		})
	}
}

// A resumed process that dies before it registers ran no session the lane saw it launch, so the
// lane carries one end for the process that registered and then the launch of the resume that did.
func TestAResumeThatDiesBeforeItRegistersQueuesNoSecondEnd(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := migratedStore(t)
	c := stateClaim(t, "LEGION-305", claim.RoleImplementer, supervise.StateReady)
	locator := func(incarnation string) *runtime.Locator {
		return &runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: c.Token, Incarnation: incarnation, Tmux: &runtime.TmuxLocator{Window: "w", Pane: "p"}}
	}
	c.Session, c.Locator = "session-5", locator("12:40")
	c.SessionRun.WorkerModel, c.SessionRun.WorkerRelease = "@default", "v1"
	if err := s.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	var events []string
	s.PublishWorkerEvents(func(_ context.Context, _ pgx.Tx, event workerevent.Event) error {
		events = append(events, event.Kind+":"+event.Session)
		return nil
	})
	writes := []func(){
		func() { c.State, c.Locator = supervise.StateSuspended, nil },
		func() { c.State, c.Generation, c.Locator = supervise.StateLaunching, 2, locator("12:41") },
		func() { c.Locator = nil },
		func() { c.State, c.Generation, c.Locator = supervise.StateShimConnected, 3, locator("12:42") },
		func() { c.State = supervise.StateRegistered },
	}
	for _, write := range writes {
		write()
		if err := s.PutClaim(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	if want := []string{"end:session-5", "launch:session-5"}; !slices.Equal(events, want) {
		t.Fatalf("worker events = %v, want %v", events, want)
	}
}

func TestRecordedReleaseKeepsSessionForgottenAfterSuspension(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := migratedStore(t)
	openRunningTree(t, s)
	c := supervise.Claim{Token: rootToken(claim.RoleImplementer), Project: "legion", Tree: rootIssue,
		Issue: rootIssue, Role: claim.RoleImplementer, TreeEpoch: 1, Generation: 1,
		State: supervise.StateReady, Session: "session-before-forget"}
	if err := s.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	var events []workerevent.Event
	s.PublishWorkerEvents(func(_ context.Context, _ pgx.Tx, event workerevent.Event) error {
		events = append(events, event)
		return nil
	})
	_, boundary, _ := releaseRoleThroughTheStore(t, s, rootIssue, claim.RoleImplementer)
	c.State, c.SuspendedBy = supervise.StateSuspended, supervise.SuspendedByReleased
	if err := s.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	if err := s.ReleaseSuspendedClaim(ctx, "legion", rootIssue, c.Token, boundary); err != nil {
		t.Fatal(err)
	}
	c.Session = ""
	if err := s.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	var release int64
	if err := s.Pool().QueryRow(ctx, `select id from issue_releases where project = 'legion' and issue = $1`, rootIssue).Scan(&release); err != nil {
		t.Fatal(err)
	}
	_, wrote, err := s.RecordPodRelease(ctx, PodRelease{Project: "legion", Issue: rootIssue, Release: release,
		Claims: []string{string(c.Token)}, Roles: []string{"implementer"}, PodUID: "pod-1", At: time.Now()})
	if err != nil || !wrote {
		t.Fatalf("record release: wrote=%t err=%v", wrote, err)
	}
	if len(events) != 1 || events[0].Kind != "release" || events[0].Session != "session-before-forget" {
		t.Fatalf("release events = %+v; want the session suspended by the release", events)
	}
}

func releaseEventFixture(t *testing.T) (*Store, supervise.Claim, int64, PodRelease) {
	t.Helper()
	ctx := context.Background()
	s := migratedStore(t)
	openRunningTree(t, s)
	c := supervise.Claim{Token: rootToken(claim.RoleImplementer), Project: "legion", Tree: rootIssue,
		Issue: rootIssue, Role: claim.RoleImplementer, TreeEpoch: 1, Generation: 1,
		State: supervise.StateReady, Session: "released-session"}
	if err := s.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	_, boundary, _ := releaseRoleThroughTheStore(t, s, rootIssue, claim.RoleImplementer)
	var mark int64
	if err := s.Pool().QueryRow(ctx, `select id from issue_releases where project = 'legion' and issue = $1`, rootIssue).Scan(&mark); err != nil {
		t.Fatal(err)
	}
	return s, c, boundary, PodRelease{Project: "legion", Issue: rootIssue, Release: mark,
		Claims: []string{string(c.Token)}, Roles: []string{"implementer"}, PodUID: "pod-1", At: time.Now().UTC()}
}

func enqueueReleaseEvent(ctx context.Context, tx pgx.Tx, item workerevent.Event) error {
	payload := record.WorkerEvent{Project: "LEGION", Run: stateRun, At: time.Now(), Events: []workerevent.Event{{
		Kind: item.Kind, Issue: item.Issue, Role: item.Role, Session: item.Session, Pod: item.Pod,
	}}}
	row, err := record.NewOutboxRow("LEGION", payload, time.Now())
	if err != nil {
		return err
	}
	return record.NewStore().Enqueue(ctx, tx, row)
}

func assertReleaseEvents(t *testing.T, s *Store, want int) {
	t.Helper()
	var total, matching int
	err := s.Pool().QueryRow(context.Background(), `select count(*), count(*) filter (
		where payload->'events'->0->>'kind' = 'release'
		and payload->'events'->0->>'issue' = $1
		and payload->'events'->0->>'role' = 'implementer'
		and payload->'events'->0->>'session' = 'released-session'
		and payload->'events'->0->>'pod' = 'pod-1')
		from outbox where kind = 'worker_event'`, rootIssue).Scan(&total, &matching)
	if err != nil {
		t.Fatal(err)
	}
	if total != want || matching != want {
		t.Fatalf("worker events = %d, matching release events = %d; want %d of each", total, matching, want)
	}
}

func suspendReleaseEventClaim(t *testing.T, s *Store, c supervise.Claim, boundary int64) {
	t.Helper()
	c.State, c.SuspendedBy = supervise.StateSuspended, supervise.SuspendedByReleased
	if err := s.PutClaim(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	if err := s.ReleaseSuspendedClaim(context.Background(), "legion", rootIssue, c.Token, boundary); err != nil {
		t.Fatal(err)
	}
}

func TestReleaseEventQueueFailureRollsBackAndRetryQueuesOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, c, boundary, rel := releaseEventFixture(t)
	fail := true
	s.PublishWorkerEvents(func(ctx context.Context, tx pgx.Tx, item workerevent.Event) error {
		if err := enqueueReleaseEvent(ctx, tx, item); err != nil {
			return err
		}
		if fail {
			return errors.New("failure after enqueue")
		}
		return nil
	})
	suspendReleaseEventClaim(t, s, c, boundary)
	if _, _, err := s.RecordPodRelease(ctx, rel); err == nil {
		t.Fatal("release record succeeded after the event queue failed")
	}
	assertReleaseEvents(t, s, 0)
	var records int
	if err := s.Pool().QueryRow(ctx, `select count(*) from pod_releases where issue_release_id = $1`, rel.Release).Scan(&records); err != nil {
		t.Fatal(err)
	}
	if records != 0 {
		t.Fatalf("release records after failed queue = %d, want zero", records)
	}
	fail = false
	id, wrote, err := s.RecordPodRelease(ctx, rel)
	if err != nil || !wrote {
		t.Fatalf("retry = id %d, wrote %t, err %v", id, wrote, err)
	}
	again, wrote, err := s.RecordPodRelease(ctx, rel)
	if err != nil || wrote || again != id {
		t.Fatalf("duplicate = id %d, wrote %t, err %v; want id %d and no write", again, wrote, err, id)
	}
	assertReleaseEvents(t, s, 1)
}

func TestReleaseEventUsesImplicitlyNamedMark(t *testing.T) {
	t.Parallel()
	s, c, boundary, rel := releaseEventFixture(t)
	s.PublishWorkerEvents(enqueueReleaseEvent)
	suspendReleaseEventClaim(t, s, c, boundary)
	rel.Release = 0
	if _, wrote, err := s.RecordPodRelease(context.Background(), rel); err != nil || !wrote {
		t.Fatalf("record release with implicit mark: wrote %t, err %v", wrote, err)
	}
	assertReleaseEvents(t, s, 1)
}

func TestOldReleaseWithoutSessionSnapshotDoesNotInventAnEvent(t *testing.T) {
	t.Parallel()
	s, c, boundary, rel := releaseEventFixture(t)
	// The old daemon suspended this claim before worker-session snapshots existed.
	suspendReleaseEventClaim(t, s, c, boundary)
	s.PublishWorkerEvents(enqueueReleaseEvent)
	if _, wrote, err := s.RecordPodRelease(context.Background(), rel); err != nil || !wrote {
		t.Fatalf("record old release: wrote %t, err %v", wrote, err)
	}
	assertReleaseEvents(t, s, 0)
}

// A teardown that gives up on a release's record settles the release in its place
// (SettleUnrecordedRelease), and the worker lane still gets the release events the record would
// have queued. The events go under a savepoint, so a queue that fails leaves the give-up whole and
// is answered as unqueued; and where a record named the mark after all, the settle queues no second
// event.
func TestAnUnrecordedReleaseQueuesItsReleaseEvents(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// recorded is whether a record of the release committed before the settle.
		recorded bool
		// queueFails is whether the settle's queue of the release events fails.
		queueFails bool
	}{
		{name: "the settle queues the events the record would have"},
		{name: "a queue that fails leaves the give-up whole", queueFails: true},
		{name: "a record that committed gets no second event", recorded: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			s, c, boundary, rel := releaseEventFixture(t)
			s.PublishWorkerEvents(enqueueReleaseEvent)
			suspendReleaseEventClaim(t, s, c, boundary)
			if tc.recorded {
				if _, wrote, err := s.RecordPodRelease(ctx, rel); err != nil || !wrote {
					t.Fatalf("record the release: wrote %t, err %v", wrote, err)
				}
			}
			if tc.queueFails {
				s.PublishWorkerEvents(func(ctx context.Context, tx pgx.Tx, item workerevent.Event) error {
					if err := enqueueReleaseEvent(ctx, tx, item); err != nil {
						return err
					}
					return errors.New("failure after enqueue")
				})
			}
			recorded, unqueued, err := s.SettleUnrecordedRelease(ctx, rel)
			if err != nil || recorded != tc.recorded || (unqueued != nil) != tc.queueFails {
				t.Fatalf("settle = recorded %t, unqueued %v, err %v; want recorded %t and a failed queue %t",
					recorded, unqueued, err, tc.recorded, tc.queueFails)
			}
			var marks, records, givenUp int
			err = s.Pool().QueryRow(ctx, `select
				(select count(*) from issue_releases where id = $1),
				(select count(*) from pod_releases where issue_release_id = $1),
				(select count(*) from pod_release_give_ups where issue_release_id = $1)`, rel.Release).Scan(&marks, &records, &givenUp)
			want := []int{0, 0, 1}
			if tc.recorded {
				want = []int{1, 1, 0}
			}
			if got := []int{marks, records, givenUp}; err != nil || !slices.Equal(got, want) {
				t.Fatalf("marks, records and give-ups = %v (%v), want %v", got, err, want)
			}
			events := 1
			if tc.queueFails {
				events = 0
			}
			assertReleaseEvents(t, s, events)
		})
	}
}

// A release that suspended two sessions, whose give-up queues the first release event and fails at
// the second: the settle rolls both back and commits the rest, and the after-commit hook the first
// event's queue registered (the daemon's wake of the worker lane, projectRecords.Enqueue) does not
// run, since the row it would wake the lane for is gone.
func TestAGiveUpWhoseSecondReleaseEventFailsLeavesNoWakeForTheFirst(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := migratedStore(t)
	openRunningTree(t, s)
	var queued, woken atomic.Int32
	s.PublishWorkerEvents(func(ctx context.Context, tx pgx.Tx, item workerevent.Event) error {
		if err := enqueueReleaseEvent(ctx, tx, item); err != nil {
			return err
		}
		pg.OnCommit(ctx, func() { woken.Add(1) })
		if queued.Add(1) == 2 {
			return errors.New("the second release event could not be queued")
		}
		return nil
	})
	claims := []supervise.Claim{}
	for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleArchitect} {
		c := supervise.Claim{Token: rootToken(role), Project: "legion", Tree: rootIssue, Issue: rootIssue, Role: role,
			TreeEpoch: 1, Generation: 1, State: supervise.StateReady, Session: string(role) + "-session"}
		if err := s.PutClaim(ctx, c); err != nil {
			t.Fatal(err)
		}
		claims = append(claims, c)
	}
	boundary, stop, _ := releaseTwoRolesThroughTheStore(t, s)
	suspendReleaseEventClaim(t, s, claims[0], boundary)
	suspendReleaseEventClaim(t, s, claims[1], stop)
	var mark int64
	if err := s.Pool().QueryRow(ctx, `select id from issue_releases where project = 'legion' and issue = $1`, rootIssue).Scan(&mark); err != nil {
		t.Fatal(err)
	}
	rel := PodRelease{Project: "legion", Issue: rootIssue, Release: mark, PodUID: "pod-1", At: time.Now().UTC(),
		Claims: []string{string(rootToken(claim.RoleArchitect)), string(rootToken(claim.RoleImplementer))}}

	recorded, unqueued, err := s.SettleUnrecordedRelease(ctx, rel)
	if err != nil || recorded || unqueued == nil {
		t.Fatalf("settle = recorded %t, unqueued %v, err %v; want the give-up settled and its events answered unqueued", recorded, unqueued, err)
	}
	var events, givenUp int
	if err := s.Pool().QueryRow(ctx, `select
		(select count(*) from outbox where kind = 'worker_event'),
		(select count(*) from pod_release_give_ups where issue_release_id = $1)`, mark).Scan(&events, &givenUp); err != nil || events != 0 || givenUp != 1 {
		t.Fatalf("worker events %d and give-ups %d (%v), want none of the first and the one give-up", events, givenUp, err)
	}
	if queued.Load() != 2 {
		t.Fatalf("the settle queued %d release events, want both tried: the case needs a first that was queued", queued.Load())
	}
	if got := woken.Load(); got != 0 {
		t.Fatalf("after-commit hooks run = %d, want none: the rolled-back events' wakes ran for rows that do not exist", got)
	}
}

func TestConcurrentForgetKeepsTheSuspendedReleaseSession(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, c, boundary, rel := releaseEventFixture(t)
	s.PublishWorkerEvents(enqueueReleaseEvent)
	tx, err := s.Pool().BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	c.State, c.SuspendedBy = supervise.StateSuspended, supervise.SuspendedByReleased
	if err := s.PutClaimTx(ctx, tx, c); err != nil {
		t.Fatal(err)
	}
	var holder int32
	if err := tx.QueryRow(ctx, `select pg_backend_pid()`).Scan(&holder); err != nil {
		t.Fatal(err)
	}
	forget := c
	forget.Session = ""
	forgetCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- s.PutClaim(forgetCtx, forget) }()
	if !testwait.Holds(20*time.Second, 20*time.Millisecond, func() bool { return blockedBy(t, s, holder) }) {
		t.Fatal("forget did not wait for the suspension's claim lock")
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatalf("forget session: %v", err)
	}
	got, found, err := s.ReadClaim(ctx, c.Token)
	if err != nil || !found || got.Session != "" {
		t.Fatalf("claim after forget = %+v, found %t, err %v; want no session", got, found, err)
	}
	if err := s.ReleaseSuspendedClaim(ctx, "legion", rootIssue, c.Token, boundary); err != nil {
		t.Fatal(err)
	}
	if _, wrote, err := s.RecordPodRelease(ctx, rel); err != nil || !wrote {
		t.Fatalf("record release after forget: wrote %t, err %v", wrote, err)
	}
	assertReleaseEvents(t, s, 1)
}

// A take and a pause's stop hold the issue's release mark for share (lockReleaseMark) and may then
// wait for a lock that a write of a released claim holds: a stop waits for the issue's pause lock
// that another stop holds while that other stop writes its claim. So the write keeps the session
// it suspended for the release's record under no lock a share lock of the mark refuses, and lands
// while the mark is held; the release's record then queues a release event that names that session.
func TestKeepingAReleasedSessionDoesNotWaitForAShareLockOnTheMark(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, c, boundary, rel := releaseEventFixture(t)
	s.PublishWorkerEvents(enqueueReleaseEvent)
	holder, err := s.Pool().BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if standing, err := lockReleaseMark(ctx, holder, "legion", rootIssue); err != nil || !standing {
		t.Fatalf("lock the mark for share = %t, %v; want the standing mark locked", standing, err)
	}
	var backend int32
	if err := holder.QueryRow(ctx, `select pg_backend_pid()`).Scan(&backend); err != nil {
		t.Fatal(err)
	}
	writeCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	c.State, c.SuspendedBy = supervise.StateSuspended, supervise.SuspendedByReleased
	done := make(chan error, 1)
	go func() { done <- s.PutClaim(writeCtx, c) }()
	var landed error
	waited := false
	if !testwait.Holds(20*time.Second, 20*time.Millisecond, func() bool {
		select {
		case landed = <-done:
			return true
		default:
		}
		waited = blockedBy(t, s, backend)
		return waited
	}) {
		t.Fatal("the released claim's write neither landed nor waited for the mark's share lock")
	}
	if waited {
		t.Fatal("the released claim's write waits for the mark's share lock: keeping its session writes what a share lock of the mark guards")
	}
	if landed != nil {
		t.Fatalf("the released claim's write: %v", landed)
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.ReleaseSuspendedClaim(ctx, "legion", rootIssue, c.Token, boundary); err != nil {
		t.Fatal(err)
	}
	if _, wrote, err := s.RecordPodRelease(ctx, rel); err != nil || !wrote {
		t.Fatalf("record the release: wrote %t, %v", wrote, err)
	}
	assertReleaseEvents(t, s, 1)
}

// A write of a released claim can meet the delete of its issue's release mark, by the teardown's
// clear or a cancel. Where the delete commits while the write waits for the mark, the write keeps
// no session and lands: a kept session names its mark, and the mark is gone.
func TestKeepingAReleasedSessionWhileItsMarkIsDeletedKeepsNothing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, c, _, _ := releaseEventFixture(t)
	s.PublishWorkerEvents(enqueueReleaseEvent)
	deleter, err := s.Pool().BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = deleter.Rollback(ctx) }()
	if err := deleteIssueRelease(ctx, deleter, "legion", rootIssue); err != nil {
		t.Fatalf("delete the mark: %v", err)
	}
	var backend int32
	if err := deleter.QueryRow(ctx, `select pg_backend_pid()`).Scan(&backend); err != nil {
		t.Fatal(err)
	}
	writeCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	c.State, c.SuspendedBy = supervise.StateSuspended, supervise.SuspendedByReleased
	done := make(chan error, 1)
	go func() { done <- s.PutClaim(writeCtx, c) }()
	testwait.Eventually(t, "the released claim's write to wait for the mark's delete", func() bool {
		return blockedBy(t, s, backend)
	})
	if err := deleter.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the released claim's write", done); err != nil {
		t.Fatalf("the released claim's write: %v", err)
	}
	if got := rowsAsText(t, s, `select count(*)::text from issue_release_worker_sessions`); !slices.Equal(got, []string{"0"}) {
		t.Fatalf("kept sessions after the mark's delete = %v, want none", got)
	}
}
