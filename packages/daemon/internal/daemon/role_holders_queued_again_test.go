package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// heldPublishWait bounds each wait of these tests on the board lane: a lane that has not sent, or
// not drained, by then is hung, and the test fails naming the step rather than running to the
// package's timeout.
const heldPublishWait = 2 * time.Minute

// heldRoleHoldersPublish is a real Dispatch client whose first role-holder publication is held
// inside its PUT: the call sends the set it carries on entered, and goes on to Dispatch once
// release is closed; when its context ends first, it returns that context's error. Every later
// publication goes straight through. So a test changes a claim while a worker of the board lane is
// inside that PUT with the set it read before the change, the moment a claim that readies
// mid-publication meets in production, and races for nothing. The lane's context is drain's, whose
// cleanup ends it, so a test that fails while the PUT is held leaves no lane blocked behind it.
type heldRoleHoldersPublish struct {
	dispatch.Client
	entered chan []dispatch.RoleHolder
	release chan struct{}
	held    atomic.Bool
}

func (*heldRoleHoldersPublish) ForceStartRequest(context.Context, string, string) (dispatch.ForceStartRequestState, error) {
	panic("unexpected dispatch.Client.ForceStartRequest in heldRoleHoldersPublish")
}

func (*heldRoleHoldersPublish) PutForceStartState(context.Context, dispatch.ForceStartResult) error {
	panic("unexpected dispatch.Client.PutForceStartState in heldRoleHoldersPublish")
}

func newHeldRoleHoldersPublish(client dispatch.Client) *heldRoleHoldersPublish {
	return &heldRoleHoldersPublish{Client: client, entered: make(chan []dispatch.RoleHolder, 1), release: make(chan struct{})}
}

func (d *heldRoleHoldersPublish) PutRoleHolders(ctx context.Context, key string, holders []dispatch.RoleHolder) error {
	if d.held.CompareAndSwap(false, true) {
		d.entered <- append([]dispatch.RoleHolder{}, holders...)
		select {
		case <-d.release:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return d.Client.PutRoleHolders(ctx, key, holders)
}

// IssueEvent reads back through the client the fake wraps: a real Dispatch's, or a stand-in's with
// an IssueEvent of its own, never none (newHeldRoleHoldersPublish).
func (d *heldRoleHoldersPublish) IssueEvent(ctx context.Context, key string, id int64) (json.RawMessage, bool, error) {
	return d.Client.IssueEvent(ctx, key, id)
}

// inFlight waits until the held publication is inside its PUT and answers the set it carries.
func (d *heldRoleHoldersPublish) inFlight(t *testing.T) []dispatch.RoleHolder {
	t.Helper()
	select {
	case sent := <-d.entered:
		return sent
	case <-time.After(heldPublishWait):
		t.Fatalf("the board lane sent no role-holder publication within %s", heldPublishWait)
		return nil
	}
}

// drain runs r's board lane over issue's role-holder publications on a goroutine of its own, as
// the daemon's lane runs them, and answers end, which lets the held PUT go and waits for the lane
// to drain. A test that fails before it calls end leaves nothing running: the cleanup ends the
// lane's context, which ends the held PUT, and waits for the lane to return before the rig's
// database is dropped.
func (d *heldRoleHoldersPublish) drain(t *testing.T, r *roleHoldersRig, issue string) (end func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(r.ctx)
	exited := make(chan struct{})
	var drained bool
	go func() {
		defer close(exited)
		drained, _ = r.runner.drain(ctx, issue, []record.OutboxKind{record.OutboxKindRoleHoldersPublish})
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-exited:
		case <-time.After(heldPublishWait):
			t.Errorf("the board lane of %s had not returned %s after the test ended", issue, heldPublishWait)
		}
	})
	return func() {
		t.Helper()
		close(d.release)
		select {
		case <-exited:
			if !drained {
				t.Fatalf("the board lane of %s did not drain", issue)
			}
		case <-time.After(heldPublishWait):
			t.Fatalf("the board lane of %s did not drain within %s", issue, heldPublishWait)
		}
	}
}

// An architect whose claim readies while its issue's role-holder publication is inside its PUT,
// carrying the set read before that ready, is named on Dispatch as soon as that PUT ends: the
// board lane runs the publication again at once, with the set the ready made. So once the lane
// drains, the role holders Dispatch stores for the issue are the architect alone; a lane that
// drops the publication queued while the first was in flight leaves Dispatch holding the empty
// set that first PUT carried. The worker is held inside its PUT (heldRoleHoldersPublish) rather
// than raced for, and the lane's clock is held (microClock), so the lease the worker took never
// lapses inside the test however slow the machine is: the test fails on every run of the code it
// guards against.
func TestAnArchitectThatReadiesDuringItsIssuesPublicationIsNamedWhenThatPublicationEnds(t *testing.T) {
	t.Parallel()
	baseURL, token := startScratchDispatch(t)
	issue := createScratchDispatchIssue(t, baseURL, "legion")
	r := newRoleHoldersRig(t)
	clock := microClock()
	held := newHeldRoleHoldersPublish(dispatch.New(baseURL, api.DaemonAPIVersion(), dispatch.BearerTransport(token, nil)))
	r.runner.dispatch, r.runner.now, r.runner.clock = held, clock.Now, clock

	// The boot's publication of the issue, before any claim holds a role of it: the board lane
	// reads the empty set and is inside its PUT.
	r.enqueueAt(issue, clock.Now())
	end := held.drain(t, r, issue)
	if sent := held.inFlight(t); len(sent) != 0 {
		t.Fatalf("the boot's publication of %s carries %+v, want the empty set: no claim holds a role yet", issue, sent)
	}

	// The architect's claim readies, and the ready route queues the publication of its issue
	// (roleHoldersChanged) while that worker is still inside the PUT of the empty set.
	const session = "ses-architect"
	architectClaim := r.seedClaim(issue, claim.RoleArchitect, session, supervise.StateReady, 0)
	w := &workflowRuntime{pool: r.pool, records: r.records, dispatchProject: gatePublishProject, log: quietLogger()}
	if err := w.roleHoldersChanged(r.ctx, supervise.Claim{Project: "legion", Tree: issue, Issue: issue, Role: claim.RoleArchitect}); err != nil {
		t.Fatalf("the ready's queue of the publication of %s: %v", issue, err)
	}
	end()

	want := []dispatch.RoleHolder{{Role: "architect", Session: session, Claim: string(architectClaim), WorksStep: true}}
	if named := scratchRoleHolders(t, baseURL, token, issue); !reflect.DeepEqual(named, want) {
		t.Fatalf("Dispatch names %+v on %s once the publication in flight at its ready ended, want %+v: the outbox holds %s",
			named, issue, want, roleHoldersRowsOf(t, r.pool, issue, clock.Now()))
	}
}

// A role-holder publication whose issue's set changes while it is inside its PUT keeps its lease
// until its run ends, renewed as any running row's is, so another daemon's sweep (a daemon of an
// earlier release, which takes no project hold, runs beside this one during an upgrade) claims
// nothing while it runs. So the older set it carries lands
// first, and the newer set the change queued lands after it, run by the same lane as soon as the
// first run ends. The PUT is held past the moment the row's first lease would have lapsed, which
// the client's own request timeout keeps a real PUT short of, so the renewed lease alone is what
// keeps the order here. A daemon frozen past its lease, its renewal frozen with it, is outside
// what a lease can hold: another daemon then runs the row, as it runs any row whose lease lapsed.
func TestAPublicationQueuedAgainInFlightKeepsItsLeaseSoTheOlderSetNeverLandsLast(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-208"
	r := newRoleHoldersRig(t)
	clock := microClock()
	held := newHeldRoleHoldersPublish(r.client)
	r.runner.dispatch, r.runner.now, r.runner.clock = held, clock.Now, clock
	other := &outbox{pool: r.pool, records: r.records, dispatch: r.client, dispatchProject: gatePublishProject, now: clock.Now, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: clock.Now}

	r.enqueueAt(issue, clock.Now())
	end := held.drain(t, r, issue)
	if sent := held.inFlight(t); len(sent) != 0 {
		t.Fatalf("the first publication of %s carries %+v, want the empty set", issue, sent)
	}
	r.seedClaim(issue, claim.RoleArchitect, "ses-architect", supervise.StateReady, 0)
	r.enqueueAt(issue, clock.Now())

	// Four renewal ticks take the held clock past the moment the first lease would have lapsed;
	// at each, the other daemon's sweep finds the row still leased and sends nothing.
	renewEvery := outboxLease / 3
	for tick := range 4 {
		clock.advance(renewEvery)
		if fired := clock.fire(renewEvery); fired != 1 {
			t.Fatalf("tick %d: renewal timers fired = %d, want the running row's", tick, fired)
		}
		if err := other.RunOnce(r.ctx); err != nil {
			t.Fatalf("tick %d: the other daemon's sweep: %v", tick, err)
		}
		if landed := r.client.taken(); len(landed) != 0 {
			t.Fatalf("tick %d, %s after the run's claim: the other daemon sent %+v while the run that holds the row is inside its PUT, want nothing: the outbox holds %s",
				tick, renewEvery*time.Duration(tick+1), landed, roleHoldersRowsOf(t, r.pool, issue, clock.Now()))
		}
	}
	end()

	want := []roleHoldersPublished{
		{Issue: issue, Holders: []dispatch.RoleHolder{}},
		{Issue: issue, Holders: []dispatch.RoleHolder{{Role: "architect", Session: "ses-architect", Claim: heldClaim(t, issue, claim.RoleArchitect), WorksStep: true}}},
	}
	if landed := r.client.taken(); !reflect.DeepEqual(landed, want) {
		t.Fatalf("Dispatch took %+v in that order, want %+v: the older set first and the newer one last", landed, want)
	}
	if _, rows := queuedRoleHolders(t, r.pool); rows != 0 {
		t.Fatalf("the outbox holds %d publications after the lane drained, want none: %s", rows, roleHoldersRowsOf(t, r.pool, issue, clock.Now()))
	}
}

// roleHoldersRowsOf is the role-holder publication rows of issue as the outbox holds them, the
// reading that says why a set did not go out: each row's id, attempts, its lease token as stored,
// and when the lease ends against now, the lane's own clock, which a test that holds that clock
// has moved away from the database's.
func roleHoldersRowsOf(t *testing.T, pool *store.Pool, issue string, now time.Time) string {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select id, attempts, lease_token, lease_until from outbox
		where kind = $1 and issue = $2 order by id`, string(record.OutboxKindRoleHoldersPublish), issue)
	if err != nil {
		t.Fatalf("read the role-holder publication rows of %s: %v", issue, err)
	}
	defer rows.Close()
	var read []string
	for rows.Next() {
		var id int64
		var attempts int
		var token string
		var until *time.Time
		if err := rows.Scan(&id, &attempts, &token, &until); err != nil {
			t.Fatalf("read the role-holder publication rows of %s: %v", issue, err)
		}
		lease := fmt.Sprintf("lease token %q", token)
		if until != nil {
			lease += fmt.Sprintf(" until %s, %s from the lane's clock at %s", until.UTC().Format(time.RFC3339Nano), until.Sub(now), now.Format(time.RFC3339Nano))
		}
		read = append(read, fmt.Sprintf("row %d, %d attempts, %s", id, attempts, lease))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the role-holder publication rows of %s: %v", issue, err)
	}
	if len(read) == 0 {
		return "no row"
	}
	return strings.Join(read, "; ")
}
