package daemon

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

const (
	bootOwnSession     = "ses-own-tree"
	bootOtherSession   = "ses-another-tree"
	bootUnknownSession = "ses-stranger"
	bootOtherTree      = "CAPTURE-900"
)

type bootClaimFixture struct {
	key             string
	status          string
	listedClaim     string
	listedUnread    bool
	recorded        *record.Issue
	liveClaim       *dispatch.Claim
	slotted         bool
	operatorHolds   bool
	queued, deleted bool
}

func bootParked(key string) *record.Issue {
	return bootRecord(key, "backlog", phase.Done)
}

func bootRecord(key, status string, at phase.Phase) *record.Issue {
	return &record.Issue{Key: key, Tree: key, Project: "CAPTURE", Title: key, Phase: at, Generation: 1,
		Status: status, Rank: "A", HandedOver: true, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
}

func bootClaimListing() []bootClaimFixture {
	return []bootClaimFixture{
		{key: "CAPTURE-1", status: "backlog", listedClaim: "session:" + bootOwnSession,
			recorded: bootParked("CAPTURE-1"), liveClaim: sessionClaim(bootOwnSession), queued: true, deleted: true},
		{key: "CAPTURE-2", status: "backlog", listedClaim: "user:alice",
			recorded: bootParked("CAPTURE-2"), liveClaim: &dispatch.Claim{Kind: "user", ID: "alice"}, queued: true},
		{key: "CAPTURE-3", status: "backlog", listedClaim: "session:" + bootOtherSession,
			recorded: bootParked("CAPTURE-3"), liveClaim: sessionClaim(bootOtherSession), queued: true},
		{key: "CAPTURE-4", status: "backlog", listedClaim: "session:" + bootUnknownSession,
			recorded: bootParked("CAPTURE-4"), liveClaim: sessionClaim(bootUnknownSession), queued: true},
		{key: "CAPTURE-5", status: "backlog", listedClaim: "session:" + bootOwnSession,
			liveClaim: sessionClaim(bootOwnSession)},
		{key: "CAPTURE-6", status: "done", listedClaim: "session:" + bootOwnSession,
			recorded: bootRecord("CAPTURE-6", "done", phase.Done), liveClaim: sessionClaim(bootOwnSession)},
		{key: "CAPTURE-7", status: "in_progress", listedClaim: "session:" + bootOwnSession, slotted: true,
			recorded: bootRecord("CAPTURE-7", "in_progress", phase.Implementing), liveClaim: sessionClaim(bootOwnSession)},
		{key: "CAPTURE-8", status: "backlog", listedUnread: true,
			recorded: bootParked("CAPTURE-8"), liveClaim: sessionClaim(bootOwnSession), queued: true, deleted: true},
		{key: "CAPTURE-9", status: "backlog", listedClaim: "session:" + bootOwnSession,
			recorded: bootParked("CAPTURE-9"), liveClaim: sessionClaim(bootOwnSession), operatorHolds: true, queued: true},
		{key: "CAPTURE-10", status: "backlog", recorded: bootParked("CAPTURE-10")},
	}
}

type bootClaimDispatch struct {
	*outboxDispatch
	mu       sync.Mutex
	listing  []dispatch.IssueSummary
	shown    map[string]dispatch.Issue
	answer   func(n int) error
	released []string
}

func (d *bootClaimDispatch) ListIssues(context.Context, string, []string) ([]dispatch.IssueSummary, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.listing), nil
}

func (d *bootClaimDispatch) ListChildren(_ context.Context, parent string) ([]dispatch.IssueSummary, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return childrenIn(d.listing, parent), nil
}

func (d *bootClaimDispatch) IssueRow(_ context.Context, key string) (dispatch.Issue, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.shown[key], nil
}

func (d *bootClaimDispatch) ReleaseClaim(_ context.Context, key string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.released = append(d.released, key)
	if d.answer != nil {
		if err := d.answer(len(d.released) - 1); err != nil {
			return err
		}
	}
	shown := d.shown[key]
	shown.Claim, shown.ClaimUnread = nil, false
	d.shown[key] = shown
	return nil
}

func (d *bootClaimDispatch) releases() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.released)
}

func (d *bootClaimDispatch) releasesOf(key string) int {
	count := 0
	for _, released := range d.releases() {
		if released == key {
			count++
		}
	}
	return count
}

type bootClaimRig struct {
	t      *testing.T
	pool   *store.Pool
	w      *workflowRuntime
	client *bootClaimDispatch
	runner *outbox
	clock  *heldClock
}

func newBootClaimRig(t *testing.T, fixtures []bootClaimFixture, answer func(int) error) *bootClaimRig {
	t.Helper()
	client := &bootClaimDispatch{outboxDispatch: &outboxDispatch{}, shown: map[string]dispatch.Issue{}, answer: answer}
	for _, fixture := range fixtures {
		client.listing = append(client.listing, dispatch.IssueSummary{Key: fixture.key, Title: fixture.key,
			Status: fixture.status, Rank: "A", HandedOver: true, ClaimedBy: fixture.listedClaim, ClaimUnread: fixture.listedUnread})
		client.shown[fixture.key] = dispatch.Issue{Key: fixture.key, Status: fixture.status,
			Claim: fixture.liveClaim, ClaimUnread: fixture.listedUnread && fixture.liveClaim == nil}
	}
	pool, w := catchUpRig(t, client, 1)
	w.consumers = bootClaimConsumers(t, pool)
	w.repositories = newRepositories("CAPTURE", ghrepo.Renames{})
	records := record.NewStore()
	for _, fixture := range fixtures {
		if fixture.recorded == nil {
			continue
		}
		putOutboxIssue(t, pool, records, *fixture.recorded)
		seedSessionClaim(t, pool, fixture.key+"-architect", "CAPTURE", fixture.key, fixture.key, bootOwnSession)
		seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
			if fixture.operatorHolds {
				token, err := claim.ProjectToken("CAPTURE")
				if err != nil {
					return err
				}
				if err := testpg.TakeExclusive(ctx, tx); err != nil {
					return err
				}
				_, err = records.OpenTreeLifecycle(ctx, tx, token, fixture.key, treelifecycle.AuthorityOperator)
				return err
			}
			if !fixture.slotted {
				return nil
			}
			if err := records.PutSlot(ctx, tx, record.Slot{Issue: fixture.key, Index: 0, AdmittedAt: catchUpClock()}); err != nil {
				return err
			}
			return openTreeTx(ctx, tx, "CAPTURE", fixture.key)
		})
	}
	seedSessionClaim(t, pool, "elsewhere-architect", "CAPTURE", bootOtherTree, bootOtherTree, bootOtherSession)
	clock := microClock()
	return &bootClaimRig{t: t, pool: pool, w: w, client: client, clock: clock,
		runner: &outbox{pool: pool, dispatchProject: "CAPTURE", project: "CAPTURE", records: records, dispatch: client,
			log: quietLogger(), now: clock.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: clock.Now}}
}

func bootClaimConsumers(t *testing.T, pool *store.Pool) *intake.Consumers {
	t.Helper()
	consumers, _ := bootClaimConsumersOn(t, pool)
	return consumers
}

func bootClaimConsumersOn(t *testing.T, pool *store.Pool) (*intake.Consumers, jetstream.JetStream) {
	t.Helper()
	conn := testnats.Connect(t, workflowNATS(t))
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	consumers, err := intake.OpenConsumers(context.Background(), js, pool, intake.ConsumerSpec{
		Project: "CAPTURE", Repositories: []ghrepo.Repository{ghrepo.MustParse("acme/widgets")},
		AckWait: time.Second, NakDelay: time.Millisecond, Logger: quietLogger(), ReadDispatchEvent: dispatchtest.NoStoredEventsReader(t, "bootClaimConsumers"),
		ReadDispatchProjectEvent: dispatchtest.NoStoredProjectEventsReader(t, "bootClaimConsumers"),
	})
	if err != nil {
		t.Fatalf("OpenConsumers: %v", err)
	}
	return consumers, js
}

func (r *bootClaimRig) boot() {
	r.t.Helper()
	if err := r.w.reconcile(context.Background()); err != nil {
		r.t.Fatalf("boot reconcile: %v", err)
	}
}

func (r *bootClaimRig) queued() []string {
	r.t.Helper()
	rows, err := r.pool.Query(context.Background(), "select issue from outbox where kind = $1 order by id",
		string(record.OutboxKindClaimRelease))
	if err != nil {
		r.t.Fatalf("read the claim release rows: %v", err)
	}
	defer rows.Close()
	queued := []string{}
	for rows.Next() {
		var issue string
		if err := rows.Scan(&issue); err != nil {
			r.t.Fatalf("read the claim release rows: %v", err)
		}
		queued = append(queued, issue)
	}
	if err := rows.Err(); err != nil {
		r.t.Fatalf("read the claim release rows: %v", err)
	}
	return queued
}

func (r *bootClaimRig) drain() {
	r.t.Helper()
	for range 8 {
		r.clock.advance(time.Minute)
		if err := r.runner.RunOnce(context.Background()); err != nil {
			r.t.Fatalf("drain the outbox: %v", err)
		}
		if len(r.queued()) == 0 {
			return
		}
	}
	r.t.Fatalf("claim release rows left after eight drains = %v, want every row ended", r.queued())
}

// TestBootReleasesParkedClaims is the boot's claim release pass (workflowRuntime's
// releaseParkedClaims) over the real store: which of a Dispatch listing's claims it queues a
// release row for, what each of those rows then does to the board, that a boot run again while a
// row still waits on its holder queues a second one, and that the repository recovery starts no
// pass at all.
func TestBootReleasesParkedClaims(t *testing.T) {
	t.Parallel()
	t.Run("one boot over the board", testBootQueuesTheParkedClaims)
	t.Run("a second boot while the first row waits", testASecondBootQueuesASecondRelease)
	t.Run("the repository recovery", testTheRecoveryStartsNoClaimReleasePass)
}

func testBootQueuesTheParkedClaims(t *testing.T) {
	fixtures := bootClaimListing()
	rig := newBootClaimRig(t, fixtures, nil)
	rig.boot()

	want := []string{}
	for _, fixture := range fixtures {
		if fixture.queued {
			want = append(want, fixture.key)
		}
	}
	if got := rig.queued(); !slices.Equal(got, want) {
		t.Fatalf("the boot queued claim releases for %v, want %v", got, want)
	}

	rig.drain()
	for _, fixture := range fixtures {
		deletes := 0
		if fixture.deleted {
			deletes = 1
		}
		if got := rig.client.releasesOf(fixture.key); got != deletes {
			t.Fatalf("Dispatch was sent %d claim releases of %s, want %d", got, fixture.key, deletes)
		}
	}
}

func testASecondBootQueuesASecondRelease(t *testing.T) {
	parked := bootClaimFixture{key: "CAPTURE-1", status: "backlog", listedClaim: "session:" + bootOwnSession,
		recorded: bootParked("CAPTURE-1"), liveClaim: sessionClaim(bootOwnSession)}
	rig := newBootClaimRig(t, []bootClaimFixture{parked}, answersInTurn(claimConflict(dispatch.IssueClaimed)))
	rig.boot()
	rig.clock.advance(time.Minute)
	if err := rig.runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("drain the outbox: %v", err)
	}
	if got, want := rig.queued(), []string{parked.key}; !slices.Equal(got, want) {
		t.Fatalf("rows after the first boot's release waited on its holder = %v, want %v", got, want)
	}
	if got := rig.client.releasesOf(parked.key); got != 1 {
		t.Fatalf("Dispatch was sent %d claim releases before the second boot, want the one it refused", got)
	}

	rig.boot()
	if got, want := rig.queued(), []string{parked.key, parked.key}; !slices.Equal(got, want) {
		t.Fatalf("rows after the second boot = %v, want the waiting row and a second one", got)
	}

	rig.drain()
	if got := rig.client.releasesOf(parked.key); got != 2 {
		t.Fatalf("Dispatch was sent %d claim releases in all, want the refused one and the one it took", got)
	}
	if shown, _ := rig.client.IssueRow(context.Background(), parked.key); shown.Claim != nil {
		t.Fatalf("%s is still claimed by %s, want the claim off the board", parked.key, shown.Claim.Holder())
	}
}

func testTheRecoveryStartsNoClaimReleasePass(t *testing.T) {
	fixtures := bootClaimListing()
	rig := newBootClaimRig(t, fixtures, nil)
	keep := func(map[string]*record.Issue, dispatch.IssueSummary) bool { return true }
	if _, _, err := rig.w.reconcileListing(context.Background(), rig.client.listing, keep, false, nil); err != nil {
		t.Fatalf("recovery reconcile: %v", err)
	}
	if got := rig.queued(); len(got) != 0 {
		t.Fatalf("the recovery queued claim releases for %v, want none", got)
	}
}
