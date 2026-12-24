package daemon

import (
	"context"
	"encoding/json"
	"fmt"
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

// The worker's notice must be visible when its lane wakes. The provider-error hook writes
// outside the supervision transaction, so it must open its own commit scope.
// A wake before commit would see no row and leave delivery to the periodic sweep.
func TestAProviderErrorsNoticeWakesItsLaneOnlyOnceItsRowCommits(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	ctx := context.Background()
	registerProjectController(t, pool, "CAPTURE")
	token, err := claim.ProjectToken("CAPTURE")
	if err != nil {
		t.Fatal(err)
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
		Role: claim.RoleImplementer, Generation: 1}, "six provider errors in a row")

	testwait.Eventually(t, "the architect notice to commit and wake its lane", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(seenAtWake) >= 1
	})
	mu.Lock()
	defer mu.Unlock()
	if len(seenAtWake) != 1 || seenAtWake[0] != 1 || notices() != 1 {
		t.Fatalf("lanes saw %v rows at wake; outbox has %d provider notices, want one wake with one committed row", seenAtWake, notices())
	}
	assertNoProviderErrorControllerRows(t, pool)
}

// A worker's provider errors go to its architect and a child architect's go to its parent.
// A root architect's provider errors go only to the daemon log, not back to the failing session.
func TestAProviderErrorRunHasOnlyItsArchitectNoticeOrRootErrorLog(t *testing.T) {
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
		for _, registered := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/registered=%t", tc.name, registered), func(t *testing.T) {
				pool := isolatedOutboxPool(t)
				ctx := t.Context()
				records := record.NewStore()
				noticeTree(t, pool, records, false)
				if registered {
					registerProjectController(t, pool, "LEGION")
				}
				lines := make(providerErrorLog, 8)
				log := slog.New(slog.NewJSONHandler(lines, nil))
				projected := projectRecords{Store: records, project: "LEGION", log: log}
				engine := workflow.New(projected, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, log, workflowtest.Core)
				admission := admit.New(projected, engine, 1, "LEGION", log)
				w := &workflowRuntime{pool: pool, records: projected, admission: admission, log: log}
				token := mustClaimToken(t, tc.issue, tc.role)
				w.providerErrorRunReached(supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-1",
					Issue: tc.issue, Role: tc.role, Generation: 17}, reason)

				if tc.architect == "" {
					select {
					case line := <-lines:
						var got map[string]any
						if err := json.Unmarshal([]byte(line), &got); err != nil {
							t.Fatal(err)
						}
						delete(got, "time")
						want := map[string]any{
							"level": "ERROR", "msg": "supervise: a root architect's turns keep ending in a provider error",
							"issue": "LEGION-1", "tree": "LEGION-1", "claim": "legion-legion-legion-1-architect",
							"launch": float64(17), "reason": reason,
						}
						if !reflect.DeepEqual(got, want) {
							t.Fatalf("root provider-error log = %+v, want %+v", got, want)
						}
					case <-time.After(10 * time.Second):
						t.Fatal("no committed root provider-error log")
					}
					if outboxRows(t, pool) != 0 || len(lines) != 0 {
						t.Fatalf("root provider error produced extra logs or outbox rows: %d logs, %d rows", len(lines), outboxRows(t, pool))
					}
					return
				}

				awaitProviderErrorNotice(t, pool)
				assertNoProviderErrorControllerRows(t, pool)
				sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
				architectClaim(t, sup, "LEGION-1", supervise.StateWorking)
				if tc.issue != "LEGION-1" {
					architectClaim(t, sup, tc.issue, supervise.StateWorking)
				}
				publisher := &holderPublisher{}
				if registered {
					publisher.holds(legionController, "ses-controller")
				}
				runner := &outbox{log: log, pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup, project: "legion", now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
				if err := runner.RunOnce(ctx); err != nil {
					t.Fatalf("run the notices: %v", err)
				}

				_, delivered := publisher.snapshot()
				want := record.Notice{Kind: record.ProviderErrorsNotice, Role: tc.role, Reason: reason}
				topic, message := architectTopic(t, tc.architect), "provider-errors on "+tc.issue
				if len(delivered) != 1 || delivered[0].topic != topic || delivered[0].message != message ||
					!reflect.DeepEqual(delivered[0].payload, want) || outboxRows(t, pool) != 0 {
					t.Fatalf("delivered %+v, want one %q on %s carrying %+v and no remaining rows", delivered, message, topic, want)
				}
			})
		}
	}
}

type providerErrorLog chan string

func (lines providerErrorLog) Write(line []byte) (int, error) {
	lines <- string(line)
	return len(line), nil
}

// An agent can do a step of a different role than the one it started under.
// The architect's notice names the step's role and does not route to either worker claim.
func TestAProviderErrorsNoticeNamesTheStepRoleNotTheAgentClaim(t *testing.T) {
	t.Parallel()
	const reason = "6 turns in a row on claude-opus-4-8 ended in the provider's reasoning_extraction content filter"
	for _, tc := range []struct {
		name  string
		token claim.Token
	}{
		{name: "key a's agent on the tester's step", token: mustClaimToken(t, "LEGION-1", claim.RoleImplementer)},
		{name: "the tester's own claim", token: mustClaimToken(t, "LEGION-1", claim.RoleTester)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := isolatedOutboxPool(t)
			ctx := context.Background()
			records := record.NewStore()
			noticeTree(t, pool, records, false)
			registerProjectController(t, pool, "LEGION")
			log := quietLogger()
			projected := projectRecords{Store: records, project: "LEGION", log: log}
			engine := workflow.New(projected, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, log, workflowtest.Core)
			admission := admit.New(projected, engine, 1, "LEGION", log)
			w := &workflowRuntime{pool: pool, records: projected, admission: admission, engine: engine,
				handlers: []intake.Handler{engine, admission}, dispatchProject: "LEGION", log: log}

			w.providerErrorRunReached(supervise.Claim{Token: tc.token, Project: "legion", Tree: "LEGION-1", Issue: "LEGION-1",
				Role: claim.RoleTester, Generation: 1}, reason)
			awaitProviderErrorNotice(t, pool)
			assertNoProviderErrorControllerRows(t, pool)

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
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("the run of %s queued %+v, want only the architect's notice naming the role and no claim: %+v", tc.token, got, want)
			}
		})
	}
}

func awaitProviderErrorNotice(t *testing.T, pool *store.Pool) {
	t.Helper()
	testwait.Eventually(t, "the architect's provider-errors notice to commit", func() bool {
		var n int
		if err := pool.QueryRow(t.Context(), `select count(*) from outbox where kind = 'notice' and payload->>'kind' = 'provider-errors'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n > 0
	})
}

func assertNoProviderErrorControllerRows(t *testing.T, pool *store.Pool) {
	t.Helper()
	var n int
	if err := pool.QueryRow(t.Context(), `select count(*) from outbox where kind = 'controller_notice' and payload->>'kind' = 'provider-errors'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("queued %d controller provider-error notices, want none", n)
	}
}
