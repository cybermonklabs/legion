package daemon

import (
	"context"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// A provider outage sends the project's controller nothing: each issue's architect is told of its
// own claim's run of provider errors, and no notice goes to the controller, however many agents
// the outage reaches (INFRA-9487 R2: outages send no notice). The controller's registered session
// holds its topic live throughout, so a notice queued for it would be published; none is, before the
// outbox's sweep interval closes or after it. Each claim's run is recorded in the store before its
// report, as the machine's own write records it.
func TestAProviderOutageSendsTheControllerNothing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	st, err := store.Open(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	project, err := claim.ProjectToken("LEGION")
	if err != nil {
		t.Fatal(err)
	}
	generation, err := st.MintController(ctx, project, []byte("capability"))
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := st.RegisterController(ctx, project, generation, "ses-outage-controller", []byte("secret"), time.Now(), 0); err != nil || !ok {
		t.Fatalf("register controller: %t, %v", ok, err)
	}
	log := quietLogger()
	const projectKey = "LEGION"
	const reason = "six turns in a row refused by the same model provider"
	publisher := &holderPublisher{}
	publisher.holds(legionController, "ses-outage-controller")
	var clock atomic.Int64
	clock.Store(time.Now().UTC().UnixNano())
	now := func() time.Time { return time.Unix(0, clock.Load()).UTC() }
	const sweep = time.Second
	newRuntime := func() *workflowRuntime {
		records := record.NewStore()
		projected := projectRecords{Store: records, project: projectKey, log: log}
		engine := workflow.New(projected, workflow.Config{Project: projectKey, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, log, workflowtest.Core)
		admission := admit.New(projected, engine, 4, projectKey, log)
		sup, _ := newOutboxSupervisor(t, project, t.TempDir())
		runner := &outbox{log: log, pool: pool, dispatchProject: projectKey, records: records, notices: publisher,
			supervisor: sup, project: project, now: now, sweepEvery: sweep, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: now}
		return &workflowRuntime{pool: pool, records: projected, admission: admission, engine: engine, dispatchProject: projectKey, log: log, outbox: runner}
	}
	w := newRuntime()
	put := func(c supervise.Claim) {
		t.Helper()
		if _, err := st.PutClaim(ctx, c); err != nil {
			t.Fatalf("record %s's run of provider errors: %v", c.Token, err)
		}
	}
	var agents []supervise.Claim
	for _, issue := range []string{"LEGION-1", "LEGION-2", "LEGION-3"} {
		for _, role := range []claim.Role{claim.RoleTester, claim.RoleReviewer} {
			token, err := claim.NewToken(project, issue, role)
			if err != nil {
				t.Fatal(err)
			}
			c := supervise.Claim{Token: token, Project: project, Tree: issue, Issue: issue, Role: role,
				Generation: 1, State: supervise.StateQueued, ProviderErrorRun: 6}
			put(c)
			w.providerErrorRunReached(c, reason)
			agents = append(agents, c)
		}
	}
	testwait.Eventually(t, "each architect's provider-error notice to commit", func() bool {
		var rows int
		if err := pool.QueryRow(ctx, `select count(*) from outbox where project = $1 and kind = $2
			and payload->>'kind' = 'provider-errors' and payload->>'reason' = $3`,
			projectKey, string(record.OutboxKindNotice), reason).Scan(&rows); err != nil {
			t.Fatal(err)
		}
		return rows == len(agents)
	})
	controllerRows := func() int {
		t.Helper()
		var rows int
		if err := pool.QueryRow(ctx, `select count(*) from outbox where project = $1 and kind = $2`,
			projectKey, string(record.OutboxKindControllerNotice)).Scan(&rows); err != nil {
			t.Fatal(err)
		}
		return rows
	}
	controllerPublications := func() []outboxPublish {
		_, delivered := publisher.snapshot()
		return slices.DeleteFunc(delivered, func(notice outboxPublish) bool {
			return notice.topic != controllerRoleTopic || !strings.HasPrefix(notice.message, "provider-errors")
		})
	}
	drain := func() {
		t.Helper()
		if err := w.outbox.RunOnce(ctx); err != nil {
			t.Fatal(err)
		}
	}
	for interval := 0; interval < 3; interval++ {
		drain()
		if rows, got := controllerRows(), controllerPublications(); rows != 0 || len(got) != 0 {
			t.Fatalf("after %d sweep intervals a provider outage of %d agents left %d controller notice rows and published %+v to the controller, want none: each architect is told",
				interval, len(agents), rows, got)
		}
		clock.Add(int64(sweep + time.Millisecond))
	}
}
