package daemon

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const architectOOMDeath = "the pod's roles container was killed because it used more than its 19 GiB memory limit"

func dyingNotices(t *testing.T, pool *store.Pool) []record.Notice {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select payload from outbox where kind = $1 and payload->'failure'->>'detail' = $2 order by id`,
		string(record.OutboxKindNotice), record.ArchitectDiesWithWork)
	if err != nil {
		t.Fatalf("read the death notices: %v", err)
	}
	defer rows.Close()
	var notices []record.Notice
	for rows.Next() {
		var payload []byte
		if err := rows.Scan(&payload); err != nil {
			t.Fatalf("scan a death notice: %v", err)
		}
		var notice record.Notice
		if err := json.Unmarshal(payload, &notice); err != nil {
			t.Fatalf("decode a death notice: %v", err)
		}
		notices = append(notices, notice)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the death notices: %v", err)
	}
	return notices
}

func TestEachCrossingOfAnArchitectsDeathsWithWorkQueuesItsOwnNoticeOnce(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, false)
	w := &workflowRuntime{log: quietLogger(), pool: pool, records: records, limits: supervise.Limits{LaunchFailures: 3}}
	open := func() *store.Store {
		st := outboxTreeStore(t, pool, "LEGION-1")
		st.PublishArchitectFailures(w.limits.LaunchFailures, w.queueArchitectFailure)
		return st
	}
	st := open()
	c := failingArchitect(t, "LEGION-3", 0)
	c.LastDeathCause = architectOOMDeath
	c, err := st.AdmitClaim(t.Context(), c)
	if err != nil {
		t.Fatal(err)
	}
	for i, step := range []struct {
		deaths, notices int
		restart         bool
	}{
		// Deaths that a turn that ended put back to none tell nobody, however many there were in all.
		{deaths: 1}, {deaths: 2}, {deaths: 0}, {deaths: 1}, {deaths: 2}, {deaths: 0},
		{deaths: 1}, {deaths: 2}, {deaths: 3, notices: 1},
		// The daemon's restart writes the claim again with the same deaths, and tells nobody again.
		{deaths: 3, notices: 1, restart: true},
		{deaths: 4, notices: 1}, {deaths: 6, notices: 2}, {deaths: 0, notices: 2}, {deaths: 3, notices: 3},
	} {
		if step.restart {
			st = open()
		}
		c.Budgets.Deaths = step.deaths
		if _, err := st.PutClaim(t.Context(), c); err != nil {
			t.Fatal(err)
		}
		if got := len(dyingNotices(t, pool)); got != step.notices {
			t.Fatalf("step %d, the claim written with %d deaths: %d death notices, want %d", i, step.deaths, got, step.notices)
		}
	}
	notice := dyingNotices(t, pool)[0]
	if f := notice.Failure; notice.Kind != "worker-died" || notice.Role != claim.RoleArchitect || f.Death != architectOOMDeath ||
		f.Cause != string(supervise.CauseDied) || f.Deaths != (record.FailureBudget{Count: 3, Limit: 3}) {
		t.Fatalf("the death notice is %+v with the failure %+v, want an architect's worker-died with its plain-words death and 3 of 3 deaths", notice, f)
	}
}

func TestAChildArchitectsDeathsInItsTurnsTellItsCurrentParentAlone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, false)
	st := outboxTreeStore(t, pool, "LEGION-1")
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	onTheClaimsStore(sup, st, false)
	w := &workflowRuntime{log: quietLogger(), pool: pool, records: records, limits: supervise.Limits{LaunchFailures: 3}}
	sup.deps.Limits.LaunchFailures = w.limits.LaunchFailures
	st.PublishArchitectFailures(w.limits.LaunchFailures, w.queueArchitectFailure)
	token := mustClaimToken(t, "LEGION-3", claim.RoleArchitect)
	machine, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-1", Issue: "LEGION-3",
		Role: claim.RoleArchitect, State: supervise.StateQueued})
	if err != nil {
		t.Fatal(err)
	}
	sup.deps.Conns.(*fake.Conns).Register(token, fake.NewConn())
	if err := machine.Handle(ctx, supervise.RequestSpawn{Claim: token}); err != nil {
		t.Fatal(err)
	}
	handle := func(step string, events ...supervise.Event) {
		t.Helper()
		for _, ev := range events {
			if err := machine.Handle(ctx, ev); err != nil {
				t.Fatalf("%s: handle %T: %v", step, ev, err)
			}
		}
	}
	turn := func() {
		t.Helper()
		if generation := machine.Claim().Generation; machine.Claim().State == supervise.StateLaunching {
			handle("bring the architect up", supervise.StreamHello{Claim: token, Generation: generation},
				supervise.RequestRegister{Claim: token, Generation: generation, Session: "ses-1", SessionFile: "/tmp/ses-1.jsonl", CapabilityHash: []byte("capability")},
				supervise.RequestReady{Claim: token, Generation: generation, Session: "ses-1"})
		}
		handle("start a turn", supervise.StreamTurnStart{Claim: token})
	}
	// Each death's relaunch charges a failed launch too, and an architect keeps its failed launches through ready, so
	// three deaths within the hour would hold its next launch until the oldest of them is an hour old. Each run stays up
	// for an hour before it dies, so its failed launches start over at each death (supervise's forgiveLaunchFailures),
	// and only its deaths with work outstanding reach the limit.
	clock := sup.deps.Clock.(*hourClock)
	die := func() {
		t.Helper()
		turn()
		clock.pass(61 * time.Minute)
		handle("the death in the turn", supervise.RuntimeObservation{Observation: runtime.Observation{
			Locator: *machine.Claim().Locator, Kind: runtime.Gone, At: time.Now(), Detail: "OOMKilled", OutOfMemory: true,
			Cause: runtime.DeathCause{Kind: runtime.DeathMemoryLimit, Limit: 19 << 30},
		}})
	}

	die()
	die()
	turn()
	handle("end the turn", supervise.StreamTurnEnd{Claim: token, Generation: machine.Claim().Generation})
	if deaths := machine.Claim().Budgets.Deaths; deaths != 0 {
		t.Fatalf("the turn that ended left %d deaths, want none", deaths)
	}
	die()
	die()
	if notices := dyingNotices(t, pool); len(notices) != 0 {
		t.Fatalf("four deaths with a turn ended between them queued %+v, want no notice", notices)
	}
	die()
	notices := dyingNotices(t, pool)
	if len(notices) != 1 || notices[0].Failure.Death != machine.Claim().LastDeathCause || notices[0].Failure.Death == "" {
		t.Fatalf("the third death in a row queued %+v, want one notice with the plain-words death %q", notices, machine.Claim().LastDeathCause)
	}
	if rows := controllerNoticeRows(t, pool); rows != 0 {
		t.Fatalf("the controller was queued %d notices, want none", rows)
	}
	root, child := "LEGION-1", "LEGION-2"
	tree := map[string]record.Issue{
		root:       {Key: root, Project: "LEGION", Tree: root},
		child:      {Key: child, Project: "LEGION", Tree: root, Parent: &root},
		"LEGION-3": {Key: "LEGION-3", Project: "LEGION", Tree: root, Parent: &child},
	}
	runs := func(claim.Token) bool { return true }
	if got, err := noticeArchitect("legion", tree, tree["LEGION-3"], notices[0], runs); err != nil || got != mustClaimToken(t, child, claim.RoleArchitect) {
		t.Fatalf("the child's death notice goes to %s (%v), want its parent's architect", got, err)
	}
	if got, err := noticeArchitect("legion", tree, tree[root], architectDyingNotice(machine.Claim(), w.limits), runs); err != nil ||
		got != mustClaimToken(t, root, claim.RoleArchitect) {
		t.Fatalf("the root's death notice goes to %s (%v), want the root's own architect", got, err)
	}
}

func TestAChildArchitectsDeathNoticeReachesItsParentUntilATurnOfTheChildEnds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		deaths    int
		delivered bool
	}{
		{name: "the child still dies with work outstanding", deaths: 3, delivered: true},
		{name: "a turn of the child ended", deaths: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			noticeTree(t, pool, records, false)
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			architectClaim(t, sup, "LEGION-1", supervise.StateWorking)
			architectClaim(t, sup, "LEGION-2", supervise.StateWorking)
			child := supervise.Claim{Token: mustClaimToken(t, "LEGION-3", claim.RoleArchitect), Project: "legion", Tree: "LEGION-1", Issue: "LEGION-3",
				Role: claim.RoleArchitect, State: supervise.StateQueued, Budgets: supervise.Budgets{Deaths: tc.deaths}, LastDeathCause: architectOOMDeath}
			if _, _, err := createPinnedForTest(t, sup, context.Background(), child); err != nil {
				t.Fatal(err)
			}
			child.Budgets.Deaths = 3
			enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-3", architectDyingNotice(child, supervise.Limits{LaunchFailures: 3}), time.Now()))
			publisher := &holderPublisher{}
			runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup,
				project: "legion", now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
			if err := runner.RunOnce(context.Background()); err != nil {
				t.Fatalf("run: %v", err)
			}
			_, delivered := publisher.snapshot()
			if tc.delivered && (len(delivered) != 1 || delivered[0].topic != architectTopic(t, "LEGION-2")) ||
				!tc.delivered && len(delivered) != 0 || outboxRows(t, pool) != 0 {
				t.Fatalf("delivered %v with %d rows left; want it delivered once to LEGION-2: %t", deliveredKinds(t, delivered), outboxRows(t, pool), tc.delivered)
			}
		})
	}
}
