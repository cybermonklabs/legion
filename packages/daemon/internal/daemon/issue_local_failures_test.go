package daemon

import (
	"cmp"
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/notify"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

// everyTopicPublisher records the topic of every publish the outbox tries, delivered or not, so a test
// reads every recipient path a notice took.
type everyTopicPublisher struct {
	*holderPublisher
	mu    sync.Mutex
	tried []string
}

func (p *everyTopicPublisher) Publish(ctx context.Context, topic, message string, payload any, key string) (notify.Published, error) {
	p.note(topic)
	return p.holderPublisher.Publish(ctx, topic, message, payload, key)
}

func (p *everyTopicPublisher) PublishKept(ctx context.Context, topic, message string, payload any, key string) (notify.Published, error) {
	p.note(topic)
	return p.holderPublisher.PublishKept(ctx, topic, message, payload, key)
}

func (p *everyTopicPublisher) note(topic string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.tried = append(p.tried, topic)
}

func (p *everyTopicPublisher) triedOutside(t *testing.T, issues ...string) []string {
	t.Helper()
	allowed := make([]string, 0, len(issues))
	for _, issue := range issues {
		allowed = append(allowed, architectTopic(t, issue))
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	var outside []string
	for _, topic := range p.tried {
		if !slices.Contains(allowed, topic) {
			outside = append(outside, topic)
		}
	}
	return outside
}

func waitForOutboxRows(t *testing.T, pool *store.Pool, want int) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); outboxRows(t, pool) < want; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("%d outbox rows queued, want %d: one row for each failure owed to an issue's architect", outboxRows(t, pool), want)
		}
	}
	time.Sleep(200 * time.Millisecond)
	if got := outboxRows(t, pool); got != want {
		t.Fatalf("%d outbox rows queued, want exactly %d", got, want)
	}
}

// runCtx bounds one outbox run, so a run that waits on a recipient fails the test instead of hanging it.
func runCtx(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	t.Cleanup(cancel)
	return ctx
}

func failingArchitect(t *testing.T, issue string, failures int) supervise.Claim {
	t.Helper()
	at := time.Date(2026, 12, 31, 9, 0, 0, 0, time.UTC)
	return supervise.Claim{Token: mustClaimToken(t, issue, claim.RoleArchitect), Project: "legion", Tree: "LEGION-1", Issue: issue,
		Role: claim.RoleArchitect, State: supervise.StateLaunching, Budgets: supervise.Budgets{LaunchFailures: failures},
		PendingCause: supervise.CauseProviderError, LastStartFailure: "529 overloaded", LastStartFailureAt: at}
}

// Two issue-local obligations outlive the sessions they are owed to. The child LEGION-2's architect keeps
// failing, which owes its parent LEGION-1 a remedy; a worker of the grandchild LEGION-3 ran out, which owes
// LEGION-2's architect a remedy. The root's own architect ends before it decides and keeps failing its new
// starts past the former limit of three, then a restarted daemon sees it recover. Each obligation reaches the
// current architect of its issue directly, the root's architect reads its own failure facts, and none of the
// four goes to the controller or to anyone outside the two architects. The controller has its own one notice
// that the root's architect cannot start.
func TestEachIssuesObligationOutlivesItsDeadArchitectAndReachesItsCurrentArchitectAlone(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, false)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaim(t, sup, "LEGION-1", supervise.StateLaunching)
	architectClaim(t, sup, "LEGION-2", supervise.StateLaunching)
	w := &workflowRuntime{log: quietLogger(), pool: pool, records: records, limits: supervise.Limits{LaunchFailures: 3}}
	queueFailure := func(issue string, count int) {
		t.Helper()
		if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
			return w.queueArchitectFailure(ctx, tx, failingArchitect(t, issue, count), false)
		}); err != nil {
			t.Fatal(err)
		}
	}

	queueFailure("LEGION-2", 3)
	if got := outboxRows(t, pool); got != 1 {
		t.Fatalf("the child's failure queued %d notices, want one for its parent", got)
	}
	worker := record.Notice{Kind: "worker-died", Role: claim.RoleTester, Phase: phase.Testing,
		Reason: "LEGION-3's tester ran out of launches", Failure: &record.NoticeFailure{Cause: string(supervise.CauseProviderError),
			Detail: "launch failures ran out: 529 overloaded", StartFailure: "529 overloaded",
			LaunchFailures: record.FailureBudget{Count: 3, Limit: 3}}}
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-3", worker, time.Now()))
	for _, failures := range []int{3, 6} {
		queueFailure("LEGION-1", failures)
	}
	if got, told := outboxRows(t, pool), controllerNoticeRows(t, pool); got != 5 || told != 1 {
		t.Fatalf("the issue failures queued %d notices, %d of them for the controller, want four separate issue notices and one for the controller", got, told)
	}
	// The controller's one notice goes, so that the rest follows the architects' four alone.
	if _, err := pool.Exec(t.Context(), `delete from outbox where kind = $1`, string(record.OutboxKindControllerNotice)); err != nil {
		t.Fatal(err)
	}

	publisher := &everyTopicPublisher{holderPublisher: &holderPublisher{}}
	publisher.setAbsent(architectTopic(t, "LEGION-1"), architectTopic(t, "LEGION-2"))
	clock := time.Now()
	now := func() time.Time { return clock }
	runner := func() *outbox {
		return &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup,
			project: "legion", now: now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: now}
	}
	tick := func(r *outbox, ticks int, when string) {
		t.Helper()
		for n := range ticks {
			if err := r.RunOnce(runCtx(t)); err != nil {
				t.Fatalf("tick %d %s: %v", n, when, err)
			}
			clock = clock.Add(2 * time.Minute)
		}
	}
	before := runner()
	tick(before, 3, "while both architects fail")
	if _, delivered := publisher.snapshot(); len(delivered) != 0 || outboxRows(t, pool) != 4 {
		t.Fatalf("while no architect holds its role: delivered %v with %d rows, want nothing delivered and all four obligations kept",
			deliveredKinds(t, delivered), outboxRows(t, pool))
	}

	after := runner()
	publisher.setAbsent(architectTopic(t, "LEGION-2"))
	tick(after, 3, "after the root's architect recovered")
	_, delivered := publisher.snapshot()
	var counts []int
	for _, published := range delivered {
		notice, _ := published.payload.(record.Notice)
		if published.topic != architectTopic(t, "LEGION-1") {
			t.Fatalf("after the root recovered: delivered %v, want each notice to LEGION-1's architect alone", deliveredKinds(t, delivered))
		}
		if notice.Failure == nil || notice.Failure.StartFailure != "529 overloaded" || !record.LaunchesFailing(notice) {
			t.Fatalf("the recovered root's architect read %+v with failure %+v, want the failing launches with their recorded failure", notice, notice.Failure)
		}
		counts = append(counts, notice.Failure.LaunchFailures.Count)
	}
	slices.Sort(counts)
	if !slices.Equal(counts, []int{3, 3, 6}) || outboxRows(t, pool) != 1 {
		t.Fatalf("the recovered root's architect read failures of %v launches with %d rows left, want LEGION-2's 3 and its own 3 and 6, the worker's notice kept for LEGION-2",
			counts, outboxRows(t, pool))
	}

	publisher.setAbsent()
	tick(after, 3, "after the child's architect returned")
	_, delivered = publisher.snapshot()
	last := delivered[len(delivered)-1]
	if len(delivered) != 4 || last.topic != architectTopic(t, "LEGION-2") || last.payload.(record.Notice).Role != claim.RoleTester || outboxRows(t, pool) != 0 {
		t.Fatalf("after LEGION-2's architect returned: delivered %v with %d rows left, want the tester's failure once more, to LEGION-2's architect",
			deliveredKinds(t, delivered), outboxRows(t, pool))
	}
	if outside := publisher.triedOutside(t, "LEGION-1", "LEGION-2"); len(outside) != 0 || controllerNoticeRows(t, pool) != 0 {
		t.Fatalf("the outbox tried %v outside the two architects, and %d controller notices were queued; want none: a remedy goes to its issue's architect alone",
			outside, controllerNoticeRows(t, pool))
	}
}

// One provider outage fails several sessions of one tree at once: workers of three issues and a child
// architect hit runs of provider errors, the root's and the child's architects fail their launches.
// Each owner hears of its own session alone: nothing names more than one session, no notice is queued
// for the controller, and every publish goes to an architect of the tree.
func TestOneProviderOutageAcrossManySessionsTellsEachOwnerOfItsOwnAndNobodyOfAll(t *testing.T) {
	t.Parallel()
	pool, w := providerErrorsRig(t)
	w.limits = supervise.Limits{LaunchFailures: 3}
	const reason = "6 turns in a row ended in the provider's 529 overloaded"
	type session struct {
		issue string
		role  claim.Role
	}
	runs := []session{{"LEGION-1", claim.RoleImplementer}, {"LEGION-2", claim.RoleTester}, {"LEGION-3", claim.RoleImplementer},
		{"LEGION-2", claim.RoleArchitect}, {"LEGION-1", claim.RoleArchitect}}
	for _, s := range runs {
		w.providerErrorRunReached(supervise.Claim{Token: mustClaimToken(t, s.issue, s.role), Project: "legion", Tree: "LEGION-1", Issue: s.issue,
			Role: s.role, Generation: 1, ProviderErrorRun: 6}, reason)
	}
	for _, issue := range []string{"LEGION-1", "LEGION-2"} {
		notice := architectFailingNotice(failingArchitect(t, issue, 3), w.limits)
		enqueueOutbox(t, pool, w.records, mustOutboxRow(t, issue, notice, time.Now()))
	}
	waitForOutboxRows(t, pool, 6)

	type told struct {
		issue string
		kind  record.NoticeKind
		role  claim.Role
	}
	rows, err := pool.Query(context.Background(), `select issue, kind, payload->>'kind', payload->>'role' from outbox order by id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []told
	for rows.Next() {
		var issue, kind, notice, role string
		if err := rows.Scan(&issue, &kind, &notice, &role); err != nil {
			t.Fatal(err)
		}
		if kind != string(record.OutboxKindNotice) {
			t.Fatalf("the outage queued a %s row for %s (%s), want issue notices alone: no notice of the outage goes to the controller", kind, issue, notice)
		}
		got = append(got, told{issue, record.NoticeKind(notice), claim.Role(role)})
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	want := []told{
		{"LEGION-1", record.ProviderErrorsNotice, claim.RoleImplementer}, {"LEGION-2", record.ProviderErrorsNotice, claim.RoleTester},
		{"LEGION-3", record.ProviderErrorsNotice, claim.RoleImplementer}, {"LEGION-2", record.ProviderErrorsNotice, claim.RoleArchitect},
		{"LEGION-1", "worker-died", claim.RoleArchitect}, {"LEGION-2", "worker-died", claim.RoleArchitect},
	}
	sortTold := func(list []told) {
		slices.SortFunc(list, func(a, b told) int {
			if c := cmp.Compare(a.issue, b.issue); c != 0 {
				return c
			}
			if c := cmp.Compare(string(a.kind), string(b.kind)); c != 0 {
				return c
			}
			return cmp.Compare(string(a.role), string(b.role))
		})
	}
	sortTold(got)
	sortTold(want)
	if !slices.Equal(got, want) {
		t.Fatalf("the outage queued %+v, want one notice of each failing session's own run on its own issue, %+v: the root architect's run tells nobody and no notice sums the outage",
			got, want)
	}

	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaim(t, sup, "LEGION-1", supervise.StateWorking)
	architectClaim(t, sup, "LEGION-2", supervise.StateLaunching)
	publisher := &everyTopicPublisher{holderPublisher: &holderPublisher{}}
	clock := time.Now()
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: w.records, notices: publisher, supervisor: sup,
		project: "legion", now: func() time.Time { return clock }, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	for tick := 0; tick < len(want) && outboxRows(t, pool) > 0; tick++ {
		if err := runner.RunOnce(runCtx(t)); err != nil {
			t.Fatalf("tick %d: %v", tick, err)
		}
		clock = clock.Add(2 * time.Minute)
	}
	if _, delivered := publisher.snapshot(); len(delivered) != len(want) || outboxRows(t, pool) != 0 {
		t.Fatalf("delivered %v with %d rows left, want one publish for each of the %d sessions: nothing sums the outage",
			deliveredKinds(t, delivered), outboxRows(t, pool), len(want))
	}
	if outside := publisher.triedOutside(t, "LEGION-1", "LEGION-2"); len(outside) != 0 {
		t.Fatalf("the outbox published to %v, want the tree's architects alone: an outage alerts nobody else", outside)
	}
}
