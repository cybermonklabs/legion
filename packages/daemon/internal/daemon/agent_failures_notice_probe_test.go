package daemon

import (
	"context"
	"fmt"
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

// Isolate the seam after the supervisor's provider-error count reaches its notice threshold.
// The architect's per-worker notices are not controller notices and must not count as such.
func TestAgentFailuresControllerOutageNoticeBoundary(t *testing.T) {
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
	const firstReason = "six turns in a row refused by the same model provider"
	const laterReason = "six more refusals in a later interval"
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
	var agents []supervise.Claim
	for _, issue := range []string{"LEGION-1", "LEGION-2", "LEGION-3"} {
		for _, role := range []claim.Role{claim.RoleTester, claim.RoleReviewer} {
			token, err := claim.NewToken(project, issue, role)
			if err != nil {
				t.Fatal(err)
			}
			c := supervise.Claim{Token: token, Project: project, Tree: issue, Issue: issue, Role: role,
				Generation: 1, State: supervise.StateQueued, ProviderErrorRun: 6}
			w.providerErrorRunReached(c, firstReason)
			agents = append(agents, c)
		}
	}
	awaitArchitectRows := func(reason string, want int) {
		t.Helper()
		// The architect's own notice commits with the corresponding controller membership.
		testwait.Eventually(t, "architect provider-error rows to commit", func() bool {
			var rows int
			if err := pool.QueryRow(ctx, `select count(*) from outbox where project = $1 and kind = $2
				and payload->>'kind' = 'provider-errors' and payload->>'reason' = $3`,
				projectKey, string(record.OutboxKindNotice), reason).Scan(&rows); err != nil {
				t.Fatal(err)
			}
			return rows == want
		})
	}
	awaitArchitectRows(firstReason, len(agents))
	controllerPublications := func() []outboxPublish {
		_, delivered := publisher.snapshot()
		return slices.DeleteFunc(delivered, func(notice outboxPublish) bool {
			return notice.topic != controllerRoleTopic || !strings.HasPrefix(notice.message, "provider-errors")
		})
	}
	drain := func(w *workflowRuntime) {
		t.Helper()
		if err := w.outbox.RunOnce(ctx); err != nil {
			t.Fatal(err)
		}
	}
	drain(w)
	if got := len(controllerPublications()); got != 0 {
		t.Errorf("controller outage notices before the collection interval closed = %d, want zero", got)
	}
	// Replace both the callback owner and the outbox runner before flushing. Their next
	// observations come from PostgreSQL, not a collector retained in this process.
	w = newRuntime()
	clock.Add(int64(sweep + time.Millisecond))
	drain(w)
	got := controllerPublications()
	if len(got) != 1 {
		t.Fatalf("controller outage notices = %d, want one naming all six agents", len(got))
	}
	readMembership := func(notice outboxPublish, members []supervise.Claim) {
		t.Helper()
		text := fmt.Sprintf("%s %+v", notice.message, notice.payload)
		for _, agent := range agents {
			if contains := strings.Contains(text, string(agent.Token)); contains != slices.ContainsFunc(members, func(c supervise.Claim) bool {
				return c.Token == agent.Token
			}) {
				t.Errorf("controller notice %s membership of %s: %t; payload %s", notice.key, agent.Token, contains, text)
			}
		}
	}
	readMembership(got[0], agents)
	firstKey := got[0].key

	later := agents[2:4]
	for _, c := range later {
		w.providerErrorRunReached(c, laterReason)
	}
	awaitArchitectRows(laterReason, len(later))
	clock.Add(int64(sweep + time.Millisecond))
	drain(w)
	got = controllerPublications()
	if len(got) != 2 || firstKey == "" || got[1].key == "" || got[1].key == firstKey {
		t.Fatalf("controller publications across two intervals = %+v, want two distinct durable keys", got)
	}
	readMembership(got[1], later)
}
