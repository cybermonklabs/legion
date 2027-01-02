package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/listenerwire"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workspace"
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

func (p *holderPublisher) Publish(_ context.Context, topic, message string, payload any, key string) (notify.Published, error) {
	published := outboxPublish{topic: topic, message: message, key: key, payload: unmarked(payload)}
	_, err := p.answer(&published)
	return notify.Published{Holder: published.holder}, err
}

func (p *holderPublisher) PublishKept(_ context.Context, topic, message string, payload any, key string) (notify.Published, error) {
	published := outboxPublish{topic: topic, message: message, key: key, payload: unmarked(payload), keep: true}
	kept, err := p.answer(&published)
	return notify.Published{Holder: published.holder, Kept: kept}, err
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

// statingListener answers as holderPublisher does, and refuses a message that no holder takes as the listener does:
// a notify client reads the 404 of a listener whose event_id is what states gives for the request.
type statingListener struct {
	*holderPublisher
	origin  string
	states  func(listenerwire.PublishRequest) string
	refuser *notify.HTTPPublisher
	saidMu  sync.Mutex
	said    []string
	reached []string
}

func newStatingListener(t *testing.T, origin string, states func(listenerwire.PublishRequest) string) *statingListener {
	t.Helper()
	listener := &statingListener{holderPublisher: &holderPublisher{}, origin: origin, states: states}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var sent listenerwire.PublishRequest
		if err := json.NewDecoder(r.Body).Decode(&sent); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		stated := listener.states(sent)
		listener.saidMu.Lock()
		listener.said = append(listener.said, stated)
		listener.saidMu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(listenerwire.RoleRefusal{Error: "no holder for role " + strings.TrimPrefix(sent.Topic, notify.RoleTopicPrefix),
			Reason: "unclaimed", EventID: stated})
	}))
	t.Cleanup(server.Close)
	listener.refuser = notify.New(server.URL, "")
	return listener
}

func (l *statingListener) NoticeOrigin() string { return l.origin }

func (l *statingListener) Publish(ctx context.Context, topic, message string, payload any, key string) (notify.Published, error) {
	taken, err := l.holderPublisher.Publish(ctx, topic, message, payload, key)
	if errors.Is(err, notify.ErrNoHolder) {
		return l.refuser.Publish(ctx, topic, message, payload, key)
	}
	if err == nil {
		body, err := json.Marshal(payload)
		if err != nil {
			return notify.Published{}, err
		}
		l.saidMu.Lock()
		l.reached = append(l.reached, listenerwire.DaemonNoticeEventID(l.origin, topic, key, message, string(body)))
		l.saidMu.Unlock()
	}
	return taken, err
}

func (l *statingListener) statements() []string {
	l.saidMu.Lock()
	defer l.saidMu.Unlock()
	return slices.Clone(l.said)
}

func (l *statingListener) received() []string {
	l.saidMu.Lock()
	defer l.saidMu.Unlock()
	return slices.Clone(l.reached)
}

const statingDaemon = "legion-daemon:LEGION"

func statesTheDaemonsID(sent listenerwire.PublishRequest) string {
	var payload string
	if sent.Payload != nil {
		payload = *sent.Payload
	}
	return listenerwire.DaemonNoticeEventID(statingDaemon, sent.Topic, sent.DedupeKey, sent.Message, payload)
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
	token := mustClaimToken(t, issue, claim.RoleArchitect)
	if _, _, err := createPinnedForTest(t, sup, context.Background(), supervise.Claim{
		Token: token, Project: "legion", Tree: "LEGION-1", Issue: issue, Role: claim.RoleArchitect, State: state,
	}); err != nil {
		t.Fatalf("create the architect claim of %s: %v", issue, err)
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
		session      string
		coming       bool
		owner        string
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
		{name: "a design-basis notice for a running sub-architect", issue: "LEGION-2", kind: "basis-ended", subArchitect: supervise.StateWorking, owner: "LEGION-2"},
		{name: "a design-basis notice with no sub-architect", issue: "LEGION-2", kind: "basis-ended", owner: "LEGION-1"},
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

func TestANoticeForASubArchitectWhoseSessionEndedWaitsForItsNextStart(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, false)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaim(t, sup, "LEGION-1", supervise.StateWorking)
	if _, _, err := createPinnedForTest(t, sup, context.Background(), supervise.Claim{Token: mustClaimToken(t, "LEGION-2", claim.RoleArchitect), Project: "legion",
		Tree: "LEGION-1", Issue: "LEGION-2", Role: claim.RoleArchitect, State: supervise.StateQueued, Session: "ses-sub"}); err != nil {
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
		now: func() time.Time { return clock }, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return clock }}

	for tick := range 20 {
		if err := runner.RunOnce(context.Background()); err != nil {
			t.Fatalf("tick %d: %v", tick, err)
		}
		clock = clock.Add(2 * time.Minute)
	}
	_, delivered := publisher.snapshot()
	if got := deliveredKinds(t, delivered); fmt.Sprint(got) != "[child-closed to LEGION-1 phase-finished to LEGION-1]" || outboxRows(t, pool) != 2 {
		t.Fatalf("after 20 ticks over 40 minutes: delivered %v with %d rows left, want the close and the root's notice at the root architect, "+
			"and the sub-architect's notice held beside its queued start", got, outboxRows(t, pool))
	}
}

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
		delivered   string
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
			runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup, project: "legion", now: time.Now}

			err := runner.execute(ctx, row)
			attempts, delivered := publisher.snapshot()
			if tc.delivered == "" {
				if !errors.Is(err, errNoticeWaits) || attempts != 1 || len(delivered) != 0 {
					t.Fatalf("the notice ran to %v after %d publishes, delivered %+v; want it held for the child's own architect (errNoticeWaits) after one publish to that architect's topic",
						err, attempts, delivered)
				}
				return
			}
			if err != nil || len(delivered) != 1 || delivered[0].topic != architectTopic(t, tc.delivered) || delivered[0].key != record.OutboxPublishKey(row.ID, row.CreatedAt) {
				t.Fatalf("the notice ran to %v, delivered %+v; want it published once to %s under the row's key", err, delivered, architectTopic(t, tc.delivered))
			}
		})
	}
}

func TestANoticeForAnEndedArchitectFinishesWithoutDelivery(t *testing.T) {
	t.Parallel()
	childClosed := record.Notice{Kind: "child-closed", Role: claim.RoleArchitect, Reason: "LEGION-2 is done"}
	basisEnded := record.Notice{Kind: "basis-ended", Role: claim.RoleArchitect, Version: 3, Ref: "dispatch://LEGION-208/spec",
		Reason: "The approval request of LEGION-208's spec ended. LEGION-1 no longer waits for it."}
	for _, tc := range []struct {
		name    string
		state   supervise.ClaimState
		lingers bool
		issue   string
		notice  record.Notice
	}{
		{name: "the architect's claim failed", state: supervise.StateFailed, issue: "LEGION-2", notice: childClosed},
		{name: "the tree lingers before its architect's end_session ran", state: supervise.StateWorking, lingers: true, issue: "LEGION-2", notice: childClosed},
		{name: "a basis notice with no architect claim", issue: "LEGION-1", notice: basisEnded},
		{name: "a basis notice for a failed architect", state: supervise.StateFailed, issue: "LEGION-1", notice: basisEnded},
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

func TestANoticeForARootWhoseSessionEndedIsHeldUntilItHoldsItsRoleAgain(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, false)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaim(t, sup, "LEGION-1", supervise.StateQueued)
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
		t.Fatalf("while the root's topic has no holder: delivered %+v, %d rows, log %q; want the row held, logged once", delivered, outboxRows(t, pool), logged.String())
	}
	publisher.setAbsent()
	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("run after the root holds its role again: %v", err)
	}
	if _, delivered := publisher.snapshot(); fmt.Sprint(deliveredKinds(t, delivered)) != "[pull-request-missing to LEGION-1]" || outboxRows(t, pool) != 0 {
		t.Fatalf("after the root holds its role again: delivered %v, %d rows left; want the held pull-request-missing delivered", deliveredKinds(t, delivered), outboxRows(t, pool))
	}
}

func TestANoticeForARootArchitectWhoseSessionEndedStartsIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		session string
		status  string
		lingers bool
		stopped int64
		starts  bool
		rows    int
	}{
		{name: "its session ended", session: "ses-root", starts: true, rows: 2},
		{name: "control: the root moved to backlog", session: "ses-root", status: "backlog", rows: 1},
		{name: "control: an architect that never launched", rows: 1},
		{name: "control: an architect that somebody stopped", session: "ses-root", stopped: -1, rows: 1},
		{name: "control: its tree lingers", session: "ses-root", lingers: true},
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
				Role: claim.RoleArchitect, State: supervise.StateQueued, Session: tc.session, StoppedStartRow: tc.stopped}); err != nil {
				t.Fatalf("create the root architect's claim: %v", err)
			}
			enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-2", record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: "no pull request"}, time.Now()))
			publisher := newStatingListener(t, statingDaemon, statesTheDaemonsID)
			publisher.setAbsent(architectTopic(t, "LEGION-1"))
			runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup,
				project: "legion", now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}

			if err := runner.RunOnce(context.Background()); err != nil {
				t.Fatalf("run the notice: %v", err)
			}
			starts := architectStartsOf(t, pool, "LEGION-1")
			if _, delivered := publisher.snapshot(); len(delivered) != 0 || outboxRows(t, pool) != tc.rows {
				t.Fatalf("after the notice's attempt: delivered %+v, %d rows, starts %+v; want none delivered and %d rows", delivered, outboxRows(t, pool), starts, tc.rows)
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
			carried := starts[0].Deliveries.IDs()
			if said := publisher.statements(); len(said) != 1 || said[0] == "" || !slices.Equal(carried, said) {
				t.Fatalf("the start of the root architect carries %q, and the listener's refusal stated %q; want the one id the listener stated", carried, said)
			}
			root := readIssue(t, pool, "LEGION-1")
			tree := treeSnapshot{noticeRoute: noticeRoute{project: "legion", root: *root, issues: map[string]record.Issue{root.Key: *root}}}
			if err := runner.wakeRootForNotice(context.Background(), tree, token, 0, carried[0]); err != nil {
				t.Fatalf("the notice's next attempt: %v", err)
			}
			restarted := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: record.NewStore(), notices: publisher, supervisor: sup,
				project: "legion", now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
			if err := restarted.wakeRootForNotice(context.Background(), tree, token, 0, "another-notice", carried[0]); err != nil {
				t.Fatalf("another notice's attempt after a restart: %v", err)
			}
			if err := restarted.wakeRootForNotice(context.Background(), tree, token, 0, "another-notice"); err != nil {
				t.Fatalf("the other notice's next attempt: %v", err)
			}
			again := architectStartsOf(t, pool, "LEGION-1")
			if len(again) != 1 || !slices.Equal(again[0].Deliveries.IDs(), []string{carried[0], "another-notice"}) {
				t.Fatalf("starts of the root architect after more attempts while the start is queued = %+v, want the first alone, carrying each notice once", again)
			}
		})
	}
}

func TestARootArchitectsStartNamesANoticeOnlyUnderTheIDTheListenerStates(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		origin  string
		states  func(listenerwire.PublishRequest) string
		carries bool
	}{
		{name: "a listener that states the notice's id", origin: statingDaemon, states: statesTheDaemonsID, carries: true},
		{name: "control: a listener of an earlier release states none", origin: statingDaemon, states: func(listenerwire.PublishRequest) string { return "" }},
		{name: "control: a publisher with the Envoy token has no session to check the id against", states: statesTheDaemonsID},
		{name: "control: the listener states an id the daemon does not give the attempt", origin: statingDaemon,
			states: func(listenerwire.PublishRequest) string { return "5737dc4b1f83df53a8f25a5e7a8f7a12" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			noticeTree(t, pool, records, false)
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			token := mustClaimToken(t, "LEGION-1", claim.RoleArchitect)
			if _, _, err := createPinnedForTest(t, sup, context.Background(), supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-1", Issue: "LEGION-1",
				Role: claim.RoleArchitect, State: supervise.StateQueued, Session: "ses-root"}); err != nil {
				t.Fatalf("create the root architect's claim: %v", err)
			}
			enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-2", record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: "no pull request"}, time.Now()))
			publisher := newStatingListener(t, tc.origin, tc.states)
			publisher.setAbsent(architectTopic(t, "LEGION-1"))
			runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup,
				project: "legion", now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}

			if err := runner.RunOnce(context.Background()); err != nil {
				t.Fatalf("run the notice: %v", err)
			}
			said := publisher.statements()
			starts := architectStartsOf(t, pool, "LEGION-1")
			if len(said) != 1 || len(starts) != 1 {
				t.Fatalf("the listener stated %q, and the root architect has starts %+v; want one refusal and one start", said, starts)
			}
			var want []string
			if tc.carries {
				want = said
			}
			if carried := starts[0].Deliveries.IDs(); !slices.Equal(carried, want) || slices.ContainsFunc(carried, func(id string) bool {
				return strings.HasPrefix(id, "legion-outbox:")
			}) {
				t.Fatalf("the start of the root architect carries %q, want %q and no dedupe key", carried, want)
			}
		})
	}
}

func architectStartsOf(t *testing.T, pool *store.Pool, issue string) []record.SuperviseRequest {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select id, issue, payload, deliveries from outbox where issue = $1 and kind = 'supervise'
		and payload->>'op' = 'start' and payload->>'role' = 'architect' order by id`, issue)
	if err != nil {
		t.Fatalf("read the architect starts of %s: %v", issue, err)
	}
	defer rows.Close()
	var starts []record.SuperviseRequest
	for rows.Next() {
		row := record.OutboxRow{Kind: record.OutboxKindSupervise}
		if err := rows.Scan(&row.ID, &row.Issue, &row.Payload, &row.Deliveries); err != nil {
			t.Fatalf("scan an architect start of %s: %v", issue, err)
		}
		payload, err := record.DecodeOutboxPayload(row)
		start, isStart := payload.(record.SuperviseRequest)
		if err != nil || !isStart {
			t.Fatalf("decode the architect start %d of %s: %T, %v", row.ID, issue, payload, err)
		}
		starts = append(starts, start)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the architect starts of %s: %v", issue, err)
	}
	return starts
}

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

func TestANoticeForARootArchitectWhoseOwnExitEndedItsSessionStartsIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name            string
		paused, lingers bool
		leftWorkflow    bool
		startQueued     bool
		stoppedBy       supervise.Asker
		starts          bool
		rows            int
	}{
		{name: "its own exit", starts: true, rows: 2},
		{name: "its own exit while the project is paused", paused: true, rows: 1},
		{name: "its own exit in a lingering tree", lingers: true},
		{name: "its own exit after the issue left the workflow", leftWorkflow: true, rows: 1},
		{name: "its own exit while a start of the architect is queued", startQueued: true, rows: 2},
		{name: "control: its own exit and then an operator's stop", stoppedBy: supervise.AskedByOperator},
		{name: "control: its own exit and then the controller's stop", stoppedBy: supervise.AskedByController},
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
			if tc.stoppedBy != "" {
				machine, _ := sup.Machine(token)
				if err := machine.Handle(context.Background(), supervise.RequestStop{Claim: token, By: tc.stoppedBy, Asked: true}); err != nil {
					t.Fatalf("stop the root architect as %s: %v", tc.stoppedBy, err)
				}
				machine.Wait()
				if held := machine.View(); !held.StopHolds() || held.Session != "ses-root" {
					t.Fatalf("premise: the root architect after the %s's stop is %s on session %q with stop mark %d and last start %d; want its stop to hold on ses-root",
						tc.stoppedBy, held.State, held.Session, held.StoppedStartRow, held.LastStartRow)
				}
			}
			if tc.paused {
				if _, err := pool.Exec(context.Background(), `insert into project_pauses (project, began_at, by_kind, reason)
					values ('LEGION', now() - interval '1 minute', 'operator', 'test pause')`); err != nil {
					t.Fatalf("pause the project: %v", err)
				}
			}
			if tc.startQueued {
				enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-1", record.SuperviseRequest{Op: "start", Tree: "LEGION-1",
					Role: claim.RoleArchitect, Generation: 1, Task: "Your admission start."}, time.Now().Add(time.Hour)))
			}
			enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-2", record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: "no pull request"}, time.Now()))
			clock := time.Now()
			publisher := newStatingListener(t, statingDaemon, statesTheDaemonsID)
			publisher.setAbsent(architectTopic(t, "LEGION-1"))
			runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup,
				project: "legion", now: func() time.Time { return clock }, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return clock }}

			if err := runner.RunOnce(context.Background()); err != nil {
				t.Fatalf("run the notice: %v", err)
			}
			starts := architectStartsOf(t, pool, "LEGION-1")
			if tc.stoppedBy != "" {
				if len(starts) != 0 {
					t.Fatalf("starts of the root architect after the notice's attempt with the %s's stop holding = %+v, want none", tc.stoppedBy, starts)
				}
				current := readIssue(t, pool, "LEGION-1")
				tree := treeSnapshot{noticeRoute: noticeRoute{project: "legion", root: *current, issues: map[string]record.Issue{current.Key: *current}}}
				if err := runner.wakeRootForNotice(context.Background(), tree, token, 0, "091b54116fdda1938ee1a60758dec6b5"); err != nil {
					t.Fatalf("a notice's attempt that the listener named, with the %s's stop holding: %v", tc.stoppedBy, err)
				}
				if again := architectStartsOf(t, pool, "LEGION-1"); len(again) != 0 {
					t.Fatalf("starts of the root architect after a named notice with the %s's stop holding = %+v, want none", tc.stoppedBy, again)
				}
				return
			}
			if _, delivered := publisher.snapshot(); len(delivered) != 0 || outboxRows(t, pool) != tc.rows {
				t.Fatalf("after the notice's attempt: delivered %+v, %d rows, starts %+v; want none delivered and %d rows",
					delivered, outboxRows(t, pool), starts, tc.rows)
			}
			switch {
			case tc.startQueued:
				if len(starts) != 1 || starts[0].Task != "Your admission start." || len(starts[0].Deliveries.IDs()) != 1 {
					t.Fatalf("starts of the root architect = %+v, want the one start already queued, carrying the notice: the notice queues no second one", starts)
				}
			case !tc.starts:
				if len(starts) != 0 {
					t.Fatalf("starts of the root architect = %+v, want none", starts)
				}
				return
			default:
				want := workflow.SessionWakeRow(*readIssue(t, pool, "LEGION-1"), pods.WakeRoleMessage, string(token))
				if len(starts) != 1 || starts[0].WakeKind != want.WakeKind || starts[0].WakeDetail != want.WakeDetail || starts[0].Task != want.Task || starts[0].Phase != "" {
					t.Fatalf("starts of the root architect = %+v, want one start of a role message's kind naming %s with the wake's task", starts, token)
				}
			}
			carried := starts[0].Deliveries.IDs()
			said := publisher.statements()
			if len(said) != 1 || said[0] == "" || !slices.Equal(carried, said) {
				t.Fatalf("the start of the root architect carries %q, and the listener's refusal stated %q; want the one id the listener stated", carried, said)
			}
			if _, err := pool.Exec(context.Background(), "delete from outbox where kind = $1", string(record.OutboxKindSupervise)); err != nil {
				t.Fatalf("finish the start: %v", err)
			}
			publisher.setAbsent()
			clock = clock.Add(2 * time.Minute)
			if err := runner.RunOnce(context.Background()); err != nil {
				t.Fatalf("run after the woken root holds its role: %v", err)
			}
			if _, delivered := publisher.snapshot(); fmt.Sprint(deliveredKinds(t, delivered)) != "[pull-request-missing to LEGION-1]" || outboxRows(t, pool) != 0 {
				t.Fatalf("after the woken root holds its role: delivered %v, %d rows left; want the notice delivered once", deliveredKinds(t, delivered), outboxRows(t, pool))
			} else if !strings.HasSuffix(delivered[0].key, ":r1") {
				t.Fatalf("premise: the notice reached the woken root under key %s, want the key after one refusal, ending :r1", delivered[0].key)
			} else if reached := publisher.received(); !slices.Equal(reached, carried) {
				t.Fatalf("the notice reached the woken root under key %s with IDs %v, and its start carried %v; want the same delivery",
					delivered[0].key, reached, carried)
			}
		})
	}
}

func TestANoticeCanWakeTheArchitectAgainAfterAnUnstartedRowFinishes(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool, records := isolatedOutboxPool(t), record.NewStore()
	root := noticeTree(t, pool, records, false)
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	token := exitedRootArchitect(t, sup)
	publisher := newStatingListener(t, statingDaemon, statesTheDaemonsID)
	publisher.setAbsent(architectTopic(t, root.Key))
	clock := time.Now()
	runner := &outbox{
		log: quietLogger(), pool: pool, dispatchProject: "LEGION", project: "legion",
		records: records, notices: publisher, supervisor: sup, now: func() time.Time { return clock },
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return clock },
		tokens: outboxTokens{}, stateDir: t.TempDir(),
		acts: outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/LEGION-1"}, nil
		}},
	}
	run := func() {
		t.Helper()
		if err := runner.RunOnce(ctx); err != nil {
			t.Fatal(err)
		}
	}
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-2",
		record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: "pending notice"}, clock))
	noticeID := noticeRowID(t, pool)
	run()
	stated := publisher.statements()
	starts := architectStartsOf(t, pool, root.Key)
	if len(stated) != 1 || len(starts) != 1 || !slices.Equal(starts[0].Deliveries.IDs(), stated) {
		t.Fatalf("premise: refusal stated %v and queued starts are %v, want one start carrying the notice", stated, starts)
	}
	calls := len(rt.Calls())
	switchStatus := func(status string) {
		t.Helper()
		if tag, err := pool.Exec(ctx, `update issues set status=$2 where key=$1`, root.Key, status); err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("set %s's status to %s: %v", root.Key, status, err)
		}
	}
	switchStatus("triage")
	run()
	if got := launchesSince(rt, token, calls); len(got) != 0 || len(architectStartsOf(t, pool, root.Key)) != 0 || outboxRows(t, pool) != 1 {
		t.Fatalf("the cancelled start launched %v or left a row other than the pending notice", got)
	}
	switchStatus(root.Status)
	tree := treeSnapshot{noticeRoute: noticeRoute{project: "legion", root: root, issues: map[string]record.Issue{root.Key: root}}}
	if err := runner.wakeRootForNotice(ctx, tree, token, noticeID, stated[0]); err != nil {
		t.Fatal(err)
	}
	if got := architectStartsOf(t, pool, root.Key); len(got) != 1 || !slices.Equal(got[0].Deliveries.IDs(), stated) {
		t.Fatalf("the cancelled start consumed the pending delivery: after the next wake got %v, want one start carrying %v", got, stated)
	}
	run()
	machine, _ := sup.Machine(token)
	machine.Wait()
	if got := launchesSince(rt, token, calls); len(got) != 1 || got[0].Method != "Resume" || machine.Claim().Session != "ses-root" {
		t.Fatalf("the replaced start launched %v, want one resume of ses-root", got)
	}
}

func TestANoticeAcceptedAfterListenerRollbackKeepsItsStoredEventID(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool, records := isolatedOutboxPool(t), record.NewStore()
	root := noticeTree(t, pool, records, false)
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	token := exitedRootArchitect(t, sup)
	machine, _ := sup.Machine(token)
	const child, holder = "LEGION-2", "ses-root"
	topic := architectTopic(t, root.Key)
	publisher := newStatingListener(t, statingDaemon, statesTheDaemonsID)
	publisher.setAbsent(topic)
	clock := time.Now()
	logged := &testlog.Buffer{}
	runner := &outbox{log: slog.New(slog.NewJSONHandler(logged, nil)), pool: pool, dispatchProject: "LEGION", records: records,
		notices: publisher, supervisor: sup, project: "legion", now: func() time.Time { return clock },
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return clock },
		tokens: outboxTokens{}, stateDir: t.TempDir(),
		acts: outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/LEGION-1"}, nil
		}}}

	notice := record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: "no pull request"}
	row := mustOutboxRow(t, child, notice, clock)
	abort := errors.New("roll back the notice's transaction")
	if err := store.Transact(ctx, pool, func(txCtx context.Context, tx pgx.Tx) error {
		if err := records.Enqueue(txCtx, tx, row); err != nil {
			return err
		}
		return abort
	}); !errors.Is(err, abort) {
		t.Fatalf("roll back the queued notice: %v", err)
	}
	run := func() {
		t.Helper()
		if err := runner.RunOnce(ctx); err != nil {
			t.Fatalf("run the outbox: %v", err)
		}
	}
	run()
	if attempts, stored := publisher.snapshot(); attempts != 0 || len(stored) != 0 || outboxRows(t, pool) != 0 {
		t.Fatalf("rolled-back notice left %d attempts, stored copies %v and %d outbox rows", attempts, stored, outboxRows(t, pool))
	}
	enqueueOutbox(t, pool, records, row)
	noticeID := noticeRowID(t, pool)
	run()
	starts := architectStartsOf(t, pool, root.Key)
	stated := publisher.statements()
	if len(starts) != 1 || len(stated) != 1 || stated[0] == "" || !slices.Equal(starts[0].Deliveries.IDs(), stated) {
		t.Fatalf("the listener stated %v and queued starts are %v, want one start carrying the refusal's ID", stated, starts)
	}
	calls := len(rt.Calls())
	run()
	machine.Wait()
	launches := launchesSince(rt, token, calls)
	settled := jsonLines(t, logged, "outbox start row settled with deliveries")
	startRow := machine.Claim().LastStartRow
	if len(launches) != 1 || launches[0].Method != "Resume" || machine.Claim().Session != holder ||
		len(settled) != 1 || settled[0]["row"] != float64(startRow) || fmt.Sprint(settled[0]["deliveries"]) != "["+stated[0]+"]" {
		t.Fatalf("start row %d settled as %v and launched %+v, want one resume of %s carrying %s", startRow, settled, launches, holder, stated[0])
	}

	// The earlier listener assigns a fresh ID on acceptance and returns that exact copy on a retry.
	const earlierEvent = "6e42ada475bb41d1b1d24517d5c747a6"
	var mu sync.Mutex
	held := map[string]listenerwire.Envelope{}
	earlier := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req listenerwire.PublishRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Payload == nil {
			http.Error(w, "no exact publish", http.StatusBadRequest)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		item, repeated := held[req.DedupeKey]
		if !repeated {
			item = listenerwire.Envelope{EventID: earlierEvent, Source: "agent", SourceSession: req.SourceSession,
				Topic: req.Topic, DedupeKey: req.DedupeKey, Payload: *req.Payload, PayloadSummary: req.Message}
			held[req.DedupeKey] = item
		}
		_ = json.NewEncoder(w).Encode(listenerwire.PublishResponse{Envelope: item, Holder: holder, Duplicate: repeated})
	}))
	t.Cleanup(earlier.Close)
	runner.notices = &acceptedNoticeListener{holder: publisher, HTTPPublisher: notify.NewWithTransport(earlier.URL, http.DefaultTransport, statingDaemon)}
	interrupted := false
	runner.failFinish = func(row record.OutboxRow) error {
		if row.ID != noticeID {
			return nil
		}
		interrupted = true
		return errors.New("the notice was accepted before its settlement committed")
	}
	clock = clock.Add(2 * time.Minute)
	run()
	checkLink := func() {
		t.Helper()
		var start int64
		var physical, alias, recipient *string
		err := pool.QueryRow(ctx, `select start_row, accepted_event, accepted_alias, accepted_holder
			from architect_start_causes where architect = $1 and kind = 'notice' and cause = $2`,
			token, fmt.Sprint(noticeID)).Scan(&start, &physical, &alias, &recipient)
		if err != nil || start != startRow || physical == nil || *physical != earlierEvent ||
			alias == nil || *alias != stated[0] || recipient == nil || *recipient != holder {
			t.Fatalf("notice %d links to start %d (%v), want the stored ID %s and alias %s for holder %s at start %d",
				noticeID, start, err, earlierEvent, stated[0], holder, startRow)
		}
	}
	if !interrupted || outboxRows(t, pool) != 1 {
		t.Fatalf("interrupting settlement left %d rows (interrupted %t), want one pending notice", outboxRows(t, pool), interrupted)
	}
	checkLink()
	runner = restarted(runner)
	clock = clock.Add(30 * time.Minute)
	run()
	checkLink()
	mu.Lock()
	var stored []listenerwire.Envelope
	for _, item := range held {
		stored = append(stored, item)
	}
	mu.Unlock()
	if len(stored) != 1 || stored[0].EventID != earlierEvent || stored[0].EventID == stated[0] ||
		stored[0].Topic != topic || !strings.HasSuffix(stored[0].DedupeKey, ":r1") || outboxRows(t, pool) != 0 {
		t.Fatalf("the earlier listener stored %+v and %d outbox rows remain, want one accepted retry with its actual event ID", stored, outboxRows(t, pool))
	}
	links := jsonLines(t, logged, "outbox notice accepted under an earlier listener's event ID")
	if len(links) != 1 || links[0]["delivery"] != stated[0] || links[0]["stored_event"] != stored[0].EventID || links[0]["holder"] != holder {
		t.Fatalf("the accepted notice linked as %v, want the stored ID %s linked to the start's delivery %s", links, stored[0].EventID, stated[0])
	}
	if again := launchesSince(rt, token, calls); len(again) != 1 {
		t.Fatalf("accepting the notice launched another architect: %+v", again)
	}
}

type acceptedNoticeListener struct {
	holder notify.Roles
	*notify.HTTPPublisher
}

func (l *acceptedNoticeListener) RoleHolder(ctx context.Context, role string) (notify.Holder, error) {
	return l.holder.RoleHolder(ctx, role)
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

func TestAKeptDecisionIsToldOnceWhenACatchUpWhoseSendFailedOutlivesItsLease(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	l := newLapsingCatchUp(t)
	l.publisher.answer = fmt.Errorf("publish notice: listener returned 504 Gateway Timeout: %w",
		notify.ErrNotDelivered{Reason: notify.ReasonDeliveryFailed, Holder: "ses-architect"})
	l.publisher.hook = func() error { return l.drop(1) }
	key := rowKey(t, l.pool, l.row.ID)
	if err := l.runner.runRow(ctx, l.row); err != nil {
		t.Fatalf("run the catch-up on its lane: %v", err)
	}
	l.publisher.ranHook(t)
	l.publisher.mu.Lock()
	l.publisher.answer = nil
	l.publisher.mu.Unlock()
	for range 2 {
		l.clock.advance(2 * time.Minute)
		l.runDue(t)
	}
	l.toldOnce(t)
	again := false
	for _, published := range l.publisher.published() {
		again = again || published.key == key
	}
	if !again {
		t.Fatalf("no catch-up was published under the key of row %d, which its failed send left to be tried again", l.row.ID)
	}
	l.loggedTheRunPastItsLease(t)
}

func TestHeldRefreshNoticeDoesNotFallBackToTheParentArchitect(t *testing.T) {
	t.Parallel()
	const project, parentKey, childKey = "legion", "LEGION-208", "LEGION-209"
	parent := parentKey
	child := record.Issue{Key: childKey, Tree: parentKey, Parent: &parent}
	tree := map[string]record.Issue{parentKey: {Key: parentKey, Tree: parentKey}, childKey: child}
	parentArchitect := mustClaimToken(t, parentKey, claim.RoleArchitect)
	childArchitect := mustClaimToken(t, childKey, claim.RoleArchitect)
	runs := func(token claim.Token) bool { return token == parentArchitect }
	ordinary, err := noticeArchitect(project, tree, child, record.Notice{Kind: "phase-finished"}, runs)
	if err != nil || ordinary != parentArchitect {
		t.Fatalf("ordinary notice owner = %q, %v, want the live parent %q", ordinary, err, parentArchitect)
	}
	owner, err := noticeArchitect(project, tree, child, record.Notice{Kind: record.RefreshHeldNotice}, runs)
	if err != nil || owner != childArchitect {
		t.Fatalf("held refresh owner = %q, %v, want its issue's architect %q", owner, err, childArchitect)
	}
}
