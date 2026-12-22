package daemon

import (
	"context"
	"encoding/json"
	"log/slog"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// A run of provider errors of a phase worker's claim tells the issue's architect and the controller
// through two outbox rows, a notice and a controller notice, and each row's lane is woken only once
// both rows have committed. The notices are written on a goroutine of their own, outside any fact
// (providerErrorRunReached), so their transaction has to open the commit scope itself. Without that
// scope the records' wake runs at the write, inside the transaction (projectRecords.wakeOnCommit):
// the lane looks before the row is there, finds nothing, and the notice waits for the outbox's
// sweep, which runs every outboxLease.
func TestAProviderErrorsNoticeWakesItsLaneOnlyOnceItsRowCommits(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	ctx := context.Background()
	st, err := store.Open(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	defer st.Close()
	// A controller that is registered, since an unregistered one is told nothing (admit's
	// wakeController).
	token, err := claim.ProjectToken("CAPTURE")
	if err != nil {
		t.Fatal(err)
	}
	generation, err := st.MintController(ctx, token, []byte("capability"))
	if err != nil {
		t.Fatalf("mint the controller capability: %v", err)
	}
	if ok, err := st.RegisterController(ctx, token, generation, "ses-controller", []byte("secret"), time.Now(), 0); err != nil || !ok {
		t.Fatalf("register the controller = %t, %v", ok, err)
	}

	notices := func() int {
		var rows int
		if err := pool.QueryRow(ctx, `select count(*) from outbox where (kind = $1 or kind = $2) and payload->>'kind' = 'provider-errors'`,
			string(record.OutboxKindNotice), string(record.OutboxKindControllerNotice)).Scan(&rows); err != nil {
			t.Errorf("count the provider-errors notices: %v", err)
		}
		return rows
	}
	var mu sync.Mutex
	var seenAtWake []int
	log := slog.New(slog.DiscardHandler)
	records := projectRecords{Store: record.NewStore(), project: "CAPTURE", log: log, wake: func(string, record.OutboxKind) {
		// What the woken lane would find: the notices committed by the moment of the wake.
		visible := notices()
		mu.Lock()
		seenAtWake = append(seenAtWake, visible)
		mu.Unlock()
	}}
	engine := workflow.New(records, workflow.Config{Project: "CAPTURE", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, log, workflowtest.Core)
	admission := admit.New(records, engine, 1, "CAPTURE", log)
	w := &workflowRuntime{pool: pool, records: records, admission: admission, engine: engine,
		handlers: []intake.Handler{engine, admission}, dispatchProject: "CAPTURE", log: log}

	implementer, err := claim.NewToken(token, "CAPTURE-7", claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	w.providerErrorRunReached(supervise.Claim{Token: implementer, Project: token, Tree: "CAPTURE-7", Issue: "CAPTURE-7",
		Role: claim.RoleImplementer, Generation: 1}, "three provider errors in a row")

	testwait.Eventually(t, "the two provider-errors notices to commit and wake their lanes", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(seenAtWake) == 2 && notices() == 2
	})
	mu.Lock()
	defer mu.Unlock()
	if len(seenAtWake) != 2 || seenAtWake[0] != 2 || seenAtWake[1] != 2 {
		t.Fatalf("the lanes were woken %d times, seeing %v committed notices, want twice, each with both notices committed", len(seenAtWake), seenAtWake)
	}
}

// A run of provider errors of a phase worker reaches the issue's architect on its own role topic,
// as every notice of the issue does (deliverNotice), and the project's controller on the
// controller's role topic, once the registered controller session holds it live, each as
// `provider-errors on <issue>` and each under its own row's key. The
// architect is who narrows the work the provider keeps refusing, and the controller is who
// compacts or refreshes the claim's session, so the controller relays nothing
// (#4065). A run of the tree's architect's own claim reaches the controller
// alone: the architect copy would wake the very session the provider keeps refusing, for one more
// failing turn, and the controller holds that work. A run of a child's own architect's claim
// reaches the architect above that child, here the root's, and never the child's own architect,
// which still holds its role, so the controller relays nothing for it either.
func TestAProviderErrorsNoticeReachesTheIssuesArchitectAndTheController(t *testing.T) {
	t.Parallel()
	const reason = "6 turns in a row on claude-opus-4-8 ended in the provider's reasoning_extraction content filter"
	for _, tc := range []struct {
		name      string
		issue     string
		role      claim.Role
		architect string // whose architect topic hears it; "" for none
	}{
		{name: "a phase worker's run", issue: "LEGION-1", role: claim.RoleImplementer, architect: "LEGION-1"},
		{name: "the tree architect's own run", issue: "LEGION-1", role: claim.RoleArchitect},
		{name: "a child's own architect's run", issue: "LEGION-2", role: claim.RoleArchitect, architect: "LEGION-1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			ctx := context.Background()
			records := record.NewStore()
			noticeTree(t, pool, records, false)
			st, err := store.Open(ctx, pool.Config().ConnString())
			if err != nil {
				t.Fatalf("open the store: %v", err)
			}
			defer st.Close()
			token, err := claim.ProjectToken("LEGION")
			if err != nil {
				t.Fatal(err)
			}
			generation, err := st.MintController(ctx, token, []byte("capability"))
			if err != nil {
				t.Fatalf("mint the controller capability: %v", err)
			}
			if ok, err := st.RegisterController(ctx, token, generation, "ses-controller", []byte("secret"), time.Now(), 0); err != nil || !ok {
				t.Fatalf("register the controller = %t, %v", ok, err)
			}
			log := quietLogger()
			projected := projectRecords{Store: records, project: "LEGION", log: log}
			engine := workflow.New(projected, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, log, workflowtest.Core)
			admission := admit.New(projected, engine, 1, "LEGION", log)
			w := &workflowRuntime{pool: pool, records: projected, admission: admission, engine: engine,
				handlers: []intake.Handler{engine, admission}, dispatchProject: "LEGION", log: log}

			w.providerErrorRunReached(supervise.Claim{Token: mustClaimToken(t, tc.issue, tc.role), Project: "legion", Tree: "LEGION-1",
				Issue: tc.issue, Role: tc.role, Generation: 1}, reason)
			// The rows are one transaction, so once the controller's row is there every row is.
			testwait.Eventually(t, "the provider-errors notices to commit", func() bool {
				var rows int
				if err := pool.QueryRow(ctx, `select count(*) from outbox where kind = $1`, string(record.OutboxKindControllerNotice)).Scan(&rows); err != nil {
					t.Errorf("count the controller notices: %v", err)
				}
				return rows == 1
			})

			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			architectClaim(t, sup, "LEGION-1", supervise.StateWorking)
			if tc.issue != "LEGION-1" {
				architectClaim(t, sup, tc.issue, supervise.StateWorking)
			}
			publisher := &holderPublisher{}
			publisher.holds(legionController, "ses-controller")
			runner := &outbox{log: log, pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup, project: "legion", now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
			if err := runner.RunOnce(ctx); err != nil {
				t.Fatalf("run the notices: %v", err)
			}

			_, delivered := publisher.snapshot()
			want := record.Notice{Kind: record.ProviderErrorsNotice, Role: tc.role, Reason: reason}
			byTopic := map[string]outboxPublish{}
			for _, published := range delivered {
				byTopic[published.topic] = published
			}
			controller := controllerRoleTopic
			topics := []string{controller}
			var architect string
			if tc.architect != "" {
				architect = architectTopic(t, tc.architect)
				topics = append(topics, architect)
			}
			if rows := outboxRows(t, pool); len(delivered) != len(topics) || len(byTopic) != len(topics) || rows != len(topics) {
				t.Fatalf("published %+v with %d rows still owed, want one publish and one row for each of %v and none for any other topic",
					delivered, rows, topics)
			}
			for _, topic := range topics {
				published, ok := byTopic[topic]
				if !ok {
					t.Fatalf("delivered %+v, want a publish on %s", delivered, topic)
				}
				if message := "provider-errors on " + tc.issue; published.message != message || !reflect.DeepEqual(published.payload, want) {
					t.Fatalf("the publish on %s = %q %+v, want %s carrying %+v", topic, published.message, published.payload, message, want)
				}
				id, createdAt, ok := record.ParseOutboxKey(published.key)
				if !ok || createdAt.IsZero() {
					t.Fatalf("the publish on %s has key %q, want its outbox row's dated key", topic, published.key)
				}
				row := record.OutboxRow{ID: id}
				if err := pool.QueryRow(ctx, `select kind, issue, payload, created_at from outbox where id = $1`, id).Scan(&row.Kind, &row.Issue, &row.Payload, &row.CreatedAt); err != nil {
					t.Fatalf("read row %d for the publish on %s: %v", id, topic, err)
				}
				if !createdAt.Equal(row.CreatedAt) {
					t.Fatalf("the publish on %s has key %q, want row %d's creation time %s", topic, published.key, id, row.CreatedAt)
				}
				source, err := record.DecodeOutboxPayload(row)
				if err != nil {
					t.Fatal(err)
				}
				var wantSource record.OutboxPayload = want
				if topic == controller {
					wantSource = record.ControllerNotice(want)
				}
				if row.Issue != tc.issue || !reflect.DeepEqual(source, wantSource) {
					t.Fatalf("the publish on %s came from row %d on %s with %T %+v, want a row on %s with %T %+v",
						topic, id, row.Issue, source, source, tc.issue, wantSource, wantSource)
				}
			}
			if architect != "" && byTopic[architect].key == byTopic[controller].key {
				t.Fatalf("the two publishes share the key %q, want each under its own row's key", byTopic[architect].key)
			}
			// Envoy accepting a publish does not mean a session took the copy.
			sessionsTakeDelivered(t, runner, delivered, runner.now())
			_, after := publisher.snapshot()
			if rows := outboxRows(t, pool); rows != 0 || len(after) != len(delivered) {
				t.Fatalf("after the take receipts, %d rows and %d publishes, want no rows and only the original %d publishes",
					rows, len(after), len(delivered))
			}
		})
	}
}

// A shared outage is one controller notice, not one per agent (design row 32 of
// dispatch://INFRA-3570): while another claim of the project stands in a run of provider-error
// turns that reached the count at which the daemon tells of it (supervise.Claim.ProviderErrorsTold),
// the controller has been told of this outage, so a second claim's run reaching that count tells
// the issue's architect, who narrows that issue's work, and queues no second controller notice.
// Once no other claim stands at the count — its run went back to zero with a clean turn, or never
// reached it — a claim's run is a new outage, and the controller is told.
func TestASharedOutageIsOneControllerNotice(t *testing.T) {
	t.Parallel()
	const reason = "6 turns in a row on claude-opus-4-8 ended in a provider error"
	for _, tc := range []struct {
		name          string
		otherRun      int
		controllerRow int
	}{
		{name: "another claim told this outage", otherRun: 7, controllerRow: 0},
		{name: "no other claim at the count", otherRun: 5, controllerRow: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := isolatedOutboxPool(t)
			ctx := context.Background()
			records := record.NewStore()
			noticeTree(t, pool, records, false)
			st, err := store.Open(ctx, pool.Config().ConnString())
			if err != nil {
				t.Fatalf("open the store: %v", err)
			}
			defer st.Close()
			token, err := claim.ProjectToken("LEGION")
			if err != nil {
				t.Fatal(err)
			}
			generation, err := st.MintController(ctx, token, []byte("capability"))
			if err != nil {
				t.Fatalf("mint the controller capability: %v", err)
			}
			if ok, err := st.RegisterController(ctx, token, generation, "ses-controller", []byte("secret"), time.Now(), 0); err != nil || !ok {
				t.Fatalf("register the controller = %t, %v", ok, err)
			}
			// Another claim of the project, the architect of LEGION-2, in a run of provider-error turns.
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			if _, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: mustClaimToken(t, "LEGION-2", claim.RoleArchitect), Project: "legion",
				Tree: "LEGION-1", Issue: "LEGION-2", Role: claim.RoleArchitect, Generation: 1, State: supervise.StateQueued,
				ProviderErrorRun: tc.otherRun}, ""); err != nil {
				t.Fatalf("create the other claim: %v", err)
			}
			log := quietLogger()
			projected := projectRecords{Store: records, project: "LEGION", log: log}
			engine := workflow.New(projected, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, log, workflowtest.Core)
			admission := admit.New(projected, engine, 1, "LEGION", log)
			w := &workflowRuntime{pool: pool, records: projected, admission: admission, engine: engine,
				handlers: []intake.Handler{engine, admission}, dispatchProject: "LEGION", log: log,
				outbox: &outbox{supervisor: sup}}

			w.providerErrorRunReached(supervise.Claim{Token: mustClaimToken(t, "LEGION-1", claim.RoleImplementer), Project: "legion", Tree: "LEGION-1",
				Issue: "LEGION-1", Role: claim.RoleImplementer, Generation: 1, ProviderErrorRun: 6}, reason)
			// The rows are one transaction, so once the architect's row is there every row is.
			count := func(kind record.OutboxKind) int {
				var rows int
				if err := pool.QueryRow(ctx, `select count(*) from outbox where kind = $1`, string(kind)).Scan(&rows); err != nil {
					t.Errorf("count the %s rows: %v", kind, err)
				}
				return rows
			}
			testwait.Eventually(t, "the provider-errors notices to commit", func() bool { return count(record.OutboxKindNotice) == 1 })
			if got := count(record.OutboxKindControllerNotice); got != tc.controllerRow {
				t.Fatalf("controller notices = %d with the other claim's run at %d, want %d", got, tc.otherRun, tc.controllerRow)
			}
		})
	}
}

// A run of provider errors of a keyed agent's claim, which works a step of another role in the
// claim it started on its first step, names that claim in the controller's notice
// (record.Notice.Claim, intake.NamedClaim): two claims can hold one role of an issue, so the claim
// is the key of admission's check for a notice that still waits (record.NoticePerClaim). The
// architect's copy names none, since the walk to the architect and the notice's text read the
// role. A run of the role's own claim names no claim in either row, which each reader takes as
// the role's own token (record.ClaimOrOwn). Here the agent of key a, `…-implementer`, works the
// tester's step of LEGION-1.
func TestAProviderErrorsNoticeNamesAKeyedAgentsClaimToTheControllerAlone(t *testing.T) {
	t.Parallel()
	const reason = "6 turns in a row on claude-opus-4-8 ended in the provider's reasoning_extraction content filter"
	keyed, own := mustClaimToken(t, "LEGION-1", claim.RoleImplementer), mustClaimToken(t, "LEGION-1", claim.RoleTester)
	for _, tc := range []struct {
		name string
		// token is the claim whose turns keep ending in a provider error, and named the claim the
		// controller's notice names for it.
		token, named claim.Token
	}{
		{name: "key a's agent on the tester's step", token: keyed, named: keyed},
		{name: "the tester's own claim", token: own},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := isolatedOutboxPool(t)
			ctx := context.Background()
			records := record.NewStore()
			noticeTree(t, pool, records, false)
			st, err := store.Open(ctx, pool.Config().ConnString())
			if err != nil {
				t.Fatalf("open the store: %v", err)
			}
			defer st.Close()
			// A controller that is registered, since an unregistered one is told nothing (admit's
			// wakeController).
			token, err := claim.ProjectToken("LEGION")
			if err != nil {
				t.Fatal(err)
			}
			generation, err := st.MintController(ctx, token, []byte("capability"))
			if err != nil {
				t.Fatalf("mint the controller capability: %v", err)
			}
			if ok, err := st.RegisterController(ctx, token, generation, "ses-controller", []byte("secret"), time.Now(), 0); err != nil || !ok {
				t.Fatalf("register the controller = %t, %v", ok, err)
			}
			log := quietLogger()
			projected := projectRecords{Store: records, project: "LEGION", log: log}
			engine := workflow.New(projected, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, log, workflowtest.Core)
			admission := admit.New(projected, engine, 1, "LEGION", log)
			w := &workflowRuntime{pool: pool, records: projected, admission: admission, engine: engine,
				handlers: []intake.Handler{engine, admission}, dispatchProject: "LEGION", log: log}

			w.providerErrorRunReached(supervise.Claim{Token: tc.token, Project: "legion", Tree: "LEGION-1", Issue: "LEGION-1",
				Role: claim.RoleTester, Generation: 1}, reason)
			// The rows are one transaction, so once the controller's row is there every row is.
			testwait.Eventually(t, "the provider-errors notices to commit", func() bool {
				var rows int
				if err := pool.QueryRow(ctx, `select count(*) from outbox where kind = $1`, string(record.OutboxKindControllerNotice)).Scan(&rows); err != nil {
					t.Errorf("count the controller notices: %v", err)
				}
				return rows == 1
			})

			rows, err := pool.Query(ctx, `select id, kind, issue, payload from outbox order by id`)
			if err != nil {
				t.Fatalf("read the outbox: %v", err)
			}
			defer rows.Close()
			var got []record.OutboxPayload
			for rows.Next() {
				var row record.OutboxRow
				var kind string
				var payload []byte
				if err := rows.Scan(&row.ID, &kind, &row.Issue, &payload); err != nil {
					t.Fatalf("read the outbox: %v", err)
				}
				row.Kind, row.Payload = record.OutboxKind(kind), json.RawMessage(payload)
				decoded, err := record.DecodeOutboxPayload(row)
				if err != nil {
					t.Fatalf("decode outbox row %d: %v", row.ID, err)
				}
				got = append(got, decoded)
			}
			if err := rows.Err(); err != nil {
				t.Fatalf("read the outbox: %v", err)
			}
			want := []record.OutboxPayload{
				record.Notice{Kind: record.ProviderErrorsNotice, Role: claim.RoleTester, Reason: reason},
				record.ControllerNotice{Kind: record.ProviderErrorsNotice, Role: claim.RoleTester, Claim: tc.named, Reason: reason},
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("the run of %s queued %+v, want %+v: the architect's notice naming no claim, and the controller's naming %q",
					tc.token, got, want, tc.named)
			}
		})
	}
}
