package daemon

import (
	"context"
	"encoding/json"
	"log/slog"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// A run of provider errors of a phase worker's claim tells the issue's architect and the controller
// through two outbox rows, a notice and a controller notice, and each row's lane is woken only once
// both rows have committed. The notices are written on a goroutine of their own, outside any fact
// (providerErrorTurnEnded), so their transaction has to open the commit scope itself. Without that
// scope the records' wake runs at the write, inside the transaction (projectRecords.wakeOnCommit):
// the lane looks before the row is there, finds nothing, and the notice waits for the outbox's
// sweep, which runs every outboxLease.
//
// The seventh error is already recorded and its callback ran first. The sixth
// report must still queue the once-per-run notice.
func TestAProviderErrorsNoticeWakesItsLaneOnlyOnceItsRowCommits(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	ctx := context.Background()
	st, err := testpg.OpenStore(ctx, pool.Config().ConnString())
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
	implementer, err := claim.NewToken(token, "CAPTURE-7", claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}

	type committed struct {
		notices int
		told    bool
	}
	readCommitted := func() committed {
		var got committed
		if err := pool.QueryRow(ctx, `select count(*), exists (
				select 1 from recoveries where claim = $3 and recovery = 'provider-errors' and told_at is not null)
			from outbox where (kind = $1 or kind = $2) and payload->>'kind' = 'provider-errors'`,
			string(record.OutboxKindNotice), string(record.OutboxKindControllerNotice), string(implementer)).Scan(&got.notices, &got.told); err != nil {
			t.Errorf("read the committed provider-errors notices and mark: %v", err)
		}
		return got
	}
	var mu sync.Mutex
	var seenAtWake []committed
	log := slog.New(slog.DiscardHandler)
	records := projectRecords{Store: record.NewStore(), project: "CAPTURE", log: log, wake: func(string, record.OutboxKind) {
		// What the woken lane would find: the notices committed by the moment of the wake.
		visible := readCommitted()
		mu.Lock()
		seenAtWake = append(seenAtWake, visible)
		mu.Unlock()
	}}
	engine := workflow.New(records, workflow.Config{Project: "CAPTURE", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, log, workflowtest.Core)
	admission := admit.New(records, engine, 1, "CAPTURE", log)
	w := &workflowRuntime{pool: pool, bootStore: st, records: records, admission: admission, engine: engine,
		handlers: []intake.Handler{engine, admission}, dispatchProject: "CAPTURE", log: log}

	if err := store.TransactScoped(ctx, pool, "seed the provider notice issue", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := seedIssueAt(ctx, tx, records.Store, record.Issue{Key: "CAPTURE-7", Tree: "CAPTURE-7", Project: "CAPTURE",
			Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
			Status: "in_progress", Generation: 1}, phase.Implementing)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	report := seedSpentProviderRecovery(t, pool, st, supervise.Claim{Token: implementer, Project: token, Tree: "CAPTURE-7", Issue: "CAPTURE-7",
		Role: claim.RoleImplementer, Generation: 1, ProviderErrorRun: record.ProviderErrorThreshold,
		ProviderErrorAt: time.Now().UTC().Truncate(time.Microsecond)}, false)
	seventh := report
	seventh.ProviderErrorRun++
	seventh.ProviderErrorAt = report.ProviderErrorAt.Add(time.Second)
	if err := st.PutClaim(ctx, seventh); err != nil {
		t.Fatalf("record the seventh error before the callback for the sixth: %v", err)
	}
	if err := store.TransactScoped(ctx, pool, "run the seventh callback first", treelock.ForIssueIfRecorded(report.Issue),
		func(ctx context.Context, tx pgx.Tx) error {
			return w.decideProviderRecovery(ctx, tx, seventh, "seven provider errors in a row")
		}); err != nil {
		t.Fatal(err)
	}
	if got := readCommitted(); got != (committed{}) {
		t.Fatalf("the seventh callback told the controller before the sixth: %+v", got)
	}
	w.providerErrorTurnEnded(report, "six provider errors in a row")

	want := committed{notices: 2, told: true}
	testwait.Eventually(t, "the two provider-errors notices to commit and wake their lanes", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(seenAtWake) == 2 && readCommitted() == want
	})
	mu.Lock()
	defer mu.Unlock()
	if len(seenAtWake) != 2 || seenAtWake[0] != want || seenAtWake[1] != want {
		t.Fatalf("the lanes saw %v at wake, want two wakes, each seeing both notices and the mark committed", seenAtWake)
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
			st, err := testpg.OpenStore(ctx, pool.Config().ConnString())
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

			report := seedSpentProviderRecovery(t, pool, st, supervise.Claim{Token: mustClaimToken(t, tc.issue, tc.role), Project: "legion", Tree: "LEGION-1",
				Issue: tc.issue, Role: tc.role, Generation: 1, ProviderErrorRun: record.ProviderErrorThreshold}, false)
			w.providerErrorTurnEnded(report, reason)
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
			if len(delivered) != len(topics) || len(byTopic) != len(topics) || outboxRows(t, pool) != 0 {
				t.Fatalf("delivered %+v with %d rows left, want one publish on each of %v, none on any other topic, and no row left",
					delivered, outboxRows(t, pool), topics)
			}
			for _, topic := range topics {
				published, ok := byTopic[topic]
				if !ok {
					t.Fatalf("delivered %+v, want a publish on %s", delivered, topic)
				}
				if message := "provider-errors on " + tc.issue; published.message != message || !reflect.DeepEqual(published.payload, want) {
					t.Fatalf("the publish on %s = %q %+v, want %s carrying %+v", topic, published.message, published.payload, message, want)
				}
			}
			if architect != "" && byTopic[architect].key == byTopic[controller].key {
				t.Fatalf("the two publishes share the key %q, want each under its own row's key", byTopic[architect].key)
			}
		})
	}
}

// A shared outage is one controller notice, not one per agent (design row 32 of
// dispatch://INFRA-3570): a second claim tells only its architect while another
// claim reports an active outage with a controller notice already queued.
func TestASharedOutageIsOneControllerNotice(t *testing.T) {
	t.Parallel()
	const reason = "6 turns in a row on claude-opus-4-8 ended in a provider error"
	for _, tc := range []struct {
		name          string
		otherRun      int
		otherOutcome  record.RecoveryOutcome
		otherTold     bool
		otherClean    bool
		controllerRow int
	}{
		{name: "another claim told this outage while not spent", otherRun: 6, otherOutcome: record.RecoveryRan, otherTold: true, controllerRow: 0},
		{name: "another claim told an outage before a clean turn and is at the count again", otherRun: 7, otherOutcome: record.RecoverySpent, otherTold: true, otherClean: true, controllerRow: 0},
		{name: "another claim spent without telling the controller", otherRun: 6, otherOutcome: record.RecoverySpent, controllerRow: 1},
		{name: "no other claim at the count", otherRun: 5, otherOutcome: record.RecoverySpent, otherTold: true, controllerRow: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := isolatedOutboxPool(t)
			ctx := context.Background()
			records := record.NewStore()
			noticeTree(t, pool, records, false)
			st, err := testpg.OpenStore(ctx, pool.Config().ConnString())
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
			other := supervise.Claim{Token: mustClaimToken(t, "LEGION-2", claim.RoleArchitect), Project: token,
				Tree: "LEGION-1", Issue: "LEGION-2", Role: claim.RoleArchitect, Generation: 1, ProviderErrorRun: tc.otherRun}
			if tc.otherClean {
				other.ProviderErrorAt = time.Now()
				other.CleanTurnAt = other.ProviderErrorAt.Add(-time.Second)
			}
			seedFinishedProviderRecovery(t, pool, st, other, tc.otherOutcome, tc.otherTold)
			log := quietLogger()
			projected := projectRecords{Store: records, project: "LEGION", log: log}
			engine := workflow.New(projected, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, log, workflowtest.Core)
			admission := admit.New(projected, engine, 1, "LEGION", log)
			w := &workflowRuntime{pool: pool, records: projected, admission: admission, engine: engine,
				handlers: []intake.Handler{engine, admission}, dispatchProject: "LEGION", log: log}

			report := seedSpentProviderRecovery(t, pool, st, supervise.Claim{Token: mustClaimToken(t, "LEGION-1", claim.RoleImplementer), Project: "legion",
				Tree: "LEGION-1", Issue: "LEGION-1", Role: claim.RoleImplementer, Generation: 1, ProviderErrorRun: record.ProviderErrorThreshold}, false)
			w.providerErrorTurnEnded(report, reason)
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
			var told bool
			if err := pool.QueryRow(ctx, `select told_at is not null from recoveries where claim = $1 and recovery = 'provider-errors'`,
				string(report.Token)).Scan(&told); err != nil || told != (tc.controllerRow == 1) {
				t.Fatalf("reporting claim has told_at = %t, %v, with %d queued controller rows", told, err, tc.controllerRow)
			}
		})
	}
}

func TestAProviderErrorsNoticeOnStoppedWorkLeavesTheFirstStepAvailable(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	issue := noticeTree(t, pool, records, true)
	st, err := testpg.OpenStore(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	defer st.Close()
	registerProjectController(t, pool, issue.Project)

	toldAt := time.Now().UTC().Truncate(time.Microsecond)
	now := toldAt
	log := quietLogger()
	projected := projectRecords{Store: records, project: issue.Project, log: log}
	engine := workflow.New(projected, workflow.Config{Project: issue.Project, Clock: func() time.Time { return now }}, log, workflowtest.Core)
	w := &workflowRuntime{pool: pool, records: projected, engine: engine, admission: admit.New(projected, engine, 1, issue.Project, log)}
	report := seedProviderErrorRun(t, st, supervise.Claim{Token: mustClaimToken(t, issue.Key, claim.RoleImplementer),
		Project: "legion", Tree: issue.Tree, Issue: issue.Key, Role: claim.RoleImplementer, Generation: 1,
		ProviderErrorRun: record.ProviderErrorThreshold, ProviderErrorAt: toldAt})
	decide := func() (record.RecoveryMark, bool) {
		t.Helper()
		var mark record.RecoveryMark
		var found bool
		if err := store.TransactScoped(ctx, pool, "decide recovery on the report", treelock.ForIssueIfRecorded(issue.Key),
			func(ctx context.Context, tx pgx.Tx) error {
				if err := w.decideProviderRecovery(ctx, tx, report, "six provider errors in a row"); err != nil {
					return err
				}
				var err error
				mark, found, err = records.RecoveryMark(ctx, tx, report.Token, record.RecoveryProviderErrors)
				return err
			}); err != nil {
			t.Fatalf("decide recovery on the report: %v", err)
		}
		return mark, found
	}
	receipt := func() time.Time {
		t.Helper()
		var at time.Time
		if err := pool.QueryRow(ctx, `select told_at from recoveries where claim = $1 and recovery = 'provider-errors'
			and outcome is null and step is null and op is null and queued_at is null`, string(report.Token)).Scan(&at); err != nil {
			t.Fatalf("read the standalone receipt: %v", err)
		}
		return at
	}
	if _, found := decide(); found || !receipt().Equal(toldAt) {
		t.Fatalf("a controller notice was queued at %s; want a standalone receipt and no recovery mark", toldAt)
	}
	if err := store.TransactScoped(ctx, pool, "try to spend only a provider notice receipt", treelock.ForClaims(string(report.Token)),
		func(ctx context.Context, tx pgx.Tx) error {
			won, err := records.SpendRecovery(ctx, tx, report.Token, record.RecoveryProviderErrors, now)
			if won {
				t.Error("the notice receipt wrongly spent a recovery step")
			}
			return err
		}); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Second)
	if _, found := decide(); found || !receipt().Equal(toldAt) {
		t.Fatalf("a duplicate while the controller notice still waits changed the original receipt at %s", toldAt)
	}

	issue.Status, issue.DispatchStatus, issue.Phase = "in_progress", "in_progress", phase.Implementing
	issue.Generation++
	issue.LingerUntil = nil
	putOutboxIssue(t, pool, records, issue)
	if mark, found := decide(); !found || mark.Step != 1 || mark.Op != "compact" || mark.Outcome != record.RecoveryQueued || !mark.ToldAt.Equal(toldAt) {
		t.Fatalf("recovery after re-admission recorded %+v, want step 1 queued and the original notice kept", mark)
	}
	var notices, steps int
	if err := pool.QueryRow(ctx, `select count(*) filter (where kind = 'controller_notice' and payload->>'kind' = 'provider-errors'),
		count(*) filter (where kind = 'supervise' and payload->>'op' = 'compact') from outbox where issue = $1`, issue.Key).
		Scan(&notices, &steps); err != nil || notices != 1 || steps != 1 {
		t.Fatalf("outbox has %d controller notices and %d compactions, err %v; want one of each", notices, steps, err)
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
			st, err := testpg.OpenStore(ctx, pool.Config().ConnString())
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

			report := seedSpentProviderRecovery(t, pool, st, supervise.Claim{Token: tc.token, Project: "legion", Tree: "LEGION-1", Issue: "LEGION-1",
				Role: claim.RoleTester, Generation: 1, ProviderErrorRun: record.ProviderErrorThreshold}, false)
			w.providerErrorTurnEnded(report, reason)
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

func seedSpentProviderRecovery(t *testing.T, pool *store.Pool, st *store.Store, c supervise.Claim, told bool) supervise.Claim {
	t.Helper()
	return seedFinishedProviderRecovery(t, pool, st, c, record.RecoverySpent, told)
}

func seedFinishedProviderRecovery(t *testing.T, pool *store.Pool, st *store.Store, c supervise.Claim, outcome record.RecoveryOutcome, told bool) supervise.Claim {
	t.Helper()
	admitted := seedProviderErrorRun(t, st, c)
	if err := store.TransactScoped(t.Context(), pool, "seed a finished provider recovery", treelock.ForClaims(string(c.Token)),
		func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `insert into recoveries (claim, recovery, step, op, outcome, queued_at, ended_at, told_at)
				values ($1, 'provider-errors', 2, 'fresh_session', $2, now(), now(), case when $3 then now() - interval '1 minute' end)`,
				string(c.Token), string(outcome), told)
			return err
		}); err != nil {
		t.Fatalf("seed %s's finished provider recovery: %v", c.Token, err)
	}
	return admitted
}

func seedProviderErrorRun(t *testing.T, st *store.Store, c supervise.Claim) supervise.Claim {
	t.Helper()
	if _, err := st.OpenTreeLifecycle(t.Context(), c.Project, c.Tree, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatalf("open the provider recovery fixture's tree: %v", err)
	}
	c.State = supervise.StateQueued
	admitted, err := st.AdmitClaim(t.Context(), c)
	if err != nil {
		t.Fatalf("admit the claim with a run of provider errors: %v", err)
	}
	admitted.ProviderErrorRun = c.ProviderErrorRun
	if err := st.PutClaim(t.Context(), admitted); err != nil {
		t.Fatalf("seed the claim's provider run: %v", err)
	}
	return admitted
}
