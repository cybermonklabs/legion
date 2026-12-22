package daemon

import (
	"context"
	"log/slog"
	"reflect"
	"strings"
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

// Without the transaction's commit hook, the woken lane can read before its row is visible.
func TestAProviderErrorsNoticeWakesItsLaneOnlyOnceItsRowCommits(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	ctx := context.Background()
	st, err := store.Open(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	defer st.Close()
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

	testwait.Eventually(t, "the provider-errors notice to wake its lane", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(seenAtWake) > 0
	})
	mu.Lock()
	defer mu.Unlock()
	if len(seenAtWake) != 1 || seenAtWake[0] != 1 || notices() != 1 {
		t.Fatalf("wakes saw %v rows; want one wake with the sole architect notice visible", seenAtWake)
	}
}

func TestARootArchitectsProviderErrorsAreOneFaultPerRun(t *testing.T) {
	t.Parallel()
	const reason = "6 turns in a row on example-model ended in HTTP 503. The daemon keeps the task and tries again."
	for _, registered := range []bool{false, true} {
		name := "unregistered"
		if registered {
			name = "registered"
		}
		t.Run(name, func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			ctx := t.Context()
			records := record.NewStore()
			noticeTree(t, pool, records, false)
			if registered {
				registerProjectController(t, pool, "LEGION")
			}
			log := quietLogger()
			projected := projectRecords{Store: records, project: "LEGION", log: log}
			engine := workflow.New(projected, workflow.Config{Project: "LEGION", Steps: config.DesignGateRootIssues.Steps()}, log, workflowtest.Core)
			w := &workflowRuntime{pool: pool, records: projected, admission: admit.New(projected, engine, 1, "LEGION", log), log: log}
			c := supervise.Claim{Token: mustClaimToken(t, "LEGION-1", claim.RoleArchitect), Project: "legion",
				Tree: "LEGION-1", Issue: "LEGION-1", Role: claim.RoleArchitect, Generation: 4, ProviderErrorRun: 6}
			w.providerErrorRunReached(c, reason)
			c.Generation++
			w.providerErrorRunReached(c, reason)
			testwait.Eventually(t, "the provider-errors fault to commit", func() bool {
				var count int
				if err := pool.QueryRow(ctx, `select count(*) from operator_faults where issue = $1 and kind = 'provider-errors'`, c.Issue).Scan(&count); err != nil {
					t.Error(err)
				}
				return count == 1
			})
			var noticeRow *int64
			var evidence record.ControllerNotice
			if err := pool.QueryRow(ctx, `select notice_row, evidence from operator_faults where issue = $1 and kind = 'provider-errors'`, c.Issue).Scan(&noticeRow, &evidence); err != nil {
				t.Fatal(err)
			}
			if evidence.Claim != c.Token || !strings.Contains(evidence.Reason, "example-model") || !strings.Contains(evidence.Reason, "503") {
				t.Fatalf("fault evidence = %+v, want the root claim and its provider failure", evidence)
			}
			assertRootProviderErrorRows(t, w, c.Issue, 1)
			if noticeRow != nil {
				t.Fatalf("root provider fault links to controller row %d", *noticeRow)
			}
			c.ProviderErrorEpoch++
			w.providerErrorRunReached(c, "6 turns in a new run ended in HTTP 429")
			testwait.Eventually(t, "the same claim's second provider-error run to record a separate fault", func() bool {
				var count, second int
				if err := pool.QueryRow(ctx, `select count(*), count(*) filter (where evidence->>'reason' like '%HTTP 429%')
					from operator_faults where issue = $1 and kind = 'provider-errors'`, c.Issue).Scan(&count, &second); err != nil {
					t.Fatal(err)
				}
				return count == 2 && second == 1
			})
			assertRootProviderErrorRows(t, w, c.Issue, 2)
		})
	}
}

func assertRootProviderErrorRows(t *testing.T, w *workflowRuntime, issue string, want int) {
	t.Helper()
	var architect, controller, posts, marks int
	if err := w.pool.QueryRow(t.Context(), `select
		(select count(*) from outbox where issue = $1 and kind = 'notice' and payload->>'kind' = 'provider-errors'),
		(select count(*) from outbox where issue = $1 and kind = 'controller_notice' and payload->>'kind' = 'provider-errors'),
		(select count(*) from outbox o join operator_faults f on f.issue = o.issue and f.evidence->>'reason' = o.payload->>'body'
			where o.issue = $1 and o.kind = 'dispatch_message' and f.kind = 'provider-errors'),
		(select count(*) from processed_events p join operator_faults f on p.event_id = f.dedupe
			where f.issue = $1 and f.kind = 'provider-errors' and p.source = 'provider-errors-fault')`, issue).
		Scan(&architect, &controller, &posts, &marks); err != nil {
		t.Fatal(err)
	}
	if architect != 0 || controller != 0 || posts != want || marks != want {
		t.Fatalf("provider-error architect/controller/posts/marks = %d/%d/%d/%d, want 0/0/%d/%d", architect, controller, posts, marks, want, want)
	}
}

func TestAProviderErrorsNoticeReachesOnlyTheResponsibleArchitect(t *testing.T) {
	t.Parallel()
	const reason = "6 turns in a row on claude-opus-4-8 ended in the provider's reasoning_extraction content filter"
	for _, tc := range []struct {
		name      string
		issue     string
		role      claim.Role
		architect string
	}{
		{name: "a phase worker's run", issue: "LEGION-1", role: claim.RoleImplementer, architect: "LEGION-1"},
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
			awaitProviderErrorNotices(t, w, tc.issue, 1)

			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			architectClaim(t, sup, "LEGION-1", supervise.StateWorking)
			if tc.issue != "LEGION-1" {
				architectClaim(t, sup, tc.issue, supervise.StateWorking)
			}
			publisher := &holderPublisher{}
			publisher.holds(legionController, "ses-controller")
			runner := &outbox{log: log, pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup, project: "legion", now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, dispatch: &tickDispatch{}}
			if err := runner.RunOnce(ctx); err != nil {
				t.Fatalf("run the notices: %v", err)
			}

			_, delivered := publisher.snapshot()
			want := record.Notice{Kind: record.ProviderErrorsNotice, Role: tc.role, Reason: reason}
			topic := architectTopic(t, tc.architect)
			if len(delivered) != 1 || outboxRows(t, pool) != 0 {
				t.Fatalf("delivered %+v with %d rows left; want only the architect's notice", delivered, outboxRows(t, pool))
			}
			if got, message := delivered[0], "provider-errors on "+tc.issue; got.topic != topic || got.message != message || !reflect.DeepEqual(got.payload, want) {
				t.Fatalf("delivered %+v; want %s on %s carrying %+v", got, message, topic, want)
			}
		})
	}
}

func TestProviderErrorsOfTwoClaimsOnOneStepRoleReachTheArchitect(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-1"
	pool := isolatedOutboxPool(t)
	ctx := t.Context()
	records := record.NewStore()
	noticeTree(t, pool, records, false)
	registerProjectController(t, pool, "LEGION")
	log := quietLogger()
	projected := projectRecords{Store: records, project: "LEGION", log: log}
	engine := workflow.New(projected, workflow.Config{Project: "LEGION", Steps: config.DesignGateRootIssues.Steps()}, log, workflowtest.Core)
	w := &workflowRuntime{pool: pool, records: projected, admission: admit.New(projected, engine, 1, "LEGION", log), log: log}

	var want []record.Notice
	for i, run := range []struct {
		role   claim.Role
		reason string
	}{
		{claim.RoleImplementer, "6 turns on a keyed agent ended in HTTP 429"},
		{claim.RoleTester, "6 turns on the tester's own agent ended in HTTP 503"},
	} {
		w.providerErrorRunReached(supervise.Claim{
			Token: mustClaimToken(t, issue, run.role), Project: "legion", Tree: issue, Issue: issue,
			Role: claim.RoleTester, Generation: 1,
		}, run.reason)
		awaitProviderErrorNotices(t, w, issue, i+1)
		want = append(want, record.Notice{Kind: record.ProviderErrorsNotice, Role: claim.RoleTester, Reason: run.reason})
	}
	rows, err := pool.Query(ctx, `select payload from outbox where issue = $1 and kind = 'notice' order by id`, issue)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []record.Notice
	for rows.Next() {
		var notice record.Notice
		if err := rows.Scan(&notice); err != nil {
			t.Fatal(err)
		}
		got = append(got, notice)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("queued %+v; want both provider errors as architect notices of the tester's step: %+v", got, want)
	}
}

func awaitProviderErrorNotices(t *testing.T, w *workflowRuntime, issue string, count int) {
	t.Helper()
	testwait.Eventually(t, "the architect's provider-errors notice to commit", func() bool {
		var rows int
		if err := w.pool.QueryRow(t.Context(), `select count(*) from outbox
			where issue = $1 and kind = 'notice' and payload->>'kind' = 'provider-errors'`, issue).Scan(&rows); err != nil {
			t.Fatal(err)
		}
		return rows >= count
	})
	var copies, faults int
	if err := w.pool.QueryRow(t.Context(), `select
		(select count(*) from outbox where issue = $1 and kind = 'controller_notice'),
		(select count(*) from operator_faults where issue = $1 and kind = 'provider-errors')`, issue).
		Scan(&copies, &faults); err != nil || copies != 0 || faults != 0 {
		t.Fatalf("queued controller copies and faults of provider-errors on %s = %d/%d, %v; want neither for a supervised role", issue, copies, faults, err)
	}
}
