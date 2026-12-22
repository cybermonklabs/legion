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
)

// holderPublisher is the listener as a role publish meets it: a role topic in absent has no live
// holder, and the publish is refused as the listener refuses it (notify.ErrNoHolder); any other
// publish is delivered, and recorded in order with the holder it was stored for. holder names the
// session that holds every role topic, the session the listener's 200 names
// (notify.HTTPPublisher.Publish); nil names none, as a listener that does not say. A kept publish
// (PublishKeptNotice) to a topic in absent is kept for the role's next holder and recorded in kept
// where it asks for a keep time, as the listener keeps a daemon's publish that does (keep_for), or
// where keeps is set, as the listener of cybermonklabs/legion#4079 keeps one for a claim whose
// holder is not live; otherwise it is refused as a keep: false publish is. Its role read is
// fakeRoleListener's: the holders of the roles a test names (holds), and none of any other, whose
// publishes it answers by absent.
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
	_, err := p.answer(&published, 0)
	return published.holder, err
}

func (p *holderPublisher) PublishKeptNotice(_ context.Context, topic, message string, payload any, key string, keepFor time.Duration) (notify.Delivery, error) {
	published := outboxPublish{topic: topic, message: message, key: key, payload: unmarked(payload), keep: true}
	kept, err := p.answer(&published, keepFor)
	return notify.Delivery{Holder: published.holder, Kept: kept}, err
}

// unmarked is a fake listener's reading of a publish's payload: the notice where the outbox
// published a controller notice with the daemon's mark (markedNotice), and the payload as it came
// otherwise, so a test reads the notice its row carried. The mark itself is held by
// controller_notice_routes_test.go, through the daemon's own publisher and a listener that
// records the text it was sent.
func unmarked(payload any) any {
	if marked, ok := payload.(markedNotice); ok {
		return marked.Notice
	}
	return payload
}

// answer is the one body of both publishes: whether the listener kept the message, and its
// refusal. A delivered publish carries the holder it was stored for.
func (p *holderPublisher) answer(published *outboxPublish, keepFor time.Duration) (bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.attempts++
	if p.absent[published.topic] {
		if published.keep && (p.keeps || keepFor > 0) {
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

// holdBy has session hold every role topic from now on, as the listener resolves the role.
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

// architectTopic is the role topic of issue's architect claim.
func architectTopic(t *testing.T, issue string) string {
	t.Helper()
	return notify.RoleTopicPrefix + string(mustClaimToken(t, issue, claim.RoleArchitect))
}

// deliveredKinds is each delivered notice as "<kind> to <architect's issue>", in order.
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

// keptCopies is every message the listener's kept lane holds for a role's next holder, in order.
func (p *holderPublisher) keptCopies() []outboxPublish {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]outboxPublish(nil), p.kept...)
}

// noticeTree records a root, its child and the child's child, all of tree LEGION-1, and returns
// the root's record as it wrote it.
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
	token := mustClaimToken(t, issue, claim.RoleArchitect)
	if _, _, err := createPinnedForTest(t, sup, context.Background(), supervise.Claim{
		Token: token, Project: "legion", Tree: "LEGION-1", Issue: issue, Role: claim.RoleArchitect, State: state,
	}, ""); err != nil {
		t.Fatalf("create the architect claim of %s: %v", issue, err)
	}
	return token
}

// leasedOutboxRow enqueues row and leases it as the runner does before it executes a row, and
// returns the row as the runner then holds it.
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

// leaseOutboxRow leases outbox row id for a minute and returns its lease token.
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

// Every notice but a catch-up goes to the architect that owns its issue, by the TypeScript daemon's
// rule (record.OwningArchitect): the nearest issue at or above it whose architect claim holds its
// role (not failed; a claim queued before its first launch holds its role, and so does one whose
// session ended while a start that brings it work is queued, but one whose session ended with no
// such start holds none), else the tree root;
// a child's close or status change, and a worker-died or worker-stalled about a child's architect,
// start at its parent. A child's start is told with a child-status, whose walk starts at its
// parent, so the architect above the child hears it even while the child's own architect is
// launching. The phase-finished of a root's gate opening, the one that names no role, starts at
// the root, whose own architect hears it. A catch-up goes to the architect of its own issue alone
// (noticeArchitect). The walk stays inside the issue's tree: admission records a Dispatch
// re-parent as it comes and leaves the issue's tree as it was, so a parent that is not an issue of
// that tree — not recorded, or recorded in another tree — ends the walk at the tree's root. The
// runs are the outbox's own (ownerRuns: holdsRole by record.WalkHolds), over the claim's state, its
// session and whether a start of it is coming. A case that names no kind is a planner's
// phase-finished.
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
		// session is the session the sub-architect's claim records, and coming whether a start
		// that brings it work is queued.
		session string
		coming  bool
		owner   string
	}{
		{name: "a child's notice with no sub-architect", issue: "LEGION-2", owner: "LEGION-1"},
		{name: "the root's own notice", issue: "LEGION-1", owner: "LEGION-1"},
		{name: "a child owned by its sub-architect", issue: "LEGION-2", subArchitect: supervise.StateWorking, owner: "LEGION-2"},
		{name: "a child whose sub-architect is launching", issue: "LEGION-2", subArchitect: supervise.StateLaunching, owner: "LEGION-2"},
		{name: "a grandchild under the sub-architect's child", issue: "LEGION-3", subArchitect: supervise.StateWorking, owner: "LEGION-2"},
		{name: "a child whose sub-architect's session ended", issue: "LEGION-2", subArchitect: supervise.StateQueued, session: "ses-sub", owner: "LEGION-1"},
		{name: "a child whose sub-architect's session ended, its start queued", issue: "LEGION-2", subArchitect: supervise.StateQueued, session: "ses-sub",
			coming: true, owner: "LEGION-2"},
		{name: "a child whose sub-architect has not launched", issue: "LEGION-2", subArchitect: supervise.StateQueued, owner: "LEGION-2"},
		{name: "a child whose sub-architect failed", issue: "LEGION-2", subArchitect: supervise.StateFailed, owner: "LEGION-1"},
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
		// A resting-root notice is keyed by the ancestor (dispatch://INFRA-3320, R8), so an
		// ancestor that is a member of a tree is told through its sub-architect where one runs.
		{name: "an ancestor's resting-root notice under its running sub-architect", issue: "LEGION-2", kind: "resting-root", subArchitect: supervise.StateWorking, owner: "LEGION-2"},
		{name: "an ancestor's resting-root notice with no sub-architect", issue: "LEGION-2", kind: "resting-root", owner: "LEGION-1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sub := mustClaimToken(t, child, claim.RoleArchitect)
			held := map[claim.Token]supervise.Claim{
				mustClaimToken(t, root, claim.RoleArchitect): {State: supervise.StateWorking, Session: "ses-root"},
				sub: {State: tc.subArchitect, Session: tc.session},
			}
			kind, role := tc.kind, claim.Role("")
			switch kind {
			case "":
				kind, role = "phase-finished", claim.RolePlanner
			}
			got, err := record.OwningArchitect("legion", tree, tree[tc.issue], record.NoticeStartsAtParent(kind, role), func(token claim.Token) bool {
				view := supervise.ClaimView{Claim: held[token]}
				return record.WalkHolds(holdsRole(view), view.State, view.Session, tc.coming && token == sub)
			})
			if want := mustClaimToken(t, tc.owner, claim.RoleArchitect); err != nil || got != want {
				t.Fatalf("owner = %s, %v; want %s", got, err, want)
			}
		})
	}
}

// The executor publishes a notice to its owner's role topic and to nothing else: no issue topic,
// since every issue topic is a subject that issue's phase workers subscribe to, and no worker's role
// topic. The core holds a publish its holder answered until Envoy's receipt that a session took it
// (the stored answer), so the run answers that wait and the receipt ends the row.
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

	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup, project: "legion",
		now: time.Now, alerts: noTopicAlerts(t, quietLogger()), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	if err := runner.execute(context.Background(), row); !errors.Is(err, wait.ErrWaiting) {
		t.Fatalf("execute notice = %v, want the wait for Envoy's receipt of the publish", err)
	}
	want := architectTopic(t, "LEGION-2")
	_, delivered := publisher.snapshot()
	if len(delivered) != 1 || delivered[0].topic != want || delivered[0].key != record.OutboxPublishKey(row.ID, row.CreatedAt) {
		t.Fatalf("notice publishes = %+v, want one to %s under the row's key", delivered, want)
	}
	sessionsTakeDelivered(t, runner, delivered, time.Now())
	if err := runner.execute(context.Background(), row); err != nil {
		t.Fatalf("execute the notice after Envoy's receipt = %v, want nil: the core holds it no more, so the row finishes", err)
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

// The outbox routes a notice without waiting on its architect's launch: the runner executes one
// row at a time, and a machine holds its lock through the runtime call its decision makes, so a
// read of the architect's claim that waited would hold every row behind it for as long as a
// Sandbox relaunch waits on the cluster (LEGION-650). The architect is launching, so the notice
// goes to its role topic, as it would once the launch returned. The publish goes through the
// outbox's hold gate (outbox.publish, supervise.Machine.HoldsItsSession), which must not wait on
// the launch either (review round 13 of #4220); its control, the gate reading the hold under the
// machine's lock, fails here with "the notice waited on its architect's launch in the runtime".
// The core holds a publish its holder answered until Envoy's receipt; the run answers that wait,
// and at once.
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
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup, project: "legion",
		now: time.Now, alerts: noTopicAlerts(t, quietLogger()), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}

	executed := make(chan error, 1)
	go func() { executed <- runner.execute(context.Background(), row) }()
	select {
	case err := <-executed:
		if !errors.Is(err, wait.ErrWaiting) {
			t.Fatalf("execute the notice = %v, want the wait for Envoy's receipt of the publish", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the notice waited on its architect's launch in the runtime")
	}
	if _, delivered := publisher.snapshot(); len(delivered) != 1 || delivered[0].topic != architectTopic(t, "LEGION-1") {
		t.Fatalf("notice publishes = %+v, want one to the launching architect's role topic", delivered)
	}
}

// A sub-architect whose session end is in the runtime holds its role no longer while the stop runs:
// a notice that would reach it (here a notice of its issue's child, which has no architect of its
// own) goes up to the architect above it, here the tree root's, never to the session being stopped.
// The routing reads the claim without waiting on the end, so it reads the stop in flight from the
// machine's View (supervise.ClaimView.Stopping) (LEGION-650). The run answers the wait for Envoy's
// receipt of the publish.
func TestANoticeIsNotRoutedToASubArchitectWhoseSessionIsEnding(t *testing.T) {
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
		_ = machine.Handle(ctx, supervise.RequestEnd{Claim: sub, Reason: "its issue left its phase"})
	}()
	select {
	case <-rt.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the sub-architect's suspension never reached the runtime")
	}
	publisher := &holderPublisher{}
	row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, "LEGION-3", record.Notice{Kind: "phase-finished", Role: claim.RoleTester, Phase: phase.Testing}, time.Now()))
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup, project: "legion",
		now: time.Now, alerts: noTopicAlerts(t, quietLogger()), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	if err := runner.execute(ctx, row); !errors.Is(err, wait.ErrWaiting) {
		t.Fatalf("execute the notice = %v, want the wait for Envoy's receipt of the publish", err)
	}
	if _, delivered := publisher.snapshot(); len(delivered) != 1 || delivered[0].topic != architectTopic(t, "LEGION-1") {
		t.Fatalf("notice publishes = %+v, want one to the root's role topic, none to the sub-architect being suspended", delivered)
	}
}

// The order held is each architect's own: a notice held for the root architect while it relaunches
// does not hold a later notice for a sub-architect that is running, which is delivered at once.
// Under the core the root's notice is kept by Envoy for its next session (the kept answer) and held
// there, and the sub-architect's delivered notice is held until Envoy's receipt, which ends its row
// and leaves the root's.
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
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup, project: "legion", now: time.Now,
		alerts: noTopicAlerts(t, quietLogger()), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}

	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("run the notices: %v", err)
	}
	_, delivered := publisher.snapshot()
	sessionsTakeDelivered(t, runner, delivered, time.Now())
	if got := deliveredKinds(t, delivered); fmt.Sprint(got) != "[pull-request-missing to LEGION-2]" || outboxRows(t, pool) != 1 {
		t.Fatalf("delivered %v with %d rows left, want the sub-architect's pull-request-missing delivered and the root's design-approved still held", got, outboxRows(t, pool))
	}
	if kept := deliveredKinds(t, publisher.keptCopies()); fmt.Sprint(kept) != "[design-approved to LEGION-1]" {
		t.Fatalf("kept %v, want the root's design-approved kept by Envoy for its next session", kept)
	}
}

// A sub-architect whose session ended (its own exit, a stop, or the daemon's end of it when a person
// moved its child out of the workflow) holds its role while a start that brings it work is queued,
// so a notice that reaches it waits for that start, which brings the architect back: the core
// publishes it for Envoy to keep for the architect's next session, and queues no second start. The
// child's close, which starts at the parent, and the root's own notice reach the architect above at
// once, and the core holds each until Envoy's receipt that a session took it, which ends their
// rows: the fence is per architect, so the held notice holds no other architect's. The same claim
// with no start queued holds no role for a notice
// (TestANoticeOfAChildWhoseArchitectExitedGoesToTheArchitectAbove).
func TestANoticeForASubArchitectWhoseSessionEndedWaitsForItsNextStart(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, false)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaim(t, sup, "LEGION-1", supervise.StateWorking)
	if _, _, err := createPinnedForTest(t, sup, context.Background(), supervise.Claim{Token: mustClaimToken(t, "LEGION-2", claim.RoleArchitect), Project: "legion",
		Tree: "LEGION-1", Issue: "LEGION-2", Role: claim.RoleArchitect, State: supervise.StateQueued, Session: "ses-sub"}, ""); err != nil {
		t.Fatalf("create the sub-architect's claim: %v", err)
	}
	clock := time.Now()
	child := readIssue(t, pool, "LEGION-2")
	enqueueOutbox(t, pool, records, mustOutboxRow(t, child.Key, record.SuperviseRequest{Op: "start", Tree: child.Tree, Role: claim.RoleArchitect,
		Generation: child.GenerationOf("start", claim.RoleArchitect), Task: "plan the child"}, clock.Add(24*time.Hour)))
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-2", record.Notice{Kind: "phase-finished", Role: claim.RolePlanner, Phase: phase.Planning}, clock))
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-2", record.Notice{Kind: "child-closed", Role: claim.RoleArchitect, Reason: "LEGION-2 is done"}, clock))
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-1", record.Notice{Kind: "phase-finished", Role: claim.RoleImplementer, Phase: phase.Implementing}, clock))
	publisher := &holderPublisher{}
	publisher.setAbsent(architectTopic(t, "LEGION-2"))
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup, project: "legion",
		now: func() time.Time { return clock }, alerts: noTopicAlerts(t, quietLogger()), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return clock }}

	for tick := range 20 {
		if err := runner.RunOnce(context.Background()); err != nil {
			t.Fatalf("tick %d: %v", tick, err)
		}
		clock = clock.Add(2 * time.Minute)
	}
	_, delivered := publisher.snapshot()
	sessionsTakeDelivered(t, runner, delivered, clock)
	if got := deliveredKinds(t, delivered); fmt.Sprint(got) != "[child-closed to LEGION-1 phase-finished to LEGION-1]" || outboxRows(t, pool) != 2 {
		t.Fatalf("after 20 ticks over 40 minutes: delivered %v with %d rows left, want the close and the root's notice at the root architect, "+
			"and the sub-architect's notice held beside its queued start", got, outboxRows(t, pool))
	}
	if kept := deliveredKinds(t, publisher.keptCopies()); fmt.Sprint(kept) != "[phase-finished to LEGION-2]" {
		t.Fatalf("kept %v, want the sub-architect's phase-finished kept by Envoy for its next session", kept)
	}
	if starts := architectStartsOf(t, pool, "LEGION-2"); len(starts) != 1 {
		t.Fatalf("the sub-architect has %d starts queued, want its one queued start and none added", len(starts))
	}
}

// A child's architect whose session ended, here by its own exit, which leaves its claim queued
// with that session kept and no process, holds no role for its child's notices while no start
// that brings it work is queued: a worker-stalled of the child goes on up to the architect above,
// here the tree root's, which is ready. Held for the child's own architect, the notice would wait
// for a start that nothing queues before its child's next phase start. The controls keep
// the child's own architect as the addressee where it still is one: a start of it that brings it
// work is queued, so the notice waits for it; a catch-up of the child goes to the child's own
// architect alone (noticeArchitect) and waits for it however its claim stands; and a claim that
// never launched, which records no session, holds its role still.
func TestANoticeOfAChildWhoseArchitectExitedGoesToTheArchitectAbove(t *testing.T) {
	t.Parallel()
	stalled := func(uint64) record.Notice {
		return record.Notice{Kind: "worker-stalled", Role: claim.RolePlanner, Phase: phase.Planning, Reason: "the planner of LEGION-2 stopped stepping"}
	}
	catchUp := func(launch uint64) record.Notice {
		return record.Notice{Kind: "catch-up", Role: claim.RoleArchitect, Reason: "the child's architect relaunched",
			CatchUp: &record.CatchUp{Generation: 1, Launch: launch, Issues: []record.CatchUpIssue{}}}
	}
	for _, tc := range []struct {
		name        string
		exited      bool
		startQueued bool
		notice      func(launch uint64) record.Notice
		// delivered is the issue whose architect the notice is published to, or "" for a notice
		// that waits for the child's own architect.
		delivered string
	}{
		{name: "an exited architect no start brings back", exited: true, notice: stalled, delivered: "LEGION-1"},
		{name: "an exited architect whose start is queued", exited: true, startQueued: true, notice: stalled},
		{name: "a catch-up of the child of an exited architect", exited: true, notice: catchUp},
		{name: "an architect that never launched", notice: stalled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			noticeTree(t, pool, records, false)
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			architectClaim(t, sup, "LEGION-1", supervise.StateReady)
			child := architectClaim(t, sup, "LEGION-2", supervise.StateQueued)
			machine, _ := sup.Machine(child)
			if tc.exited {
				sup.deps.Conns.(*fake.Conns).Register(child, fake.NewConn())
				if err := machine.Handle(ctx, supervise.RequestSpawn{Claim: child}); err != nil {
					t.Fatalf("spawn the child's architect: %v", err)
				}
				generation := machine.Claim().Generation
				for _, ev := range []supervise.Event{
					supervise.StreamHello{Claim: child, Generation: generation},
					supervise.RequestRegister{Claim: child, Generation: generation, Session: "ses-child", SessionFile: "/tmp/child.jsonl"},
					supervise.RequestReady{Claim: child, Generation: generation, Session: "ses-child"},
					supervise.RequestExit{Claim: child, Generation: generation, Session: "ses-child", Reason: "its work is done"},
				} {
					if err := machine.Handle(ctx, ev); err != nil {
						t.Fatalf("handle %T: %v", ev, err)
					}
				}
				machine.Wait()
			}
			held, wantSession := machine.View(), ""
			if tc.exited {
				wantSession = "ses-child"
			}
			if held.State != supervise.StateQueued || held.Session != wantSession || held.Locator != nil || held.Stopping {
				t.Fatalf("premise: the child's architect is %s on session %q with process %+v, stopping %v; want it queued on session %q with no process",
					held.State, held.Session, held.Locator, held.Stopping, wantSession)
			}
			if tc.startQueued {
				issue := readIssue(t, pool, "LEGION-2")
				enqueueOutbox(t, pool, records, mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleArchitect,
					Generation: issue.GenerationOf("start", claim.RoleArchitect), Task: "plan the child"}, time.Now().Add(time.Hour)))
			}
			publisher := &holderPublisher{}
			publisher.setAbsent(architectTopic(t, "LEGION-2"))
			row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, "LEGION-2", tc.notice(held.Generation), time.Now()))
			runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup, project: "legion", now: time.Now,
				alerts: noTopicAlerts(t, quietLogger()), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}

			err := runner.execute(ctx, row)
			attempts, delivered := publisher.snapshot()
			if tc.delivered == "" {
				kept := publisher.keptCopies()
				if !errors.Is(err, wait.ErrWaiting) || attempts != 1 || len(delivered) != 0 || len(kept) != 1 || kept[0].topic != architectTopic(t, "LEGION-2") {
					t.Fatalf("the notice ran to %v after %d publishes, delivered %+v, kept %+v; want it kept for the child's own architect after one publish to that architect's topic",
						err, attempts, delivered, kept)
				}
				return
			}
			if !errors.Is(err, wait.ErrWaiting) || len(delivered) != 1 || delivered[0].topic != architectTopic(t, tc.delivered) || delivered[0].key != record.OutboxPublishKey(row.ID, row.CreatedAt) {
				t.Fatalf("the notice ran to %v, delivered %+v; want it published once to %s under the row's key, waiting for Envoy's receipt", err, delivered, architectTopic(t, tc.delivered))
			}
		})
	}
}

// A notice whose owning architect has ended waits on nobody: a claim that failed comes
// back only through a new start (an operator's retry, a re-admission, or for a child's architect
// its child's next phase start), whose ready queues a catch-up of its own, and a lingering tree's
// architect has its session ended until re-admission, which starts it with the tree's record
// rather than the notices of its close. A claim whose session ended outside a linger has not
// ended: its notices wait for its next start
// (TestANoticeForARootWhoseSessionEndedIsHeldUntilItHoldsItsRoleAgain). A resting-root notice
// (dispatch://INFRA-3320, R8) is keyed by the
// ancestor whose approval a root rests on, here LEGION-1, the root of its own tree: with that
// tree's architect claim absent or failed, it goes the same way, and the ancestor's next catch-up
// names the root as well (workflow's TestRestingRootsHoldTheAncestorSignOff).
//
// Under the core a notice its recipient cannot take is written on its issue page with one alert,
// and nothing is published: the row ends once Dispatch took the message.
func TestANoticeForAnEndedArchitectFinishesWithoutDelivery(t *testing.T) {
	t.Parallel()
	childClosed := record.Notice{Kind: "child-closed", Role: claim.RoleArchitect, Reason: "LEGION-2 is done"}
	restingRoot := record.Notice{Kind: "resting-root", Role: claim.RoleArchitect, Version: 3, Ref: "dispatch://LEGION-1/spec",
		Reason: "An ancestor's approval opened the spec step of LEGION-208. A person approved version 3 of the primary document of LEGION-1. " +
			"LEGION-208 rests on this approval. The checks of LEGION-208 serve these requirements of LEGION-1: dispatch://LEGION-1/spec#b-p2@v3."}
	for _, tc := range []struct {
		name string
		// state is the state of LEGION-1's architect claim, "" for no claim at all.
		state   supervise.ClaimState
		lingers bool
		issue   string
		notice  record.Notice
	}{
		{name: "the architect's claim failed", state: supervise.StateFailed, issue: "LEGION-2", notice: childClosed},
		// The linger's end_session of the architect is an outbox row of its own, which may not have run.
		{name: "the tree lingers before its architect's end_session ran", state: supervise.StateWorking, lingers: true, issue: "LEGION-2", notice: childClosed},
		{name: "an ancestor's resting-root notice with no architect claim", issue: "LEGION-1", notice: restingRoot},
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
			id := noticeRowID(t, pool)
			logged := &syncBuffer{}
			log := slog.New(slog.NewTextHandler(logged, nil))
			publisher := &holderPublisher{}
			publisher.setAbsent(architectTopic(t, "LEGION-1"))
			dispatch := &noticeDispatch{}
			alertSink := &pubsubStandin{}
			runner := &outbox{log: log, pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup,
				dispatch: dispatch, project: "legion", now: time.Now, alerts: alertRouteTo(t, logged, alertSink), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}

			for run := range 2 {
				if err := runner.RunOnce(context.Background()); err != nil {
					t.Fatalf("run %d: %v", run, err)
				}
			}
			_, delivered := publisher.snapshot()
			posts := dispatch.postsOn(tc.issue)
			if len(delivered) != 0 || len(posts) != 1 || !strings.Contains(posts[0], string(tc.notice.Kind)+": ") || outboxRows(t, pool) != 0 {
				t.Fatalf("delivered %+v, messages on %s %q, %d rows left; want no delivery, the notice written on its issue once and the row ended",
					delivered, tc.issue, posts, outboxRows(t, pool))
			}
			if alerts := alertsKeyed(alertSink, id); alerts != 1 {
				t.Fatalf("%d alerts keyed outbox/%d, want one\nlog:\n%s", alerts, id, logged.String())
			}
		})
	}
}

// A task-stopped notice of an owner's stop_task names the architect that made the call
// (record.Notice.StoppedBy), and that architect is answered by its own call: the executor
// finishes the row without publishing when the architect the notice's issue reaches is the one
// that stopped the task, with one log line, and publishes it to that architect when it is
// another claim. The route takes the stop from any architect of the issue's tree, so the two
// differ in both directions: the root's architect stopping a child whose sub-architect runs, and
// the child's own sub-architect stopping it. The core holds the published row until Envoy's
// receipt that a session took it.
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
				project: "legion", now: time.Now, alerts: noTopicAlerts(t, quietLogger()), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}

			if err := runner.RunOnce(context.Background()); err != nil {
				t.Fatalf("run the notice: %v", err)
			}
			_, delivered := publisher.snapshot()
			sessionsTakeDelivered(t, runner, delivered, time.Now())
			if got := deliveredKinds(t, delivered); !slices.Equal(got, tc.want) || outboxRows(t, pool) != 0 {
				t.Fatalf("delivered %v with %d rows left, want %v and the row finished", got, outboxRows(t, pool), tc.want)
			}
			if tc.want == nil && !strings.Contains(logged.String(), "its architect stopped the task itself") {
				t.Fatalf("log %q, want the line that the row finished because its architect stopped the task itself", logged.String())
			}
		})
	}
}

// A root architect whose session the daemon ended outside a linger comes back when a start of it or
// the operator's task (`legion claims deliver`) launches it, so its notices are held for it, not
// finished: the core publishes the notice for Envoy to keep for the architect's next session, and
// the row waits until Envoy's receipt that the session the kept copy reached took it. Nothing is
// written on its issue. The fence is per architect, so the held rows hold no other architect's
// notices.
func TestANoticeForARootWhoseSessionEndedIsHeldUntilItHoldsItsRoleAgain(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, false)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaim(t, sup, "LEGION-1", supervise.StateQueued)
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-2", record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: "no pull request"}, time.Now()))
	id := noticeRowID(t, pool)
	logged := &syncBuffer{}
	log := slog.New(slog.NewTextHandler(logged, nil))
	clock := time.Now()
	publisher := &holderPublisher{}
	publisher.setAbsent(architectTopic(t, "LEGION-1"))
	dispatch := &noticeDispatch{}
	alertSink := &pubsubStandin{}
	runner := &outbox{log: log, pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup,
		dispatch: dispatch, project: "legion", now: func() time.Time { return clock }, alerts: alertRouteTo(t, logged, alertSink), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return clock }}

	for tick := range 2 {
		if err := runner.RunOnce(context.Background()); err != nil {
			t.Fatalf("tick %d: %v", tick, err)
		}
		clock = clock.Add(2 * time.Minute)
	}
	kept := publisher.keptCopies()
	if _, delivered := publisher.snapshot(); len(delivered) != 0 || len(kept) != 1 || kept[0].topic != architectTopic(t, "LEGION-1") || outboxRows(t, pool) != 1 {
		t.Fatalf("while the root's topic has no holder: delivered %+v, kept %+v, %d rows; want the notice kept for the root's next session and the row held",
			delivered, kept, outboxRows(t, pool))
	}
	if posts := dispatch.postsOn("LEGION-2"); len(posts) != 0 {
		t.Fatalf("messages on LEGION-2 %q while the root's notice is kept for it, want none", posts)
	}
	publisher.setAbsent()
	sessionsTakeDelivered(t, runner, kept, clock)
	if posts, alerts := dispatch.postsOn("LEGION-2"), alertsKeyed(alertSink, id); outboxRows(t, pool) != 0 || len(posts) != 0 || alerts != 0 {
		t.Fatalf("after the root's next session took the kept notice: %d rows, messages on LEGION-2 %q, %d alerts; want the row ended with no message and no alert",
			outboxRows(t, pool), posts, alerts)
	}
}

// A notice held for the architect of a tree root whose session has ended — its own exit, a stop,
// or the daemon's end, each of which leaves the claim queued with its session kept — starts it
// again, as a message to it does (workflow's sessionWake): the notice's attempt queues one start
// of the architect, of a role message's kind naming its role topic, and the notice waits for the
// woken session. Another attempt while that start is queued queues no second one. The controls
// start nothing: a root moved to backlog, out of the workflow, and a tree that lingers, whose
// notice the core writes on its issue with one alert, since the architect cannot take it there;
// and a root that never launched, which records no session, whose notice waits.
func TestANoticeForARootArchitectWhoseSessionEndedStartsIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		session string
		status  string
		lingers bool
		// starts is whether the notice starts the architect, and rows how many rows the outbox
		// holds after its attempt: the notice, and the start where one is queued. posted is whether
		// the core wrote the notice on its issue.
		starts bool
		rows   int
		posted bool
	}{
		{name: "its session ended", session: "ses-root", starts: true, rows: 2},
		{name: "control: the root moved to backlog", session: "ses-root", status: "backlog", posted: true},
		{name: "control: an architect that never launched", rows: 1},
		{name: "control: its tree lingers", session: "ses-root", lingers: true, posted: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			noticeTree(t, pool, records, tc.lingers)
			if tc.status != "" {
				root := readIssue(t, pool, "LEGION-1")
				root.Status = tc.status
				putOutboxIssue(t, pool, records, *root)
			}
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			token := mustClaimToken(t, "LEGION-1", claim.RoleArchitect)
			if _, _, err := createPinnedForTest(t, sup, context.Background(), supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-1", Issue: "LEGION-1",
				Role: claim.RoleArchitect, State: supervise.StateQueued, Session: tc.session}, ""); err != nil {
				t.Fatalf("create the root architect's claim: %v", err)
			}
			enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-2", record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: "no pull request"}, time.Now()))
			publisher := &holderPublisher{}
			publisher.setAbsent(architectTopic(t, "LEGION-1"))
			board := &noticeDispatch{}
			runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup, dispatch: board,
				project: "legion", now: time.Now, alerts: noTopicAlerts(t, quietLogger()), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}

			if err := runner.RunOnce(context.Background()); err != nil {
				t.Fatalf("run the notice: %v", err)
			}
			starts := architectStartsOf(t, pool, "LEGION-1")
			if _, delivered := publisher.snapshot(); len(delivered) != 0 || outboxRows(t, pool) != tc.rows {
				t.Fatalf("after the notice's attempt: delivered %+v, %d rows, starts %+v; want none delivered and %d rows", delivered, outboxRows(t, pool), starts, tc.rows)
			}
			if posts := board.postsOn("LEGION-2"); (len(posts) == 1) != tc.posted || len(posts) > 1 {
				t.Fatalf("messages on LEGION-2 = %q, want one: %v", posts, tc.posted)
			}
			if !tc.starts {
				if len(starts) != 0 {
					t.Fatalf("starts of the root architect = %+v, want none", starts)
				}
				return
			}
			want := workflow.SessionWakeRow(*readIssue(t, pool, "LEGION-1"), pods.WakeRoleMessage, string(token))
			if len(starts) != 1 || starts[0].WakeKind != want.WakeKind || starts[0].WakeDetail != want.WakeDetail || starts[0].Task != want.Task || starts[0].Phase != "" {
				t.Fatalf("starts of the root architect = %+v, want one start of a role message's kind naming %s with the wake's task", starts, token)
			}
			// The start already queued stands: the attempt queues none and waits for it.
			if err := runner.startSessionEnded(context.Background(), token, "the notice's next attempt"); !errors.Is(err, wait.ErrWaiting) {
				t.Fatalf("the notice's next attempt = %v, want a wait for the start already queued", err)
			}
			if again := architectStartsOf(t, pool, "LEGION-1"); len(again) != 1 {
				t.Fatalf("starts of the root architect after another attempt while the start is queued = %+v, want the first alone", again)
			}
		})
	}
}

// architectStartsOf is every queued start of issue's architect, oldest first.
func architectStartsOf(t *testing.T, pool *store.Pool, issue string) []record.SuperviseRequest {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select payload from outbox where issue = $1 and kind = 'supervise'
		and payload->>'op' = 'start' and payload->>'role' = 'architect' order by id`, issue)
	if err != nil {
		t.Fatalf("read the architect starts of %s: %v", issue, err)
	}
	defer rows.Close()
	var starts []record.SuperviseRequest
	for rows.Next() {
		var payload []byte
		var start record.SuperviseRequest
		if err := rows.Scan(&payload); err != nil {
			t.Fatalf("scan an architect start of %s: %v", issue, err)
		}
		if err := json.Unmarshal(payload, &start); err != nil {
			t.Fatalf("decode an architect start of %s: %v", issue, err)
		}
		starts = append(starts, start)
	}
	return starts
}

// exitedRootArchitect creates LEGION-1's architect claim, launches it, has its agent register as
// the session ses-root and say it is ready, and then report its own exit, as pi-legion reports it:
// a tree root's architect's exit ends its session and leaves its claim queued with that session
// kept (supervise's exit). It fails the test unless the claim stands so, and answers its token.
func exitedRootArchitect(t *testing.T, sup *supervisor) claim.Token {
	t.Helper()
	ctx := context.Background()
	token := architectClaim(t, sup, "LEGION-1", supervise.StateQueued)
	machine, found := sup.Machine(token)
	if !found {
		t.Fatalf("no machine supervises %s", token)
	}
	sup.deps.Conns.(*fake.Conns).Register(token, fake.NewConn())
	if err := machine.Handle(ctx, supervise.RequestSpawn{Claim: token}); err != nil {
		t.Fatalf("spawn the root architect: %v", err)
	}
	generation := machine.Claim().Generation
	for _, ev := range []supervise.Event{
		supervise.StreamHello{Claim: token, Generation: generation},
		supervise.RequestRegister{Claim: token, Generation: generation, Session: "ses-root", SessionFile: "/tmp/root.jsonl"},
		supervise.RequestReady{Claim: token, Generation: generation, Session: "ses-root"},
		supervise.RequestExit{Claim: token, Generation: generation, Session: "ses-root", Reason: "the agent ended its session"},
	} {
		if err := machine.Handle(ctx, ev); err != nil {
			t.Fatalf("handle %T: %v", ev, err)
		}
	}
	machine.Wait()
	if held := machine.View(); held.State != supervise.StateQueued || held.Session != "ses-root" || held.Locator != nil {
		t.Fatalf("premise: the root architect after its exit is %s on session %q with process %+v; want it queued on its session ses-root with no process",
			held.State, held.Session, held.Locator)
	}
	return token
}

// A notice for a tree root's architect whose own exit ended its session starts it again, as a
// message to it does (workflow's sessionWake): the exit leaves the claim queued with its session
// kept (supervise's exit), and the notice core reads such a claim as one Legion can start
// (roleHolder), so the notice's attempt queues one start of the architect in that session
// (startSessionEnded, workflow.SessionWakeRow), publishes the notice and asks Envoy to keep it for
// the root's next session. The notice is that session's once Envoy's receipt says it took it.
// While a project's pause stands, the outbox holds the notice's row itself for the resume
// (record's pauseHolds), so the core does not run it: nothing starts the architect and nothing is
// published. A root whose tree lingers, and one whose issue has left the workflow, cannot take the
// notice, so the core writes it on its issue at once with one alert and starts nothing. While a
// start of the architect is already queued, the attempt queues no second one and the notice waits
// for that start.
//
// The control: with startSessionEnded taken away from the core's start, the notice of a root whose
// own exit ended its session is kept, no start is queued, and the rows that want the start fail.
func TestANoticeForARootArchitectWhoseOwnExitEndedItsSessionStartsIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name            string
		paused, lingers bool
		// leftWorkflow is whether the root has left the workflow by its status while its tree does
		// not linger.
		leftWorkflow bool
		// startQueued is whether a start of the architect is queued before the notice's attempt.
		startQueued bool
		// starts is whether the notice's attempt queues the architect's start, rows how many rows
		// the outbox holds after it, and posted whether the core wrote the notice on its issue.
		starts bool
		rows   int
		posted bool
	}{
		{name: "its own exit", starts: true, rows: 2},
		{name: "its own exit while the project is paused", paused: true, rows: 1},
		{name: "its own exit in a lingering tree", lingers: true, posted: true},
		{name: "its own exit after the issue left the workflow", leftWorkflow: true, posted: true},
		{name: "its own exit while a start of the architect is queued", startQueued: true, rows: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			root := noticeTree(t, pool, records, tc.lingers)
			if tc.leftWorkflow {
				root.Status = "backlog"
				putOutboxIssue(t, pool, records, root)
			}
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			token := exitedRootArchitect(t, sup)
			if tc.paused {
				// A pause stands in the store, which the notice core reads, and in the supervisor's
				// gate, which a start reads, as a project's pause writes both.
				sup.deps.Paused = func() (int64, bool) { return 7, true }
				if _, err := pool.Exec(context.Background(), `insert into project_pauses (project, began_at, by_kind, reason)
					values ('LEGION', now() - interval '1 minute', 'operator', 'the operator pauses the project')`); err != nil {
					t.Fatalf("record the project's pause: %v", err)
				}
			}
			if tc.startQueued {
				// The admission start of the architect, due an hour on: no attempt here runs it.
				enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-1", record.SuperviseRequest{Op: "start", Tree: "LEGION-1",
					Role: claim.RoleArchitect, Generation: 1, Task: "Your admission start."}, time.Now().Add(time.Hour)))
			}
			enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-2", record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: "no pull request"}, time.Now()))
			clock := time.Now()
			board := &postingDispatch{t: t}
			alerts := &pubsubStandin{}
			var alertLog bytes.Buffer
			publisher := &holderPublisher{keeps: true}
			publisher.setAbsent(architectTopic(t, "LEGION-1"))
			runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup,
				project: "legion", now: func() time.Time { return clock }, dispatch: board, alerts: alertRouteTo(t, &alertLog, alerts),
				owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return clock }}

			if err := runner.RunOnce(context.Background()); err != nil {
				t.Fatalf("run the notice: %v", err)
			}
			starts := architectStartsOf(t, pool, "LEGION-1")
			if _, delivered := publisher.snapshot(); len(delivered) != 0 || outboxRows(t, pool) != tc.rows {
				t.Fatalf("after the notice's attempt: delivered %+v, %d rows, starts %+v; want none delivered and %d rows",
					delivered, outboxRows(t, pool), starts, tc.rows)
			}
			_, acceptedAlerts := alerts.state()
			posted := 0
			if tc.posted {
				posted = 1
			}
			if board.postsTo("LEGION-2") != posted || len(acceptedAlerts) != posted {
				t.Fatalf("fallback posted %d messages and %d alerts; want %d of each", board.postsTo("LEGION-2"), len(acceptedAlerts), posted)
			}
			switch {
			case tc.startQueued:
				if len(starts) != 1 || starts[0].Task != "Your admission start." {
					t.Fatalf("starts of the root architect = %+v, want the one start already queued: the notice queues no second one", starts)
				}
				return
			case !tc.starts:
				if len(starts) != 0 {
					t.Fatalf("starts of the root architect = %+v, want none", starts)
				}
				return
			}
			want := workflow.SessionWakeRow(*readIssue(t, pool, "LEGION-1"), pods.WakeRoleMessage, string(token))
			if len(starts) != 1 || starts[0].WakeKind != want.WakeKind || starts[0].WakeDetail != want.WakeDetail || starts[0].Task != want.Task || starts[0].Phase != "" {
				t.Fatalf("starts of the root architect = %+v, want one start of a role message's kind naming %s with the wake's task", starts, token)
			}
			// The start runs, its lane deletes the row it finished, and the woken session holds its
			// role.
			if _, err := pool.Exec(context.Background(), "delete from outbox where kind = $1", string(record.OutboxKindSupervise)); err != nil {
				t.Fatalf("finish the start: %v", err)
			}
			if kept := publisher.keptCopies(); fmt.Sprint(deliveredKinds(t, kept)) != "[pull-request-missing to LEGION-1]" || outboxRows(t, pool) != 1 {
				t.Fatalf("after the resume: kept %v, %d rows; want the notice kept for the root's next session and its row held", deliveredKinds(t, kept), outboxRows(t, pool))
			}
			publisher.setAbsent()
			sessionsTakeDelivered(t, runner, publisher.keptCopies(), clock)
			if got := outboxRows(t, pool); got != 0 {
				t.Fatalf("after Envoy's take, %d rows left; want none", got)
			}
		})
	}
}

// An earlier notice's architect is found as its own kind routes it: a child's close starts at the
// parent, so it goes to the root architect though the closed child has a running sub-architect of
// its own.
//
// Under the core no notice waits on another: each is published at once and asks Envoy to keep it
// for the root's next session (the kept answer), so the close and the later notice are both kept,
// in the order they were raised, which is the order the root's next session reads them in. Envoy's
// receipt that the session took each ends its row.
func TestAChildCloseAndALaterNoticeAreBothKeptForTheRootInTheirOrder(t *testing.T) {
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
		now: func() time.Time { return clock }, alerts: noTopicAlerts(t, quietLogger()), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return clock }}
	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("run the close: %v", err)
	}
	clock = clock.Add(20 * time.Second)
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-1", record.Notice{Kind: "design-approved", Version: 3}, clock))
	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("run the later notice: %v", err)
	}
	kept := publisher.keptCopies()
	if _, delivered := publisher.snapshot(); len(delivered) != 0 || fmt.Sprint(deliveredKinds(t, kept)) != "[child-closed to LEGION-1 design-approved to LEGION-1]" || outboxRows(t, pool) != 2 {
		t.Fatalf("delivered %v, kept %v, %d rows; want nothing delivered, the close then the later notice kept for the root's next session, both rows held",
			deliveredKinds(t, delivered), deliveredKinds(t, kept), outboxRows(t, pool))
	}
	sessionsTakeDelivered(t, runner, kept, clock)
	if rows := outboxRows(t, pool); rows != 0 {
		t.Fatalf("%d rows left after Envoy's receipts of the kept copies, want none", rows)
	}
}

// reparent records a Dispatch re-parent of LEGION-2 as admission does: its parent changes and its
// tree does not.
func reparent(t *testing.T, pool *store.Pool, records record.Store, parent string) {
	t.Helper()
	root := "LEGION-1"
	putOutboxIssue(t, pool, records, record.Issue{Key: "LEGION-2", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: root, Parent: &parent, Title: "Child", Phase: phase.Planning, Generation: 1, Status: "in_progress"})
}

// A child re-parented under an issue the workflow has not recorded stays in its tree: its notice
// goes to its own architect while that holds its role, else to the tree's root architect (the
// child has none here), and neither it nor the tree's other notices wait on the unrecorded parent.
// The root's own notice and a grandchild's, to the grandchild's running sub-architect, are
// delivered on the same tick. The core holds each delivered notice until Envoy's receipt, which
// ends the rows.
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
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup, project: "legion", now: time.Now,
		alerts: noTopicAlerts(t, quietLogger()), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("run: %v", err)
	}
	sessionsTakeDelivered(t, runner, deliveredBy(publisher), time.Now())
	if _, delivered := publisher.snapshot(); fmt.Sprint(deliveredKinds(t, delivered)) != "[phase-finished to LEGION-1 design-approved to LEGION-1 phase-finished to LEGION-3]" || outboxRows(t, pool) != 0 {
		t.Fatalf("delivered %v with %d rows left, want the re-parented child's and the root's notices to the root, the grandchild's to its sub-architect, none left",
			deliveredKinds(t, delivered), outboxRows(t, pool))
	}
}

// A child re-parented under another tree's root stays in its own tree: its notices go to its own
// architect while that holds its role, else, as its close does, to its own tree's root architect;
// none goes to the other tree's. The rows end at Envoy's receipts of the delivered notices.
func TestANoticeOfAChildReparentedUnderAnotherTreeStaysWithItsOwnTree(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, false)
	putOutboxIssue(t, pool, records, record.Issue{Key: "LEGION-50", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-50", Title: "Other root", Phase: phase.Implementing, Generation: 1, Status: "in_progress"})
	reparent(t, pool, records, "LEGION-50")
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaim(t, sup, "LEGION-1", supervise.StateWorking)
	architectClaim(t, sup, "LEGION-50", supervise.StateWorking)
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-2", record.Notice{Kind: "phase-finished", Role: claim.RolePlanner, Phase: phase.Planning}, time.Now()))
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-2", record.Notice{Kind: "child-closed", Role: claim.RoleArchitect, Reason: "LEGION-2 is done"}, time.Now()))
	publisher := &holderPublisher{}
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup, project: "legion", now: time.Now,
		alerts: noTopicAlerts(t, quietLogger()), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("run: %v", err)
	}
	sessionsTakeDelivered(t, runner, deliveredBy(publisher), time.Now())
	if _, delivered := publisher.snapshot(); fmt.Sprint(deliveredKinds(t, delivered)) != "[phase-finished to LEGION-1 child-closed to LEGION-1]" || outboxRows(t, pool) != 0 {
		t.Fatalf("delivered %v with %d rows left, want both notices to LEGION-1's architect", deliveredKinds(t, delivered), outboxRows(t, pool))
	}
}

// A notice whose architect cannot be resolved from the record (here an issue whose key makes no
// claim token) holds back no later notice of its tree.
//
// The unroutable row has no issue page, so its first attempt sends one alert without
// calling Dispatch. The root's notice still goes to its architect and ends at Envoy's receipt.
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
	// The unroutable row is written first but falls due after the root's notice, so the root's
	// notice meets it as an earlier notice of the tree.
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-4x", record.Notice{Kind: "phase-finished", Role: claim.RolePlanner, Phase: phase.Planning}, clock.Add(time.Minute)))
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-1", record.Notice{Kind: "design-approved", Version: 2}, clock))
	var unroutable int64
	if err := pool.QueryRow(context.Background(), `select id from outbox where issue = 'LEGION-4x'`).Scan(&unroutable); err != nil {
		t.Fatalf("read the unroutable row: %v", err)
	}
	logged := &syncBuffer{}
	log := slog.New(slog.NewTextHandler(logged, nil))
	publisher := &holderPublisher{}
	board := &issueOnlyNoticeBoard{refusingNoticeBoard: refusingNoticeBoard{postingDispatch: postingDispatch{t: t}}}
	alertSink := &pubsubStandin{}
	runner := &outbox{log: log, pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup,
		dispatch: board, project: "legion", now: func() time.Time { return clock }, alerts: alertRouteTo(t, logged, alertSink), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return clock }}
	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("first run: %v", err)
	}
	_, delivered := publisher.snapshot()
	sessionsTakeDelivered(t, runner, delivered, clock)
	if fmt.Sprint(deliveredKinds(t, delivered)) != "[design-approved to LEGION-1]" || outboxRows(t, pool) != 1 {
		t.Fatalf("delivered %v with %d rows left, want the root's notice delivered past the unroutable one", deliveredKinds(t, delivered), outboxRows(t, pool))
	}
	clock = clock.Add(2 * time.Minute)
	for run := range 2 {
		if err := runner.RunOnce(context.Background()); err != nil {
			t.Fatalf("run %d after the unroutable row fell due: %v", run, err)
		}
		if rows := outboxRows(t, pool); rows != 0 {
			t.Fatalf("run %d after the unroutable row fell due: %d rows left, want none", run, rows)
		}
	}
	text := logged.String()
	if board.projectCalls != 0 || board.postsTo(root) != 0 ||
		strings.Count(text, `level=WARN msg="outbox notice raised to no role: it has no architect"`) != 1 ||
		!strings.Contains(text, "issue=LEGION-4x") ||
		strings.Count(text, `msg="outbox notice of the project has no issue page; its alert is its one record"`) != 1 {
		t.Fatalf("%d calls to the malformed key and %d posts to the root, log %q; want only one alert for LEGION-4x",
			board.projectCalls, board.postsTo(root), text)
	}
	if alerts := alertsKeyed(alertSink, unroutable); alerts != 1 {
		t.Fatalf("%d alerts keyed outbox/%d, want one\nlog:\n%s", alerts, unroutable, logged.String())
	}
}

// A child moved under a child of another tree, whose own sub-architect runs, still belongs to its
// own tree: the tree's issues are read by tree, so the other tree's issues are no parents of it, and
// its notice goes to its own tree's owner. The row ends at Envoy's receipt of the delivered notice.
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
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup, project: "legion", now: time.Now,
		alerts: noTopicAlerts(t, quietLogger()), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("run: %v", err)
	}
	want := architectTopic(t, "LEGION-1")
	sessionsTakeDelivered(t, runner, deliveredBy(publisher), time.Now())
	if _, delivered := publisher.snapshot(); len(delivered) != 1 || delivered[0].topic != want || outboxRows(t, pool) != 0 {
		t.Fatalf("delivered %+v with %d rows left, want the one notice to %s", delivered, outboxRows(t, pool), want)
	}
}

// A notice of a tree whose root is not recorded has no architect to go to, and it does not wait on a
// root that cannot be read.
//
// Under the core such a row is raised to no role, so it is written on its issue page with one alert
// on its first attempt, with one WARN line.
func TestANoticeOfATreeWhoseRootIsNotRecordedFinishesUndelivered(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	root := "LEGION-1"
	putOutboxIssue(t, pool, records, record.Issue{Key: "LEGION-2", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: root, Parent: &root, Title: "Child", Phase: phase.Planning, Generation: 1, Status: "in_progress"})
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-2", record.Notice{Kind: "phase-finished", Role: claim.RolePlanner, Phase: phase.Planning}, time.Now()))
	id := noticeRowID(t, pool)
	logged := &syncBuffer{}
	log := slog.New(slog.NewTextHandler(logged, nil))
	publisher := &holderPublisher{}
	publisher.setAbsent(architectTopic(t, root))
	dispatch := &noticeDispatch{}
	alertSink := &pubsubStandin{}
	runner := &outbox{log: log, pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup,
		dispatch: dispatch, project: "legion", now: time.Now, alerts: alertRouteTo(t, logged, alertSink), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	for run := range 2 {
		if err := runner.RunOnce(context.Background()); err != nil {
			t.Fatalf("run %d: %v", run, err)
		}
	}
	posts := dispatch.postsOn("LEGION-2")
	if _, delivered := publisher.snapshot(); len(delivered) != 0 || outboxRows(t, pool) != 0 || len(posts) != 1 || !strings.Contains(posts[0], "phase-finished: ") ||
		strings.Count(logged.String(), `level=WARN msg="outbox notice raised to no role: it has no architect"`) != 1 {
		t.Fatalf("delivered %+v with %d rows left, messages on LEGION-2 %q, log %q; want the notice written on its issue once with one WARN line",
			delivered, outboxRows(t, pool), posts, logged.String())
	}
	if alerts := alertsKeyed(alertSink, id); alerts != 1 {
		t.Fatalf("%d alerts keyed outbox/%d, want one\nlog:\n%s", alerts, id, logged.String())
	}
}

// A newer ready of an architect drops every catch-up the outbox holds for that architect's issue
// (DropCatchUps), a row the runner has already leased included. The runner executes a leased row
// from memory, so the notice executor reads the row under its lease in the tree's snapshot and
// publishes nothing when the row is gone: the architect is told the fresh catch-up alone, not the
// dropped one first. The fresh catch-up's row ends at Envoy's receipt of its publish.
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
		project: "legion", now: func() time.Time { return clock }, alerts: noTopicAlerts(t, quietLogger()), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return clock }}

	if err := runner.execute(ctx, leased); err != nil {
		t.Fatalf("execute the leased first catch-up: %v", err)
	}
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatalf("run the outbox: %v", err)
	}
	_, delivered := publisher.snapshot()
	sessionsTakeDelivered(t, runner, delivered, clock)
	// The delivery states the tree again, its reason with it (deliverNotice), so each catch-up is
	// told apart by the generation it was written for, which the row keeps.
	var got []string
	for _, published := range delivered {
		got = append(got, fmt.Sprintf("generation %d", published.payload.(record.Notice).CatchUp.Generation))
	}
	if fmt.Sprint(got) != "[generation 2]" || outboxRows(t, pool) != 0 {
		t.Fatalf("delivered %v with %d rows left; want the second catch-up alone", got, outboxRows(t, pool))
	}
}

// ranPastItsLeaseLine is the lane's one line for a run that settles after the last lease it
// committed (runRow).
const ranPastItsLeaseLine = "outbox row ran past its lease; its finish or retry fences on the token, and a drop of its issue's catch-ups keeps a catch-up naming kept decisions while its claim stands"

// lapsingAsk is the kept decision a lapsingCatchUp names.
const lapsingAsk = "dispatch://LEGION-1/ask/ask-1"

// lapsingCatchUp is a root's catch-up that names one kept decision, with the tree it states and
// the architect claim it goes to, run by an outbox whose clock the test holds (heldClock): no timer
// of the clock fires unless the test fires it, so a run's lease renewal never ticks, and advance
// moves the time every claim, drop and settle reads, so the lease a claim wrote lapses while the
// run goes on. The runner logs to logs and publishes to publisher.
type lapsingCatchUp struct {
	pool      *store.Pool
	records   record.Store
	clock     *heldClock
	publisher *hookPublisher
	logs      *testlog.Buffer
	runner    *outbox
	// row is the catch-up as its lane lists it.
	row record.OutboxRow
}

// newLapsingCatchUp builds the tree, the architect claim and the kept decision as
// TestAReadyLeavesTheCatchUpThatIsPublishingWhatItNamed does, and queues the catch-up of launch 1
// that names and claims the decision.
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
			notices: publisher, supervisor: sup, project: "legion", now: clock.Now, clock: clock, alerts: noTopicAlerts(t, quietLogger()), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: clock.Now}}
}

// drop is the architect's next ready while the catch-up's claim stands past its lease: the clock
// moves on by more than outboxLease from the claim, past the lease the claim wrote, and the ready
// queues the catch-up of launch at that moment (workflow.QueueCatchUp), which first drops the
// root's queued catch-ups (DropCatchUps). It answers an error rather than failing the test, so it
// can run inside the run, and it answers one when the catch-up holds no claim whose lease has
// lapsed by then, since the drop would then not meet a run past its lease.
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

// runDue runs every row of the outbox due at the clock's time (RunOnce), as the lanes and the
// sweep would, and then applies Envoy's receipt of each catch-up the listener delivered
// (sessionsTakeDelivered): the notice core holds a delivered catch-up until that receipt, and its
// row's end is what settles the telling (settleTold).
func (l *lapsingCatchUp) runDue(t *testing.T) {
	t.Helper()
	if err := l.runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("run the outbox's due rows: %v", err)
	}
	sessionsTakeDelivered(t, l.runner, l.publisher.published(), l.clock.Now())
}

// toldOnce fails t unless the kept decision was named by exactly one published catch-up, nothing
// is left kept, and the outbox holds no row, every due row having run. The count is read first:
// a decision told twice is the fault these tests stand against.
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

// loggedTheRunPastItsLease fails t unless the lane logged once, at Warn, that the catch-up's run
// settled after its lease, naming the row, its kind, its issue, the lease and the moment it ended.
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

// toldMarkHook is the record store with one operation run inside the mark that records a catch-up's
// telling (record.KeptToldSource, the outbox's toldKept): the publish has delivered, and the mark
// is not yet written. The hook runs once, on a transaction of its own, before the first such mark
// is written; the mark is then written as the store writes it.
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

// A lane runs the row it claimed to its settle whatever its lease says: nothing cancels a row
// mid-effect, and the renewal that keeps the lease live can be held back (a database it cannot
// reach, a process the scheduler stalls). A catch-up that names a kept decision and outlives its
// lease that way still tells the decision once. A drop of the root's catch-ups past the lapse (the
// architect's next ready, workflow.QueueCatchUp) keeps the row while its claim stands, so the
// fresh catch-up the drop's transaction writes names nothing of it, whether the drop comes after
// the run read its row and before its publish, or after the publish and before the mark of the
// telling commits (toldKept). The lane logs such a run once, at Warn, when it settles past its
// lease. A run that stops mid-row before its publish, as a daemon that stops leaves it, leaves its
// claim to lapse: the sweep after the lapse runs the rows, and the decision is still told once.
// The clock is held (heldClock), so no renewal ticks, and the drop moves it past the claim's lease.
func TestAKeptDecisionIsToldOnceWhenACatchUpOutlivesItsLease(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	t.Run("a drop after the read and before the publish", func(t *testing.T) {
		l := newLapsingCatchUp(t)
		// The hook runs inside the publish, after the run read its row under its claim (stillOwed)
		// and found nothing newer (catchUpSuperseded).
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
		originalKey := rowKey(t, l.pool, l.row.ID)
		marks := &toldMarkHook{Store: l.records, hook: func() error { return l.drop(2) }}
		l.runner.records = marks
		if err := l.runner.runRow(ctx, l.row); err != nil {
			t.Fatalf("run the catch-up on its lane: %v", err)
		}
		l.runDue(t)
		marks.ranHook(t)
		// The told-mark hook queued the successor during RunOnce's fixed due-row
		// snapshot. The original must be finished; only that new row needs a pass.
		successors := catchUpRows(t, l.pool, "LEGION-1")
		if len(successors) != 1 || successors[0].ID == l.row.ID {
			t.Fatalf("after the original's take: catch-up rows %+v, want only the successor of row %d", successors, l.row.ID)
		}
		if sent := l.publisher.published(); len(sent) != 1 || sent[0].key != originalKey {
			t.Fatalf("before running the successor: published %+v, want the original catch-up alone", sent)
		}
		successorKey := rowKey(t, l.pool, successors[0].ID)
		l.runDue(t)
		if sent := l.publisher.published(); len(sent) != 2 || sent[1].key != successorKey {
			t.Fatalf("after taking the successor: published %+v, want the original and successor %d once each", sent, successors[0].ID)
		}
		l.toldOnce(t)
		l.loggedTheRunPastItsLease(t)
	})
	t.Run("a run that stops mid-row before its publish", func(t *testing.T) {
		l := newLapsingCatchUp(t)
		// The lane's claim, as runRow takes it, and then nothing: the daemon stopped mid-row.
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
		// The sweep after the lapse runs every due row.
		l.runDue(t)
		l.toldOnce(t)
	})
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
