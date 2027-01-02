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

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

const heldPublishWait = 2 * time.Minute

type heldRoleHoldersPublish struct {
	dispatch.Client
	entered chan []dispatch.RoleHolder
	release chan struct{}
	held    atomic.Bool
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

func (d *heldRoleHoldersPublish) IssueEvent(ctx context.Context, key string, id int64) (json.RawMessage, bool, error) {
	return d.Client.IssueEvent(ctx, key, id)
}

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

func TestAnArchitectThatReadiesDuringItsIssuesPublicationIsNamedWhenThatPublicationEnds(t *testing.T) {
	t.Parallel()
	baseURL, token := startScratchDispatch(t)
	issue := createScratchDispatchIssue(t, baseURL, "legion")
	r := newRoleHoldersRig(t)
	clock := microClock()
	held := newHeldRoleHoldersPublish(dispatch.New(baseURL, api.DaemonAPIVersion(), dispatch.BearerTransport(token, nil)))
	r.runner.dispatch, r.runner.now, r.runner.clock = held, clock.Now, clock

	r.enqueueAt(issue, clock.Now())
	end := held.drain(t, r, issue)
	if sent := held.inFlight(t); len(sent) != 0 {
		t.Fatalf("the boot's publication of %s carries %+v, want the empty set: no claim holds a role yet", issue, sent)
	}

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
