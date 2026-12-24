package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

type holderPublisher struct {
	fakeRoleListener
	mu        sync.Mutex
	absent    map[string]bool
	holder    func() string
	keeps     bool
	attempts  int
	delivered []outboxPublish
	kept      []outboxPublish
}

func (p *holderPublisher) Publish(_ context.Context, topic, message string, payload any, key string) (string, error) {
	published := outboxPublish{topic: topic, message: message, key: key, payload: unmarked(payload)}
	_, err := p.answer(&published)
	return published.holder, err
}

func (p *holderPublisher) PublishKept(_ context.Context, topic, message string, payload any, key string) (bool, string, error) {
	published := outboxPublish{topic: topic, message: message, key: key, payload: unmarked(payload), keep: true}
	kept, err := p.answer(&published)
	return kept, published.holder, err
}

func unmarked(payload any) any {
	switch value := payload.(type) {
	case markedNotice:
		return value.Notice
	case json.RawMessage:
		var text string
		if json.Unmarshal(value, &text) == nil {
			return text
		}
		var marked markedNotice
		if json.Unmarshal(value, &marked) == nil {
			return marked.Notice
		}
	}
	return payload
}

func (p *holderPublisher) answer(published *outboxPublish) (bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.attempts++
	if p.absent[published.topic] {
		if published.keep && p.keeps {
			p.kept = append(p.kept, *published)
			return true, nil
		}
		return false, fmt.Errorf("publish notice to %s: listener returned 404 Not Found: {\"reason\":\"unclaimed\"}: %w", published.topic, notify.ErrNoHolder)
	}
	if p.holder != nil {
		published.holder = p.holder()
	}
	p.delivered = append(p.delivered, *published)
	return false, nil
}

func (p *holderPublisher) holdBy(session func() string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.holder = session
}

func (p *holderPublisher) setAbsent(topics ...string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.absent = map[string]bool{}
	for _, topic := range topics {
		p.absent[topic] = true
	}
}

func architectTopic(t *testing.T, issue string) string {
	t.Helper()
	return notify.RoleTopicPrefix + string(mustClaimToken(t, issue, claim.RoleArchitect))
}

func deliveredKinds(t *testing.T, delivered []outboxPublish) []string {
	t.Helper()
	var got []string
	for _, published := range delivered {
		owner := "?"
		for _, issue := range []string{"LEGION-1", "LEGION-2", "LEGION-3"} {
			if published.topic == architectTopic(t, issue) {
				owner = issue
			}
		}
		got = append(got, string(published.payload.(record.Notice).Kind)+" to "+owner)
	}
	return got
}

func (p *holderPublisher) snapshot() (int, []outboxPublish) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.attempts, append([]outboxPublish(nil), p.delivered...)
}

func (p *holderPublisher) keptCopies() []outboxPublish {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]outboxPublish(nil), p.kept...)
}

func noticeTree(t *testing.T, pool *store.Pool, records record.Store, lingers bool) record.Issue {
	t.Helper()
	root, child := "LEGION-1", "LEGION-2"
	rootIssue := record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: root, Title: "Root", Phase: phase.Implementing, Generation: 1, Status: "in_progress"}
	if lingers {
		until := time.Now().Add(time.Hour)
		rootIssue.Phase, rootIssue.Status, rootIssue.LingerUntil = phase.Done, "done", &until
	}
	putOutboxIssue(t, pool, records, rootIssue)
	putOutboxIssue(t, pool, records, record.Issue{Key: child, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: root, Parent: &root, Title: "Child", Phase: phase.Planning, Generation: 1, Status: "in_progress"})
	putOutboxIssue(t, pool, records, record.Issue{Key: "LEGION-3", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: root, Parent: &child, Title: "Grandchild", Phase: phase.Testing, Generation: 1, Status: "testing"})
	return rootIssue
}

func architectClaim(t *testing.T, sup *supervisor, issue string, state supervise.ClaimState) claim.Token {
	t.Helper()
	return createArchitectClaim(t, sup, issue, state, "")
}

func createArchitectClaim(t *testing.T, sup *supervisor, issue string, state supervise.ClaimState, source supervise.SuspendSource) claim.Token {
	t.Helper()
	token := mustClaimToken(t, issue, claim.RoleArchitect)
	if _, _, err := createPinnedForTest(t, sup, context.Background(), supervise.Claim{
		Token: token, Project: "legion", Tree: "LEGION-1", Issue: issue, Role: claim.RoleArchitect,
		State: state, SuspendedBy: source,
	}, ""); err != nil {
		t.Fatalf("create the architect claim of %s in %s, suspended by %q: %v", issue, state, source, err)
	}
	return token
}

func leasedOutboxRow(t *testing.T, pool *store.Pool, records record.Store, row record.OutboxRow) record.OutboxRow {
	t.Helper()
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		row.ID, err = records.EnqueueID(ctx, tx, row)
		return err
	}); err != nil {
		t.Fatalf("enqueue the row: %v", err)
	}
	row.CreatedAt = rowCreatedAt(t, pool, row.ID)
	row.LeaseToken = leaseOutboxRow(t, pool, row.ID)
	return row
}

func leaseOutboxRow(t *testing.T, pool *store.Pool, id int64) string {
	t.Helper()
	token := fmt.Sprintf("lease-%d", id)
	if _, err := pool.Exec(context.Background(), "update outbox set lease_token = $2, lease_until = now() + interval '1 minute' where id = $1", id, token); err != nil {
		t.Fatalf("lease outbox row %d: %v", id, err)
	}
	return token
}

func mustClaimToken(t *testing.T, issue string, role claim.Role) claim.Token {
	t.Helper()
	token, err := claim.NewToken("legion", issue, role)
	if err != nil {
		t.Fatalf("claim token of %s %s: %v", issue, role, err)
	}
	return token
}

func TestTheArchitectThatOwnsANotice(t *testing.T) {
	t.Parallel()
	root, child, unrecorded, elsewhere := "LEGION-1", "LEGION-2", "LEGION-77", "LEGION-50"
	tree := map[string]record.Issue{
		root:       {Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root},
		child:      {Key: child, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Parent: &root},
		"LEGION-3": {Key: "LEGION-3", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Parent: &child},
		"LEGION-4": {Key: "LEGION-4", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Parent: &unrecorded},
		"LEGION-5": {Key: "LEGION-5", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Parent: &elsewhere},
	}
	for _, tc := range []struct {
		name         string
		issue        string
		kind         record.NoticeKind
		subArchitect supervise.ClaimState
		owner        string
	}{
		{name: "a child's notice with no sub-architect", issue: "LEGION-2", owner: "LEGION-1"},
		{name: "the root's own notice", issue: "LEGION-1", owner: "LEGION-1"},
		{name: "a child owned by its sub-architect", issue: "LEGION-2", subArchitect: supervise.StateWorking, owner: "LEGION-2"},
		{name: "a child whose sub-architect is launching", issue: "LEGION-2", subArchitect: supervise.StateLaunching, owner: "LEGION-2"},
		{name: "a grandchild under the sub-architect's child", issue: "LEGION-3", subArchitect: supervise.StateWorking, owner: "LEGION-2"},
		{name: "a child whose sub-architect retired", issue: "LEGION-2", subArchitect: supervise.StateRetired, owner: "LEGION-1"},
		{name: "a child whose sub-architect failed", issue: "LEGION-2", subArchitect: supervise.StateFailed, owner: "LEGION-1"},
		{name: "a child whose sub-architect was suspended", issue: "LEGION-2", subArchitect: supervise.StateSuspended, owner: "LEGION-1"},
		{name: "a child's close under its running sub-architect", issue: "LEGION-2", kind: "child-closed", subArchitect: supervise.StateWorking, owner: "LEGION-1"},
		{name: "a child's status change under its running sub-architect", issue: "LEGION-2", kind: "child-status", subArchitect: supervise.StateWorking, owner: "LEGION-1"},
		{name: "a child's start under its launching sub-architect", issue: "LEGION-2", kind: "child-status", subArchitect: supervise.StateLaunching, owner: "LEGION-1"},
		{name: "a grandchild's start under the sub-architect's child", issue: "LEGION-3", kind: "child-status", subArchitect: supervise.StateWorking, owner: "LEGION-2"},
		{name: "a grandchild's close under the sub-architect's child", issue: "LEGION-3", kind: "child-closed", subArchitect: supervise.StateWorking, owner: "LEGION-2"},
		{name: "the root's own close", issue: "LEGION-1", kind: "child-closed", owner: "LEGION-1"},
		{name: "a child whose parent is not recorded", issue: "LEGION-4", owner: "LEGION-1"},
		{name: "a child whose parent is in another tree", issue: "LEGION-5", owner: "LEGION-1"},
		{name: "the close of a child whose parent is not recorded", issue: "LEGION-4", kind: "child-closed", owner: "LEGION-1"},
		{name: "the close of a child whose parent is in another tree", issue: "LEGION-5", kind: "child-status", owner: "LEGION-1"},
		{name: "an ancestor's resting-root notice under its running sub-architect", issue: "LEGION-2", kind: "resting-root", subArchitect: supervise.StateWorking, owner: "LEGION-2"},
		{name: "an ancestor's resting-root notice with no sub-architect", issue: "LEGION-2", kind: "resting-root", owner: "LEGION-1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			states := map[claim.Token]supervise.ClaimState{
				mustClaimToken(t, root, claim.RoleArchitect):  supervise.StateWorking,
				mustClaimToken(t, child, claim.RoleArchitect): tc.subArchitect,
			}
			kind, role := tc.kind, claim.Role("")
			switch kind {
			case "":
				kind, role = "phase-finished", claim.RolePlanner
			}
			got, err := record.OwningArchitect("legion", tree, tree[tc.issue], record.NoticeStartsAtParent(kind, role), func(token claim.Token) bool {
				return holdsRole(supervise.ClaimView{Claim: supervise.Claim{State: states[token]}})
			})
			if want := mustClaimToken(t, tc.owner, claim.RoleArchitect); err != nil || got != want {
				t.Fatalf("owner = %s, %v; want %s", got, err, want)
			}
		})
	}
}

func TestANoticeGoesToTheOwningArchitectsRoleTopicAlone(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, false)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaim(t, sup, "LEGION-1", supervise.StateWorking)
	architectClaim(t, sup, "LEGION-2", supervise.StateWorking)
	publisher := &holderPublisher{}
	row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, "LEGION-3", record.Notice{Kind: "phase-finished", Role: claim.RoleTester, Phase: phase.Testing}, time.Now()))

	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup, project: "legion", owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
	if err := runner.execute(context.Background(), row); err != nil {
		t.Fatalf("execute notice: %v", err)
	}
	want := architectTopic(t, "LEGION-2")
	_, delivered := publisher.snapshot()
	if len(delivered) != 1 || delivered[0].topic != want || delivered[0].key != record.OutboxPublishKey(row.ID, row.CreatedAt) {
		t.Fatalf("notice publishes = %+v, want one to %s under the row's key", delivered, want)
	}
	for _, issue := range []string{"LEGION-1", "LEGION-2", "LEGION-3"} {
		subjects := []string{"notifications.legion.legion." + issue}
		for _, role := range []claim.Role{claim.RolePlanner, claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer, claim.RoleMerger} {
			subjects = append(subjects, notify.RoleTopicPrefix+string(mustClaimToken(t, issue, role)))
		}
		if slices.Contains(subjects, delivered[0].topic) {
			t.Fatalf("the notice went to %s, a subject a phase worker of %s holds", delivered[0].topic, issue)
		}
	}
}

func TestANoticeIsRoutedWhileItsArchitectLaunches(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, false)
	sup, fakeRuntime := newOutboxSupervisor(t, "legion", t.TempDir())
	rt := newStallingRuntime(t, fakeRuntime, false)
	sup.deps.Runtime = rt
	architect := architectClaim(t, sup, "LEGION-1", supervise.StateQueued)
	machine, _ := sup.Machine(architect)
	rt.stalling.Store(true)
	go func() { _ = machine.Handle(context.Background(), supervise.RequestSpawn{Claim: architect}) }()
	select {
	case <-rt.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the architect's launch never reached the runtime")
	}
	publisher := &holderPublisher{}
	row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, "LEGION-1", record.Notice{Kind: "phase-finished", Role: claim.RoleImplementer, Phase: phase.Implementing}, time.Now()))
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup, project: "legion", owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}

	executed := make(chan error, 1)
	go func() { executed <- runner.execute(context.Background(), row) }()
	select {
	case err := <-executed:
		if err != nil {
			t.Fatalf("execute the notice: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the notice waited on its architect's launch in the runtime")
	}
	if _, delivered := publisher.snapshot(); len(delivered) != 1 || delivered[0].topic != architectTopic(t, "LEGION-1") {
		t.Fatalf("notice publishes = %+v, want one to the launching architect's role topic", delivered)
	}
}

func TestANoticeIsNotRoutedToASubArchitectBeingSuspended(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, false)
	sup, fakeRuntime := newOutboxSupervisor(t, "legion", t.TempDir())
	rt := newStallingRuntime(t, fakeRuntime, false)
	sup.deps.Runtime = rt
	architectClaim(t, sup, "LEGION-1", supervise.StateWorking)
	sub := architectClaim(t, sup, "LEGION-2", supervise.StateQueued)
	sup.deps.Conns.(*fake.Conns).Register(sub, fake.NewConn())
	machine, _ := sup.Machine(sub)
	ctx := context.Background()
	if err := machine.Handle(ctx, supervise.RequestSpawn{Claim: sub}); err != nil {
		t.Fatalf("spawn the sub-architect: %v", err)
	}
	generation := machine.Claim().Generation
	for _, ev := range []supervise.Event{
		supervise.StreamHello{Claim: sub, Generation: generation},
		supervise.RequestRegister{Claim: sub, Generation: generation, Session: "ses-sub", SessionFile: "/tmp/sub.jsonl"},
		supervise.RequestReady{Claim: sub, Generation: generation, Session: "ses-sub"},
	} {
		if err := machine.Handle(ctx, ev); err != nil {
			t.Fatalf("handle %T: %v", ev, err)
		}
	}
	rt.stallsSuspend.Store(true)
	go func() {
		_ = machine.Handle(ctx, supervise.RequestSuspend{Claim: sub, Reason: "its issue left its phase", By: supervise.SuspendedByDaemon})
	}()
	select {
	case <-rt.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the sub-architect's suspension never reached the runtime")
	}
	publisher := &holderPublisher{}
	row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, "LEGION-3", record.Notice{Kind: "phase-finished", Role: claim.RoleTester, Phase: phase.Testing}, time.Now()))
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup, project: "legion", owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
	if err := runner.execute(ctx, row); err != nil {
		t.Fatalf("execute the notice: %v", err)
	}
	if _, delivered := publisher.snapshot(); len(delivered) != 1 || delivered[0].topic != architectTopic(t, "LEGION-1") {
		t.Fatalf("notice publishes = %+v, want one to the root's role topic, none to the sub-architect being suspended", delivered)
	}
}

func TestANoticeHeldForAnAbsentArchitectArrivesInOrderOnceItReturns(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, false)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaim(t, sup, "LEGION-1", supervise.StateLaunching)
	first := mustOutboxRow(t, "LEGION-2", record.Notice{Kind: "phase-finished", Role: claim.RolePlanner, Phase: phase.Planning}, time.Now())
	second := mustOutboxRow(t, "LEGION-3", record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: "no pull request"}, time.Now())
	third := mustOutboxRow(t, "LEGION-1", record.Notice{Kind: "design-approved", Version: 2}, time.Now())
	for _, row := range []record.OutboxRow{first, second, third} {
		enqueueOutbox(t, pool, records, row)
	}
	var logged bytes.Buffer
	clock := time.Now()
	publisher := &holderPublisher{}
	publisher.setAbsent(architectTopic(t, "LEGION-1"))
	runner := &outbox{log: slog.New(slog.NewTextHandler(&logged, nil)), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup,
		project: "legion", now: func() time.Time { return clock }, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return clock }}

	for tick := range 3 {
		if err := runner.RunOnce(context.Background()); err != nil {
			t.Fatalf("tick %d: %v", tick, err)
		}
		clock = clock.Add(2 * time.Minute)
	}
	attempts, delivered := publisher.snapshot()
	if len(delivered) != 0 || attempts != 3 || outboxRows(t, pool) != 3 {
		t.Fatalf("while nobody holds the architect's role: %d attempts, delivered %+v, %d rows; want the first notice tried each tick, none delivered, all three kept",
			attempts, delivered, outboxRows(t, pool))
	}
	for _, row := range []int{1, 2, 3} {
		if got := strings.Count(logged.String(), fmt.Sprintf("msg=\"outbox row waits\" row=%d kind=notice ", row)); got != 1 {
			t.Fatalf("held notice row %d was logged %d times over 3 ticks, want once:\n%s", row, got, logged.String())
		}
	}
	var lastError string
	if err := pool.QueryRow(context.Background(), "select id, last_error from outbox where "+notStateRows+" order by id limit 1").Scan(&first.ID, &lastError); err != nil {
		t.Fatalf("read the first held row: %v", err)
	}
	first.LeaseToken = leaseOutboxRow(t, pool, first.ID)
	if held := runner.execute(context.Background(), first); !errors.Is(held, errNoticeWaits) || !errors.Is(held, notify.ErrNoHolder) ||
		!strings.Contains(lastError, `"reason":"unclaimed"`) {
		t.Fatalf("held error %v, last_error %q: want a wait that carries the listener's no-holder refusal", held, lastError)
	}

	publisher.setAbsent()
	for tick := range 3 {
		if err := runner.RunOnce(context.Background()); err != nil {
			t.Fatalf("tick %d after the architect returned: %v", tick, err)
		}
		clock = clock.Add(2 * time.Minute)
	}
	_, delivered = publisher.snapshot()
	if got := deliveredKinds(t, delivered); fmt.Sprint(got) != "[phase-finished to LEGION-1 pull-request-missing to LEGION-1 design-approved to LEGION-1]" || outboxRows(t, pool) != 0 {
		t.Fatalf("after the architect returned: delivered %v with %d rows left, want the three notices in the order written and none left", got, outboxRows(t, pool))
	}
}

func TestARootArchitectDeathNoticeWaitsForTheSameRunsRecovery(t *testing.T) {
	t.Parallel()
	for _, outcome := range []string{"recovered", "waiting on a person", "recheck spent", "no slot", "new tree run", "reused row", "legacy recovered", "another project"} {
		t.Run(outcome, func(t *testing.T) {
			ctx := t.Context()
			runner, sup, _, root := podWaitRunner(t, nil)
			topic := architectTopic(t, root.Key)
			publisher := &holderPublisher{}
			publisher.setAbsent(topic)
			runner.notices = publisher
			now := time.Now()
			runner.now = func() time.Time { return now }
			if _, err := runner.pool.Exec(ctx, `insert into slots (issue, index, admitted_at) values ($1, 1, $2)`, root.Key, now); err != nil {
				t.Fatal(err)
			}
			if outcome == "waiting on a person" || outcome == "reused row" {
				root.Phase = phase.AwaitingPerson
				root.Awaiting = &record.Awaiting{Ask: "ask-parked-root"}
				putOutboxIssue(t, runner.pool, runner.records, root)
				if err := store.Transact(ctx, runner.pool, func(ctx context.Context, tx pgx.Tx) error {
					return runner.records.ReleaseSlotForWait(ctx, tx, root.Key, now)
				}); err != nil {
					t.Fatalf("seed parked root release: %v", err)
				}
			}
			const death = "the architect's process exited"
			failed := supervise.Claim{
				Token: mustClaimToken(t, root.Key, claim.RoleArchitect), Project: runner.project, Tree: root.Tree,
				Issue: root.Key, Role: claim.RoleArchitect, Generation: 2, ServingGeneration: root.TreeRun(),
				State: supervise.StateFailed, FailureCause: supervise.CauseDied, Failure: death, LastDeathCause: death,
				Budgets: supervise.Budgets{Deaths: 2},
			}
			failed, err := sup.store.AdmitClaim(ctx, failed)
			if err != nil {
				t.Fatal(err)
			}
			engine := workflow.New(runner.records, workflow.Config{Project: root.Project, Clock: runner.now,
				Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
			if result, err := intake.ApplyFact(ctx, runner.pool, "supervise", "root-died", intake.ClaimFailedOf(failed, sup.deps.Limits), engine); err != nil || result.Refusal != nil {
				t.Fatalf("apply the root architect's death: %v, refusal %+v", err, result.Refusal)
			}
			var id int64
			if err := runner.pool.QueryRow(ctx, `select id from outbox where issue = $1 and kind = 'notice' and payload->>'kind' = 'worker-died'`, root.Key).Scan(&id); err != nil {
				t.Fatalf("find the root architect's death notice: %v", err)
			}
			if err := runner.RunOnce(ctx); err != nil {
				t.Fatal(err)
			}
			var lastError string
			if err := runner.pool.QueryRow(ctx, `select last_error from outbox where id = $1`, id).Scan(&lastError); err != nil ||
				!strings.Contains(lastError, "waits for its architect's recovery") {
				t.Fatalf("before the sweep can recheck the failed claim: the death notice records %q, %v; want it waiting for recovery", lastError, err)
			}
			if attempts, delivered := publisher.snapshot(); attempts != 0 || len(delivered) != 0 || outboxRows(t, runner.pool) != 1 {
				t.Fatalf("before the sweep can recheck the failed claim: %d publish attempts, delivered %+v, %d pending; want the original notice held without attempting to send",
					attempts, delivered, outboxRows(t, runner.pool))
			}
			if outcome == "waiting on a person" {
				saved := readIssue(t, runner.pool, root.Key)
				if !saved.AwaitingPerson() || saved.Awaiting.Ask != root.Awaiting.Ask ||
					saved.Status != root.Status || saved.ReleasedForWaitAt == nil {
					t.Fatalf("holding the death card changed the parked root: %+v", saved)
				}
			}

			switch outcome {
			case "recheck spent":
				row := mustOutboxRow(t, root.Key, record.SuperviseRequest{
					Op: "start", Tree: root.Tree, Role: claim.RoleArchitect,
					Generation: root.TreeRun(), RecheckFailedLaunch: &failed.Generation,
				}, now.Add(time.Hour))
				row.Attempts, row.LastError = 1, "the recheck failed"
				enqueueOutbox(t, runner.pool, runner.records, row)
			case "no slot":
				if _, err := runner.pool.Exec(ctx, `delete from slots where issue = $1`, root.Key); err != nil {
					t.Fatal(err)
				}
			default:
				switch outcome {
				case "new tree run":
					if _, err := runner.pool.Exec(ctx, `update issues set generation = $2, tree_generation = $2 where key = $1`, root.Key, root.TreeRun()+1); err != nil {
						t.Fatal(err)
					}
					failed.ServingGeneration++
				case "reused row", "legacy recovered":
					if _, err := runner.pool.Exec(ctx, `update outbox set created_at = created_at + interval '1 microsecond' where id = $1`, id); err != nil {
						t.Fatal(err)
					}
				case "another project":
					other := root
					other.Project, other.Key, other.Tree = "OTHER", "OTHER-208", "OTHER-208"
					putOutboxIssue(t, runner.pool, runner.records, other)
					if _, err := runner.pool.Exec(ctx, `update outbox set issue = $2 where id = $1`, id, other.Key); err != nil {
						t.Fatal(err)
					}
					otherSupervisor, _ := newOutboxSupervisor(t, "other", t.TempDir())
					otherSupervisor.store = sup.store
					runner.supervisor, runner.project, runner.dispatchProject = otherSupervisor, "other", other.Project
					token, err := record.OwnerClaim(other)
					if err != nil {
						t.Fatal(err)
					}
					failed.Token, failed.Project, failed.Issue, failed.Tree = token, "other", other.Key, other.Tree
				}
				if outcome != "reused row" {
					failed.State, failed.Failure, failed.FailureCause = supervise.StateIdle, "", ""
					failed.Generation++
					if err := sup.store.PutClaim(ctx, failed); err != nil {
						t.Fatal(err)
					}
					publisher.setAbsent()
				}
			}
			now = now.Add(time.Minute)
			if err := runner.RunOnce(ctx); err != nil {
				t.Fatal(err)
			}
			wantPending := 0
			if outcome == "recheck spent" {
				wantPending = 1
				var pendingID int64
				if err := runner.pool.QueryRow(ctx, `select id from outbox where issue = $1 and kind = $2`,
					root.Key, string(record.OutboxKindSupervise)).Scan(&pendingID); err != nil || pendingID == id {
					t.Fatalf("after %s, pending recheck row = %d, %v; want only the start row, not notice %d", outcome, pendingID, err, id)
				}
			}
			if got := outboxRows(t, runner.pool); got != wantPending {
				t.Fatalf("after %s the outbox has %d pending rows; want %d", outcome, got, wantPending)
			}
			_, delivered := publisher.snapshot()
			if outcome != "recovered" && outcome != "legacy recovered" && outcome != "waiting on a person" {
				if len(delivered) != 0 {
					t.Fatalf("after %s delivered %+v; want none", outcome, delivered)
				}
				return
			}
			if len(delivered) != 1 || delivered[0].topic != topic {
				t.Fatalf("after same-run recovery delivered %+v; want exactly one notice to %s", delivered, topic)
			}
			got := delivered[0].payload.(record.Notice)
			if got.Kind != "worker-died" || got.Failure == nil || got.Failure.Cause != "died" ||
				got.Failure.Detail != death || got.Failure.Death != death ||
				got.Failure.Deaths != (record.FailureBudget{Count: 2, Limit: 2}) {
				t.Fatalf("after same-run recovery delivered %+v with failure %+v; want the original structured failure", got, got.Failure)
			}
		})
	}
}

func TestANoticeHeldForOneArchitectHoldsNoOtherArchitectsNotice(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, false)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaim(t, sup, "LEGION-1", supervise.StateLaunching)
	architectClaim(t, sup, "LEGION-2", supervise.StateWorking)
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-1", record.Notice{Kind: "design-approved", Version: 2}, time.Now()))
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-3", record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: "no pull request"}, time.Now()))
	publisher := &holderPublisher{}
	publisher.setAbsent(architectTopic(t, "LEGION-1"))
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup, project: "legion", now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}

	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("run the notices: %v", err)
	}
	_, delivered := publisher.snapshot()
	if got := deliveredKinds(t, delivered); fmt.Sprint(got) != "[pull-request-missing to LEGION-2]" || outboxRows(t, pool) != 1 {
		t.Fatalf("delivered %v with %d rows left, want the sub-architect's pull-request-missing delivered and the root's design-approved still held", got, outboxRows(t, pool))
	}
}

func TestNoNoticeWaitsOnASuspendedSubArchitect(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, false)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaim(t, sup, "LEGION-1", supervise.StateWorking)
	architectClaim(t, sup, "LEGION-2", supervise.StateSuspended)
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-2", record.Notice{Kind: "phase-finished", Role: claim.RolePlanner, Phase: phase.Planning}, time.Now()))
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-2", record.Notice{Kind: "child-closed", Role: claim.RoleArchitect, Reason: "LEGION-2 is done"}, time.Now()))
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-1", record.Notice{Kind: "phase-finished", Role: claim.RoleImplementer, Phase: phase.Implementing}, time.Now()))
	publisher := &holderPublisher{}
	publisher.setAbsent(architectTopic(t, "LEGION-2"))
	clock := time.Now()
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup, project: "legion",
		now: func() time.Time { return clock }, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return clock }}

	for tick := range 20 {
		if err := runner.RunOnce(context.Background()); err != nil {
			t.Fatalf("tick %d: %v", tick, err)
		}
		clock = clock.Add(2 * time.Minute)
	}
	_, delivered := publisher.snapshot()
	if got := deliveredKinds(t, delivered); fmt.Sprint(got) != "[phase-finished to LEGION-1 child-closed to LEGION-1 phase-finished to LEGION-1]" || outboxRows(t, pool) != 0 {
		t.Fatalf("after 20 ticks over 40 minutes: delivered %v with %d rows left, want all three at the root architect and none left", got, outboxRows(t, pool))
	}
}

func TestANoticeForAnEndedArchitectFinishesWithoutDelivery(t *testing.T) {
	t.Parallel()
	childClosed := record.Notice{Kind: "child-closed", Role: claim.RoleArchitect, Reason: "LEGION-2 is done"}
	restingRoot := record.Notice{Kind: "resting-root", Role: claim.RoleArchitect, Version: 3, Ref: "dispatch://LEGION-1/spec",
		Reason: "An ancestor's approval opened the spec step of LEGION-208. A person approved version 3 of the primary document of LEGION-1. " +
			"LEGION-208 rests on this approval. The checks of LEGION-208 serve these requirements of LEGION-1: dispatch://LEGION-1/spec#b-p2@v3."}
	for _, tc := range []struct {
		name    string
		state   supervise.ClaimState
		lingers bool
		issue   string
		notice  record.Notice
	}{
		{name: "the architect's claim retired", state: supervise.StateRetired, issue: "LEGION-2", notice: childClosed},
		{name: "the architect's claim failed", state: supervise.StateFailed, issue: "LEGION-2", notice: childClosed},
		{name: "the tree lingers before its architect's suspend ran", state: supervise.StateWorking, lingers: true, issue: "LEGION-2", notice: childClosed},
		{name: "an ancestor's resting-root notice with no architect claim", issue: "LEGION-1", notice: restingRoot},
		{name: "an ancestor's resting-root notice, its architect's claim retired", state: supervise.StateRetired, issue: "LEGION-1", notice: restingRoot},
		{name: "an ancestor's resting-root notice, its architect's claim failed", state: supervise.StateFailed, issue: "LEGION-1", notice: restingRoot},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			noticeTree(t, pool, records, tc.lingers)
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			if tc.state != "" {
				architectClaim(t, sup, "LEGION-1", tc.state)
			}
			enqueueOutbox(t, pool, records, mustOutboxRow(t, tc.issue, tc.notice, time.Now()))
			var logged bytes.Buffer
			publisher := &holderPublisher{}
			publisher.setAbsent(architectTopic(t, "LEGION-1"))
			runner := &outbox{log: slog.New(slog.NewTextHandler(&logged, nil)), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup,
				project: "legion", now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}

			if err := runner.RunOnce(context.Background()); err != nil {
				t.Fatalf("run the notice: %v", err)
			}
			_, delivered := publisher.snapshot()
			lines := strings.Split(strings.TrimSpace(logged.String()), "\n")
			kind, issue := "kind="+string(tc.notice.Kind), "issue="+tc.issue
			if len(delivered) != 0 || outboxRows(t, pool) != 0 || len(lines) != 1 || !strings.Contains(lines[0], kind) || !strings.Contains(lines[0], issue) {
				t.Fatalf("delivered %+v, %d rows left, log %q; want no delivery, the row finished, one line naming %s and %s", delivered, outboxRows(t, pool),
					logged.String(), tc.notice.Kind, tc.issue)
			}
			t.Logf("finished undelivered: %s", lines[0])
		})
	}
}

func TestATaskStoppedNoticeReachesNoArchitectThatStoppedTheTask(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, issue, stoppedBy string
		want                   []string
	}{
		{name: "a root's task stopped by the root's architect", issue: "LEGION-1", stoppedBy: "LEGION-1"},
		{name: "a child's task stopped by the root's architect, its sub-architect running", issue: "LEGION-2", stoppedBy: "LEGION-1",
			want: []string{"task-stopped to LEGION-2"}},
		{name: "a child's task stopped by its own sub-architect", issue: "LEGION-2", stoppedBy: "LEGION-2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			noticeTree(t, pool, records, false)
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			architectClaim(t, sup, "LEGION-1", supervise.StateWorking)
			architectClaim(t, sup, "LEGION-2", supervise.StateWorking)
			by := mustClaimToken(t, tc.stoppedBy, claim.RoleArchitect)
			why := "task a of " + tc.issue + " was stopped by its owner"
			enqueueOutbox(t, pool, records, mustOutboxRow(t, tc.issue, record.Notice{Kind: "task-stopped", Role: claim.RoleTester, Phase: phase.Testing,
				StoppedBy: by, Reason: why + ", the architect " + string(by)}, time.Now()))
			var logged bytes.Buffer
			publisher := &holderPublisher{}
			runner := &outbox{log: slog.New(slog.NewTextHandler(&logged, nil)), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup,
				project: "legion", now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}

			if err := runner.RunOnce(context.Background()); err != nil {
				t.Fatalf("run the notice: %v", err)
			}
			_, delivered := publisher.snapshot()
			if got := deliveredKinds(t, delivered); !slices.Equal(got, tc.want) || outboxRows(t, pool) != 0 {
				t.Fatalf("delivered %v with %d rows left, want %v and the row finished", got, outboxRows(t, pool), tc.want)
			}
			if tc.want == nil && !strings.Contains(logged.String(), "its architect stopped the task itself") {
				t.Fatalf("log %q, want the line that the row finished because its architect stopped the task itself", logged.String())
			}
		})
	}
}

func TestANoticeForAnOperatorSuspendedRootIsHeldUntilItHoldsItsRoleAgain(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, false)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaimSuspendedBy(t, sup, "LEGION-1", supervise.SuspendedByOperator)
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-2", record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: "no pull request"}, time.Now()))
	var logged bytes.Buffer
	clock := time.Now()
	publisher := &holderPublisher{}
	publisher.setAbsent(architectTopic(t, "LEGION-1"))
	runner := &outbox{log: slog.New(slog.NewTextHandler(&logged, nil)), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup,
		project: "legion", now: func() time.Time { return clock }, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return clock }}

	for tick := range 2 {
		if err := runner.RunOnce(context.Background()); err != nil {
			t.Fatalf("tick %d: %v", tick, err)
		}
		clock = clock.Add(2 * time.Minute)
	}
	if _, delivered := publisher.snapshot(); len(delivered) != 0 || outboxRows(t, pool) != 1 || strings.Count(logged.String(), "msg=\"outbox row waits\" row=1 kind=notice ") != 1 {
		t.Fatalf("while the suspended root holds no role: delivered %+v, %d rows, log %q; want the row held, logged once", delivered, outboxRows(t, pool), logged.String())
	}
	publisher.setAbsent()
	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("run after the root holds its role again: %v", err)
	}
	if _, delivered := publisher.snapshot(); fmt.Sprint(deliveredKinds(t, delivered)) != "[pull-request-missing to LEGION-1]" || outboxRows(t, pool) != 0 {
		t.Fatalf("after the root holds its role again: delivered %v, %d rows left; want the held pull-request-missing delivered", deliveredKinds(t, delivered), outboxRows(t, pool))
	}
}

func architectClaimSuspendedBy(t *testing.T, sup *supervisor, issue string, source supervise.SuspendSource) claim.Token {
	t.Helper()
	return createArchitectClaim(t, sup, issue, supervise.StateSuspended, source)
}

func TestANoticeForARootArchitectItsOwnExitSuspendedResumesIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name            string
		source          supervise.SuspendSource
		paused, lingers bool
		leftWorkflow    bool
		startQueued     bool
		resumed         bool
	}{
		{name: "its own exit", source: supervise.SuspendedByExit, resumed: true},
		{name: "the operator", source: supervise.SuspendedByOperator},
		{name: "the controller", source: supervise.SuspendedByController},
		{name: "its own exit while the project is paused", source: supervise.SuspendedByExit, paused: true},
		{name: "its own exit in a lingering tree", source: supervise.SuspendedByExit, lingers: true},
		{name: "its own exit after the issue left the workflow", source: supervise.SuspendedByExit, leftWorkflow: true},
		{name: "its own exit while a start of the architect is queued", source: supervise.SuspendedByExit, startQueued: true, resumed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			root := noticeTree(t, pool, records, tc.lingers)
			if tc.leftWorkflow {
				root.Phase, root.Status, root.Hold = phase.Held, "backlog", &record.Hold{From: root.Phase}
				putOutboxIssue(t, pool, records, root)
			}
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			if tc.paused {
				sup.deps.Paused = func() (int64, bool) { return 7, true }
			}
			token := architectClaimSuspendedBy(t, sup, "LEGION-1", tc.source)
			enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-2", record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: "no pull request"}, time.Now()))
			clock := time.Now()
			publisher := &holderPublisher{}
			publisher.setAbsent(architectTopic(t, "LEGION-1"))
			runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup,
				project: "legion", now: func() time.Time { return clock }}

			machine, found := sup.Machine(token)
			if !found {
				t.Fatalf("no machine supervises %s", token)
			}
			if tc.startQueued {
				enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-1", record.SuperviseRequest{
					Op: "start", Tree: "LEGION-1", Role: claim.RoleArchitect, Generation: 1, WakeKind: pods.WakeRoleMessage, WakeDetail: string(token),
					Task: workflow.WakeTask(pods.WakeRoleMessage, string(token), workflow.StoppedByExit), ExitWake: true,
				}, clock.Add(time.Hour)))
				err := runner.wakeForDelivery(context.Background(), token, "a notice of LEGION-2", 0)
				if at, until := wait.UntilAt(err); !until || !at.Equal(clock.Add(deliveryWakeInRelease)) || !wait.OnlyRoutine(err) ||
					!strings.Contains(err.Error(), "waits for the start queued for LEGION-1's architect") {
					t.Fatalf("the wake while a start of the architect is queued: %v; want a routine wait of %s for that start", err, deliveryWakeInRelease)
				}
				if err := runner.RunOnce(context.Background()); err != nil {
					t.Fatalf("run the notice while a start of the architect is queued: %v", err)
				}
				var due time.Time
				if err := pool.QueryRow(context.Background(), "select next_at from outbox where kind = $1", string(record.OutboxKindNotice)).Scan(&due); err != nil {
					t.Fatalf("read when the notice's row is due after its attempt: %v", err)
				}
				held := machine.View()
				if _, delivered := publisher.snapshot(); !held.ExitSuspended() || len(delivered) != 0 || due.Sub(clock).Round(time.Millisecond) != deliveryWakeInRelease {
					t.Fatalf("while a start of the architect is queued: the claim is %s by %q, delivered %+v, the row due %s after its attempt; want the claim still suspended by its exit, none delivered and the row due %s on",
						held.State, held.SuspendedBy, delivered, due.Sub(clock), deliveryWakeInRelease)
				}
				if _, err := pool.Exec(context.Background(), "delete from outbox where kind = $1", string(record.OutboxKindSupervise)); err != nil {
					t.Fatalf("finish the queued start: %v", err)
				}
				clock = clock.Add(deliveryWakeInRelease)
			}
			if err := runner.RunOnce(context.Background()); err != nil {
				t.Fatalf("run the notice: %v", err)
			}
			held := machine.View()
			if suspended := held.State == supervise.StateSuspended; suspended == tc.resumed || (!tc.resumed && held.SuspendedBy != tc.source) {
				t.Fatalf("after the notice's attempt the claim is %s by %q; want resumed %t, and a claim not resumed still suspended by %q",
					held.State, held.SuspendedBy, tc.resumed, tc.source)
			}
			wantRows := 1
			if tc.lingers {
				wantRows = 0
			}
			if _, delivered := publisher.snapshot(); len(delivered) != 0 || outboxRows(t, pool) != wantRows {
				t.Fatalf("while the root holds no role: delivered %+v, %d rows; want none delivered and %d rows", delivered, outboxRows(t, pool), wantRows)
			}
			if !tc.resumed {
				return
			}
			publisher.setAbsent()
			clock = clock.Add(2 * time.Minute)
			if err := runner.RunOnce(context.Background()); err != nil {
				t.Fatalf("run after the woken root holds its role: %v", err)
			}
			if _, delivered := publisher.snapshot(); fmt.Sprint(deliveredKinds(t, delivered)) != "[pull-request-missing to LEGION-1]" || outboxRows(t, pool) != 0 {
				t.Fatalf("after the woken root holds its role: delivered %v, %d rows left; want the notice delivered once", deliveredKinds(t, delivered), outboxRows(t, pool))
			}
		})
	}

	t.Run("its own exit, taken over by the operator after the attempt read it", func(t *testing.T) {
		pool := isolatedOutboxPool(t)
		records := record.NewStore()
		noticeTree(t, pool, records, false)
		sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
		token := architectClaimSuspendedBy(t, sup, "LEGION-1", supervise.SuspendedByExit)
		machine, found := sup.Machine(token)
		if !found {
			t.Fatalf("no machine supervises %s", token)
		}
		logs := &testlog.Buffer{}
		runner := &outbox{log: slog.New(slog.NewJSONHandler(logs, nil)), pool: pool, dispatchProject: "LEGION", records: records,
			notices: &holderPublisher{}, supervisor: sup, project: "legion", now: time.Now}
		ctx := context.Background()
		wake, err := runner.claimWakeOf(ctx, token)
		if err != nil || !wake.resume || !wake.view.ExitSuspended() {
			t.Fatalf("the attempt's read of the claim: resume %t of a claim %s by %q, %v; want a resume of a claim its own exit suspended",
				wake.resume, wake.view.State, wake.view.SuspendedBy, err)
		}
		if err := machine.Handle(ctx, supervise.RequestSuspend{Claim: token, Reason: "the operator suspends the root architect",
			By: supervise.SuspendedByOperator, Asked: true}); err != nil {
			t.Fatalf("the operator's suspension after the attempt's read: %v", err)
		}
		err = runner.deliveryWake(ctx, token, wake, "a notice of LEGION-2", 0)
		held := machine.View()
		if err != nil || held.State != supervise.StateSuspended || held.SuspendedBy != supervise.SuspendedByOperator {
			t.Fatalf("the attempt after the operator took the claim over: %v, the claim %s by %q; want no wait, no error and the claim still suspended by the operator",
				err, held.State, held.SuspendedBy)
		}
		if line := "a role its own exit stopped is starting again"; strings.Contains(logs.String(), line) {
			t.Fatalf("the attempt logged %q, want no such line: the claim did not start again. Log:\n%s", line, logs.String())
		}
	})
}

func TestAHeldChildCloseHoldsTheArchitectsLaterNotices(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, false)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaim(t, sup, "LEGION-1", supervise.StateLaunching)
	architectClaim(t, sup, "LEGION-2", supervise.StateWorking)
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-2", record.Notice{Kind: "child-closed", Role: claim.RoleArchitect, Reason: "LEGION-2 is done"}, time.Now()))
	clock := time.Now()
	publisher := &holderPublisher{}
	publisher.setAbsent(architectTopic(t, "LEGION-1"))
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup, project: "legion",
		now: func() time.Time { return clock }, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return clock }}
	for tick := range 6 {
		if err := runner.RunOnce(context.Background()); err != nil {
			t.Fatalf("tick %d: %v", tick, err)
		}
		clock = clock.Add(20 * time.Second)
	}
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-1", record.Notice{Kind: "design-approved", Version: 3}, clock))
	var closeDue, laterDue time.Time
	if err := pool.QueryRow(context.Background(), `select
		(select next_at from outbox where payload ->> 'kind' = 'child-closed'),
		(select next_at from outbox where payload ->> 'kind' = 'design-approved')`).Scan(&closeDue, &laterDue); err != nil {
		t.Fatalf("read the two rows' due times: %v", err)
	}
	if !laterDue.Before(closeDue) {
		t.Fatalf("the later notice is due at %s and the held close at %s; want the later notice due first", laterDue, closeDue)
	}
	publisher.setAbsent()
	for tick := range 8 {
		if err := runner.RunOnce(context.Background()); err != nil {
			t.Fatalf("tick %d after the root returned: %v", tick, err)
		}
		clock = clock.Add(20 * time.Second)
	}
	if _, delivered := publisher.snapshot(); fmt.Sprint(deliveredKinds(t, delivered)) != "[child-closed to LEGION-1 design-approved to LEGION-1]" || outboxRows(t, pool) != 0 {
		t.Fatalf("delivered %v with %d rows left, want the held close first, then the later notice, both to the root", deliveredKinds(t, delivered), outboxRows(t, pool))
	}
}

func reparent(t *testing.T, pool *store.Pool, records record.Store, parent string) {
	t.Helper()
	root := "LEGION-1"
	putOutboxIssue(t, pool, records, record.Issue{Key: "LEGION-2", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: root, Parent: &parent, Title: "Child", Phase: phase.Planning, Generation: 1, Status: "in_progress"})
}

func TestANoticeOfAChildReparentedOutsideTheRecordReachesItsTreesRoot(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, false)
	reparent(t, pool, records, "LEGION-99")
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaim(t, sup, "LEGION-1", supervise.StateWorking)
	architectClaim(t, sup, "LEGION-3", supervise.StateWorking)
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-2", record.Notice{Kind: "phase-finished", Role: claim.RolePlanner, Phase: phase.Planning}, time.Now()))
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-1", record.Notice{Kind: "design-approved", Version: 2}, time.Now()))
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-3", record.Notice{Kind: "phase-finished", Role: claim.RoleTester, Phase: phase.Testing}, time.Now()))
	publisher := &holderPublisher{}
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup, project: "legion", now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("run: %v", err)
	}
	if _, delivered := publisher.snapshot(); fmt.Sprint(deliveredKinds(t, delivered)) != "[phase-finished to LEGION-1 design-approved to LEGION-1 phase-finished to LEGION-3]" || outboxRows(t, pool) != 0 {
		t.Fatalf("delivered %v with %d rows left, want the re-parented child's and the root's notices to the root, the grandchild's to its sub-architect, none left",
			deliveredKinds(t, delivered), outboxRows(t, pool))
	}
}

func TestAnUnroutableNoticeHoldsNothingBackAndFinishesOnItsOwnAttempt(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, false)
	root := "LEGION-1"
	putOutboxIssue(t, pool, records, record.Issue{Key: "LEGION-4x", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: root, Parent: &root, Title: "Malformed", Phase: phase.Planning, Generation: 1, Status: "in_progress"})
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaim(t, sup, "LEGION-1", supervise.StateWorking)
	clock := time.Now()
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-4x", record.Notice{Kind: "phase-finished", Role: claim.RolePlanner, Phase: phase.Planning}, clock.Add(time.Minute)))
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-1", record.Notice{Kind: "design-approved", Version: 2}, clock))
	var logged bytes.Buffer
	publisher := &holderPublisher{}
	runner := &outbox{log: slog.New(slog.NewTextHandler(&logged, nil)), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup,
		project: "legion", now: func() time.Time { return clock }, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return clock }}
	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("first run: %v", err)
	}
	if _, delivered := publisher.snapshot(); fmt.Sprint(deliveredKinds(t, delivered)) != "[design-approved to LEGION-1]" || outboxRows(t, pool) != 1 {
		t.Fatalf("delivered %v with %d rows left, want the root's notice delivered past the unroutable one", deliveredKinds(t, delivered), outboxRows(t, pool))
	}
	clock = clock.Add(2 * time.Minute)
	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("second run: %v", err)
	}
	if outboxRows(t, pool) != 0 || strings.Count(logged.String(), `msg="outbox notice finished undelivered: it has no architect"`) != 1 || !strings.Contains(logged.String(), "issue=LEGION-4x") {
		t.Fatalf("%d rows left, log %q; want the unroutable row finished with one line naming its issue", outboxRows(t, pool), logged.String())
	}
}

func TestANoticeOfAChildMovedUnderAnotherTreesSubArchitectStaysWithItsOwnTree(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, false)
	other := "LEGION-50"
	putOutboxIssue(t, pool, records, record.Issue{Key: other, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: other, Title: "Other root", Phase: phase.Implementing, Generation: 1, Status: "in_progress"})
	putOutboxIssue(t, pool, records, record.Issue{Key: "LEGION-51", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: other, Parent: &other, Title: "Other child", Phase: phase.Implementing, Generation: 1, Status: "in_progress"})
	reparent(t, pool, records, "LEGION-51")
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaim(t, sup, "LEGION-1", supervise.StateWorking)
	architectClaim(t, sup, "LEGION-51", supervise.StateWorking)
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-2", record.Notice{Kind: "phase-finished", Role: claim.RolePlanner, Phase: phase.Planning}, time.Now()))
	publisher := &holderPublisher{}
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup, project: "legion", now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("run: %v", err)
	}
	want := architectTopic(t, "LEGION-1")
	if _, delivered := publisher.snapshot(); len(delivered) != 1 || delivered[0].topic != want || outboxRows(t, pool) != 0 {
		t.Fatalf("delivered %+v with %d rows left, want the one notice to %s", delivered, outboxRows(t, pool), want)
	}
}

func TestANoticeOfATreeWhoseRootIsNotRecordedFinishesUndelivered(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	root := "LEGION-1"
	putOutboxIssue(t, pool, records, record.Issue{Key: "LEGION-2", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: root, Parent: &root, Title: "Child", Phase: phase.Planning, Generation: 1, Status: "in_progress"})
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-2", record.Notice{Kind: "phase-finished", Role: claim.RolePlanner, Phase: phase.Planning}, time.Now()))
	var logged bytes.Buffer
	publisher := &holderPublisher{}
	publisher.setAbsent(architectTopic(t, root))
	runner := &outbox{log: slog.New(slog.NewTextHandler(&logged, nil)), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup,
		project: "legion", now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("run: %v", err)
	}
	if _, delivered := publisher.snapshot(); len(delivered) != 0 || outboxRows(t, pool) != 0 ||
		strings.Count(logged.String(), `level=ERROR msg="outbox notice finished undelivered: it has no architect"`) != 1 {
		t.Fatalf("delivered %+v with %d rows left, log %q; want the row finished undelivered with one error line", delivered, outboxRows(t, pool), logged.String())
	}
}

func TestACatchUpDroppedUnderItsLeaseIsNotPublished(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	ctx := context.Background()
	noticeTree(t, pool, records, false)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaim(t, sup, "LEGION-1", supervise.StateWorking)
	catchUp := func(generation uint64) record.Notice {
		return record.Notice{Kind: "catch-up", Role: claim.RoleArchitect, Reason: fmt.Sprintf("generation %d", generation),
			CatchUp: &record.CatchUp{Generation: generation, Gates: []record.CatchUpGate{{Step: record.DesignStepSpec, Gated: true, Unregistered: true}}, Issues: []record.CatchUpIssue{}}}
	}
	clock := time.Now()
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-1", catchUp(1), clock))
	var leased record.OutboxRow
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		due, err := records.DueRows(ctx, tx, "LEGION", "LEGION-1", nil, clock)
		if err != nil {
			return err
		}
		if len(due) != 1 {
			return fmt.Errorf("%d rows due, want the first catch-up", len(due))
		}
		var claimed bool
		leased, claimed, err = records.ClaimRow(ctx, tx, due[0].ID, clock, time.Minute)
		if err == nil && !claimed {
			return errors.New("the first catch-up was not claimed")
		}
		return err
	}); err != nil {
		t.Fatalf("lease the first catch-up: %v", err)
	}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := records.DropCatchUps(ctx, tx, "LEGION-1"); err != nil {
			return err
		}
		return records.Enqueue(ctx, tx, mustOutboxRow(t, "LEGION-1", catchUp(2), clock))
	}); err != nil {
		t.Fatalf("drop the first catch-up and write the second: %v", err)
	}
	publisher := &holderPublisher{}
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup,
		project: "legion", now: func() time.Time { return clock }, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return clock }}

	if err := runner.execute(ctx, leased); err != nil {
		t.Fatalf("execute the leased first catch-up: %v", err)
	}
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatalf("run the outbox: %v", err)
	}
	_, delivered := publisher.snapshot()
	var got []string
	for _, published := range delivered {
		got = append(got, fmt.Sprintf("generation %d", published.payload.(record.Notice).CatchUp.Generation))
	}
	if fmt.Sprint(got) != "[generation 2]" || outboxRows(t, pool) != 0 {
		t.Fatalf("delivered %v with %d rows left; want the second catch-up alone", got, outboxRows(t, pool))
	}
}

const ranPastItsLeaseLine = "outbox row ran past its lease; its finish or retry fences on the token, and a drop of its issue's catch-ups keeps a catch-up naming kept decisions while its claim stands"

const lapsingAsk = "dispatch://LEGION-1/ask/ask-1"

type lapsingCatchUp struct {
	pool      *store.Pool
	records   record.Store
	clock     *heldClock
	publisher *hookPublisher
	logs      *testlog.Buffer
	runner    *outbox
	row       record.OutboxRow
}

func newLapsingCatchUp(t *testing.T) *lapsingCatchUp {
	t.Helper()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, false)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaim(t, sup, "LEGION-1", supervise.StateWorking)
	clock := &heldClock{at: time.Now().UTC().Truncate(time.Microsecond)}
	keepDecision(t, pool, records, "LEGION-1", lapsingAsk, time.Date(2026, 10, 24, 9, 0, 0, 0, time.UTC))
	keptCatchUp(t, pool, records, "LEGION-1", 1, clock.Now())
	rows := catchUpRows(t, pool, "LEGION-1")
	if naming := catchUpsNaming(t, pool, "LEGION-1", 0, lapsingAsk); len(rows) != 1 || namingRef(naming) != 1 {
		t.Fatalf("the catch-ups of LEGION-1 name %s: %v, want the one catch-up to name it", lapsingAsk, naming)
	}
	logs := &testlog.Buffer{}
	publisher := &hookPublisher{}
	return &lapsingCatchUp{pool: pool, records: records, clock: clock, publisher: publisher, logs: logs, row: rows[0],
		runner: &outbox{log: slog.New(slog.NewJSONHandler(logs, nil)), pool: pool, dispatchProject: "LEGION", records: records,
			notices: publisher, supervisor: sup, project: "legion", now: clock.Now, clock: clock, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: clock.Now}}
}

func (l *lapsingCatchUp) drop(launch uint64) error {
	ctx := context.Background()
	l.clock.advance(outboxLease + time.Second)
	now := l.clock.Now()
	var until time.Time
	if err := l.pool.QueryRow(ctx, "select lease_until from outbox where id = $1 and lease_token <> ''", l.row.ID).Scan(&until); err != nil {
		return fmt.Errorf("read the claim of the catch-up %d, which a drop past its lease must meet: %w", l.row.ID, err)
	}
	if !until.Before(now) {
		return fmt.Errorf("the catch-up %d is leased until %s, and the drop is at %s: want its lease lapsed",
			l.row.ID, until.Format(time.RFC3339Nano), now.Format(time.RFC3339Nano))
	}
	return queueKeptCatchUp(ctx, l.pool, l.records, "LEGION-1", launch, now)
}

func (l *lapsingCatchUp) runDue(t *testing.T) {
	t.Helper()
	if err := l.runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("run the outbox's due rows: %v", err)
	}
}

func (l *lapsingCatchUp) toldOnce(t *testing.T) {
	t.Helper()
	var told int
	for _, published := range l.publisher.published() {
		if notice, ok := published.payload.(record.Notice); ok && notice.CatchUp != nil && strings.Contains(notice.CatchUp.Decided, lapsingAsk) {
			told++
		}
	}
	if told != 1 {
		t.Fatalf("%s was told %d times by the catch-ups published, want once: a run past its lease still tells what its row "+
			"claims, so a drop of the root's catch-ups keeps that row, and the fresh catch-up names nothing of it", lapsingAsk, told)
	}
	if left := keptDecisions(t, l.pool, l.records, "LEGION-1"); len(left) != 0 {
		t.Fatalf("kept after every due row ran = %s, want none: the telling forgets what it named", keptRefs(left))
	}
	if rows := outboxRows(t, l.pool); rows != 0 {
		t.Fatalf("%d rows left in the outbox after every due row ran, want none", rows)
	}
}

func (l *lapsingCatchUp) loggedTheRunPastItsLease(t *testing.T) {
	t.Helper()
	lines := loggedMessages(t, l.logs.String(), ranPastItsLeaseLine)
	if len(lines) != 1 {
		t.Fatalf("the lane logged %d lines of a run past its lease, want one for row %d: %v", len(lines), l.row.ID, lines)
	}
	line := lines[0]
	if line["msg"] != ranPastItsLeaseLine || line["level"] != "WARN" || line["row"] != float64(l.row.ID) ||
		line["kind"] != string(record.OutboxKindNotice) || line["issue"] != "LEGION-1" {
		t.Fatalf("the line of the run past its lease = %v, want it at WARN naming row %d, kind %s and issue LEGION-1",
			line, l.row.ID, record.OutboxKindNotice)
	}
	for _, attr := range []string{"lease_until", "ended"} {
		if _, ok := line[attr]; !ok {
			t.Fatalf("the line of the run past its lease = %v, want it to carry %s", line, attr)
		}
	}
}

type toldMarkHook struct {
	record.Store
	mu      sync.Mutex
	hook    func() error
	hookErr error
}

func (s *toldMarkHook) MarkProcessed(ctx context.Context, tx pgx.Tx, source, eventID string) (bool, error) {
	if source == record.KeptToldSource {
		s.mu.Lock()
		hook := s.hook
		s.hook = nil
		s.mu.Unlock()
		if hook != nil {
			if err := hook(); err != nil {
				s.mu.Lock()
				s.hookErr = err
				s.mu.Unlock()
			}
		}
	}
	return s.Store.MarkProcessed(ctx, tx, source, eventID)
}

func (s *toldMarkHook) ranHook(t *testing.T) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.hookErr != nil {
		t.Fatalf("the operation run inside the told mark failed: %v", s.hookErr)
	}
	if s.hook != nil {
		t.Fatal("the operation armed for the told mark never ran: the row marked no telling")
	}
}

func TestAKeptDecisionIsToldOnceWhenACatchUpOutlivesItsLease(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	t.Run("a drop after the read and before the publish", func(t *testing.T) {
		l := newLapsingCatchUp(t)
		l.publisher.hook = func() error { return l.drop(2) }
		if err := l.runner.runRow(ctx, l.row); err != nil {
			t.Fatalf("run the catch-up on its lane: %v", err)
		}
		l.publisher.ranHook(t)
		l.runDue(t)
		l.toldOnce(t)
		l.loggedTheRunPastItsLease(t)
	})
	t.Run("a drop after the publish and before the told mark commits", func(t *testing.T) {
		l := newLapsingCatchUp(t)
		marks := &toldMarkHook{Store: l.records, hook: func() error { return l.drop(2) }}
		l.runner.records = marks
		if err := l.runner.runRow(ctx, l.row); err != nil {
			t.Fatalf("run the catch-up on its lane: %v", err)
		}
		marks.ranHook(t)
		l.runDue(t)
		l.toldOnce(t)
		l.loggedTheRunPastItsLease(t)
	})
	t.Run("a run that stops mid-row before its publish", func(t *testing.T) {
		l := newLapsingCatchUp(t)
		if err := store.Transact(ctx, l.pool, func(ctx context.Context, tx pgx.Tx) error {
			_, claimed, err := l.records.ClaimRow(ctx, tx, l.row.ID, l.clock.Now(), outboxLease)
			if err == nil && !claimed {
				return fmt.Errorf("outbox row %d was not claimed", l.row.ID)
			}
			return err
		}); err != nil {
			t.Fatalf("claim the catch-up as its lane does: %v", err)
		}
		if err := l.drop(2); err != nil {
			t.Fatalf("the architect's next ready past the claim's lease: %v", err)
		}
		l.runDue(t)
		l.toldOnce(t)
	})
}

func TestAKeptDecisionIsToldOnceWhenAReHeldCatchUpOutlivesItsLease(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	l := newLapsingCatchUp(t)
	l.publisher.answer = fmt.Errorf("publish notice: listener returned 504 Gateway Timeout: %w",
		notify.ErrNotDelivered{Reason: notify.ReasonReceiptTimeout, Holder: "ses-architect"})
	l.publisher.hook = func() error { return l.drop(1) }
	key := rowKey(t, l.pool, l.row.ID)
	if err := l.runner.runRow(ctx, l.row); err != nil {
		t.Fatalf("run the catch-up on its lane: %v", err)
	}
	l.publisher.ranHook(t)
	l.publisher.mu.Lock()
	l.publisher.answer = nil
	l.publisher.mu.Unlock()
	l.clock.advance(noticeReholdDelays[0] + time.Second)
	l.runDue(t)
	l.toldOnce(t)
	copied := false
	for _, published := range l.publisher.published() {
		copied = copied || published.key == key
	}
	if !copied {
		t.Fatalf("no catch-up was published under the key of row %d: the re-hold queued no copy of it", l.row.ID)
	}
	l.loggedTheRunPastItsLease(t)
}

func TestCoreObligationNoticeKeepsItsOriginalOwner(t *testing.T) {
	t.Parallel()
	const root, child = "LEGION-208", "LEGION-209"
	parent := root
	issue := record.Issue{Key: child, Tree: root, Parent: &parent}
	tree := map[string]record.Issue{root: {Key: root, Tree: root}, child: issue}
	original, err := claim.NewToken("legion", child, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	current, err := claim.NewToken("legion", root, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	runs := func(token claim.Token) bool { return token == current }
	ordinary, err := noticeArchitect("legion", tree, issue, record.Notice{Kind: "phase-finished"}, runs)
	if err != nil || ordinary != current {
		t.Fatalf("ordinary notice owner = %q, %v, want %q", ordinary, err, current)
	}
	bound, err := noticeArchitect("legion", tree, issue, record.Notice{
		Kind: record.CoreObligationOwnerNotice, Claim: original,
		Obligation: &record.ObligationRef{Kind: "notice", Subject: child + "/a", Episode: 7},
	}, runs)
	if err != nil || bound != original {
		t.Fatalf("obligation notice owner = %q, %v, want original %q", bound, err, original)
	}
}
